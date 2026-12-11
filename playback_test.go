package main

import (
	"bytes"
	"database/sql"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/acar-black-box/acar-server/internal/segments"
)

// The test MP4s, as ffprobe reads them (internal/segments/testdata/README.md):
// the video of each av-N.mp4 counts 20 images over 20480 units of 1/10240 s;
// the sound of av-0.mp4 88 AAC frames over 90112 units of 1/44100 s, that of
// av-1.mp4 and av-2.mp4 86 frames over 88064 units. The video of av-0.mp4 is
// delayed by an empty edit of 23 ms, the sound of av-1.mp4 by 20 ms, that of
// av-2.mp4 by 17 ms.
const (
	videoScale   = 10240
	audioScale   = 44100
	clipDuration = 20480 // video of each av-N.mp4
)

// playlistEntry is a media segment of a playlist.
type playlistEntry struct {
	duration float64
	gap      bool
	uri      string
}

type playlist struct {
	text    string
	entries []playlistEntry
	maps    []string // the URI of each EXT-X-MAP, in order
}

func (b *browser) playlist(id segments.RecordingID) playlist {
	b.t.Helper()
	p := b.get("/enregistrements/" + id.String() + "/lecture.m3u8")
	if p.status != http.StatusOK {
		b.t.Fatalf("playlist: %d\n%s", p.status, p.body)
	}
	if ct := p.header.Get("Content-Type"); ct != "application/vnd.apple.mpegurl" {
		b.t.Errorf("playlist Content-Type = %q", ct)
	}
	if cc := p.header.Get("Cache-Control"); cc != "no-store" {
		b.t.Errorf("playlist Cache-Control = %q, want no-store", cc)
	}
	pl := playlist{text: p.body}
	var next playlistEntry
	for line := range strings.SplitSeq(p.body, "\n") {
		switch {
		case strings.HasPrefix(line, "#EXTINF:"):
			d, err := strconv.ParseFloat(strings.TrimSuffix(strings.TrimPrefix(line, "#EXTINF:"), ","), 64)
			if err != nil {
				b.t.Fatalf("playlist line %q: %v", line, err)
			}
			next.duration = d
		case line == "#EXT-X-GAP":
			next.gap = true
		case strings.HasPrefix(line, `#EXT-X-MAP:URI="`):
			pl.maps = append(pl.maps, strings.TrimSuffix(strings.TrimPrefix(line, `#EXT-X-MAP:URI="`), `"`))
		case line != "" && !strings.HasPrefix(line, "#"):
			next.uri = line
			pl.entries = append(pl.entries, next)
			next = playlistEntry{}
		}
	}
	if !strings.HasPrefix(p.body, "#EXTM3U\n") {
		b.t.Errorf("not a playlist:\n%s", p.body)
	}
	return pl
}

// media gets a file the playlist names, relative to the playlist.
func (b *browser) media(id segments.RecordingID, uri string) page {
	b.t.Helper()
	return b.get("/enregistrements/" + id.String() + "/" + uri)
}

// mp4Box is a box of an MP4 file, read by the tests on their own.
type mp4Box struct {
	typ     string
	payload []byte
}

func readBoxes(t *testing.T, b []byte) []mp4Box {
	t.Helper()
	var boxes []mp4Box
	for len(b) > 0 {
		if len(b) < 8 {
			t.Fatalf("truncated box")
		}
		size := int(binary.BigEndian.Uint32(b))
		if size < 8 || size > len(b) {
			t.Fatalf("box %q of size %d, %d bytes left", b[4:8], size, len(b))
		}
		boxes = append(boxes, mp4Box{string(b[4:8]), b[8:size]})
		b = b[size:]
	}
	return boxes
}

// path finds the boxes at a path of box types, such as "moov/trak".
func path(t *testing.T, b []byte, types string) []mp4Box {
	t.Helper()
	parts := strings.Split(types, "/")
	found := []mp4Box{{payload: b}}
	for _, typ := range parts {
		var next []mp4Box
		for _, f := range found {
			for _, c := range readBoxes(t, f.payload) {
				if c.typ == typ {
					next = append(next, c)
				}
			}
		}
		found = next
	}
	return found
}

// trackRun is what a fragment says of one track.
type trackRun struct {
	trackID  uint32
	baseTime uint64
	samples  int
	duration uint64
}

