package main

import (
	"html"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/acar-black-box/acar-server/internal/segments"
	"github.com/acar-black-box/acar-server/internal/segments/segmenttest"
)

// readMP4 reads one of the MP4s made for the tests: see
// internal/segments/testdata/README.md.
func readMP4(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile("internal/segments/testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// sealAt makes Segment number of Recording id, its capture started at by the
// phone's clock, with content as its MP4.
func (p *phone) sealAt(id segments.RecordingID, number uint32, mode segments.Mode, at time.Time, content []byte) []byte {
	p.t.Helper()
	h := segments.Header{Recording: id, Number: number, CapturedAt: at, Mode: mode}
	return segmenttest.Seal(p.t, p.serverKey, h, content)
}

// send seals and uploads Segment number of Recording id, and checks it gets
// its Receipt.
func (p *phone) send(id segments.RecordingID, number uint32, mode segments.Mode, at time.Time, content []byte) {
	p.t.Helper()
	file := p.sealAt(id, number, mode, at, content)
	wantReceipt(p.t, p.upload(file), http.StatusCreated, file)
}

// finish sends the end of Recording id and checks it is kept.
func (p *phone) finish(id segments.RecordingID, status string, count int64) {
	p.t.Helper()
	if a := p.end(id.String(), endRequest{status, count}); a.status != http.StatusCreated {
		p.t.Fatalf("end of %s: %d %v, want 201", id, a.status, a.body)
	}
}

// listRow is a row of the list of Recordings: the Recording it is about,
// and its text as a reader sees it.
type listRow struct {
	id   string
	text string
}

var (
	rowPattern = regexp.MustCompile(`(?s)<tr data-recording="([0-9a-f-]+)">(.*?)</tr>`)
	tagPattern = regexp.MustCompile(`<[^>]*>`)
)

// visibleText is what a reader sees of some HTML: its text, spaces collapsed.
func visibleText(h string) string {
	return strings.Join(strings.Fields(html.UnescapeString(tagPattern.ReplaceAllString(h, " "))), " ")
}

func listRows(body string) []listRow {
	var rows []listRow
	for _, m := range rowPattern.FindAllStringSubmatch(body, -1) {
		rows = append(rows, listRow{id: m[1], text: visibleText(m[2])})
	}
	return rows
}

// wantRows checks the list shows the Recordings ids, in that order.
func wantRows(t *testing.T, body string, ids ...segments.RecordingID) []listRow {
	t.Helper()
	rows := listRows(body)
	var got, want []string
	for _, r := range rows {
		got = append(got, r.id)
	}
	for _, id := range ids {
		want = append(want, id.String())
	}
	if strings.Join(got, " ") != strings.Join(want, " ") {
		t.Fatalf("the list shows\n%v\nwant\n%v\nbody:\n%s", got, want, body)
	}
	return rows
}

func wantText(t *testing.T, r listRow, texts ...string) {
	t.Helper()
	for _, text := range texts {
		if !strings.Contains(r.text, text) {
			t.Errorf("the row of %s does not say %q: %q", r.id, text, r.text)
		}
	}
}

// march1 is 1 March 2026 at hh:mm UTC; the server's clock starts at 09:00.
func march1(hh, mm int) time.Time { return time.Date(2026, 3, 1, hh, mm, 0, 0, time.UTC) }

func TestHomeListsTheRecordingsNewestFirstWithWhatTheServerHolds(t *testing.T) {
	s := startServer(t, t.TempDir())
	alice := setupAlice(t, s)
	lea := pairedPhone(t, s, alice, "Téléphone de Léa")
	clip := readMP4(t, "av-1.mp4") // 2 s
	older, newer, empty := newRecordingID(t), newRecordingID(t), newRecordingID(t)

	// Segment 1 comes first: the date is still that of Segment 0, once received.
	lea.send(older, 1, segments.Video, march1(7, 0).Add(2*time.Second), clip)
	lea.send(older, 0, segments.Video, march1(7, 0), clip)
	lea.send(older, 3, segments.Video, march1(7, 0).Add(6*time.Second), clip)
	lea.finish(older, "finished", 5)
	lea.send(newer, 0, segments.Video, march1(8, 30), clip)
	lea.send(newer, 1, segments.Video, march1(8, 30).Add(2*time.Second), clip)
	s.clock.Advance(3 * time.Hour)
	lea.finish(empty, "interrupted", 3) // no Segment: dated by the server, at 12:00

	rows := wantRows(t, alice.get("/").body, empty, newer, older)

	wantText(t, rows[0], "1 mars 2026 à 12:00 UTC", "Téléphone de Léa", "incomplet, aucun Segment reçu", "interrompu",
		"3 Segments manquants")
	wantText(t, rows[1], "1 mars 2026 à 08:30 UTC", "Téléphone de Léa", "00:04", "en cours", "il y a 3 h")
	wantText(t, rows[2], "1 mars 2026 à 07:00 UTC", "00:10", "incomplet", "terminé", "2 Segments manquants", "il y a 3 h")
	if strings.Contains(rows[1].text, "manquant") {
		t.Errorf("a Recording under way with no hole reports Segments missing: %q", rows[1].text)
	}
	for _, r := range rows {
		if strings.Contains(r.text, "altéré") {
			t.Errorf("the row of %s reports Segments altered: %q", r.id, r.text)
		}
	}
	if !strings.Contains(alice.get("/").body, `<time datetime="2026-03-01T07:00:00Z">`) {
		t.Error("the date is not in a <time> element carrying the exact instant, for the script to show it in the browser's time zone")
	}

	// Once every Segment is in, the Recording is complete.
	lea.send(newer, 2, segments.Video, march1(8, 30).Add(4*time.Second), clip)
	lea.finish(newer, "finished", 3)
	rows = wantRows(t, alice.get("/").body, empty, newer, older)
	wantText(t, rows[1], "00:06", "complet", "terminé", "il y a 0 s")
}

var optionPattern = regexp.MustCompile(`<option value="(\d+)"[^>]*>([^<]+)</option>`)

// deviceFilter finds the value of the Device labelled label in the list's filter.
func deviceFilter(t *testing.T, body, label string) string {
	t.Helper()
	for _, m := range optionPattern.FindAllStringSubmatch(body, -1) {
		if html.UnescapeString(m[2]) == label {
			return m[1]
		}
	}
	t.Fatalf("no Device %q in the filter:\n%s", label, body)
	return ""
}

func TestARevokedDeviceIsToldApartFromTheNewOneOfTheSameName(t *testing.T) {
	s := startServer(t, t.TempDir())
	alice := setupAlice(t, s)
	before := pairedPhone(t, s, alice, "Téléphone de Léa")
	video, audio := newRecordingID(t), newRecordingID(t)
	before.send(video, 0, segments.Video, march1(8, 0), readMP4(t, "av-1.mp4"))
	wantRedirect(t, alice.post(revokePath(t, alice, "Téléphone de Léa"), nil), "/appareils")
	after := pairedPhone(t, s, alice, "Téléphone de Léa") // reinstalled: a new Device
	after.send(audio, 0, segments.Audio, march1(8, 30), readMP4(t, "audio.mp4"))

	body := alice.get("/").body
	rows := wantRows(t, body, audio, video)

	wantText(t, rows[1], "Téléphone de Léa (révoqué le 1 mars)")
	wantText(t, rows[0], "Téléphone de Léa", "Audio")
	if strings.Contains(rows[0].text, "révoqué") || strings.Contains(rows[1].text, "Audio") {
		t.Errorf("the rows mix up the two Devices or the two modes: %q, %q", rows[0].text, rows[1].text)
	}
	revoked := deviceFilter(t, body, "Téléphone de Léa (révoqué le 1 mars)")
	wantRows(t, alice.get("/?appareil="+revoked).body, video)
	wantRows(t, alice.get("/?appareil="+deviceFilter(t, body, "Téléphone de Léa")).body, audio)
}

func TestTheListIsFilteredByDeviceReceptionStatusAndPeriod(t *testing.T) {
	s := startServer(t, t.TempDir())
	alice := setupAlice(t, s)
	lea := pairedPhone(t, s, alice, "Téléphone de Léa")
	maxPhone := pairedPhone(t, s, alice, "Téléphone de Max")
	clip := readMP4(t, "av-1.mp4")
	complete, receiving, incomplete, latest := newRecordingID(t), newRecordingID(t), newRecordingID(t), newRecordingID(t)
	lea.send(complete, 0, segments.Video, time.Date(2026, 2, 28, 23, 30, 0, 0, time.UTC), clip)
	lea.finish(complete, "finished", 1)
	maxPhone.send(receiving, 0, segments.Video, march1(0, 30), clip)
	lea.send(incomplete, 0, segments.Video, march1(10, 0), clip)
	lea.finish(incomplete, "interrupted", 2)
	lea.send(latest, 0, segments.Video, time.Date(2026, 3, 2, 8, 0, 0, 0, time.UTC), clip)
	leaID := deviceFilter(t, alice.get("/").body, "Téléphone de Léa")

	cases := map[string][]segments.RecordingID{
		"":                             {latest, incomplete, receiving, complete},
		"?appareil=" + leaID:           {latest, incomplete, complete},
		"?etat=en-cours":               {latest, receiving},
		"?etat=complet":                {complete},
		"?etat=incomplet":              {incomplete},
		"?du=2026-03-01":               {latest, incomplete, receiving},
		"?au=2026-03-01":               {incomplete, receiving, complete},
		"?du=2026-03-01&au=2026-03-01": {incomplete, receiving},
		// Days of Paris in winter, an hour ahead of UTC: 1 March starts on 28 February at 23:00 UTC.
		"?du=2026-03-01&au=2026-03-01&decalage=60":                           {incomplete, receiving, complete},
		"?appareil=" + leaID + "&du=2026-03-01&au=2026-03-01":                {incomplete},
		"?appareil=" + leaID + "&etat=en-cours":                              {latest},
		"?appareil=" + leaID + "&etat=incomplet&du=2026-03-01&decalage=-300": {incomplete},
		"?etat=nimporte&du=hier":                                             {latest, incomplete, receiving, complete},
	}
	for query, want := range cases {
		t.Run(query, func(t *testing.T) {
			wantRows(t, alice.get("/"+query).body, want...)
		})
	}

	none := alice.get("/?appareil=" + leaID + "&etat=en-cours&au=2026-03-01")
	wantPage(t, none, http.StatusOK, "Aucun enregistrement ne correspond à ces filtres.",
		`<option value="`+leaID+`" selected>Téléphone de Léa</option>`, `<option value="en-cours" selected>`, `name="au" value="2026-03-01"`)
}

func TestOlderRecordingsAreOnPagesOf50ThatNewOnesDoNotShift(t *testing.T) {
	s := startServer(t, t.TempDir())
	alice := setupAlice(t, s)
	lea := pairedPhone(t, s, alice, "Téléphone de Léa")
	var all []segments.RecordingID // newest first
	for i := range 55 {
		id := newRecordingID(t)
		lea.finish(id, "interrupted", 0) // complete, dated by the server
		if i%10 == 0 {
			lea.finish(newRecordingID(t), "interrupted", 1) // incomplete, filtered out below
		}
		all = append([]segments.RecordingID{id}, all...)
		s.clock.Advance(time.Minute)
	}

	first := alice.get("/?etat=complet").body
	wantRows(t, first, all[:50]...)
	older := regexp.MustCompile(`<a href="([^"]+)">Plus anciens</a>`).FindStringSubmatch(first)
	if older == nil {
		t.Fatalf("no link to older Recordings:\n%s", first)
	}
	next := html.UnescapeString(older[1])
	if !strings.Contains(next, "etat=complet") {
		t.Errorf("the link to older Recordings %q forgets the filter", next)
	}
	wantRows(t, alice.get(next).body, all[50:]...)

	// A new Recording shows on the first page only.
	newest := newRecordingID(t)
	lea.finish(newest, "finished", 0)
	second := alice.get(next).body
	wantRows(t, second, all[50:]...)
	if strings.Contains(second, "Plus anciens") {
		t.Error("the last page links to older Recordings")
	}
	wantRows(t, alice.get("/?etat=complet").body, append([]segments.RecordingID{newest}, all[:49]...)...)
}

func TestTheListScriptGetsTheTableAloneWithItsFilters(t *testing.T) {
	s := startServer(t, t.TempDir())
	alice := setupAlice(t, s)
	lea := pairedPhone(t, s, alice, "Téléphone de Léa")
	clip := readMP4(t, "av-1.mp4")
	receiving, done := newRecordingID(t), newRecordingID(t)
	lea.send(done, 0, segments.Video, march1(7, 0), clip)
	lea.finish(done, "finished", 1)
	lea.send(receiving, 0, segments.Video, march1(8, 0), clip)

	refresh := func(path string) page {
		req, _ := http.NewRequest(http.MethodGet, s.url+path, nil)
		req.Header.Set("Acar-Partial", "1")
		return alice.do(req)
	}
	p := refresh("/?etat=en-cours")
	wantPage(t, p, http.StatusOK, "00:02")
	if strings.Contains(p.body, "<html") || strings.Contains(p.body, `id="filters"`) {
		t.Errorf("the refresh got the whole page, not the table alone:\n%s", p.body)
	}
	if got := p.header.Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store", got)
	}
	wantRows(t, p.body, receiving)

	s.clock.Advance(10 * time.Second)
	lea.send(receiving, 1, segments.Video, march1(8, 0).Add(2*time.Second), clip)
	rows := wantRows(t, refresh("/?etat=en-cours").body, receiving)
	wantText(t, rows[0], "00:04", "il y a 0 s")
	s.clock.Advance(2 * time.Minute)
	wantText(t, wantRows(t, refresh("/?etat=en-cours").body, receiving)[0], "il y a 2 min")

	wantRedirect(t, newBrowser(t, s).get("/?etat=en-cours"), "/login?next="+url.QueryEscape("/?etat=en-cours"))
}
