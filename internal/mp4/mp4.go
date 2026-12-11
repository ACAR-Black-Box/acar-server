// Package mp4 rewrites the MP4 of a Segment as fragmented MP4 (ISO BMFF),
// for HLS (ADR 0005): it reads the moov of a whole MP4 held in memory, gives
// the duration of each of its tracks in the track's own time scale, and makes
// an initialization segment and a fragment placed at a given time; a Layout
// makes one initialization segment for Movies described differently, whose
// fragments each name their own description. It knows neither HLS, nor the
// database, nor encryption.
package mp4

import (
	"encoding/binary"
	"errors"
	"fmt"
)

// ErrUnreadable says a file is not an MP4 this package can rewrite.
var ErrUnreadable = errors.New("unreadable MP4")

func unreadable(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrUnreadable, fmt.Sprintf(format, args...))
}

// Movie is a whole MP4, its video and audio tracks read.
type Movie struct {
	Tracks    []Track
	timescale uint32 // of the movie, that of its edit lists
	file      []byte // the samples are read from it
}

// Track is a video or audio track of a Movie.
type Track struct {
	ID        uint32
	Handler   string // "vide" or "soun"
	Timescale uint32
	// Duration is the sum of the durations of its samples, in Timescale.
	Duration uint64
	// Delay is how long after the start of the Movie its first sample is
	// shown, in Timescale, as an empty edit says: how the app places the
	// sound, cut just after the image that starts the Segment.
	Delay uint64

	tkhd, mdhd, hdlr, header, dinf, stsd []byte // whole boxes, copied into the initialization segment
	mediaTime                            int64  // where the edit list starts in the media, in Timescale
	hasCTO                               bool
	samples                              []sample
}

type sample struct {
	offset, size uint32
	duration     uint32
	cto          int32 // composition time offset
	sync         bool
}

// Parse reads an MP4 whose moov describes its samples (not a fragmented
// one), keeping its video and audio tracks.
func Parse(file []byte) (*Movie, error) {
	top, err := readBoxes(file)
	if err != nil {
		return nil, err
	}
	moov, ok := find(top, "moov")
	if !ok {
		return nil, unreadable("no moov")
	}
	children, err := readBoxes(moov.payload)
	if err != nil {
		return nil, err
	}
	if _, ok := find(children, "mvex"); ok {
		return nil, unreadable("already fragmented")
	}
	mvhd, ok := find(children, "mvhd")
	if !ok {
		return nil, unreadable("no mvhd")
	}
	m := &Movie{file: file}
	if m.timescale, err = timescaleOf(mvhd.payload, 12, 20); err != nil {
		return nil, err
	}
	for _, b := range children {
		if b.typ != "trak" {
			continue
		}
		t, keep, err := m.readTrack(b.payload)
		if err != nil {
			return nil, err
		}
		if keep {
			m.Tracks = append(m.Tracks, t)
		}
	}
	if len(m.Tracks) == 0 {
		return nil, unreadable("no video or audio track")
	}
	return m, nil
}

// timescaleOf reads the time scale of an mvhd or mdhd payload, at offset v0
// in version 0 and v1 in version 1.
func timescaleOf(p []byte, v0, v1 int) (uint32, error) {
	at := v0
	if len(p) > 0 && p[0] == 1 {
		at = v1
	}
	if len(p) < at+4 {
		return 0, unreadable("header too short")
	}
	ts := binary.BigEndian.Uint32(p[at:])
	if ts == 0 {
		return 0, unreadable("time scale of 0")
	}
	return ts, nil
}

