package main

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/acar-black-box/acar-server/internal/segments"
	"github.com/acar-black-box/acar-server/internal/segments/segmenttest"
)

// phone plays a paired phone: it seals its Segments for the server's key
// from the QR code and sends them with its Upload token, as the app does.
type phone struct {
	t           *testing.T
	s           *runningServer
	uploadToken string
	serverKey   []byte
}

func pairedPhone(t *testing.T, s *runningServer, b *browser, name string) *phone {
	t.Helper()
	token, key := pairPhoneWithKey(t, s, b, name)
	return &phone{t: t, s: s, uploadToken: token, serverKey: key}
}

func newRecordingID(t *testing.T) segments.RecordingID {
	t.Helper()
	var id segments.RecordingID
	if _, err := rand.Read(id[:]); err != nil {
		t.Fatal(err)
	}
	return id
}

// capturedAt is when the phone says the capture of Segment number started.
func capturedAt(number uint32) time.Time {
	return time.UnixMilli(1772355600000).Add(time.Duration(number) * 2 * time.Second)
}

// seal makes Segment number of Recording id, with content standing for its MP4.
func (p *phone) seal(id segments.RecordingID, number uint32, mode segments.Mode, content string) []byte {
	p.t.Helper()
	h := segments.Header{Recording: id, Number: number, CapturedAt: capturedAt(number), Mode: mode}
	return segmenttest.Seal(p.t, p.serverKey, h, []byte(content))
}

func contentDigest(file []byte) string {
	sum := sha256.Sum256(file)
	return "sha-256=:" + base64.StdEncoding.EncodeToString(sum[:]) + ":"
}

func sha256Hex(file []byte) string {
	sum := sha256.Sum256(file)
	return hex.EncodeToString(sum[:])
}

// uploadAs sends a Segment file with the given Authorization and
// Content-Digest headers, either left out when empty.
func uploadAs(t *testing.T, s *runningServer, authorization string, file []byte, digest string) apiAnswer {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, s.url+"/api/v1/segments", bytes.NewReader(file))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/octet-stream")
	if authorization != "" {
		req.Header.Set("Authorization", authorization)
	}
	if digest != "" {
		req.Header.Set("Content-Digest", digest)
	}
	return sendAPI(t, req)
}

// upload sends a Segment file as the app does.
func (p *phone) upload(file []byte) apiAnswer {
	p.t.Helper()
	return uploadAs(p.t, p.s, "Bearer "+p.uploadToken, file, contentDigest(file))
}

// end sends the end of Recording id.
func (p *phone) end(id string, body any) apiAnswer {
	p.t.Helper()
	return callAPI(p.t, p.s, http.MethodPut, "/api/v1/recordings/"+id+"/end", body, "Bearer "+p.uploadToken)
}

type endRequest struct {
	Status   string `json:"status"`
	Segments int64  `json:"segments"`
}

// wantReceipt checks the answer is the Receipt of file, with status.
func wantReceipt(t *testing.T, a apiAnswer, status int, file []byte) {
	t.Helper()
	if a.status != status || a.body["sha256"] != sha256Hex(file) || len(a.body) != 1 {
		t.Errorf("got %d %v, want %d with the Segment's sha256 %s", a.status, a.body, status, sha256Hex(file))
	}
}

