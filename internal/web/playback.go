package web

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/acar-black-box/acar-server/internal/audit"
	"github.com/acar-black-box/acar-server/internal/auth"
	"github.com/acar-black-box/acar-server/internal/mp4"
	"github.com/acar-black-box/acar-server/internal/recordings"
	"github.com/acar-black-box/acar-server/internal/segments"
)

// playbackView is the Recording a playback page plays.
type playbackView struct {
	Recording recordingView
	Playlist  string // with the Segments missing as the page opens, held as gaps
	State     string
	Playable  bool // some Segment was received: there is something to play
	Live      bool // no end received yet: the player starts at the live edge
	Gaps      []gapView
	Missing   string    // the Segments missing as the page opens, for the state to say which arrived since
	Base      string    // the address of the Recording
	PurgeAt   time.Time // when the server purges it, if it is in the Trash
	// Downloadable says some Segment on the timeline reads, as far as the
	// server knows: there is something to download.
	Downloadable bool
}

// gapView is a gap as the playback page lists it, and as its state gives it.
type gapView struct {
	Kind  string  `json:"kind"`  // missing or altered
	Start float64 `json:"start"` // seconds on the timeline
	End   float64 `json:"end"`
	Label string  `json:"label"` // "00:12 → 00:16 : Segments 6 à 7 manquants"
	First uint32  `json:"first"` // the Segments it covers
	Last  uint32  `json:"last"`
	// Leading is a run of Segments missing before the first one received,
	// which the timeline starts after.
	Leading bool `json:"leading"`
}

func gapViews(tl recordings.Timeline) []gapView {
	var list []gapView
	for _, g := range tl.Gaps {
		kind, one, many := "missing", "manquant", "manquants"
		if g.Kind == recordings.Altered {
			kind, one, many = "altered", "altéré", "altérés"
		}
		what := fmt.Sprintf("Segment %d %s", g.First, one)
		if g.Last > g.First {
			what = fmt.Sprintf("Segments %d à %d %s", g.First, g.Last, many)
		}
		v := gapView{Kind: kind, Start: g.Start.Seconds(), End: g.End.Seconds(), First: g.First, Last: g.Last, Leading: g.Leading}
		if g.Leading {
			v.Label = "Avant le début : " + what
		} else {
			v.Label = clock(g.Start) + " → " + clock(g.End) + " : " + what
		}
		list = append(list, v)
	}
	return list
}

// missingRanges writes the numbers of the Segments missing on the timeline,
// as ranges: "0-1,6-7,12".
func missingRanges(tl recordings.Timeline) string {
	var parts []string
	for _, g := range tl.Gaps {
		if g.Kind != recordings.Missing {
			continue
		}
		if g.Last > g.First {
			parts = append(parts, fmt.Sprintf("%d-%d", g.First, g.Last))
		} else {
			parts = append(parts, strconv.FormatUint(uint64(g.First), 10))
		}
	}
	return strings.Join(parts, ",")
}

// maxRanges bounds the ranges a state request may ask about.
const maxRanges = 1000

func parseRanges(s string) ([][2]uint32, bool) {
	var list [][2]uint32
	if s == "" {
		return nil, true
	}
	for part := range strings.SplitSeq(s, ",") {
		first, last, isRange := strings.Cut(part, "-")
		a, err := strconv.ParseUint(first, 10, 32)
		if err != nil {
			return nil, false
		}
		b := a
		if isRange {
			if b, err = strconv.ParseUint(last, 10, 32); err != nil || b < a {
				return nil, false
			}
		}
		list = append(list, [2]uint32{uint32(a), uint32(b)})
		if len(list) > maxRanges {
			return nil, false
		}
	}
	return list, true
}

// heldParam is the parameter of the playlist, its initialization segments
// and its fragments that names the Segments missing when the playback page
// opened, which the player keeps as gaps until it reloads.
const heldParam = "manquants"

// heldRanges reads the Segments numbered in the heldParam of the address,
// or answers that it cannot.
func heldRanges(w http.ResponseWriter, r *http.Request) ([][2]uint32, bool) {
	held, ok := parseRanges(r.URL.Query().Get(heldParam))
	if !ok {
		http.Error(w, "manquants : des numéros ou des plages séparés par des virgules, comme 0-1,6", http.StatusBadRequest)
	}
	return held, ok
}