func (m *Movie) readTrack(trak []byte) (t Track, keep bool, err error) {
	boxes, err := readBoxes(trak)
	if err != nil {
		return t, false, err
	}
	tkhd, ok1 := find(boxes, "tkhd")
	mdia, ok2 := find(boxes, "mdia")
	if !ok1 || !ok2 {
		return t, false, unreadable("track without tkhd or mdia")
	}
	mdiaBoxes, err := readBoxes(mdia.payload)
	if err != nil {
		return t, false, err
	}
	hdlr, ok := find(mdiaBoxes, "hdlr")
	if !ok || len(hdlr.payload) < 12 {
		return t, false, unreadable("track without handler")
	}
	t.Handler = string(hdlr.payload[8:12])
	if t.Handler != "vide" && t.Handler != "soun" {
		return t, false, nil
	}
	mdhd, ok1 := find(mdiaBoxes, "mdhd")
	minf, ok2 := find(mdiaBoxes, "minf")
	if !ok1 || !ok2 {
		return t, false, unreadable("track without mdhd or minf")
	}
	idAt := 12
	if len(tkhd.payload) > 0 && tkhd.payload[0] == 1 {
		idAt = 20
	}
	if len(tkhd.payload) < idAt+4 {
		return t, false, unreadable("tkhd too short")
	}
	t.ID = binary.BigEndian.Uint32(tkhd.payload[idAt:])
	if t.Timescale, err = timescaleOf(mdhd.payload, 12, 20); err != nil {
		return t, false, err
	}
	minfBoxes, err := readBoxes(minf.payload)
	if err != nil {
		return t, false, err
	}
	for _, b := range minfBoxes {
		switch b.typ {
		case "vmhd", "smhd":
			t.header = b.whole
		case "dinf":
			t.dinf = b.whole
		}
	}
	stbl, ok := find(minfBoxes, "stbl")
	if !ok || t.header == nil {
		return t, false, unreadable("track without stbl or media header")
	}
	t.tkhd, t.mdhd, t.hdlr = tkhd.whole, mdhd.whole, hdlr.whole
	if err := t.readSamples(stbl.payload, len(m.file)); err != nil {
		return t, false, err
	}
	if edts, ok := find(boxes, "edts"); ok {
		if err := t.readEdits(edts.payload, m.timescale); err != nil {
			return t, false, err
		}
	}
	return t, true, nil
}

// readEdits reads the edit list: an empty edit first delays the track, the
// next edit says where it starts in the media.
func (t *Track) readEdits(edts []byte, movieTimescale uint32) error {
	boxes, err := readBoxes(edts)
	if err != nil {
		return err
	}
	elst, ok := find(boxes, "elst")
	if !ok {
		return nil
	}
	p := elst.payload
	if len(p) < 8 {
		return unreadable("elst too short")
	}
	version, count := p[0], binary.BigEndian.Uint32(p[4:])
	size := 12
	if version == 1 {
		size = 20
	}
	if uint64(len(p)-8) < uint64(count)*uint64(size) {
		return unreadable("elst too short")
	}
	for i := range int(count) {
		e := p[8+i*size:]
		var duration uint64
		var mediaTime int64
		if version == 1 {
			duration, mediaTime = binary.BigEndian.Uint64(e), int64(binary.BigEndian.Uint64(e[8:]))
		} else {
			duration, mediaTime = uint64(binary.BigEndian.Uint32(e)), int64(int32(binary.BigEndian.Uint32(e[4:])))
		}
		if mediaTime == -1 {
			if i == 0 {
				t.Delay = (duration*uint64(t.Timescale) + uint64(movieTimescale)/2) / uint64(movieTimescale)
			}
			continue
		}
		t.mediaTime = mediaTime
		return nil
	}
	return nil
}

func (t *Track) readSamples(stbl []byte, fileSize int) error {
	boxes, err := readBoxes(stbl)
	if err != nil {
		return err
	}
	stsd, ok := find(boxes, "stsd")
	if !ok {
		return unreadable("no stsd")
	}
	t.stsd = stsd.whole

	sizes, err := readSizes(boxes)
	if err != nil {
		return err
	}
	t.samples = make([]sample, len(sizes))
	for i, size := range sizes {
		t.samples[i] = sample{size: size, sync: true}
	}

	stts, ok := find(boxes, "stts")
	if !ok {
		return unreadable("no stts")
	}
	n := 0
	err = forEntries(stts.payload, 8, func(e []byte) error {
		count, delta := binary.BigEndian.Uint32(e), binary.BigEndian.Uint32(e[4:])
		for range count {
			if n == len(t.samples) {
				return unreadable("stts longer than the samples")
			}
			t.samples[n].duration = delta
			t.Duration += uint64(delta)
			n++
		}
		return nil
	})
	if err != nil {
		return err
	}
	if n != len(t.samples) {
		return unreadable("stts shorter than the samples")
	}

	if ctts, ok := find(boxes, "ctts"); ok {
		t.hasCTO = true
		n := 0
		err := forEntries(ctts.payload, 8, func(e []byte) error {
			count, offset := binary.BigEndian.Uint32(e), int32(binary.BigEndian.Uint32(e[4:]))
			for range count {
				if n == len(t.samples) {
					return unreadable("ctts longer than the samples")
				}
				t.samples[n].cto = offset
				n++
			}
			return nil
		})
		if err != nil {
			return err
		}
	}

	if stss, ok := find(boxes, "stss"); ok {
		for i := range t.samples {
			t.samples[i].sync = false
		}
		err := forEntries(stss.payload, 4, func(e []byte) error {
			n := binary.BigEndian.Uint32(e)
			if n == 0 || int(n) > len(t.samples) {
				return unreadable("stss names a sample that does not exist")
			}
			t.samples[n-1].sync = true
			return nil
		})
		if err != nil {
			return err
		}
	}
	return t.readOffsets(boxes, fileSize)
}

