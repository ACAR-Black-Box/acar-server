package recordings

import (
	"encoding/json"
	"math/bits"
	"time"

	"github.com/acar-black-box/acar-server/internal/mp4"
)

// Without a length of its own, a Segment counts for this long on the
// timeline: a Segment missing after the last one received, one whose MP4
// cannot be read, and each Segment of a hole whose length the phone's clock
// cannot be trusted with.
const (
	defaultSegmentMillis = 2_000
	maxSegmentMillis     = 60_000 // above this per missing Segment, the phone's clock jumped
)

// media is what places a Segment on its Recording's timeline, read from its
// MP4 at reception and kept with it.
type media struct {
	Init   string       `json:"init"` // identifies the initialization segment its MP4 makes
	Tracks []trackMedia `json:"tracks"`
}

type trackMedia struct {
	Handler   string `json:"handler"`
	Timescale uint64 `json:"timescale"`
	Duration  uint64 `json:"duration"`
	Delay     uint64 `json:"delay"`
}

func mediaOf(m *mp4.Movie) media {
	md := media{Init: initKey(m.Init())}
	for _, t := range m.Tracks {
		md.Tracks = append(md.Tracks, trackMedia{Handler: t.Handler, Timescale: uint64(t.Timescale),
			Duration: t.Duration, Delay: t.Delay})
	}
	return md
}

// primary is the track that sets the length of the Segment: its video, or its sound.
func (m media) primary() trackMedia {
	for _, t := range m.Tracks {
		if t.Handler == "vide" {
			return t
		}
	}
	return m.Tracks[0]
}

func parseMedia(s *string) *media {
	if s == nil {
		return nil
	}
	var m media
	if json.Unmarshal([]byte(*s), &m) != nil || len(m.Tracks) == 0 {
		return nil
	}
	return &m
}

// EntryKind says how an entry of the timeline plays.
type EntryKind int

const (
	Playable EntryKind = iota // a Segment received, read as it was received
	Missing                   // a Segment the server has not received
	Altered                   // a Segment received that can no longer be read
)

// Entry is one Segment's place on the timeline of its Recording.
type Entry struct {
	Number          uint32
	Kind            EntryKind
	Start, Duration time.Duration
	// InitNumber is the Segment whose MP4 makes the initialization segment
	// of this one; it changes where the description of a track changes.
	InitNumber uint32
	// Description identifies how the tracks of its MP4 are described:
	// Segments alike make the same initialization segment. Empty when its
	// MP4 cannot be read.
	Description string
	// BaseTimes is when each track of the Segment's MP4 starts, in that
	// track's time scale, delay included.
	BaseTimes []uint64
}

// Gap is a run of Segments missing, or altered, on the timeline.
type Gap struct {
	Kind        EntryKind // Missing or Altered
	First, Last uint32    // the Segments it covers
	Start, End  time.Duration
	// Leading is a run of Segments missing before the first one received:
	// the timeline starts after it, so it has no length.
	Leading bool
}

// Timeline lays a Recording out for playback: its Segments end to end, each
// as long as its own tracks, with the holes in between estimated from the
// phone's clock.
type Timeline struct {
	Entries  []Entry
	Gaps     []Gap
	Duration time.Duration
}

// segmentRow is a Segment as the timeline needs it.
type segmentRow struct {
	number     uint32
	capturedAt int64 // ms, by the phone's clock
	media      *media
	altered    bool
}