// recordingFor reads the Recording in the address, and its timeline with the
// Segments held as missing, or answers that there is none: a Recording in the
// Trash exists for an Admin only.
func (s *server) recordingFor(w http.ResponseWriter, r *http.Request, acc auth.Account, held [][2]uint32) (recordings.Recording, recordings.Timeline, bool) {
	id, err := segments.ParseRecordingID(r.PathValue("uuid"))
	if err != nil {
		s.render(w, r, http.StatusNotFound, "notfound", pageData{Account: &acc})
		return recordings.Recording{}, recordings.Timeline{}, false
	}
	rec, tl, err := s.recordings.Timeline(r.Context(), id, held)
	if err == nil && rec.Deleted() && !acc.IsAdmin() {
		err = recordings.ErrNoRecording // only an Admin reaches the Trash
	}
	if errors.Is(err, recordings.ErrNoRecording) {
		s.render(w, r, http.StatusNotFound, "notfound", pageData{Account: &acc})
		return recordings.Recording{}, recordings.Timeline{}, false
	} else if err != nil {
		s.internalError(w, r, err)
		return recordings.Recording{}, recordings.Timeline{}, false
	}
	return rec, tl, true
}

func (s *server) playback(w http.ResponseWriter, r *http.Request, acc auth.Account, _ string) {
	rec, tl, ok := s.recordingFor(w, r, acc, nil)
	if !ok {
		return
	}
	base := recordingsPath + "/" + rec.ID.String()
	view := &playbackView{
		Recording: s.recordingView(rec),
		Playlist:  base + "/lecture.m3u8",
		State:     base + "/etat",
		Playable:  len(tl.Entries) > 0,
		Live:      rec.End == "",
		Gaps:      gapViews(tl),
		Missing:   missingRanges(tl),
		Base:      base,
	}
	for _, e := range tl.Entries {
		view.Downloadable = view.Downloadable || e.Kind == recordings.Playable
	}
	if rec.Deleted() {
		view.PurgeAt = recordings.PurgeAt(rec.DeletedAt)
	}
	if view.Missing != "" {
		view.Playlist += "?" + heldParam + "=" + view.Missing
	}
	// One Consultation per opening of the page, before it is sent.
	if _, err := s.record(r.Context(), acc, audit.View, rec, nil); err != nil {
		s.internalError(w, r, err)
		return
	}
	s.render(w, r, http.StatusOK, "recording", pageData{Account: &acc, Playback: view})
}

// playlist is the HLS media playlist of a Recording (ADR 0005): an EVENT
// playlist that grows with its Segments, until the end closes it. Each
// Segment missing or altered is a gap.
func (s *server) playlist(w http.ResponseWriter, r *http.Request, acc auth.Account, _ string) {
	held, ok := heldRanges(w, r)
	if !ok {
		return
	}
	rec, tl, ok := s.recordingFor(w, r, acc, held)
	if !ok {
		return
	}
	var suffix string // the player keeps the same Segments held as missing for its every request
	if held := r.URL.Query().Get(heldParam); held != "" {
		suffix = "?" + heldParam + "=" + held
	}
	var b strings.Builder
	target := 1.0
	for _, e := range tl.Entries {
		target = max(target, math.Round(e.Duration.Seconds()))
	}
	fmt.Fprintf(&b, "#EXTM3U\n#EXT-X-VERSION:7\n#EXT-X-TARGETDURATION:%d\n", int(target))
	if len(tl.Entries) > 0 {
		fmt.Fprintf(&b, "#EXT-X-MEDIA-SEQUENCE:%d\n", tl.Entries[0].Number)
	}
	b.WriteString("#EXT-X-PLAYLIST-TYPE:EVENT\n#EXT-X-INDEPENDENT-SEGMENTS\n")
	var init uint32
	mapped := false
	for _, e := range tl.Entries {
		if e.Kind == recordings.Playable {
			init = e.InitNumber
			fmt.Fprintf(&b, "#EXT-X-MAP:URI=\"init/%d.mp4%s\"\n", init, suffix)
			mapped = true
			break
		}
	}
	for _, e := range tl.Entries {
		if e.Kind == recordings.Playable && mapped && e.InitNumber != init {
			init = e.InitNumber
			fmt.Fprintf(&b, "#EXT-X-DISCONTINUITY\n#EXT-X-MAP:URI=\"init/%d.mp4%s\"\n", init, suffix)
		}
		fmt.Fprintf(&b, "#EXTINF:%.6f,\n", e.Duration.Seconds())
		if e.Kind != recordings.Playable {
			b.WriteString("#EXT-X-GAP\n")
		}
		fmt.Fprintf(&b, "segments/%d.m4s%s\n", e.Number, suffix)
	}
	if rec.End != "" {
		b.WriteString("#EXT-X-ENDLIST\n")
	}
	w.Header().Set("Content-Type", "application/vnd.apple.mpegurl")
	w.Write([]byte(b.String()))
}

// segmentNumber reads "12.mp4" or "12.m4s" from the address.
func segmentNumber(r *http.Request, ext string) (uint32, bool) {
	name, ok := strings.CutSuffix(r.PathValue("file"), ext)
	if !ok {
		return 0, false
	}
	n, err := strconv.ParseUint(name, 10, 32)
	return uint32(n), err == nil
}

