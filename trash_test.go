package main

import (
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/acar-black-box/acar-server/internal/segments"
)

// trashRows lists the rows of the Trash, as a reader sees them.
func trashRows(t *testing.T, b *browser) []listRow {
	t.Helper()
	p := b.get("/corbeille")
	wantPage(t, p, http.StatusOK, "<h1>Corbeille</h1>")
	var rows []listRow
	for _, m := range regexp.MustCompile(`(?s)<tr data-deleted="([0-9a-f-]+)">(.*?)</tr>`).FindAllStringSubmatch(p.body, -1) {
		rows = append(rows, listRow{id: m[1], text: visibleText(m[2])})
	}
	return rows
}

func TestADeletedRecordingGoesToTheTrashForEveryoneAndAnAdminRestoresIt(t *testing.T) {
	s := startServer(t, t.TempDir())
	alice := setupAlice(t, s)
	bob := newReader(t, s, alice, "bob")
	lea := pairedPhone(t, s, alice, "Téléphone de Léa")
	id, other := newRecordingID(t), newRecordingID(t)
	clip := readMP4(t, "av-1.mp4")
	lea.send(id, 0, segments.Video, march1(8, 0), clip) // under way: no end yet
	lea.send(other, 0, segments.Video, march1(7, 0), clip)
	base := "/enregistrements/" + id.String()

	wantPage(t, alice.get(base), http.StatusOK, `href="`+base+`/supprimer"`)
	if strings.Contains(bob.get(base).body, "/supprimer") {
		t.Error("a Reader is offered to delete")
	}
	confirm := alice.get(base + "/supprimer")
	wantPage(t, confirm, http.StatusOK, "Supprimer l", "Téléphone de Léa", "Corbeille",
		`<time datetime="2026-03-08T09:00:00Z">8 mars 2026 à 09:00 UTC</time>`, `<form method="post" action="`+base+`/supprimer">`)
	wantRedirect(t, alice.post(base+"/supprimer", nil), "/")
	wantLog(t, s, `level=INFO msg="recording deleted" recording=`+id.String()+` by=alice`)

	// Gone from the list, for everyone.
	for _, b := range []*browser{alice, bob} {
		wantRows(t, b.get("/").body, other)
		wantRows(t, b.get("/?appareil=1&etat=en-cours").body, other)
	}
	// A Reader can no longer reach it at all.
	for _, path := range []string{base, base + "/lecture.m3u8", base + "/init/0.mp4", base + "/segments/0.m4s", base + "/etat", base + "/telecharger"} {
		wantPage(t, bob.get(path), http.StatusNotFound)
	}
	wantPage(t, bob.post(base+"/restaurer", nil), http.StatusNotFound)
	wantPage(t, bob.get(base+"/supprimer"), http.StatusNotFound)
	wantPage(t, bob.post(base+"/supprimer", nil), http.StatusNotFound)

	// An Admin still watches it, under a banner.
	page := alice.get(base)
	wantPage(t, page, http.StatusOK, "Dans la Corbeille : effacé le", "8 mars 2026 à 09:00 UTC", "sauf Restauration",
		`<form method="post" action="`+base+`/restaurer"`)
	if strings.Contains(page.body, base+"/supprimer") {
		t.Error("a Recording in the Trash is offered to be deleted again")
	}
	alice.playlist(id)
	wantPage(t, alice.media(id, "segments/0.m4s"), http.StatusOK)

	rows := trashRows(t, alice)
	if len(rows) != 1 || rows[0].id != id.String() {
		t.Fatalf("Trash rows: %v", rows)
	}
	wantText(t, rows[0], "1 mars 2026 à 08:00 UTC", "Téléphone de Léa", "00:02", "en cours",
		"Supprimé le 1 mars 2026 à 09:00 UTC par alice", "Effacé le 8 mars 2026 à 09:00 UTC")

	// The phone goes on sending: kept and acknowledged as before.
	lea.send(id, 1, segments.Video, march1(8, 0).Add(2*time.Second), clip)
	lea.finish(id, "finished", 2)

	wantRedirect(t, alice.post(base+"/restaurer", nil), base)
	wantLog(t, s, `level=INFO msg="recording restored" recording=`+id.String()+` by=alice`)
	row := wantRows(t, bob.get("/").body, id, other)[0]
	wantText(t, row, "complet", "terminé", "00:04")
	if strings.Contains(alice.get(base).body, "Dans la Corbeille") {
		t.Error("a restored Recording still shows the Trash banner")
	}
	if len(trashRows(t, alice)) != 0 {
		t.Error("a restored Recording is still in the Trash")
	}
	// Deleting or restoring twice changes nothing.
	wantRedirect(t, alice.post(base+"/restaurer", nil), base)
	wantPage(t, alice.get("/enregistrements/"+newRecordingID(t).String()+"/supprimer"), http.StatusNotFound)
	wantPage(t, alice.post("/enregistrements/"+newRecordingID(t).String()+"/restaurer", nil), http.StatusNotFound)
}