func TestSegmentUploadNeedsTheUploadTokenOfADeviceStillPaired(t *testing.T) {
	s := startServer(t, t.TempDir())
	alice := setupAlice(t, s)
	lea := pairedPhone(t, s, alice, "Téléphone de Léa")
	id := newRecordingID(t)
	file := lea.seal(id, 0, segments.Video, "segment 0")

	for name, authorization := range map[string]string{
		"no Authorization":     "",
		"unknown token":        "Bearer " + newUploadToken(t),
		"not a Bearer":         "Basic " + lea.uploadToken,
		"token without Bearer": lea.uploadToken,
	} {
		t.Run(name, func(t *testing.T) {
			a := uploadAs(t, s, authorization, file, contentDigest(file))
			wantAPIError(t, a, http.StatusUnauthorized, "unauthorized")
			if got := a.header.Get("WWW-Authenticate"); !strings.HasPrefix(got, "Bearer") {
				t.Errorf("WWW-Authenticate = %q, want a Bearer challenge", got)
			}
		})
	}

	// alice's Session cookie does not stand for an Upload token.
	req, _ := http.NewRequest(http.MethodPost, s.url+"/api/v1/segments", bytes.NewReader(file))
	req.Header.Set("Content-Digest", contentDigest(file))
	for _, c := range alice.client.Jar.Cookies(&url.URL{Scheme: "http", Host: s.addr}) {
		req.AddCookie(c)
	}
	wantAPIError(t, sendAPI(t, req), http.StatusUnauthorized, "unauthorized")

	wantReceipt(t, lea.upload(file), http.StatusCreated, file)

	// The Revocation applies from the Device's next request, on both routes.
	wantRedirect(t, alice.post(revokePath(t, alice, "Téléphone de Léa"), nil), "/appareils")
	wantAPIError(t, lea.upload(lea.seal(id, 1, segments.Video, "segment 1")), http.StatusUnauthorized, "device_revoked")
	wantAPIError(t, lea.upload(file), http.StatusUnauthorized, "device_revoked")
	wantAPIError(t, lea.end(id.String(), endRequest{"finished", 2}), http.StatusUnauthorized, "device_revoked")
	wantAPIError(t, uploadAs(t, s, "Bearer "+newUploadToken(t), file, contentDigest(file)), http.StatusUnauthorized, "unauthorized")
}

func TestSegmentGetsAReceiptWithItsHashAndTheSameOneWhenSentAgain(t *testing.T) {
	s := startServer(t, t.TempDir())
	lea := pairedPhone(t, s, setupAlice(t, s), "Téléphone de Léa")
	file := lea.seal(newRecordingID(t), 0, segments.Video, "segment 0")

	wantReceipt(t, lea.upload(file), http.StatusCreated, file)

	// The Receipt was lost on the way: the phone sends the Segment again.
	s.clock.Advance(time.Minute)
	wantReceipt(t, lea.upload(file), http.StatusOK, file)
}

func TestSimultaneousUploadsOfTheSameSegmentGetOneReceiptEach(t *testing.T) {
	s := startServer(t, t.TempDir())
	lea := pairedPhone(t, s, setupAlice(t, s), "Téléphone de Léa")
	id := newRecordingID(t)
	first := lea.seal(id, 0, segments.Video, "segment 0")
	other := lea.seal(id, 0, segments.Video, "another segment 0")

	statuses := make(chan apiAnswer, 8)
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Go(func() {
			if i%2 == 0 {
				statuses <- lea.upload(first)
			} else {
				statuses <- lea.upload(other)
			}
		})
	}
	wg.Wait()
	close(statuses)

	count := map[string]int{}
	for a := range statuses {
		code, _ := a.body["error"].(string)
		count[fmt.Sprint(a.status, code)]++
	}
	// One of the two contents was kept first; the four uploads of the other
	// one are conflicts, and the three others of the first get its Receipt again.
	want := map[string]int{"201": 1, "200": 3, "409segment_conflict": 4}
	if !maps.Equal(count, want) {
		t.Errorf("answers %v, want %v", count, want)
	}
}

func TestSegmentsMayArriveInAnyOrderAndInAudio(t *testing.T) {
	s := startServer(t, t.TempDir())
	lea := pairedPhone(t, s, setupAlice(t, s), "Téléphone de Léa")
	video, audio := newRecordingID(t), newRecordingID(t)

	// The most recent first, as after a network outage.
	for n := uint32(5); n > 0; n-- {
		file := lea.seal(video, n-1, segments.Video, "video")
		wantReceipt(t, lea.upload(file), http.StatusCreated, file)
	}
	for _, n := range []uint32{2, 0, 1} {
		file := lea.seal(audio, n, segments.Audio, "audio")
		wantReceipt(t, lea.upload(file), http.StatusCreated, file)
	}
}