func fragmentRuns(t *testing.T, frag []byte) []trackRun {
	t.Helper()
	var runs []trackRun
	for _, traf := range path(t, frag, "moof/traf") {
		var r trackRun
		for _, b := range readBoxes(t, traf.payload) {
			switch b.typ {
			case "tfhd":
				r.trackID = binary.BigEndian.Uint32(b.payload[4:])
			case "tfdt":
				if b.payload[0] == 1 {
					r.baseTime = binary.BigEndian.Uint64(b.payload[4:])
				} else {
					r.baseTime = uint64(binary.BigEndian.Uint32(b.payload[4:]))
				}
			case "trun":
				flags := binary.BigEndian.Uint32(b.payload) & 0xffffff
				r.samples = int(binary.BigEndian.Uint32(b.payload[4:]))
				if flags&0x100 == 0 {
					t.Fatal("trun without sample durations")
				}
				at := 8
				if flags&0x1 != 0 {
					at += 4
				}
				if flags&0x4 != 0 {
					at += 4
				}
				per := 4
				for _, f := range []uint32{0x200, 0x400, 0x800} {
					if flags&f != 0 {
						per += 4
					}
				}
				for i := range r.samples {
					r.duration += uint64(binary.BigEndian.Uint32(b.payload[at+i*per:]))
				}
			}
		}
		runs = append(runs, r)
	}
	return runs
}

// handlers lists the handler of each track of an initialization segment,
// with its time scale.
func handlers(t *testing.T, init []byte) []string {
	t.Helper()
	var list []string
	for _, trak := range path(t, init, "moov/trak") {
		hdlr := path(t, trak.payload, "mdia/hdlr")[0].payload
		mdhd := path(t, trak.payload, "mdia/mdhd")[0].payload
		list = append(list, string(hdlr[8:12])+"/"+strconv.Itoa(int(binary.BigEndian.Uint32(mdhd[12:]))))
	}
	return list
}

func TestThePlaylistFollowsARecordingUntilItsEnd(t *testing.T) {
	s := startServer(t, t.TempDir())
	alice := setupAlice(t, s)
	lea := pairedPhone(t, s, alice, "Téléphone de Léa")
	id := newRecordingID(t)
	start := march1(8, 0)

	lea.send(id, 0, segments.Video, start, readMP4(t, "av-0.mp4"))
	first := alice.playlist(id)
	if !strings.Contains(first.text, "#EXT-X-PLAYLIST-TYPE:EVENT\n") || strings.Contains(first.text, "#EXT-X-ENDLIST") {
		t.Errorf("a Recording under way does not have an open EVENT playlist:\n%s", first.text)
	}
	if len(first.entries) != 1 || len(first.maps) != 1 {
		t.Fatalf("playlist with one Segment:\n%s", first.text)
	}

	lea.send(id, 1, segments.Video, start.Add(2023*time.Millisecond), readMP4(t, "av-1.mp4"))
	second := alice.playlist(id)
	if len(second.entries) != 2 || !strings.HasPrefix(second.text, strings.TrimSuffix(first.text, "\n")) &&
		!strings.HasPrefix(second.text, first.text) {
		t.Errorf("the playlist does not grow by the new Segment, leaving the rest as it was:\nbefore\n%s\nafter\n%s", first.text, second.text)
	}

	lea.finish(id, "finished", 2)
	last := alice.playlist(id)
	if !strings.HasSuffix(last.text, "#EXT-X-ENDLIST\n") || len(last.entries) != 2 {
		t.Errorf("the playlist does not end with the Recording:\n%s", last.text)
	}
	for _, e := range last.entries {
		if e.gap {
			t.Errorf("a Segment received is marked as a gap:\n%s", last.text)
		}
	}
}

