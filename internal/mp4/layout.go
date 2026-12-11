package mp4

import "encoding/binary"

// Layout is one initialization segment for Movies whose tracks are described
// in different ways, its variants, such as a Recording whose encoder or
// image size changes from one Segment to the next. Tracks of the same kind
// and time scale share a track of the Layout, which holds one sample
// description per variant that has it; a fragment of a Movie names its own.
// A track's header, its rotation matrix included, is that of the first
// variant: an MP4 track has only one, whatever its descriptions.
type Layout struct {
	timescale uint32
	tracks    []layoutTrack
	variants  [][]trackRef // for each variant, where each of its tracks goes
}

type layoutTrack struct {
	handler   string
	timescale uint32
	from      Track    // the first track of the kind, whose boxes the Layout copies
	entries   [][]byte // one sample description per variant that has the track
}

// NewLayout lays out Movies described each as one variant, in order: the
// tracks of the first one come first.
func NewLayout(variants []*Movie) *Layout {
	l := &Layout{}
	for v, m := range variants {
		if v == 0 {
			l.timescale = m.timescale
		}
		used := map[int]bool{}
		refs := make([]trackRef, len(m.Tracks))
		for i, t := range m.Tracks {
			at := -1
			for j, lt := range l.tracks {
				if !used[j] && lt.handler == t.Handler && lt.timescale == t.Timescale {
					at = j
					break
				}
			}
			if at < 0 {
				l.tracks = append(l.tracks, layoutTrack{handler: t.Handler, timescale: t.Timescale, from: t})
				at = len(l.tracks) - 1
			}
			used[at] = true
			l.tracks[at].entries = append(l.tracks[at].entries, firstEntry(normalizeStsd(t.stsd)))
			refs[i] = trackRef{id: uint32(at + 1), description: uint32(len(l.tracks[at].entries))}
		}
		l.variants = append(l.variants, refs)
	}
	return l
}

// Init is the initialization segment of the Layout.
func (l *Layout) Init() []byte {
	var tracks []initTrack
	for i, lt := range l.tracks {
		id := uint32(i + 1)
		var stsd writer
		stsd.box("stsd", func() {
			stsd.u32(0)
			stsd.u32(uint32(len(lt.entries)))
			for _, e := range lt.entries {
				stsd.raw(e)
			}
		})
		tracks = append(tracks, initTrack{id: id, tkhd: withTrackID(lt.from.tkhd, id), from: lt.from, stsd: stsd.b})
	}
	return writeInit(l.timescale, tracks)
}

// Fragment is m, described as the variant numbered variant, as one fragment
// of the Layout: see Movie.Fragment. ok is false if m does not have the
// tracks of its variant.
func (l *Layout) Fragment(variant int, m *Movie, sequence uint32, baseTimes []uint64) (b []byte, ok bool) {
	if variant < 0 || variant >= len(l.variants) || len(l.variants[variant]) != len(m.Tracks) || len(baseTimes) != len(m.Tracks) {
		return nil, false
	}
	return m.fragment(sequence, baseTimes, l.variants[variant]), true
}

// firstEntry is the first sample entry of a whole stsd box, the one its
// samples use, or what follows its count if it cannot be read.
func firstEntry(stsd []byte) []byte {
	if len(stsd) < 16 {
		return nil
	}
	entries, err := readBoxes(stsd[16:])
	if err != nil || len(entries) == 0 {
		return stsd[16:]
	}
	return entries[0].whole
}

// withTrackID copies a whole tkhd box with its track id set to id.
func withTrackID(tkhd []byte, id uint32) []byte {
	b := append([]byte(nil), tkhd...)
	at := 20 // header, version and flags, creation and modification times
	if len(b) > 8 && b[8] == 1 {
		at = 28
	}
	if len(b) >= at+4 {
		binary.BigEndian.PutUint32(b[at:], id)
	}
	return b
}