func TestAKeptSegmentIsNeverReplaced(t *testing.T) {
	s := startServer(t, t.TempDir())
	lea := pairedPhone(t, s, setupAlice(t, s), "Téléphone de Léa")
	id := newRecordingID(t)
	first := lea.seal(id, 3, segments.Video, "first")
	wantReceipt(t, lea.upload(first), http.StatusCreated, first)

	wantAPIError(t, lea.upload(lea.seal(id, 3, segments.Video, "second")), http.StatusConflict, "segment_conflict")
	// Even the same content sealed again makes another file.
	wantAPIError(t, lea.upload(lea.seal(id, 3, segments.Video, "first")), http.StatusConflict, "segment_conflict")

	wantReceipt(t, lea.upload(first), http.StatusOK, first)
	wantLog(t, s, `level=WARN msg="segment refused" device="Téléphone de Léa" error=segment_conflict`)
}

func TestARecordingBelongsToItsDeviceAndToOneMode(t *testing.T) {
	s := startServer(t, t.TempDir())
	alice := setupAlice(t, s)
	lea := pairedPhone(t, s, alice, "Téléphone de Léa")
	maxPhone := pairedPhone(t, s, alice, "Téléphone de Max")
	id := newRecordingID(t)
	file := lea.seal(id, 0, segments.Video, "segment 0")
	wantReceipt(t, lea.upload(file), http.StatusCreated, file)

	wantAPIError(t, maxPhone.upload(maxPhone.seal(id, 1, segments.Video, "segment 1")), http.StatusConflict, "recording_conflict")
	wantAPIError(t, maxPhone.upload(file), http.StatusConflict, "recording_conflict")
	wantAPIError(t, maxPhone.end(id.String(), endRequest{"finished", 2}), http.StatusConflict, "recording_conflict")
	wantAPIError(t, lea.upload(lea.seal(id, 1, segments.Audio, "segment 1")), http.StatusConflict, "recording_conflict")
	wantLog(t, s, `level=WARN msg="segment refused" device="Téléphone de Max" error=recording_conflict`)

	// After the Revocation of Léa's phone, its Segments stay hers.
	wantRedirect(t, alice.post(revokePath(t, alice, "Téléphone de Léa"), nil), "/appareils")
	wantAPIError(t, maxPhone.upload(file), http.StatusConflict, "recording_conflict")
	again := pairedPhone(t, s, alice, "Téléphone de Léa") // reinstalled: a new Device
	wantAPIError(t, again.upload(again.seal(id, 1, segments.Video, "segment 1")), http.StatusConflict, "recording_conflict")
}

func TestTheEndOfARecordingMayComeBeforeOrAfterItsSegments(t *testing.T) {
	s := startServer(t, t.TempDir())
	lea := pairedPhone(t, s, setupAlice(t, s), "Téléphone de Léa")

	// Before any Segment, as when the phone was offline.
	early := newRecordingID(t)
	a := lea.end(early.String(), endRequest{"finished", 3})
	if a.status != http.StatusCreated || a.body["status"] != "finished" || a.body["segments"] != 3.0 {
		t.Errorf("end before the Segments: %d %v, want 201 with the end kept", a.status, a.body)
	}
	for _, n := range []uint32{2, 0, 1} {
		file := lea.seal(early, n, segments.Video, "segment")
		wantReceipt(t, lea.upload(file), http.StatusCreated, file)
	}
	wantAPIError(t, lea.upload(lea.seal(early, 3, segments.Video, "segment 3")), http.StatusConflict, "segment_beyond_end")
	wantLog(t, s, `level=WARN msg="segment refused" device="Téléphone de Léa" error=segment_beyond_end`)

	// After its Segments; then sent again.
	late := newRecordingID(t)
	for n := range uint32(2) {
		lea.upload(lea.seal(late, n, segments.Video, "segment"))
	}
	for _, status := range []int{http.StatusCreated, http.StatusOK} {
		a := lea.end(late.String(), endRequest{"interrupted", 2})
		if a.status != status || a.body["status"] != "interrupted" || a.body["segments"] != 2.0 {
			t.Errorf("end after the Segments: %d %v, want %d with the end kept", a.status, a.body, status)
		}
	}
	// The first end stands.
	wantAPIError(t, lea.end(late.String(), endRequest{"finished", 2}), http.StatusConflict, "end_conflict")
	wantAPIError(t, lea.end(late.String(), endRequest{"interrupted", 3}), http.StatusConflict, "end_conflict")
	wantLog(t, s, `level=WARN msg="end refused" device="Téléphone de Léa" error=end_conflict`)

	// An end cannot leave out a Segment already kept.
	kept := newRecordingID(t)
	lea.upload(lea.seal(kept, 4, segments.Video, "segment 4"))
	wantAPIError(t, lea.end(kept.String(), endRequest{"finished", 4}), http.StatusConflict, "end_conflict")
	if a := lea.end(kept.String(), endRequest{"finished", 5}); a.status != http.StatusCreated {
		t.Errorf("end just past the highest Segment: %d %v, want 201", a.status, a.body)
	}

	// Interrupted before its first Segment.
	if a := lea.end(newRecordingID(t).String(), endRequest{"interrupted", 0}); a.status != http.StatusCreated || a.body["segments"] != 0.0 {
		t.Errorf("end with no Segment: %d %v, want 201", a.status, a.body)
	}
}