func TestSegmentsAreReassembledEndToEndInFragmentedMP4(t *testing.T) {
	s := startServer(t, t.TempDir())
	alice := setupAlice(t, s)
	lea := pairedPhone(t, s, alice, "Téléphone de Léa")
	id := newRecordingID(t)
	start := march1(8, 0)
	clips := [][]byte{readMP4(t, "av-0.mp4"), readMP4(t, "av-1.mp4"), readMP4(t, "av-2.mp4")}
	for n, clip := range clips {
		lea.send(id, uint32(n), segments.Video, start.Add(time.Duration(n)*2*time.Second), clip)
	}
	lea.finish(id, "finished", 3)
	pl := alice.playlist(id)
	if len(pl.entries) != 3 || len(pl.maps) != 1 {
		t.Fatalf("playlist of three Segments:\n%s", pl.text)
	}

	init := alice.media(id, pl.maps[0])
	wantPage(t, init, http.StatusOK)
	if ct, cc := init.header.Get("Content-Type"), init.header.Get("Cache-Control"); ct != "video/mp4" || cc != "no-store" {
		t.Errorf("initialization segment: Content-Type %q, Cache-Control %q", ct, cc)
	}
	if got := strings.Join(handlers(t, []byte(init.body)), " "); got != "vide/10240 soun/44100" {
		t.Errorf("tracks of the initialization segment: %s, want the video and the sound", got)
	}
	if n := len(path(t, []byte(init.body), "moov/mvex/trex")); n != 2 {
		t.Errorf("the initialization segment announces fragments for %d tracks, want 2", n)
	}

	// Each Segment's video follows the previous one's exactly, after the
	// 23 ms by which av-0.mp4 delays its video; each sound starts where the
	// previous one ended, and as far after its video as in its Segment.
	wantVideo := []uint64{236, 236 + clipDuration, 236 + 2*clipDuration}
	audioDelay := []float64{0, 0.020, 0.017}
	videoDelay := []float64{0.023, 0, 0}
	wantSamples := [][2]int{{20, 88}, {20, 86}, {20, 86}}
	var audioEnd uint64
	for n, e := range pl.entries {
		frag := alice.media(id, e.uri)
		wantPage(t, frag, http.StatusOK)
		if ct := frag.header.Get("Content-Type"); ct != "video/mp4" {
			t.Errorf("fragment %d: Content-Type %q", n, ct)
		}
		runs := fragmentRuns(t, []byte(frag.body))
		if len(runs) != 2 {
			t.Fatalf("fragment %d has %d tracks", n, len(runs))
		}
		video, audio := runs[0], runs[1]
		if video.samples != wantSamples[n][0] || audio.samples != wantSamples[n][1] {
			t.Errorf("fragment %d: %d images and %d sound frames, want %v", n, video.samples, audio.samples, wantSamples[n])
		}
		if video.baseTime != wantVideo[n] || video.duration != clipDuration {
			t.Errorf("fragment %d: video from %d for %d, want from %d for %d", n, video.baseTime, video.duration, wantVideo[n], clipDuration)
		}
		videoStart := float64(video.baseTime)/videoScale - videoDelay[n]
		audioStart := float64(audio.baseTime) / audioScale
		if math.Abs(audioStart-videoStart-audioDelay[n]) > 0.001 {
			t.Errorf("fragment %d: sound at %.4f s, video at %.4f s: they drift apart", n, audioStart, videoStart+videoDelay[n])
		}
		if n > 0 && math.Abs(float64(audio.baseTime)-float64(audioEnd)) > audioScale/1000 {
			t.Errorf("fragment %d: sound from %d, the previous one ended at %d", n, audio.baseTime, audioEnd)
		}
		audioEnd = audio.baseTime + audio.duration
		if math.Abs(e.duration-float64(clipDuration+map[int]uint64{0: 236}[n])/videoScale) > 0.001 {
			t.Errorf("entry %d lasts %.3f s in the playlist", n, e.duration)
		}
		mdat := path(t, []byte(frag.body), "mdat")
		if len(mdat) != 1 || len(mdat[0].payload) < 100 || !bytes.Contains(clips[n], mdat[0].payload[:100]) {
			t.Errorf("fragment %d does not carry the samples of its Segment", n)
		}
		if strings.Contains(frag.body, "moov") {
			t.Errorf("fragment %d still has a moov", n)
		}
	}
}

func TestARotatedRecordingKeepsItsRotationAndAnAudioOneHasItsSoundOnly(t *testing.T) {
	s := startServer(t, t.TempDir())
	alice := setupAlice(t, s)
	lea := pairedPhone(t, s, alice, "Téléphone de Léa")
	rotated, audio := newRecordingID(t), newRecordingID(t)
	lea.send(rotated, 0, segments.Video, march1(8, 0), readMP4(t, "rotated.mp4"))
	lea.send(audio, 0, segments.Audio, march1(8, 0), readMP4(t, "audio.mp4"))

	init := []byte(alice.media(rotated, alice.playlist(rotated).maps[0]).body)
	tkhd := path(t, init, "moov/trak/tkhd")[0].payload
	matrix := tkhd[40:76] // version 0
	want := []int32{0, -65536, 0, 65536, 0, 0, 0, 0, 1 << 30}
	for i, w := range want {
		if got := int32(binary.BigEndian.Uint32(matrix[4*i:])); got != w {
			t.Fatalf("matrix of the video track %v, want that of rotated.mp4 %v", matrix, want)
		}
	}

	pl := alice.playlist(audio)
	if got := strings.Join(handlers(t, []byte(alice.media(audio, pl.maps[0]).body)), " "); got != "soun/44100" {
		t.Errorf("tracks of an Audio Recording: %s", got)
	}
	frag := alice.media(audio, pl.entries[0].uri)
	if runs := fragmentRuns(t, []byte(frag.body)); len(runs) != 1 || runs[0].samples == 0 {
		t.Errorf("fragment of an Audio Recording: %+v", runs)
	}
	if ct := frag.header.Get("Content-Type"); ct != "audio/mp4" {
		t.Errorf("fragment of an Audio Recording: Content-Type %q", ct)
	}
	wantPage(t, alice.get("/enregistrements/"+audio.String()), http.StatusOK, "<audio")
	wantPage(t, alice.get("/enregistrements/"+rotated.String()), http.StatusOK, "<video")
}

