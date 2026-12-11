package main

import (
	"bufio"
	"database/sql"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/acar-black-box/acar-server/internal/segments"
)

// journalRow is an entry of the audit log, as the Journal page shows it.
type journalRow struct {
	id   string
	text string
	html string
}

var journalRowPattern = regexp.MustCompile(`(?s)<tr data-entry="(\d+)"[^>]*>(.*?)</tr>`)

// journal reads a page of the Journal, its entries and its link to older ones.
func journal(t *testing.T, b *browser, query string) (rows []journalRow, older string) {
	t.Helper()
	p := b.get("/journal" + query)
	wantPage(t, p, http.StatusOK, "<h1>Journal</h1>")
	for _, m := range journalRowPattern.FindAllStringSubmatch(p.body, -1) {
		rows = append(rows, journalRow{id: m[1], text: visibleText(m[2]), html: m[2]})
	}
	if m := regexp.MustCompile(`<a class="older" href="([^"]+)">`).FindStringSubmatch(p.body); m != nil {
		older = strings.ReplaceAll(m[1], "&amp;", "&")
	}
	return rows, older
}

// wantEntries checks the Journal's entries say texts, the newest first.
func wantEntries(t *testing.T, rows []journalRow, texts ...string) {
	t.Helper()
	var got []string
	for _, r := range rows {
		got = append(got, r.text)
	}
	if len(rows) != len(texts) {
		t.Fatalf("the Journal shows %d entries, want %d:\n%s", len(rows), len(texts), strings.Join(got, "\n"))
	}
	for i, text := range texts {
		if !strings.Contains(rows[i].text, text) {
			t.Errorf("entry %d says %q, want %q\nall:\n%s", i, rows[i].text, text, strings.Join(got, "\n"))
		}
	}
}

func TestTheJournalTellsWhoDidWhatAndStaysReadableAfterwards(t *testing.T) {
	dataDir := t.TempDir()
	s := startServer(t, dataDir)
	alice := setupAlice(t, s)
	lea := pairedPhone(t, s, alice, "Téléphone de Léa")
	newReader(t, s, alice, "bob")
	bobID := accountID(t, alice, "bob")
	wantRedirect(t, alice.post("/comptes/"+bobID+"/role", roleForm("admin")), "/comptes")
	link, _ := url.Parse(linkFromPage(t, alice.post("/comptes/"+bobID+"/reinitialiser", nil)))
	wantRedirect(t, newBrowser(t, s).post(link.Path, acceptForm("", "bob's new passphrase")), "/")
	if _, err := runResetPassword(t, dataDir, "bob"); err != nil {
		t.Fatal(err)
	}
	invite(t, alice, "reader", "Pour Max")
	id := regexp.MustCompile(`/comptes/invitations/(\d+)/annuler`).FindStringSubmatch(alice.get("/comptes").body)[1]
	wantRedirect(t, alice.post("/comptes/invitations/"+id+"/annuler", nil), "/comptes")

	rec := newRecordingID(t)
	lea.send(rec, 0, segments.Video, march1(8, 0), readMP4(t, "av-1.mp4"))
	carol := newReader(t, s, alice, "carol")
	carol.get("/enregistrements/" + rec.String())
	carol.download(rec)
	base := "/enregistrements/" + rec.String()
	wantRedirect(t, alice.post(base+"/supprimer", nil), "/")
	wantRedirect(t, alice.post(base+"/restaurer", nil), base)
	wantRedirect(t, alice.post(revokePath(t, alice, "Téléphone de Léa"), nil), "/appareils")
	wantRedirect(t, alice.post("/comptes/"+accountID(t, alice, "carol")+"/fermer", nil), "/comptes")
	wantRedirect(t, alice.post(base+"/supprimer", nil), "/")

	what := "Enregistrement du 1 mars 2026 à 08:00 UTC (Téléphone de Léa)"
	newest := []string{
		"alice Suppression " + what,
		"alice Compte fermé Compte carol",
		"alice Révocation Appareil « Téléphone de Léa »",
		"alice Restauration " + what,
		"alice Suppression " + what,
		"carol Téléchargement commencé " + what,
		"carol Consultation " + what,
		"carol Invitation acceptée Invitation « Pour carol » (Lecteur) Compte créé : carol",
		"alice Invitation créée Invitation « Pour carol » (Lecteur)",
		"alice Invitation annulée Invitation « Pour Max » (Lecteur)",
		"alice Invitation créée Invitation « Pour Max » (Lecteur)",
		"Hébergeur Mot de passe réinitialisé par l'Hébergeur Compte bob",
		"bob Réinitialisation utilisée Compte bob",
		"alice Réinitialisation créée Compte bob",
		"alice Rôle changé Compte bob de Lecteur à Admin",
		"bob Invitation acceptée Invitation « Pour bob » (Lecteur) Compte créé : bob",
		"alice Invitation créée Invitation « Pour bob » (Lecteur)",
		"alice Appairage Appareil « Téléphone de Léa »",
		"Code d'installation Premier Admin créé Compte alice",
	}
	rows, _ := journal(t, alice, "")
	wantEntries(t, rows, newest...)
	if !strings.Contains(rows[0].html, `<time datetime="2026-03-01T09:00:00Z">`) || !strings.Contains(rows[0].html, `href="`+base+`"`) {
		t.Errorf("an entry about a Recording still there has no time or no link to it: %s", rows[0].html)
	}

	// Seven days on, the Recording is purged by the server; the entries stay
	// readable, the closed Account's included.
	if err := s.stop(t); err != nil {
		t.Fatal(err)
	}
	s.clock.Advance(7 * day)
	s = startServerWithClock(t, dataDir, s.clock)
	alice = login(t, s, "alice", alicePassword)
	rows, _ = journal(t, alice, "")
	wantEntries(t, rows, append([]string{"Serveur Effacement " + what}, newest...)...)
	if strings.Contains(rows[0].html, `href="`+base+`"`) {
		t.Error("an entry links to a Recording purged")
	}
}

