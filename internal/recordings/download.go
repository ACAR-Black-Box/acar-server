package recordings

import (
	"context"
	"errors"
	"io"

	"github.com/acar-black-box/acar-server/internal/mp4"
	"github.com/acar-black-box/acar-server/internal/segments"
)

// Download is a Recording as one fragmented MP4: its initialization segment,
// then a fragment for each Segment that reads, at its place on the timeline,
// holes left as jumps in time. It is made Segment by Segment, each one
// decrypted in memory and checked against its Receipt, as for playback:
// nothing in clear is ever written (ADR 0004).
type Download struct {
	Recording Recording
	Init      []byte

	s        *Service
	entries  []Entry
	layout   *mp4.Layout
	variants map[string]int        // by the Description of the Segments
	opened   map[uint32]*mp4.Movie // read to make the Layout, not yet given
	next     int
	sequence uint32
}

// Download readies the file of Recording id with the Segments on its
// timeline now; those received later are not in it. It gives ErrNoSegment
// when no Segment reads.
func (s *Service) Download(ctx context.Context, id segments.RecordingID) (*Download, error) {
	rec, tl, err := s.Timeline(ctx, id, nil)
	if err != nil {
		return nil, err
	}
	d := &Download{Recording: rec, s: s, entries: tl.Entries, variants: map[string]int{}, opened: map[uint32]*mp4.Movie{}}
	// One Segment per variant gives its description: the first that reads.
	var movies []*mp4.Movie
	for _, e := range tl.Entries {
		if e.Kind != Playable {
			continue
		}
		if _, ok := d.variants[e.Description]; ok {
			continue
		}
		movie, err := s.Read(ctx, id, e.Number)
		if errors.Is(err, ErrAltered) {
			continue // another Segment alike may read
		} else if err != nil {
			return nil, err
		}
		d.variants[e.Description] = len(movies)
		d.opened[e.Number] = movie
		movies = append(movies, movie)
	}
	if len(movies) == 0 {
		return nil, ErrNoSegment
	}
	d.layout = mp4.NewLayout(movies)
	d.Init = d.layout.Init()
	return d, nil
}

// Next returns the next fragment of the file, or io.EOF after the last one.
// A Segment found altered on the way is a hole, logged as during playback.
func (d *Download) Next(ctx context.Context) ([]byte, error) {
	for d.next < len(d.entries) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		e := d.entries[d.next]
		d.next++
		variant, ok := d.variants[e.Description]
		if e.Kind != Playable || !ok {
			continue
		}
		movie := d.opened[e.Number]
		delete(d.opened, e.Number)
		if movie == nil {
			var err error
			if movie, err = d.s.Read(ctx, d.Recording.ID, e.Number); errors.Is(err, ErrAltered) {
				continue
			} else if err != nil {
				return nil, err
			}
		}
		d.sequence++
		if frag, ok := d.layout.Fragment(variant, movie, d.sequence, e.BaseTimes); ok {
			return frag, nil
		}
		d.sequence--
	}
	return nil, io.EOF
}