// gapLabels lists the gaps under the player, as a reader sees them.
func gapLabels(body string) []string {
	var labels []string
	for _, m := range regexp.MustCompile(`(?s)<li class="(missing|altered)"><a [^>]*>(.*?)</a></li>`).FindAllStringSubmatch(body, -1) {
		labels = append(labels, visibleText(m[2]))
	}
	return labels
}

func TestHolesAreGapsAsLongAsThePhoneClockSaysWithinBounds(t *testing.T) {
	s := startServer(t, t.TempDir())
	alice := setupAlice(t, s)
	lea := pairedPhone(t, s, alice, "Téléphone de Léa")
	id := newRecordingID(t)
	clip := readMP4(t, "av-1.mp4") // 2 s, video and sound start together
	start := march1(8, 0)

	lea.send(id, 0, segments.Video, start, clip)
	lea.send(id, 1, segments.Video, start.Add(2*time.Second), clip)
	// 16 s between the end of Segment 1 and the start of Segment 4: 8 s for each of Segments 2 and 3.
	lea.send(id, 4, segments.Video, start.Add(20*time.Second), clip)
	// The phone's clock went back: Segment 5 counts for 2 s.
	lea.send(id, 6, segments.Video, start.Add(10*time.Second), clip)
	// Its clock jumped 10 minutes ahead: more than a minute for Segment 7, which counts for 2 s.
	lea.send(id, 8, segments.Video, start.Add(10*time.Minute), clip)
	lea.finish(id, "finished", 11) // Segments 9 and 10 never came: 2 s each

	pl := alice.playlist(id)
	var got []string
	for _, e := range pl.entries {
		got = append(got, fmt.Sprintf("%s %.3f gap=%v", e.uri, e.duration, e.gap))
	}
	want := []string{
		"segments/0.m4s 2.000 gap=false", "segments/1.m4s 2.000 gap=false",
		"segments/2.m4s 8.000 gap=true", "segments/3.m4s 8.000 gap=true",
		"segments/4.m4s 2.000 gap=false", "segments/5.m4s 2.000 gap=true",
		"segments/6.m4s 2.000 gap=false", "segments/7.m4s 2.000 gap=true",
		"segments/8.m4s 2.000 gap=false", "segments/9.m4s 2.000 gap=true", "segments/10.m4s 2.000 gap=true",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("playlist entries:\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	// After the holes, each Segment is placed where they leave it.
	for n, at := range map[string]uint64{"4": 20, "6": 24, "8": 28} {
		runs := fragmentRuns(t, []byte(alice.media(id, "segments/"+n+".m4s").body))
		if runs[0].baseTime != at*videoScale {
			t.Errorf("Segment %s starts at %d, want %d s in", n, runs[0].baseTime, at)
		}
	}
	wantPage(t, alice.media(id, "segments/2.m4s"), http.StatusNotFound)

	page := alice.get("/enregistrements/" + id.String())
	wantPage(t, page, http.StatusOK, "00:34", "incomplet, terminé")
	wantLabels := []string{
		"00:04 → 00:20 : Segments 2 à 3 manquants", "00:22 → 00:24 : Segment 5 manquant",
		"00:26 → 00:28 : Segment 7 manquant", "00:30 → 00:34 : Segments 9 à 10 manquants",
	}
	if got := gapLabels(page.body); strings.Join(got, "|") != strings.Join(wantLabels, "|") {
		t.Errorf("gaps under the player:\n%v\nwant\n%v", got, wantLabels)
	}
	wantText(t, wantRows(t, alice.get("/").body, id)[0], "00:34", "6 Segments manquants")
}

func TestSegmentsMissingAtTheStartAreListedAndAChangeOfTracksIsADiscontinuity(t *testing.T) {
	s := startServer(t, t.TempDir())
	alice := setupAlice(t, s)
	lea := pairedPhone(t, s, alice, "Téléphone de Léa")
	id := newRecordingID(t)
	start := march1(8, 0)
	lea.send(id, 2, segments.Video, start.Add(4*time.Second), readMP4(t, "av-1.mp4"))
	lea.send(id, 3, segments.Video, start.Add(6*time.Second), readMP4(t, "av-2.mp4"))
	lea.send(id, 4, segments.Video, start.Add(8*time.Second), readMP4(t, "rotated.mp4")) // video only, turned

	pl := alice.playlist(id)
	if len(pl.entries) != 3 || pl.entries[0].uri != "segments/2.m4s" || !strings.Contains(pl.text, "#EXT-X-MEDIA-SEQUENCE:2\n") {
		t.Errorf("the playlist does not start with the first Segment received:\n%s", pl.text)
	}
	if len(pl.maps) != 2 || !strings.Contains(pl.text, "#EXT-X-DISCONTINUITY\n#EXT-X-MAP:URI=\""+pl.maps[1]+"\"\n#EXTINF:2.000000,\nsegments/4.m4s") {
		t.Errorf("the change of tracks at Segment 4 is not a discontinuity with its own initialization segment:\n%s", pl.text)
	}
	if got := handlers(t, []byte(alice.media(id, pl.maps[1]).body)); len(got) != 1 {
		t.Errorf("tracks of the second initialization segment: %v", got)
	}
	if runs := fragmentRuns(t, []byte(alice.media(id, "segments/4.m4s").body)); runs[0].baseTime != 4*videoScale {
		t.Errorf("Segment 4 starts at %d, want 4 s in", runs[0].baseTime)
	}

	page := alice.get("/enregistrements/" + id.String())
	wantPage(t, page, http.StatusOK, "00:06", "en cours")
	if got := gapLabels(page.body); len(got) != 1 || got[0] != "Avant le début : Segments 0 à 1 manquants" {
		t.Errorf("gaps under the player: %v", got)
	}
	wantText(t, wantRows(t, alice.get("/").body, id)[0], "1 mars 2026 à 08:00 UTC", "2 Segments manquants")
}

// segmentFile is where the server keeps Segment number of Recording id.
func segmentFile(dataDir string, id segments.RecordingID, number int) string {
	return filepath.Join(dataDir, "recordings", id.String(), fmt.Sprintf("%06d.segment", number))
}

func TestASegmentAlteredInTheDataDirectoryIsFoundLoggedAndShownAsSuch(t *testing.T) {
	dataDir := t.TempDir()
	s := startServer(t, dataDir)
	alice := setupAlice(t, s)
	lea := pairedPhone(t, s, alice, "Téléphone de Léa")
	id := newRecordingID(t)
	start := march1(8, 0)
	for n := range 4 {
		lea.send(id, uint32(n), segments.Video, start.Add(time.Duration(n)*2*time.Second), readMP4(t, "av-1.mp4"))
	}
	lea.finish(id, "finished", 4)
	before := alice.playlist(id)

	// A byte of Segment 1 changes on the disk; the file of Segment 2 is lost.
	file, err := os.ReadFile(segmentFile(dataDir, id, 1))
	if err != nil {
		t.Fatal(err)
	}
	file[len(file)-1] ^= 1
	if err := os.WriteFile(segmentFile(dataDir, id, 1), file, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(segmentFile(dataDir, id, 2)); err != nil {
		t.Fatal(err)
	}

	for _, n := range []string{"1", "2"} {
		p := alice.media(id, before.entries[mustAtoi(t, n)].uri)
		if p.status != http.StatusUnprocessableEntity {
			t.Errorf("fragment of altered Segment %s: %d, want 422", n, p.status)
		}
		wantLog(t, s, `level=ERROR msg="segment altered" recording=`+id.String()+` segment=`+n)
	}
	wantPage(t, alice.media(id, before.entries[0].uri), http.StatusOK)
	wantPage(t, alice.media(id, before.entries[3].uri), http.StatusOK)

	// The finding stays: the playlist, the gaps and the list say so.
	after := alice.playlist(id)
	for n, e := range after.entries {
		if e.gap != (n == 1 || n == 2) || e.duration != 2 {
			t.Errorf("entry %d of the playlist: %+v", n, e)
		}
	}
	page := alice.get("/enregistrements/" + id.String())
	if got := gapLabels(page.body); len(got) != 1 || got[0] != "00:02 → 00:06 : Segments 1 à 2 altérés" {
		t.Errorf("gaps under the player: %v", got)
	}
	row := wantRows(t, alice.get("/").body, id)[0]
	wantText(t, row, "complet", "terminé", "2 Segments altérés", "00:08")
	if strings.Contains(row.text, "manquant") {
		t.Errorf("an altered Segment counts as missing: %q", row.text)
	}
	// Putting the file back does not undo the finding.
	if err := os.WriteFile(segmentFile(dataDir, id, 1), append(file[:len(file)-1:len(file)-1], file[len(file)-1]^1), 0o600); err != nil {
		t.Fatal(err)
	}
	if p := alice.media(id, before.entries[1].uri); p.status != http.StatusUnprocessableEntity {
		t.Errorf("Segment 1 put back: %d, want still altered", p.status)
	}
}

func mustAtoi(t *testing.T, s string) int {
	t.Helper()
	n, err := strconv.Atoi(s)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

func TestASegmentWhoseMP4CannotBeReadIsKeptAndPlaysAsAltered(t *testing.T) {
	s := startServer(t, t.TempDir())
	alice := setupAlice(t, s)
	lea := pairedPhone(t, s, alice, "Téléphone de Léa")
	id := newRecordingID(t)
	start := march1(8, 0)
	lea.send(id, 0, segments.Video, start, readMP4(t, "av-1.mp4"))
	lea.send(id, 1, segments.Video, start.Add(2*time.Second), []byte("not an MP4")) // still a Receipt
	lea.send(id, 2, segments.Video, start.Add(4*time.Second), readMP4(t, "av-1.mp4"))

	pl := alice.playlist(id)
	if len(pl.entries) != 3 || !pl.entries[1].gap || pl.entries[1].duration != 2 {
		t.Errorf("the unreadable Segment is not a gap of 2 s:\n%s", pl.text)
	}
	if runs := fragmentRuns(t, []byte(alice.media(id, "segments/2.m4s").body)); runs[0].baseTime != 4*videoScale {
		t.Errorf("Segment 2 starts at %d, want 4 s in", runs[0].baseTime)
	}
	wantText(t, wantRows(t, alice.get("/").body, id)[0], "en cours", "1 Segment altéré", "00:06")
	wantLog(t, s, `level=ERROR msg="segment kept, but its MP4 cannot be read: it plays as altered" recording=`+id.String()+` segment=1`)
}

// forgetMedia puts the database of a stopped server back as #10 left it:
// Segments received but never read to place them on a timeline.
func forgetMedia(t *testing.T, dataDir string) {
	t.Helper()
	db, err := sql.Open("sqlite", filepath.Join(dataDir, "acar.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, q := range []string{
		"UPDATE segments SET media = NULL, altered_at = NULL",
		"UPDATE recordings SET duration_ms = 0, altered_segments = 0",
	} {
		if _, err := db.Exec(q); err != nil {
			t.Fatal(err)
		}
	}
}

func TestSegmentsReceivedBeforeTimelinesAreReadOnceAtStartup(t *testing.T) {
	dataDir := t.TempDir()
	s := startServer(t, dataDir)
	alice := setupAlice(t, s)
	lea := pairedPhone(t, s, alice, "Téléphone de Léa")
	id := newRecordingID(t)
	start := march1(8, 0)
	lea.send(id, 0, segments.Video, start, readMP4(t, "av-0.mp4"))
	lea.send(id, 1, segments.Video, start.Add(2*time.Second), []byte("segment 1"))
	lea.send(id, 2, segments.Video, start.Add(4*time.Second), readMP4(t, "av-1.mp4"))
	want := alice.playlist(id).text
	if err := s.stop(t); err != nil {
		t.Fatal(err)
	}
	forgetMedia(t, dataDir)

	restarted := startServerWithClock(t, dataDir, s.clock)
	alice = login(t, restarted, "alice", alicePassword)

	if got := alice.playlist(id).text; got != want {
		t.Errorf("playlist after the startup read:\n%s\nwant as before:\n%s", got, want)
	}
	wantText(t, wantRows(t, alice.get("/").body, id)[0], "00:06", "1 Segment altéré")
	wantLog(t, restarted, `level=INFO msg="segments read to place them on their timelines" segments=3 recordings=1`)
	wantLog(t, restarted, `level=ERROR msg="segment altered" recording=`+id.String()+` segment=1`)

	// Once is enough.
	if err := restarted.stop(t); err != nil {
		t.Fatal(err)
	}
	again := startServerWithClock(t, dataDir, s.clock)
	if strings.Contains(again.stdout.String(), "segments read") {
		t.Errorf("the Segments were read again at the next start:\n%s", again.stdout)
	}
}

func (b *browser) state(id segments.RecordingID, query string) map[string]any {
	b.t.Helper()
	p := b.get("/enregistrements/" + id.String() + "/etat" + query)
	if p.status != http.StatusOK || p.header.Get("Content-Type") != "application/json" || p.header.Get("Cache-Control") != "no-store" {
		b.t.Fatalf("state: %d %v\n%s", p.status, p.header, p.body)
	}
	var v map[string]any
	if err := json.Unmarshal([]byte(p.body), &v); err != nil {
		b.t.Fatal(err)
	}
	return v
}

func TestThePlaybackPageShowsTheRecordingAndItsStateCountsHolesFilled(t *testing.T) {
	s := startServer(t, t.TempDir())
	alice := setupAlice(t, s)
	lea := pairedPhone(t, s, alice, "Téléphone de Léa")
	id := newRecordingID(t)
	clip := readMP4(t, "av-1.mp4")
	start := march1(8, 0)
	for _, n := range []uint32{0, 3, 5} {
		lea.send(id, n, segments.Video, start.Add(time.Duration(n)*2*time.Second), clip)
	}

	page := alice.get("/enregistrements/" + id.String())
	wantPage(t, page, http.StatusOK, "Téléphone de Léa", `<time datetime="2026-03-01T08:00:00Z">1 mars 2026 à 08:00 UTC</time>`,
		"00:12", "en cours", `data-playlist="/enregistrements/`+id.String()+`/lecture.m3u8?manquants=1-2,4"`, `data-missing="1-2,4"`, "data-live",
		`<script src="/static/hls.light.min.js"></script>`)
	if got := gapLabels(page.body); len(got) != 2 || got[0] != "00:02 → 00:06 : Segments 1 à 2 manquants" {
		t.Errorf("gaps under the player: %v", got)
	}

	state := alice.state(id, "?manquants=1-2,4")
	if state["status"] != "receiving" || state["reception"] != "en cours" || state["ended"] != false ||
		state["duration"] != "00:12" || state["arrived"] != 0.0 {
		t.Errorf("state: %v", state)
	}
	if gaps, _ := state["gaps"].([]any); len(gaps) != 2 {
		t.Errorf("state gaps: %v", state["gaps"])
	}

	// Two of the holes fill while the page is open, then the end comes.
	lea.send(id, 2, segments.Video, start.Add(4*time.Second), clip)
	lea.send(id, 4, segments.Video, start.Add(8*time.Second), clip)
	lea.finish(id, "interrupted", 6)
	state = alice.state(id, "?manquants=1-2,4")
	if state["arrived"] != 2.0 || state["ended"] != true || state["reception"] != "incomplet, interrompu" || state["status"] != "incomplete" {
		t.Errorf("state once holes filled and the end received: %v", state)
	}
	if gaps, _ := state["gaps"].([]any); len(gaps) != 1 {
		t.Errorf("state gaps: %v", state["gaps"])
	}
	page = alice.get("/enregistrements/" + id.String())
	if strings.Contains(page.body, "data-live") {
		t.Error("a Recording whose end came opens at the live edge")
	}
	wantPage(t, alice.get("/enregistrements/"+id.String()+"/etat?manquants=deux"), http.StatusBadRequest)

	// A Recording with no Segment: nothing to play, but it exists.
	empty := newRecordingID(t)
	lea.finish(empty, "interrupted", 2)
	page = alice.get("/enregistrements/" + empty.String())
	wantPage(t, page, http.StatusOK, "incomplet, aucun Segment reçu", "Aucun Segment reçu : rien à lire.", "Avant le début : Segments 0 à 1 manquants")
	if strings.Contains(page.body, "<video") {
		t.Error("a Recording with no Segment has a player")
	}

	for _, path := range []string{"/enregistrements/" + newRecordingID(t).String(), "/enregistrements/pas-un-uuid",
		"/enregistrements/" + newRecordingID(t).String() + "/lecture.m3u8", "/enregistrements/" + id.String() + "/segments/x.m4s"} {
		wantPage(t, alice.get(path), http.StatusNotFound, "Introuvable")
	}
	wantPage(t, alice.get("/enregistrements/"+id.String()+"/segments/99.m4s"), http.StatusNotFound)
}

func TestOnlyALoggedInAccountListsAndPlaysRecordings(t *testing.T) {
	dataDir := t.TempDir()
	s := startServer(t, dataDir)
	alice := setupAlice(t, s)
	lea := pairedPhone(t, s, alice, "Téléphone de Léa")
	id := newRecordingID(t)
	lea.send(id, 0, segments.Video, march1(8, 0), readMP4(t, "av-1.mp4"))
	base := "/enregistrements/" + id.String()
	paths := []string{"/", "/?etat=complet", base, base + "/lecture.m3u8", base + "/init/0.mp4", base + "/segments/0.m4s", base + "/etat"}

	anonymous := newBrowser(t, s)
	for _, path := range paths {
		login := "/login?next=" + url.QueryEscape(path)
		if path == "/" {
			login = "/login"
		}
		wantRedirect(t, anonymous.get(path), login)
		// A seized phone's Upload token opens nothing.
		req, _ := http.NewRequest(http.MethodGet, s.url+path, nil)
		req.Header.Set("Authorization", "Bearer "+lea.uploadToken)
		if p := anonymous.do(req); p.status != http.StatusSeeOther || !strings.HasPrefix(p.location, "/login") {
			t.Errorf("GET %s with the Upload token = %d to %q, want the login page", path, p.status, p.location)
		}
	}

	// An Account that must change its password does so first, here as elsewhere.
	out, err := runResetPassword(t, dataDir, "alice")
	if err != nil {
		t.Fatal(err)
	}
	reset := login(t, s, "alice", temporaryPassword.FindStringSubmatch(out)[2])
	for _, path := range paths {
		wantRedirect(t, reset.get(path), "/compte/mot-de-passe")
	}

	// Playback needs media from blob: (Media Source Extensions), and nothing more.
	p := alice.get(base)
	if got := p.header.Get("Content-Security-Policy"); got != "default-src 'self'; media-src 'self' blob:; frame-ancestors 'none'" {
		t.Errorf("Content-Security-Policy = %q", got)
	}
}

func TestAPlaylistOpenedWithItsHolesKeepsThemUntilTheReload(t *testing.T) {
	s := startServer(t, t.TempDir())
	alice := setupAlice(t, s)
	lea := pairedPhone(t, s, alice, "Téléphone de Léa")
	id := newRecordingID(t)
	clip := readMP4(t, "av-1.mp4")
	start := march1(8, 0)
	lea.send(id, 1, segments.Video, start.Add(2*time.Second), clip)
	lea.send(id, 3, segments.Video, start.Add(6*time.Second), clip)
	page := alice.get("/enregistrements/" + id.String())
	wantPage(t, page, http.StatusOK, `data-playlist="/enregistrements/`+id.String()+`/lecture.m3u8?manquants=0,2"`)
	opened := alice.get("/enregistrements/" + id.String() + "/lecture.m3u8?manquants=0,2").body
	frag := alice.media(id, "segments/3.m4s?manquants=0,2").body

	// Segment 0 comes late, then the hole fills.
	lea.send(id, 0, segments.Video, start, clip)
	lea.send(id, 2, segments.Video, start.Add(4*time.Second), clip)
	lea.send(id, 4, segments.Video, start.Add(8*time.Second), clip)

	now := alice.get("/enregistrements/" + id.String() + "/lecture.m3u8?manquants=0,2").body
	if !strings.HasPrefix(now, opened) || !strings.Contains(now, "segments/4.m4s?manquants=0,2\n") {
		t.Errorf("the playlist the player follows changed its published part, or did not grow:\nopened\n%s\nnow\n%s", opened, now)
	}
	if got := alice.media(id, "segments/3.m4s?manquants=0,2").body; got != frag {
		t.Error("a fragment already published moved on the timeline")
	}
	// A reload shows everything.
	if fresh := alice.playlist(id); len(fresh.entries) != 5 || fresh.entries[0].uri != "segments/0.m4s" || fresh.entries[2].gap {
		t.Errorf("playlist after a reload:\n%s", fresh.text)
	}
	wantPage(t, alice.get("/enregistrements/"+id.String()+"/lecture.m3u8?manquants=x"), http.StatusBadRequest)
}

func TestAnAlteredSegmentDoesNotStopTheOthersSharingItsInitializationSegment(t *testing.T) {
	dataDir := t.TempDir()
	s := startServer(t, dataDir)
	alice := setupAlice(t, s)
	lea := pairedPhone(t, s, alice, "Téléphone de Léa")
	id := newRecordingID(t)
	start := march1(8, 0)
	for n := range 3 {
		lea.send(id, uint32(n), segments.Video, start.Add(time.Duration(n)*2*time.Second), readMP4(t, "av-1.mp4"))
	}
	lea.finish(id, "finished", 3)
	pl := alice.playlist(id)
	if err := os.Remove(segmentFile(dataDir, id, 0)); err != nil {
		t.Fatal(err)
	}

	init := alice.media(id, pl.maps[0])
	wantPage(t, init, http.StatusOK)
	if got := strings.Join(handlers(t, []byte(init.body)), " "); got != "vide/10240 soun/44100" {
		t.Errorf("initialization segment made from another Segment: %s", got)
	}
	wantLog(t, s, `level=ERROR msg="segment altered" recording=`+id.String()+` segment=0`)
	if p := alice.media(id, pl.entries[0].uri); p.status != http.StatusUnprocessableEntity {
		t.Errorf("fragment of the altered Segment: %d, want 422", p.status)
	}
	wantPage(t, alice.media(id, pl.entries[1].uri), http.StatusOK)
}
