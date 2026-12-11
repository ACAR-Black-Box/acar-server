package web

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"unicode"

	"github.com/acar-black-box/acar-server/internal/audit"
	"github.com/acar-black-box/acar-server/internal/auth"
	"github.com/acar-black-box/acar-server/internal/recordings"
	"github.com/acar-black-box/acar-server/internal/segments"
)

// download sends a Recording as one MP4 file, made as it goes: its first
// bytes leave before the server has read the last Segment. The audit log
// tells when it starts, and again if it does not reach its end.
func (s *server) download(w http.ResponseWriter, r *http.Request, acc auth.Account, _ string) {
	// A Recording in the Trash is not there for a Reader: nothing is read.
	rec, _, ok := s.recordingFor(w, r, acc, nil)
	if !ok {
		return
	}
	id := rec.ID
	d, err := s.recordings.Download(r.Context(), id)
	switch {
	case errors.Is(err, recordings.ErrNoRecording), errors.Is(err, recordings.ErrNoSegment):
		s.render(w, r, http.StatusNotFound, "notfound", pageData{Account: &acc})
		return
	case err != nil:
		s.internalError(w, r, err)
		return
	}
	started, err := s.record(r.Context(), acc, audit.DownloadStarted, d.Recording, nil)
	if err != nil {
		s.internalError(w, r, err)
		return
	}
	ascii, utf := downloadName(d.Recording)
	h := w.Header()
	h.Set("Content-Type", "video/mp4")
	if d.Recording.Mode == segments.Audio {
		h.Set("Content-Type", "audio/mp4")
	}
	h.Set("Content-Disposition", `attachment; filename="`+ascii+`"; filename*=UTF-8''`+utf)
	w.WriteHeader(http.StatusOK)

	flusher, _ := w.(http.Flusher)
	_, err = w.Write(d.Init)
	for err == nil {
		var frag []byte
		if frag, err = d.Next(r.Context()); err == nil {
			_, err = w.Write(frag)
			if flusher != nil {
				flusher.Flush()
			}
		}
	}
	if errors.Is(err, io.EOF) {
		return
	}
	// Cut short: the client went away, or a Segment could not be read.
	s.logger.Warn("download interrupted", "recording", id.String(), "username", acc.Username, "err", err)
	if _, err := s.record(context.WithoutCancel(r.Context()), acc, audit.DownloadInterrupted, d.Recording,
		map[string]string{"started": strconv.FormatInt(started, 10)}); err != nil {
		s.logger.Error("recording an interrupted download in the audit log", "err", err)
	}
}

// record writes an entry of the audit log about a Recording, by acc, and
// returns its id.
func (s *server) record(ctx context.Context, acc auth.Account, action audit.Action, rec recordings.Recording, details map[string]string) (int64, error) {
	return s.audit.Record(ctx, audit.Entry{At: s.now(), Actor: actor(acc), Action: action,
		Target: rec.Target(), Details: details})
}

// downloadName names the file of a Recording by its start, in the server's
// time zone, and its Device: "ACAR 2026-12-11 14-32-05 Téléphone de Léa.mp4".
// It returns it in safe ASCII, and in UTF-8 encoded for filename* (RFC 6266).
func downloadName(rec recordings.Recording) (ascii, utf string) {
	ext := ".mp4"
	if rec.Mode == segments.Audio {
		ext = ".m4a"
	}
	device := strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || r == '/' || r == '\\' {
			return '_'
		}
		return r
	}, rec.DeviceName)
	name := "ACAR " + rec.StartedAt.Local().Format("2006-01-02 15-04-05") + " " + device + ext
	var a, u strings.Builder
	for _, r := range name {
		switch {
		case r == '"':
			a.WriteByte('_')
		case r < 0x80:
			a.WriteRune(r)
		default:
			if base, ok := unaccented[r]; ok {
				a.WriteString(base)
			} else {
				a.WriteByte('_')
			}
		}
	}
	for _, b := range []byte(name) {
		if 'a' <= b && b <= 'z' || 'A' <= b && b <= 'Z' || '0' <= b && b <= '9' || strings.IndexByte("!#$&+-.^_`|~", b) >= 0 {
			u.WriteByte(b)
		} else {
			fmt.Fprintf(&u, "%%%02X", b)
		}
	}
	return a.String(), u.String()
}

// unaccented writes the accented letters of French, and a few others, without
// their accents.
var unaccented = map[rune]string{
	'à': "a", 'â': "a", 'ä': "a", 'á': "a", 'ã': "a", 'å': "a", 'À': "A", 'Â': "A", 'Ä': "A", 'Á': "A", 'Ã': "A", 'Å': "A",
	'é': "e", 'è': "e", 'ê': "e", 'ë': "e", 'É': "E", 'È': "E", 'Ê': "E", 'Ë': "E",
	'î': "i", 'ï': "i", 'í': "i", 'ì': "i", 'Î': "I", 'Ï': "I", 'Í': "I", 'Ì': "I",
	'ô': "o", 'ö': "o", 'ó': "o", 'ò': "o", 'õ': "o", 'ø': "o", 'Ô': "O", 'Ö': "O", 'Ó': "O", 'Ò': "O", 'Õ': "O", 'Ø': "O",
	'ù': "u", 'û': "u", 'ü': "u", 'ú': "u", 'Ù': "U", 'Û': "U", 'Ü': "U", 'Ú': "U",
	'ç': "c", 'Ç': "C", 'ñ': "n", 'Ñ': "N", 'ÿ': "y", 'Ÿ': "Y", 'ý': "y", 'Ý': "Y",
	'œ': "oe", 'Œ': "OE", 'æ': "ae", 'Æ': "AE", 'ß': "ss", '’': "'",
}