// readSizes reads the size of every sample, from stsz or stz2.
func readSizes(boxes []box) ([]uint32, error) {
	if stsz, ok := find(boxes, "stsz"); ok {
		p := stsz.payload
		if len(p) < 12 {
			return nil, unreadable("stsz too short")
		}
		size, count := binary.BigEndian.Uint32(p[4:]), binary.BigEndian.Uint32(p[8:])
		if size == 0 && uint64(len(p)-12) < uint64(count)*4 || count > 1<<24 {
			return nil, unreadable("stsz too short")
		}
		sizes := make([]uint32, count)
		for i := range sizes {
			if size != 0 {
				sizes[i] = size
			} else {
				sizes[i] = binary.BigEndian.Uint32(p[12+4*i:])
			}
		}
		return sizes, nil
	}
	if stz2, ok := find(boxes, "stz2"); ok {
		p := stz2.payload
		if len(p) < 12 {
			return nil, unreadable("stz2 too short")
		}
		field, count := int(p[7]), binary.BigEndian.Uint32(p[8:])
		if field != 4 && field != 8 && field != 16 || uint64(len(p)-12)*8 < uint64(count)*uint64(field) || count > 1<<24 {
			return nil, unreadable("stz2 too short")
		}
		sizes := make([]uint32, count)
		for i := range sizes {
			switch field {
			case 4:
				b := p[12+i/2]
				if i%2 == 0 {
					sizes[i] = uint32(b >> 4)
				} else {
					sizes[i] = uint32(b & 0x0f)
				}
			case 8:
				sizes[i] = uint32(p[12+i])
			case 16:
				sizes[i] = uint32(binary.BigEndian.Uint16(p[12+2*i:]))
			}
		}
		return sizes, nil
	}
	return nil, unreadable("no sample sizes")
}

// readOffsets places every sample in the file, from its chunk (stco or co64)
// and the samples of each chunk (stsc).
func (t *Track) readOffsets(boxes []box, fileSize int) error {
	var chunks []uint64
	if stco, ok := find(boxes, "stco"); ok {
		err := forEntries(stco.payload, 4, func(e []byte) error {
			chunks = append(chunks, uint64(binary.BigEndian.Uint32(e)))
			return nil
		})
		if err != nil {
			return err
		}
	} else if co64, ok := find(boxes, "co64"); ok {
		err := forEntries(co64.payload, 8, func(e []byte) error {
			chunks = append(chunks, binary.BigEndian.Uint64(e))
			return nil
		})
		if err != nil {
			return err
		}
	} else {
		return unreadable("no chunk offsets")
	}
	stsc, ok := find(boxes, "stsc")
	if !ok {
		return unreadable("no stsc")
	}
	type run struct{ first, perChunk uint32 }
	var runs []run
	err := forEntries(stsc.payload, 12, func(e []byte) error {
		runs = append(runs, run{binary.BigEndian.Uint32(e), binary.BigEndian.Uint32(e[4:])})
		return nil
	})
	if err != nil {
		return err
	}
	n := 0
	for r, cur := range runs {
		last := uint32(len(chunks))
		if r+1 < len(runs) {
			last = runs[r+1].first - 1
		}
		if cur.first == 0 || last > uint32(len(chunks)) {
			return unreadable("stsc names a chunk that does not exist")
		}
		for c := cur.first; c <= last; c++ {
			offset := chunks[c-1]
			for range cur.perChunk {
				if n == len(t.samples) {
					return unreadable("chunks hold more samples than stsz")
				}
				s := &t.samples[n]
				if offset+uint64(s.size) > uint64(fileSize) {
					return unreadable("sample beyond the end of the file")
				}
				s.offset = uint32(offset)
				offset += uint64(s.size)
				n++
			}
		}
	}
	if n != len(t.samples) {
		return unreadable("chunks hold fewer samples than stsz")
	}
	return nil
}

