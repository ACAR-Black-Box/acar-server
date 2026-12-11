package main

import (
	"encoding/binary"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/acar-black-box/acar-server/internal/segments"
)

// download gets the file of Recording id, and checks the answer is one.
func (b *browser) download(id segments.RecordingID) page {
	b.t.Helper()
	p := b.get("/enregistrements/" + id.String() + "/telecharger")
	if p.status != http.StatusOK {
		b.t.Fatalf("download: %d\n%s", p.status, p.body)
	}
	if cc := p.header.Get("Cache-Control"); cc != "no-store" {
		b.t.Errorf("download Cache-Control = %q, want no-store", cc)
	}
	if p.header.Get("Content-Length") != "" {
		b.t.Errorf("download announces a length: it should start before the server has it all")
	}
	return p
}

// fragments reads the fragments of a downloaded file, in order, after its
// initialization segment.
func fragments(t *testing.T, file []byte) (init []byte, frags [][]byte) {
	t.Helper()
	rest := file
	for len(rest) > 0 {
		size := int(binary.BigEndian.Uint32(rest))
		typ := string(rest[4:8])
		switch typ {
		case "ftyp", "moov":
			init = append(init, rest[:size]...)
		case "moof":
			frags = append(frags, rest[:size])
		case "mdat":
			frags[len(frags)-1] = append(frags[len(frags)-1], rest[:size]...)
		default:
			t.Fatalf("unexpected box %q in the file", typ)
		}
		rest = rest[size:]
	}
	return init, frags
}

// sampleDescriptions reads the sample description index of each track of a
// fragment, 0 when the fragment does not say.
func sampleDescriptions(t *testing.T, frag []byte) []uint32 {
	t.Helper()
	var list []uint32
	for _, traf := range path(t, frag, "moof/traf") {
		tfhd := path(t, traf.payload, "tfhd")[0].payload
		flags := binary.BigEndian.Uint32(tfhd) & 0xffffff
		at := 8
		if flags&0x1 != 0 {
			at += 8
		}
		if flags&0x2 == 0 {
			list = append(list, 0)
			continue
		}
		list = append(list, binary.BigEndian.Uint32(tfhd[at:]))
	}
	return list
}

func TestARecordingDownloadsAsOneMP4WithItsHolesInPlace(t *testing.T) {
	s := startServer(t, t.TempDir())
	alice := setupAlice(t, s)
	bob := newReader(t, s, alice, "bob")
	lea := pairedPhone(t, s, alice, "Téléphone de Léa")
	id := newRecordingID(t)
	start := march1(8, 0)
	clips := [][]byte{readMP4(t, "av-0.mp4"), readMP4(t, "av-1.mp4"), nil, readMP4(t, "av-2.mp4")}
	for n, clip := range clips {
		if clip != nil { // Segment 2 never comes
			lea.send(id, uint32(n), segments.Video, start.Add(time.Duration(n)*2*time.Second), clip)
		}
	}
	lea.finish(id, "finished", 4)

	wantPage(t, bob.get("/enregistrements/"+id.String()), http.StatusOK,
		`href="/enregistrements/`+id.String()+`/telecharger"`, "Télécharger")
	p := bob.download(id)

	if ct := p.header.Get("Content-Type"); ct != "video/mp4" {
		t.Errorf("Content-Type = %q, want video/mp4", ct)
	}
	stamp := start.Local().Format("2006-01-02 15-04-05")
	wantDisposition := `attachment; filename="ACAR ` + stamp + ` Telephone de Lea.mp4"; filename*=UTF-8''ACAR%20` +
		strings.ReplaceAll(stamp, " ", "%20") + `%20T%C3%A9l%C3%A9phone%20de%20L%C3%A9a.mp4`
	if got := p.header.Get("Content-Disposition"); got != wantDisposition {
		t.Errorf("Content-Disposition = %q\nwant %q", got, wantDisposition)
	}
	init, frags := fragments(t, []byte(p.body))
	if got := strings.Join(handlers(t, init), " "); got != "vide/10240 soun/44100" {
		t.Errorf("tracks of the file: %s", got)
	}
	if n := len(path(t, init, "moov/mvex/trex")); n != 2 {
		t.Errorf("the file announces fragments for %d tracks, want 2", n)
	}
	if len(frags) != 3 {
		t.Fatalf("the file has %d fragments, want one per Segment received", len(frags))
	}
	// Segment 2 is missing: Segment 3 comes 2 s later than it would have.
	wantVideo := []uint64{236, 236 + clipDuration, 236 + 3*clipDuration}
	wantSamples := [][2]int{{20, 88}, {20, 86}, {20, 86}}
	for n, frag := range frags {
		runs := fragmentRuns(t, frag)
		if len(runs) != 2 || runs[0].baseTime != wantVideo[n] || runs[0].samples != wantSamples[n][0] || runs[1].samples != wantSamples[n][1] {
			t.Errorf("fragment %d: %+v, want video from %d and %v samples", n, runs, wantVideo[n], wantSamples[n])
		}
	}
	// Each fragment is the one playback serves for its Segment.
	for n, number := range []string{"0", "1", "3"} {
		hls := fragmentRuns(t, []byte(alice.media(id, "segments/"+number+".m4s").body))
		got := fragmentRuns(t, frags[n])
		if hls[0].baseTime != got[0].baseTime || hls[1].baseTime != got[1].baseTime {
			t.Errorf("fragment of Segment %s starts at %+v, playback at %+v", number, got, hls)
		}
	}
	if strings.Contains(p.body, "\x00\x00\x00\x00mvex") {
		t.Error("malformed file")
	}
}