func TestAConsultationIsWrittenOncePerOpeningOfThePlaybackPage(t *testing.T) {
	s := startServer(t, t.TempDir())
	alice := setupAlice(t, s)
	lea := pairedPhone(t, s, alice, "Téléphone de Léa")
	bob := newReader(t, s, alice, "bob")
	id := newRecordingID(t)
	lea.send(id, 0, segments.Video, march1(8, 0), readMP4(t, "av-1.mp4"))
	base := "/enregistrements/" + id.String()

	bob.get(base)
	pl := bob.playlist(id)
	bob.media(id, pl.maps[0])
	bob.media(id, pl.entries[0].uri)
	bob.state(id, "")
	bob.get(base)

	rows, _ := journal(t, alice, "?action=view")
	wantEntries(t, rows, "bob Consultation", "bob Consultation")
}

func TestTheJournalIsFilteredInItsAddressAndPaged(t *testing.T) {
	s := startServer(t, t.TempDir())
	alice := setupAlice(t, s)
	lea := pairedPhone(t, s, alice, "Téléphone de Léa")
	bob := newReader(t, s, alice, "bob")
	one, other := newRecordingID(t), newRecordingID(t)
	lea.send(one, 0, segments.Video, march1(8, 0), readMP4(t, "av-1.mp4"))
	lea.send(other, 0, segments.Video, march1(7, 0), readMP4(t, "av-1.mp4"))
	for range 52 {
		bob.get("/enregistrements/" + one.String())
	}
	alice.get("/enregistrements/" + one.String())
	bob.get("/enregistrements/" + other.String())

	// Newest first, 50 a page; the next page goes on from the last one.
	rows, older := journal(t, alice, "")
	if len(rows) != 50 || older == "" {
		t.Fatalf("first page: %d entries, older %q", len(rows), older)
	}
	rest, none := journal(t, alice, strings.TrimPrefix(older, "/journal"))
	// alice's setup, the Pairing, bob's Invitation and its acceptance, then 54 Consultations.
	if none != "" || len(rest) != 58-50 {
		t.Fatalf("second page: %d entries, older %q; want the 8 left", len(rest), none)
	}
	if mustAtoi(t, rest[0].id) >= mustAtoi(t, rows[49].id) {
		t.Errorf("the second page does not go on from the first: %s then %s", rows[49].id, rest[0].id)
	}

	// By author, closed Accounts included.
	bobID := accountID(t, alice, "bob")
	wantRedirect(t, alice.post("/comptes/"+bobID+"/fermer", nil), "/comptes")
	byBob, older := journal(t, alice, "?compte="+bobID)
	if len(byBob) != 50 || !strings.Contains(older, "compte="+bobID) {
		t.Errorf("bob's entries: %d, older %q; want 50 and a next page that keeps the filter", len(byBob), older)
	}
	for _, r := range byBob {
		if !strings.Contains(r.text, "UTC bob ") {
			t.Errorf("an entry not by bob: %q", r.text)
		}
	}
	page := alice.get("/journal")
	wantPage(t, page, http.StatusOK, `<option value="`+bobID+`">bob (fermé)</option>`)

	// By Recording, and by action.
	page = alice.get("/enregistrements/" + other.String())
	wantPage(t, page, http.StatusOK, `href="/journal?enregistrement=`+other.String()+`"`, "Historique")
	if strings.Contains(bob.get("/enregistrements/"+other.String()).body, "Historique") {
		t.Error("a Reader is offered the history")
	}
	byRecording, _ := journal(t, alice, "?enregistrement="+other.String())
	wantEntries(t, byRecording, "alice Consultation", "bob Consultation")
	views, _ := journal(t, alice, "?enregistrement="+one.String()+"&action=view&compte="+accountID(t, alice, "alice"))
	wantEntries(t, views, "alice Consultation")
	closures, _ := journal(t, alice, "?action=account_closed")
	wantEntries(t, closures, "alice Compte fermé Compte bob")
}