func TestMalformedEndIsRefused(t *testing.T) {
	s := startServer(t, t.TempDir())
	lea := pairedPhone(t, s, setupAlice(t, s), "Téléphone de Léa")
	id := newRecordingID(t).String()

	cases := map[string]struct {
		id   string
		body any
	}{
		"unknown status":      {id, map[string]any{"status": "stopped", "segments": 1}},
		"no status":           {id, map[string]any{"segments": 1}},
		"no segment count":    {id, map[string]any{"status": "finished"}},
		"negative count":      {id, map[string]any{"status": "finished", "segments": -1}},
		"fractional count":    {id, map[string]any{"status": "finished", "segments": 1.5}},
		"count too large":     {id, map[string]any{"status": "finished", "segments": 1<<32 + 1}},
		"not an object":       {id, []string{"finished"}},
		"not a UUID":          {"recording-1", endRequest{"finished", 1}},
		"UUID without dashes": {strings.ReplaceAll(id, "-", ""), endRequest{"finished", 1}},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			wantAPIError(t, lea.end(tc.id, tc.body), http.StatusBadRequest, "invalid_request")
		})
	}
	// None of them was kept.
	if a := lea.end(id, endRequest{"finished", 1}); a.status != http.StatusCreated {
		t.Errorf("valid end after the refused ones: %d %v, want 201", a.status, a.body)
	}
}

func TestSegmentThatIsDamagedOrCannotBeOpenedIsRefused(t *testing.T) {
	s := startServer(t, t.TempDir())
	alice := setupAlice(t, s)
	lea := pairedPhone(t, s, alice, "Téléphone de Léa")
	id := newRecordingID(t)
	file := lea.seal(id, 0, segments.Video, "segment 0")
	with := func(at int, b byte) []byte {
		f := bytes.Clone(file)
		f[at] = b
		return f
	}
	otherServer := startServer(t, t.TempDir())
	elsewhere := pairedPhone(t, otherServer, setupAlice(t, otherServer), "Téléphone de Léa")
	auth := "Bearer " + lea.uploadToken
	foreign := elsewhere.seal(id, 0, segments.Video, "segment 0")

	cases := []struct {
		name   string
		file   []byte
		digest string
		status int
		code   string
	}{
		{"hash of another file", file, contentDigest(with(40, 0)), http.StatusBadRequest, "digest_mismatch"},
		{"no Content-Digest", file, "", http.StatusBadRequest, "invalid_request"},
		{"Content-Digest without sha-256", file, "sha-512=:" + base64.StdEncoding.EncodeToString(make([]byte, 64)) + ":",
			http.StatusBadRequest, "invalid_request"},
		{"Content-Digest not in base64", file, "sha-256=:not base64:", http.StatusBadRequest, "invalid_request"},
		{"Content-Digest of the wrong length", file, "sha-256=:" + base64.StdEncoding.EncodeToString(make([]byte, 16)) + ":",
			http.StatusBadRequest, "invalid_request"},
		{"empty file", []byte{}, contentDigest([]byte{}), http.StatusBadRequest, "segment_invalid"},
		{"too short", file[:20], contentDigest(file[:20]), http.StatusBadRequest, "segment_invalid"},
		{"no magic", with(0, 'X'), contentDigest(with(0, 'X')), http.StatusBadRequest, "segment_invalid"},
		{"unknown mode", with(33, 9), contentDigest(with(33, 9)), http.StatusBadRequest, "segment_invalid"},
		{"newer format version", with(4, 2), contentDigest(with(4, 2)), http.StatusBadRequest, "unsupported_format"},
		{"header altered after sealing", with(24, 1), contentDigest(with(24, 1)), http.StatusUnprocessableEntity, "segment_undecryptable"},
		{"sealed for another server's key", foreign, contentDigest(foreign), http.StatusUnprocessableEntity, "segment_undecryptable"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			wantAPIError(t, uploadAs(t, s, auth, tc.file, tc.digest), tc.status, tc.code)
		})
	}
	// Several digests, the one the server reads among them.
	sha512 := "sha-512=:" + base64.StdEncoding.EncodeToString(make([]byte, 64)) + ":"
	wantReceipt(t, uploadAs(t, s, auth, file, sha512+", "+contentDigest(file)), http.StatusCreated, file)

	for _, code := range []string{"segment_invalid", "unsupported_format", "segment_undecryptable"} {
		wantLog(t, s, `level=WARN msg="segment refused" device="Téléphone de Léa" error=`+code)
	}
}