func TestDeletionAndRestorationFromAnotherSiteAreRefused(t *testing.T) {
	s := startServer(t, t.TempDir())
	alice := setupAlice(t, s)
	lea := pairedPhone(t, s, alice, "Téléphone de Léa")
	id := newRecordingID(t)
	lea.send(id, 0, segments.Video, march1(8, 0), readMP4(t, "av-1.mp4"))

	for _, action := range []string{"supprimer", "restaurer"} {
		req, _ := http.NewRequest(http.MethodPost, s.url+"/enregistrements/"+id.String()+"/"+action, nil)
		req.Header.Set("Sec-Fetch-Site", "cross-site")
		if p := alice.do(req); p.status != http.StatusForbidden {
			t.Errorf("cross-site %s = %d, want 403", action, p.status)
		}
	}
	wantRows(t, alice.get("/").body, id)
}

func TestTheServerPurgesARecordingSevenDaysAfterItsDeletionForGood(t *testing.T) {
	dataDir := t.TempDir()
	s := startServer(t, dataDir)
	alice := setupAlice(t, s)
	lea := pairedPhone(t, s, alice, "Téléphone de Léa")
	id := newRecordingID(t)
	clip := readMP4(t, "av-1.mp4")
	lea.send(id, 0, segments.Video, march1(8, 0), clip)
	unsent := lea.sealAt(id, 1, segments.Video, march1(8, 0).Add(2*time.Second), clip)
	wantRedirect(t, alice.post("/enregistrements/"+id.String()+"/supprimer", nil), "/")
	folder := filepath.Join(dataDir, "recordings", id.String())

	restart := func(by time.Duration) *runningServer {
		t.Helper()
		if err := s.stop(t); err != nil {
			t.Fatal(err)
		}
		s.clock.Advance(by)
		s = startServerWithClock(t, dataDir, s.clock)
		lea.s = s
		return s
	}

	restart(7*day - time.Second)
	alice = login(t, s, "alice", alicePassword)
	if rows := trashRows(t, alice); len(rows) != 1 {
		t.Fatalf("purged before 7 days: %v", rows)
	}
	if _, err := os.Stat(folder); err != nil {
		t.Fatalf("the Recording's folder went before its Purge: %v", err)
	}

	restart(time.Second)
	alice = login(t, s, "alice", alicePassword)
	if rows := trashRows(t, alice); len(rows) != 0 {
		t.Errorf("still in the Trash after 7 days: %v", rows)
	}
	wantPage(t, alice.get("/enregistrements/"+id.String()), http.StatusNotFound)
	if _, err := os.Stat(folder); !os.IsNotExist(err) {
		t.Errorf("the Recording's folder is still there: %v", err)
	}
	wantLog(t, s, `level=INFO msg="recording purged" recording=`+id.String())

	// It never comes back, whatever the phone sends.
	wantAPIError(t, lea.upload(unsent), http.StatusGone, "recording_deleted")
	wantAPIError(t, lea.end(id.String(), endRequest{"finished", 2}), http.StatusGone, "recording_deleted")
	wantAPIError(t, lea.end(id.String(), map[string]any{"status": "nonsense"}), http.StatusGone, "recording_deleted")
	wantAPIError(t, uploadAs(t, s, "Bearer "+newUploadToken(t), unsent, contentDigest(unsent)), http.StatusUnauthorized, "unauthorized")
	if _, err := os.Stat(folder); !os.IsNotExist(err) {
		t.Errorf("a refused Segment made the folder again: %v", err)
	}
	// Even from another Device.
	maxPhone := pairedPhone(t, s, alice, "Téléphone de Max")
	wantAPIError(t, maxPhone.upload(maxPhone.sealAt(id, 2, segments.Video, march1(8, 0), clip)), http.StatusGone, "recording_deleted")

	// A folder a stop left halfway through a Purge goes at the next start.
	if err := os.MkdirAll(folder, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(folder, "000000.segment"), unsent, 0o600); err != nil {
		t.Fatal(err)
	}
	restart(time.Minute)
	if _, err := os.Stat(folder); !os.IsNotExist(err) {
		t.Errorf("the folder left by a stop was not removed at startup: %v", err)
	}
}