// bigMP4 is an MP4 of one video sample of size bytes: too big for the
// buffers between the server and a client that stops reading.
func bigMP4(size int) []byte {
	box := func(typ string, parts ...[]byte) []byte {
		var payload []byte
		for _, p := range parts {
			payload = append(payload, p...)
		}
		b := binary.BigEndian.AppendUint32(nil, uint32(8+len(payload)))
		return append(append(b, typ...), payload...)
	}
	u32 := func(vs ...uint32) []byte {
		var b []byte
		for _, v := range vs {
			b = binary.BigEndian.AppendUint32(b, v)
		}
		return b
	}
	matrix := u32(0x10000, 0, 0, 0, 0x10000, 0, 0, 0, 0x40000000)
	ftyp := box("ftyp", []byte("isom"), u32(0), []byte("isom"))
	moov := func(offset uint32) []byte {
		return box("moov",
			box("mvhd", u32(0, 0, 0, 1000, 1000, 0x10000), []byte{1, 0}, make([]byte, 10), matrix, make([]byte, 24), u32(2)),
			box("trak",
				box("tkhd", u32(3, 0, 0, 1, 0, 1000, 0, 0, 0, 0), matrix, u32(64<<16, 48<<16)),
				box("mdia",
					box("mdhd", u32(0, 0, 0, 1000, 1000, 0)),
					box("hdlr", u32(0, 0), []byte("vide"), make([]byte, 13)),
					box("minf",
						box("vmhd", u32(1), make([]byte, 8)),
						box("dinf", box("dref", u32(0, 1), box("url ", u32(1)))),
						box("stbl",
							box("stsd", u32(0, 1), box("avc1", make([]byte, 78))),
							box("stts", u32(0, 1, 1, 1000)),
							box("stsc", u32(0, 1, 1, 1, 1)),
							box("stsz", u32(0, 0, 1, uint32(size))),
							box("stco", u32(0, 1, offset)))))))
	}
	head := len(ftyp) + len(moov(0)) + 8
	return append(append(append(ftyp, moov(uint32(head))...), u32(uint32(8+size))...), append([]byte("mdat"), make([]byte, size)...)...)
}

func TestADownloadCutShortIsWrittenAgainAsInterrupted(t *testing.T) {
	s := startServer(t, t.TempDir())
	alice := setupAlice(t, s)
	lea := pairedPhone(t, s, alice, "Téléphone de Léa")
	id := newRecordingID(t)
	lea.send(id, 0, segments.Video, march1(8, 0), bigMP4(12<<20))
	lea.send(id, 1, segments.Video, march1(8, 0).Add(time.Second), bigMP4(12<<20))

	conn, err := net.Dial("tcp", s.addr)
	if err != nil {
		t.Fatal(err)
	}
	var cookie string
	for _, c := range alice.client.Jar.Cookies(&url.URL{Scheme: "http", Host: s.addr}) {
		cookie = c.Name + "=" + c.Value
	}
	fmt.Fprintf(conn, "GET /enregistrements/%s/telecharger HTTP/1.1\r\nHost: %s\r\nCookie: %s\r\n\r\n", id, s.addr, cookie)
	resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("download: %v %v", resp, err)
	}
	if _, err := io.ReadFull(resp.Body, make([]byte, 1000)); err != nil {
		t.Fatal(err)
	}
	conn.Close()

	deadline := time.Now().Add(10 * time.Second)
	for {
		rows, _ := journal(t, alice, "?enregistrement="+id.String())
		if len(rows) == 2 {
			wantEntries(t, rows, "alice Téléchargement interrompu", "alice Téléchargement commencé")
			if !strings.Contains(rows[0].text, "commencé à l'entrée n° "+rows[1].id) {
				t.Errorf("the interruption does not name its start, n° %s: %q", rows[1].id, rows[0].text)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("no interruption written: %v", rows)
		}
		time.Sleep(50 * time.Millisecond)
	}
	wantLog(t, s, `level=WARN msg="download interrupted" recording=`+id.String()+` username=alice`)

	// A download that ends writes nothing more.
	alice.download(id)
	if rows, _ := journal(t, alice, "?enregistrement="+id.String()); len(rows) != 3 {
		t.Errorf("a whole download wrote %d entries, want 1", len(rows)-2)
	}
}

func TestNothingCanChangeOrEraseTheAuditLog(t *testing.T) {
	dataDir := t.TempDir()
	s := startServer(t, dataDir)
	setupAlice(t, s)
	if err := s.stop(t); err != nil {
		t.Fatal(err)
	}

	db, err := sql.Open("sqlite", filepath.Join(dataDir, "acar.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, q := range []string{"UPDATE audit_log SET actor_name = 'mallory'", "DELETE FROM audit_log"} {
		if _, err := db.Exec(q); err == nil || !strings.Contains(err.Error(), "append-only") {
			t.Errorf("%s: %v, want it refused", q, err)
		}
	}
	var n int
	if err := db.QueryRow("SELECT COUNT(*) FROM audit_log WHERE actor_name <> 'mallory'").Scan(&n); err != nil || n != 1 {
		t.Errorf("audit log after the attempts: %d entries, %v", n, err)
	}
}