// forEntries calls f on each entry of a table box: version and flags, a
// count, then count entries of size bytes.
func forEntries(p []byte, size int, f func([]byte) error) error {
	if len(p) < 8 {
		return unreadable("table too short")
	}
	count := binary.BigEndian.Uint32(p[4:])
	if uint64(len(p)-8) < uint64(count)*uint64(size) {
		return unreadable("table too short")
	}
	for i := range int(count) {
		if err := f(p[8+i*size : 8+(i+1)*size]); err != nil {
			return err
		}
	}
	return nil
}

// box is an ISO BMFF box: its type, its content, and the whole box with its
// header.
type box struct {
	typ     string
	payload []byte
	whole   []byte
}

func readBoxes(b []byte) ([]box, error) {
	var boxes []box
	for len(b) > 0 {
		if len(b) < 8 {
			return nil, unreadable("truncated box header")
		}
		size, header := uint64(binary.BigEndian.Uint32(b)), uint64(8)
		typ := string(b[4:8])
		switch size {
		case 0:
			size = uint64(len(b))
		case 1:
			if len(b) < 16 {
				return nil, unreadable("truncated box header")
			}
			size, header = binary.BigEndian.Uint64(b[8:]), 16
		}
		if size < header || size > uint64(len(b)) {
			return nil, unreadable("box %q of %d bytes, %d left", typ, size, len(b))
		}
		boxes = append(boxes, box{typ: typ, payload: b[header:size], whole: b[:size]})
		b = b[size:]
	}
	return boxes, nil
}

func find(boxes []box, typ string) (box, bool) {
	for _, b := range boxes {
		if b.typ == typ {
			return b, true
		}
	}
	return box{}, false
}

// Init is the initialization segment of the Movie: its tracks, as they are
// described, without samples, ready for fragments. Two Movies whose tracks
// are described alike have the same one.
func (m *Movie) Init() []byte {
	var tracks []initTrack
	for _, t := range m.Tracks {
		tracks = append(tracks, initTrack{id: t.ID, tkhd: t.tkhd, from: t, stsd: normalizeStsd(t.stsd)})
	}
	return writeInit(m.timescale, tracks)
}

// initTrack is a track of an initialization segment: the boxes of from, but
// its tkhd and stsd.
type initTrack struct {
	id   uint32
	tkhd []byte
	from Track
	stsd []byte
}

func writeInit(timescale uint32, tracks []initTrack) []byte {
	var w writer
	w.box("ftyp", func() {
		w.str("iso6")
		w.u32(0)
		w.str("iso6iso5mp41")
	})
	w.box("moov", func() {
		w.box("mvhd", func() {
			w.u32(0) // version 0, no flags
			w.u32(0) // creation time
			w.u32(0) // modification time
			w.u32(timescale)
			w.u32(0)          // duration: in the fragments
			w.u32(0x00010000) // rate 1.0
			w.u16(0x0100)     // volume 1.0
			w.zeros(10)
			w.matrix()
			w.zeros(24)
			var next uint32
			for _, t := range tracks {
				next = max(next, t.id)
			}
			w.u32(next + 1)
		})
		for _, it := range tracks {
			t := it.from
			w.box("trak", func() {
				w.raw(normalizeHeader(it.tkhd, 28, 36)) // tkhd: version and flags at 8, duration at 28 or 36
				w.box("mdia", func() {
					w.raw(normalizeHeader(t.mdhd, 24, 32))
					w.raw(t.hdlr)
					w.box("minf", func() {
						w.raw(t.header)
						if t.dinf != nil {
							w.raw(t.dinf)
						} else {
							w.box("dinf", func() {
								w.box("dref", func() {
									w.u32(0)
									w.u32(1)
									w.box("url ", func() { w.u32(1) }) // the media is in this file
								})
							})
						}
						w.box("stbl", func() {
							w.raw(it.stsd)
							for _, empty := range []string{"stts", "stsc", "stco"} {
								w.box(empty, func() { w.u32(0); w.u32(0) })
							}
							w.box("stsz", func() { w.u32(0); w.u32(0); w.u32(0) })
						})
					})
				})
			})
		}
		w.box("mvex", func() {
			for _, t := range tracks {
				w.box("trex", func() {
					w.u32(0)
					w.u32(t.id)
					w.u32(1) // sample description 1
					w.u32(0)
					w.u32(0)
					w.u32(0)
				})
			}
		})
	})
	return w.b
}