func TestADownloadKeepsTheRotationAndAnAudioRecordingIsAnM4A(t *testing.T) {
	s := startServer(t, t.TempDir())
	alice := setupAlice(t, s)
	lea := pairedPhone(t, s, alice, "Téléphone de Léa")
	rotated, audio := newRecordingID(t), newRecordingID(t)
	lea.send(rotated, 0, segments.Video, march1(8, 0), readMP4(t, "rotated.mp4"))
	lea.send(audio, 0, segments.Audio, march1(8, 0), readMP4(t, "audio.mp4"))

	init, _ := fragments(t, []byte(alice.download(rotated).body))
	matrix := path(t, init, "moov/trak/tkhd")[0].payload[40:76]
	want := []int32{0, -65536, 0, 65536, 0, 0, 0, 0, 1 << 30}
	for i, w := range want {
		if got := int32(binary.BigEndian.Uint32(matrix[4*i:])); got != w {
			t.Fatalf("matrix of the video track %v, want that of rotated.mp4 %v", matrix, want)
		}
	}

	p := alice.download(audio)
	if ct := p.header.Get("Content-Type"); ct != "audio/mp4" {
		t.Errorf("Content-Type of an Audio Recording = %q, want audio/mp4", ct)
	}
	if cd := p.header.Get("Content-Disposition"); !strings.HasSuffix(cd, ".m4a") || !strings.Contains(cd, `.m4a"`) {
		t.Errorf("Content-Disposition of an Audio Recording = %q, want a .m4a", cd)
	}
	init, frags := fragments(t, []byte(p.body))
	if got := strings.Join(handlers(t, init), " "); got != "soun/44100" || len(frags) != 1 {
		t.Errorf("Audio file: tracks %s, %d fragments", got, len(frags))
	}
}

func TestADownloadDescribesEachVariantOfItsTracks(t *testing.T) {
	s := startServer(t, t.TempDir())
	alice := setupAlice(t, s)
	lea := pairedPhone(t, s, alice, "Téléphone de Léa")
	id := newRecordingID(t)
	start := march1(8, 0)
	lea.send(id, 0, segments.Video, start, readMP4(t, "av-1.mp4"))
	lea.send(id, 1, segments.Video, start.Add(2*time.Second), readMP4(t, "av-2.mp4"))
	lea.send(id, 2, segments.Video, start.Add(4*time.Second), readMP4(t, "rotated.mp4")) // video only, turned
	lea.send(id, 3, segments.Video, start.Add(6*time.Second), readMP4(t, "av-1.mp4"))

	init, frags := fragments(t, []byte(alice.download(id).body))
	if got := strings.Join(handlers(t, init), " "); got != "vide/10240 soun/44100" {
		t.Fatalf("tracks of the file: %s", got)
	}
	traks := path(t, init, "moov/trak")
	entries := func(trak []byte) int {
		stsd := path(t, trak, "mdia/minf/stbl/stsd")[0].payload
		return int(binary.BigEndian.Uint32(stsd[4:]))
	}
	if v, a := entries(traks[0].payload), entries(traks[1].payload); v != 2 || a != 1 {
		t.Errorf("the video track has %d descriptions and the sound %d, want 2 and 1", v, a)
	}
	want := [][]uint32{{1, 1}, {1, 1}, {2}, {1, 1}}
	if len(frags) != len(want) {
		t.Fatalf("%d fragments, want %d", len(frags), len(want))
	}
	for n, frag := range frags {
		if got := sampleDescriptions(t, frag); len(got) != len(want[n]) || got[0] != want[n][0] {
			t.Errorf("fragment %d names descriptions %v, want %v", n, got, want[n])
		}
	}
	if runs := fragmentRuns(t, frags[2]); runs[0].baseTime != 4*videoScale {
		t.Errorf("the rotated Segment starts at %d, want 4 s in", runs[0].baseTime)
	}
}