func TestSegmentOver16MiBIsRefused(t *testing.T) {
	s := startServer(t, t.TempDir())
	lea := pairedPhone(t, s, setupAlice(t, s), "Téléphone de Léa")
	id := newRecordingID(t)

	big := lea.seal(id, 0, segments.Video, strings.Repeat("x", 16<<20-segments.HeaderSize-32-16+1))
	if len(big) != 16<<20+1 {
		t.Fatalf("test Segment is %d bytes", len(big))
	}
	wantAPIError(t, lea.upload(big), http.StatusRequestEntityTooLarge, "segment_too_large")

	largest := lea.seal(id, 0, segments.Video, strings.Repeat("x", 16<<20-segments.HeaderSize-32-16))
	wantReceipt(t, lea.upload(largest), http.StatusCreated, largest)

	// Other routes keep their small limit.
	a := callAPI(t, s, http.MethodPut, "/api/v1/recordings/"+id.String()+"/end",
		map[string]any{"status": "finished", "segments": 1, "padding": strings.Repeat("x", 16<<10)}, "Bearer "+lea.uploadToken)
	wantAPIError(t, a, http.StatusBadRequest, "invalid_request")
}

func TestDevicesPageShowsTheLastActivityOfEachDevice(t *testing.T) {
	s := startServer(t, t.TempDir())
	alice := setupAlice(t, s)
	lea := pairedPhone(t, s, alice, "Téléphone de Léa")
	maxPhone := pairedPhone(t, s, alice, "Téléphone de Max")
	wantPage(t, alice.get("/appareils"), http.StatusOK, "<td>—</td>")

	s.clock.Advance(2*24*time.Hour + 5*time.Hour + 30*time.Minute) // 3 March 2026, 14:30 UTC
	file := lea.seal(newRecordingID(t), 0, segments.Video, "segment 0")
	lea.upload(file)
	s.clock.Advance(24 * time.Hour)
	// A refused upload still shows the Device is trying.
	wantAPIError(t, uploadAs(t, s, "Bearer "+maxPhone.uploadToken, []byte("not a Segment"), contentDigest([]byte("not a Segment"))),
		http.StatusBadRequest, "segment_invalid")

	list := alice.get("/appareils").body
	for name, date := range map[string]string{"Téléphone de Léa": "3 mars 2026 à", "Téléphone de Max": "4 mars 2026 à"} {
		i := strings.Index(list, "<td>"+name+"</td>")
		if i < 0 || !strings.Contains(list[i:], "<td>"+date) || strings.Index(list[i:], "<td>"+date) > strings.Index(list[i:], "</tr>") {
			t.Errorf("the row of %s does not show its last activity on %s:\n%s", name, date, list)
		}
	}
}