// normalizeHeader copies a whole tkhd or mdhd box with its creation and
// modification times and its duration set to 0: the fragments carry the
// durations, and the times differ from one Segment to the next while the
// track stays the same. The duration is a 32-bit field at offset v0 in
// version 0, a 64-bit one at v1 in version 1; the times come first.
func normalizeHeader(whole []byte, v0, v1 int) []byte {
	b := append([]byte(nil), whole...)
	if len(b) > 8 && b[8] == 1 {
		if len(b) >= v1+8 {
			clear(b[12:28])
			clear(b[v1 : v1+8])
		}
	} else if len(b) >= v0+4 {
		clear(b[12:20])
		clear(b[v0 : v0+4])
	}
	return b
}

// normalizeStsd copies a whole stsd box with the bit rates of its sample
// entries set to 0: an encoder measures them on each Segment, while the
// track stays the same. What it cannot read, it leaves as it is.
func normalizeStsd(whole []byte) []byte {
	b := append([]byte(nil), whole...)
	if len(b) < 16 {
		return b
	}
	entries, err := readBoxes(b[16:])
	if err != nil {
		return b
	}
	for _, e := range entries {
		var fixed int // the fields of the sample entry before its boxes
		switch e.typ {
		case "avc1", "avc3", "hvc1", "hev1", "mp4v":
			fixed = 78
		case "mp4a":
			fixed = 28
		default:
			continue
		}
		if len(e.payload) < fixed {
			continue
		}
		children, err := readBoxes(e.payload[fixed:])
		if err != nil {
			continue
		}
		for _, c := range children {
			switch c.typ {
			case "btrt":
				clear(c.payload) // buffer size, maximum and average bit rates
			case "esds":
				clearDecoderBitRates(c.payload)
			}
		}
	}
	return b
}

// clearDecoderBitRates sets to 0 the bit rates of the DecoderConfigDescriptor
// in an esds payload (ISO/IEC 14496-1).
func clearDecoderBitRates(p []byte) {
	if len(p) < 4 {
		return
	}
	p = p[4:] // version and flags
	descriptor := func(p []byte) (tag byte, body []byte, ok bool) {
		if len(p) < 2 {
			return 0, nil, false
		}
		tag, n, i := p[0], 0, 1
		for ; i < 5 && i < len(p); i++ {
			n = n<<7 | int(p[i]&0x7f)
			if p[i]&0x80 == 0 {
				i++
				break
			}
		}
		if i+n > len(p) {
			return 0, nil, false
		}
		return tag, p[i : i+n], true
	}
	tag, es, ok := descriptor(p)
	if !ok || tag != 0x03 || len(es) < 3 {
		return
	}
	flags, at := es[2], 3
	if flags&0x80 != 0 {
		at += 2 // dependsOn_ES_ID
	}
	if flags&0x40 != 0 && at < len(es) {
		at += 1 + int(es[at]) // URL
	}
	if flags&0x20 != 0 {
		at += 2 // OCR_ES_Id
	}
	if at > len(es) {
		return
	}
	tag, config, ok := descriptor(es[at:])
	if !ok || tag != 0x04 || len(config) < 13 {
		return
	}
	clear(config[5:13]) // after objectType, streamType and bufferSizeDB: maxBitrate, avgBitrate
}