// initSegment is the initialization segment made from the MP4 of a Segment.
// Should that Segment be altered, any other Segment whose tracks are
// described alike makes the same one: a single altered Segment never stops
// the playback of those that share its initialization segment.
func (s *server) initSegment(w http.ResponseWriter, r *http.Request, acc auth.Account, _ string) {
	s.serveMedia(w, r, acc, ".mp4", func(rec recordings.Recording, tl recordings.Timeline, number uint32) ([]byte, error) {
		var key string
		for _, e := range tl.Entries {
			if e.Number == number {
				key = e.Description
			}
		}
		candidates := []uint32{number}
		for _, e := range tl.Entries {
			if e.Kind == recordings.Playable && e.Number != number && key != "" && e.Description == key {
				candidates = append(candidates, e.Number)
			}
		}
		err := recordings.ErrNoSegment
		for _, n := range candidates {
			var movie *mp4.Movie
			if movie, err = s.recordings.Read(r.Context(), rec.ID, n); err == nil {
				return movie.Init(), nil
			} else if !errors.Is(err, recordings.ErrAltered) {
				return nil, err
			}
		}
		return nil, err
	})
}

// fragment is a Segment as a fragment, placed on the timeline of its Recording.
func (s *server) fragment(w http.ResponseWriter, r *http.Request, acc auth.Account, _ string) {
	s.serveMedia(w, r, acc, ".m4s", func(rec recordings.Recording, tl recordings.Timeline, number uint32) ([]byte, error) {
		var entry *recordings.Entry
		for i := range tl.Entries {
			if tl.Entries[i].Number == number {
				entry = &tl.Entries[i]
			}
		}
		if entry == nil || entry.Kind == recordings.Missing {
			return nil, recordings.ErrNoSegment
		}
		if entry.Kind == recordings.Altered {
			return nil, recordings.ErrAltered
		}
		movie, err := s.recordings.Read(r.Context(), rec.ID, number)
		if err != nil {
			return nil, err
		}
		if len(movie.Tracks) != len(entry.BaseTimes) {
			return nil, recordings.ErrAltered
		}
		return movie.Fragment(number+1, entry.BaseTimes), nil
	})
}

func (s *server) serveMedia(w http.ResponseWriter, r *http.Request, acc auth.Account, ext string,
	build func(recordings.Recording, recordings.Timeline, uint32) ([]byte, error)) {
	held, ok := heldRanges(w, r)
	if !ok {
		return
	}
	rec, tl, ok := s.recordingFor(w, r, acc, held)
	if !ok {
		return
	}
	number, ok := segmentNumber(r, ext)
	if !ok {
		s.render(w, r, http.StatusNotFound, "notfound", pageData{Account: &acc})
		return
	}
	b, err := build(rec, tl, number)
	switch {
	case errors.Is(err, recordings.ErrNoSegment):
		http.Error(w, "Segment manquant", http.StatusNotFound)
	case errors.Is(err, recordings.ErrAltered):
		// The playback page's script skips it and says why.
		http.Error(w, "Segment altéré", http.StatusUnprocessableEntity)
	case err != nil:
		s.internalError(w, r, err)
	default:
		if rec.Mode == segments.Audio {
			w.Header().Set("Content-Type", "audio/mp4")
		} else {
			w.Header().Set("Content-Type", "video/mp4")
		}
		w.Write(b)
	}
}

// stateResponse is what the playback page's script reads every few seconds.
type stateResponse struct {
	Status    recordings.ReceptionStatus `json:"status"`
	Reception string                     `json:"reception"` // in words, its end included
	Ended     bool                       `json:"ended"`
	Duration  string                     `json:"duration"`
	Seconds   float64                    `json:"duration_seconds"`
	Gaps      []gapView                  `json:"gaps"`
	// Arrived counts, among the Segments the page was told were missing
	// (its "manquants" parameter), those received since.
	Arrived int64 `json:"arrived"`
}

func (s *server) recordingState(w http.ResponseWriter, r *http.Request, acc auth.Account, _ string) {
	ranges, ok := heldRanges(w, r)
	if !ok {
		return
	}
	rec, tl, ok := s.recordingFor(w, r, acc, nil)
	if !ok {
		return
	}
	arrived, err := s.recordings.Arrived(r.Context(), rec.ID, ranges)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	reception := s.recordingView(rec).ReceptionAndEnd()
	gaps := gapViews(tl)
	if gaps == nil {
		gaps = []gapView{}
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(stateResponse{
		Status: rec.Status, Reception: reception, Ended: rec.End != "",
		Duration: clock(tl.Duration), Seconds: tl.Duration.Round(time.Millisecond).Seconds(),
		Gaps: gaps, Arrived: arrived,
	})
}