// buildTimeline lays out the Segments received, by number, and the end of
// their Recording if it came.
func buildTimeline(rows []segmentRow, end *End) Timeline {
	var tl Timeline
	if len(rows) == 0 {
		if end != nil && end.Segments > 0 {
			tl.Gaps = append(tl.Gaps, Gap{Kind: Missing, First: 0, Last: uint32(end.Segments - 1), Leading: true})
		}
		return tl
	}
	pos := position{scale: 1000}
	if rows[0].number > 0 {
		tl.Gaps = append(tl.Gaps, Gap{Kind: Missing, First: 0, Last: rows[0].number - 1, Leading: true})
	}
	var prevEnd int64      // end of the previous Segment by the phone's clock
	var description string // of the run of Segments that share an initialization segment
	var initNumber uint32
	for i, r := range rows {
		if i > 0 && r.number > rows[i-1].number+1 {
			k := int64(r.number - rows[i-1].number - 1)
			estimate := r.capturedAt - prevEnd
			if estimate < defaultSegmentMillis*k || estimate > maxSegmentMillis*k {
				estimate = defaultSegmentMillis * k
			}
			tl.addMissing(&pos, rows[i-1].number+1, r.number-1, estimate)
		}
		e := Entry{Number: r.number, Kind: Playable, Start: pos.duration()}
		if r.media == nil {
			e.Kind = Altered
			pos.addMillis(defaultSegmentMillis)
		} else {
			for _, t := range r.media.Tracks {
				e.BaseTimes = append(e.BaseTimes, pos.at(t.Timescale)+t.Delay)
			}
			p := r.media.primary()
			pos.add(p.Delay+p.Duration, p.Timescale)
			e.Description = r.media.Init
			if r.altered {
				e.Kind = Altered
			} else if r.media.Init != description || description == "" {
				description, initNumber = r.media.Init, r.number
			}
			e.InitNumber = initNumber
		}
		e.Duration = pos.duration() - e.Start
		prevEnd = r.capturedAt + e.Duration.Milliseconds()
		tl.Entries = append(tl.Entries, e)
		if e.Kind == Altered {
			tl.addGap(Altered, r.number, e.Start, pos.duration())
		}
	}
	if last := rows[len(rows)-1].number; end != nil && end.Segments > int64(last)+1 {
		k := end.Segments - int64(last) - 1
		tl.addMissing(&pos, last+1, uint32(end.Segments-1), defaultSegmentMillis*k)
	}
	tl.Duration = pos.duration()
	return tl
}

// addMissing puts the Segments first to last, missing, on the timeline,
// sharing millis between them.
func (tl *Timeline) addMissing(pos *position, first, last uint32, millis int64) {
	k := int64(last - first + 1)
	for i := range k {
		start := pos.duration()
		pos.addMillis(uint64(millis*(i+1)/k - millis*i/k))
		tl.Entries = append(tl.Entries, Entry{Number: first + uint32(i), Kind: Missing, Start: start, Duration: pos.duration() - start})
		tl.addGap(Missing, first+uint32(i), start, pos.duration())
	}
}

func (tl *Timeline) addGap(kind EntryKind, number uint32, start, end time.Duration) {
	if n := len(tl.Gaps); n > 0 {
		g := &tl.Gaps[n-1]
		if g.Kind == kind && !g.Leading && g.Last+1 == number {
			g.Last, g.End = number, end
			return
		}
	}
	tl.Gaps = append(tl.Gaps, Gap{Kind: kind, First: number, Last: number, Start: start, End: end})
}

// position is a time on the timeline, counted exactly in the time scale of
// the Segments that make it up.
type position struct {
	ticks, scale uint64
}

func (p *position) add(ticks, scale uint64) {
	if scale != p.scale {
		p.ticks, p.scale = mulDiv(p.ticks, scale, p.scale), scale
	}
	p.ticks += ticks
}

func (p *position) addMillis(ms uint64) { p.ticks += mulDiv(ms, p.scale, 1000) }

// at is the position in another time scale.
func (p position) at(scale uint64) uint64 { return mulDiv(p.ticks, scale, p.scale) }

func (p position) duration() time.Duration {
	return time.Duration(p.ticks/p.scale)*time.Second + time.Duration(mulDiv(p.ticks%p.scale, uint64(time.Second), p.scale))
}

// mulDiv is a×b/c, rounded to the nearest.
func mulDiv(a, b, c uint64) uint64 {
	hi, lo := bits.Mul64(a, b)
	lo, carry := bits.Add64(lo, c/2, 0)
	q, _ := bits.Div64(hi+carry, lo, c)
	return q
}