const (
	syncFlags    = 0x02000000 // depends on no other sample
	nonSyncFlags = 0x01010000 // depends on others, not a sync sample
)

// Fragment is the Movie as one fragment, a moof and its mdat, numbered
// sequence (from 1), each track's first sample decoded at baseTimes[i], in
// that track's time scale. The edit lists become those base times: the
// caller adds each track's Delay.
func (m *Movie) Fragment(sequence uint32, baseTimes []uint64) []byte {
	refs := make([]trackRef, len(m.Tracks))
	for i, t := range m.Tracks {
		refs[i] = trackRef{id: t.ID}
	}
	return m.fragment(sequence, baseTimes, refs)
}

// trackRef is where a track of a Movie goes in an initialization segment:
// the track id there, and the sample description its samples have, 0 to
// leave it to the track's default.
type trackRef struct {
	id          uint32
	description uint32
}

func (m *Movie) fragment(sequence uint32, baseTimes []uint64, refs []trackRef) []byte {
	var w writer
	var dataOffsets []int // where each trun's data offset is, to fill in once the moof's size is known
	var tracks []Track
	for _, t := range m.Tracks {
		if len(t.samples) > 0 {
			tracks = append(tracks, t)
		}
	}
	w.box("moof", func() {
		w.box("mfhd", func() {
			w.u32(0)
			w.u32(sequence)
		})
		for i, t := range m.Tracks {
			if len(t.samples) == 0 {
				continue
			}
			w.box("traf", func() {
				w.box("tfhd", func() {
					if d := refs[i].description; d != 0 {
						w.u32(0x020000 | 0x000002) // default-base-is-moof, sample-description-index-present
						w.u32(refs[i].id)
						w.u32(d)
					} else {
						w.u32(0x020000) // default-base-is-moof
						w.u32(refs[i].id)
					}
				})
				w.box("tfdt", func() {
					w.u32(1 << 24) // version 1: 64-bit
					w.u64(baseTimes[i])
				})
				w.box("trun", func() {
					flags := uint32(0x000001 | 0x000100 | 0x000200 | 0x000400) // data offset, durations, sizes, flags
					if t.hasCTO {
						flags |= 0x000800
					}
					w.u32(1<<24 | flags) // version 1: signed composition offsets
					w.u32(uint32(len(t.samples)))
					dataOffsets = append(dataOffsets, len(w.b))
					w.u32(0)
					for _, s := range t.samples {
						w.u32(s.duration)
						w.u32(s.size)
						if s.sync {
							w.u32(syncFlags)
						} else {
							w.u32(nonSyncFlags)
						}
						if t.hasCTO {
							w.u32(uint32(int32(int64(s.cto) - t.mediaTime)))
						}
					}
				})
			})
		}
	})
	data := len(w.b) + 8 // past the mdat's header
	w.box("mdat", func() {
		for i, t := range tracks {
			binary.BigEndian.PutUint32(w.b[dataOffsets[i]:], uint32(data))
			for _, s := range t.samples {
				w.raw(m.file[s.offset : s.offset+s.size])
				data += int(s.size)
			}
		}
	})
	return w.b
}

type writer struct{ b []byte }

func (w *writer) box(typ string, content func()) {
	start := len(w.b)
	w.u32(0)
	w.str(typ)
	content()
	binary.BigEndian.PutUint32(w.b[start:], uint32(len(w.b)-start))
}

func (w *writer) u16(v uint16) { w.b = binary.BigEndian.AppendUint16(w.b, v) }
func (w *writer) u32(v uint32) { w.b = binary.BigEndian.AppendUint32(w.b, v) }
func (w *writer) u64(v uint64) { w.b = binary.BigEndian.AppendUint64(w.b, v) }
func (w *writer) str(s string) { w.b = append(w.b, s...) }
func (w *writer) raw(b []byte) { w.b = append(w.b, b...) }
func (w *writer) zeros(n int)  { w.b = append(w.b, make([]byte, n)...) }
func (w *writer) matrix() {
	w.u32(0x00010000)
	w.zeros(12)
	w.u32(0x00010000)
	w.zeros(12)
	w.u32(0x40000000)
}