func TestADownloadTakesWhatTheServerHoldsAndMakesAnAlteredSegmentAHole(t *testing.T) {
	dataDir := t.TempDir()
	s := startServer(t, dataDir)
	alice := setupAlice(t, s)
	lea := pairedPhone(t, s, alice, "Téléphone de Léa")
	id := newRecordingID(t)
	start := march1(8, 0)
	for n := range 3 {
		lea.send(id, uint32(n), segments.Video, start.Add(time.Duration(n)*2*time.Second), readMP4(t, "av-1.mp4"))
	}
	// No end yet: the Recording is under way.
	file, err := os.ReadFile(segmentFile(dataDir, id, 1))
	if err != nil {
		t.Fatal(err)
	}
	file[len(file)-1] ^= 1
	if err := os.WriteFile(segmentFile(dataDir, id, 1), file, 0o600); err != nil {
		t.Fatal(err)
	}

	_, frags := fragments(t, []byte(alice.download(id).body))
	if len(frags) != 2 || fragmentRuns(t, frags[1])[0].baseTime != 2*clipDuration {
		t.Errorf("want Segments 0 and 2, Segment 2 at its place: %d fragments", len(frags))
	}
	wantLog(t, s, `level=ERROR msg="segment altered" recording=`+id.String()+` segment=1`)
	if got := gapLabels(alice.get("/enregistrements/" + id.String()).body); len(got) != 1 || got[0] != "00:02 → 00:04 : Segment 1 altéré" {
		t.Errorf("gaps after the download: %v", got)
	}
}

func TestNothingToDownloadWithoutASegmentThatReads(t *testing.T) {
	dataDir := t.TempDir()
	s := startServer(t, dataDir)
	alice := setupAlice(t, s)
	lea := pairedPhone(t, s, alice, "Téléphone de Léa")
	empty, altered := newRecordingID(t), newRecordingID(t)
	lea.finish(empty, "interrupted", 2)
	lea.send(altered, 0, segments.Video, march1(8, 0), readMP4(t, "av-1.mp4"))
	if err := os.Remove(segmentFile(dataDir, altered, 0)); err != nil {
		t.Fatal(err)
	}

	for _, id := range []segments.RecordingID{empty, altered, newRecordingID(t)} {
		wantPage(t, alice.get("/enregistrements/"+id.String()+"/telecharger"), http.StatusNotFound, "Introuvable")
	}
	// Once the server knows, the button is gone.
	for _, id := range []segments.RecordingID{empty, altered} {
		if strings.Contains(alice.get("/enregistrements/"+id.String()).body, "/telecharger") {
			t.Errorf("Recording %s, without a Segment that reads, offers a download", id)
		}
	}

	// Neither a phone's Upload token nor no Session gets a file.
	path := "/enregistrements/" + altered.String() + "/telecharger"
	req, _ := http.NewRequest(http.MethodGet, s.url+path, nil)
	req.Header.Set("Authorization", "Bearer "+lea.uploadToken)
	if p := newBrowser(t, s).do(req); p.status != http.StatusSeeOther || !strings.HasPrefix(p.location, "/login") {
		t.Errorf("download with the Upload token = %d to %q, want the login page", p.status, p.location)
	}
}
