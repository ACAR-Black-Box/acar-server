// Package api serves the JSON API the phones use, under /api/v1/. It never
// reads the web interface's Session cookie, and the web interface never
// accepts a Device's Upload token. Every error is a JSON object with a stable
// code: {"error": "pairing_invalid"}.
package api

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"

	"github.com/acar-black-box/acar-server/internal/devices"
	"github.com/acar-black-box/acar-server/internal/recordings"
	"github.com/acar-black-box/acar-server/internal/segments"
)

const (
	maxBodyBytes    = 16 << 10 // every request but a Segment's
	maxSegmentBytes = 16 << 20
)

type server struct {
	devices    *devices.Service
	recordings *recordings.Service
	logger     *slog.Logger
}

// Handler serves the API for Devices.
func Handler(devs *devices.Service, recs *recordings.Service, logger *slog.Logger) http.Handler {
	s := &server{devices: devs, recordings: recs, logger: logger}
	mux := http.NewServeMux()
	mux.Handle("POST /api/v1/pairing", limitBody(maxBodyBytes, http.HandlerFunc(s.pair)))
	mux.Handle("POST /api/v1/segments", s.withDevice(s.receiveSegment)) // limited once the Device is known
	mux.Handle("PUT /api/v1/recordings/{uuid}/end", limitBody(maxBodyBytes, s.withDevice(s.receiveEnd)))
	mux.HandleFunc("/api/", func(w http.ResponseWriter, r *http.Request) {
		writeError(w, http.StatusNotFound, "not_found")
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		mux.ServeHTTP(w, r)
	})
}

// limitBody refuses to read more than n bytes of a request's body.
func limitBody(n int64, h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Body = http.MaxBytesReader(w, r.Body, n)
		h.ServeHTTP(w, r)
	})
}

type pairingRequest struct {
	PairingToken string `json:"pairing_token"`
	UploadToken  string `json:"upload_token"`
	Model        string `json:"model"`
	AppVersion   string `json:"app_version"`
}

type pairingResponse struct {
	Name string `json:"name"` // the Device's name, given by the Admin
}

// pair answers 201 when the phone becomes a Device, 200 when it repeats a
// request that already succeeded.
func (s *server) pair(w http.ResponseWriter, r *http.Request) {
	var req pairingRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request")
		return
	}
	d, created, err := s.devices.Pair(r.Context(), req.PairingToken, req.UploadToken, req.Model, req.AppVersion)
	switch {
	case errors.Is(err, devices.ErrRequestInvalid):
		writeError(w, http.StatusBadRequest, "invalid_request")
	case errors.Is(err, devices.ErrPairingInvalid):
		writeError(w, http.StatusBadRequest, "pairing_invalid")
	case err != nil:
		s.internalError(w, r, err)
	case created:
		writeJSON(w, http.StatusCreated, pairingResponse{Name: d.Name})
	default:
		writeJSON(w, http.StatusOK, pairingResponse{Name: d.Name})
	}
}

// withDevice lets h run only for a Device that may upload, found by the
// Upload token in "Authorization: Bearer". An unknown token and a revoked
// Device get distinct errors, so the app can tell its user it was unpaired.
func (s *server) withDevice(h func(http.ResponseWriter, *http.Request, devices.Device)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		scheme, token, _ := strings.Cut(r.Header.Get("Authorization"), " ")
		if !strings.EqualFold(scheme, "Bearer") {
			token = ""
		}
		d, err := s.devices.Authenticate(r.Context(), token)
		switch {
		case errors.Is(err, devices.ErrUnknownDevice):
			w.Header().Set("WWW-Authenticate", `Bearer error="invalid_token"`)
			writeError(w, http.StatusUnauthorized, "unauthorized")
		case errors.Is(err, devices.ErrDeviceRevoked):
			w.Header().Set("WWW-Authenticate", `Bearer error="invalid_token"`)
			writeError(w, http.StatusUnauthorized, "device_revoked")
		case err != nil:
			s.internalError(w, r, err)
		default:
			h(w, r, d)
		}
	}
}

func (s *server) internalError(w http.ResponseWriter, r *http.Request, err error) {
	s.logger.Error("api request failed", "method", r.Method, "path", r.URL.Path, "err", err)
	writeError(w, http.StatusInternalServerError, "internal_error")
}

func writeError(w http.ResponseWriter, status int, code string) {
	writeJSON(w, status, struct {
		Error string `json:"error"`
	}{code})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

type receiptResponse struct {
	SHA256 string `json:"sha256"` // of the whole Segment file, in lower-case hexadecimal
}

// refuseTooLarge answers segment_too_large once it has read what is left of
// a body up to another maxSegmentBytes: the phone that sent a Segment too
// large gets the answer, where a connection closed on what it is still
// sending would reach it as a network error, and it would send it again.
// Past that, the connection closes on the rest.
func refuseTooLarge(w http.ResponseWriter, body io.Reader) {
	_, _ = io.CopyN(io.Discard, body, maxSegmentBytes)
	writeError(w, http.StatusRequestEntityTooLarge, "segment_too_large")
}

// receiveSegment keeps the Segment file in the body and answers its Receipt:
// 201 the first time, 200 when the same Segment is already kept. Only the
// Receipt allows the phone to delete the Segment. The checks come in the
// order the API promises, each with a code that tells the phone what to do:
// send again, keep the Segment, or try later.
func (s *server) receiveSegment(w http.ResponseWriter, r *http.Request, d devices.Device) {
	body := r.Body
	if r.ContentLength > maxSegmentBytes {
		refuseTooLarge(w, body)
		return
	}
	file, err := io.ReadAll(http.MaxBytesReader(w, body, maxSegmentBytes))
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		refuseTooLarge(w, body)
		return
	} else if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request")
		return
	}
	digest, ok := sha256Digest(r.Header.Get("Content-Digest"))
	if !ok {
		writeError(w, http.StatusBadRequest, "invalid_request")
		return
	}
	if digest != sha256.Sum256(file) {
		writeError(w, http.StatusBadRequest, "digest_mismatch")
		return
	}
	receipt, created, err := s.recordings.Receive(r.Context(), d.ID, file)
	if err != nil {
		s.refuse(w, r, "segment refused", d, err)
		return
	}
	writeJSON(w, createdOrOK(created), receiptResponse{SHA256: hex.EncodeToString(receipt.SHA256[:])})
}

type endBody struct {
	Status   *string `json:"status"`
	Segments *int64  `json:"segments"`
}

type endResponse struct {
	Status   recordings.EndStatus `json:"status"`
	Segments int64                `json:"segments"`
}

// receiveEnd keeps the end of a Recording and answers it: 201 the first
// time, 200 when the same end is already kept.
func (s *server) receiveEnd(w http.ResponseWriter, r *http.Request, d devices.Device) {
	id, err := segments.ParseRecordingID(r.PathValue("uuid"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request")
		return
	}
	// A malformed body is an invalid end, which the recordings package
	// refuses after it has checked the Recording was not purged.
	var body endBody
	var end recordings.End
	if err := json.NewDecoder(r.Body).Decode(&body); err == nil && body.Status != nil && body.Segments != nil {
		end = recordings.End{Status: recordings.EndStatus(*body.Status), Segments: *body.Segments}
	}
	end, created, err := s.recordings.ReceiveEnd(r.Context(), d.ID, id, end)
	if err != nil {
		s.refuse(w, r, "end refused", d, err)
		return
	}
	writeJSON(w, createdOrOK(created), endResponse{Status: end.Status, Segments: end.Segments})
}

// createdOrOK is 201 for what the server just kept, 200 for what it already had.
func createdOrOK(created bool) int {
	if created {
		return http.StatusCreated
	}
	return http.StatusOK
}

// refusals gives the answer to each reason the recordings package has to
// refuse a Segment or an end. Those that say the phone has a problem are
// logged as warnings, with the Device's name.
var refusals = []struct {
	err    error
	status int
	code   string
	warn   bool
}{
	{segments.ErrNotSegment, http.StatusBadRequest, "segment_invalid", true},
	{segments.ErrUnsupportedFormat, http.StatusBadRequest, "unsupported_format", true},
	{segments.ErrUndecryptable, http.StatusUnprocessableEntity, "segment_undecryptable", true},
	{recordings.ErrRecordingConflict, http.StatusConflict, "recording_conflict", true},
	{recordings.ErrSegmentConflict, http.StatusConflict, "segment_conflict", true},
	{recordings.ErrBeyondEnd, http.StatusConflict, "segment_beyond_end", true},
	{recordings.ErrEndConflict, http.StatusConflict, "end_conflict", true},
	{recordings.ErrEndInvalid, http.StatusBadRequest, "invalid_request", false},
	{recordings.ErrStorageFull, http.StatusInsufficientStorage, "storage_full", false}, // logged once by recordings
	{recordings.ErrRecordingPurged, http.StatusGone, "recording_deleted", true},
}

func (s *server) refuse(w http.ResponseWriter, r *http.Request, msg string, d devices.Device, err error) {
	for _, refusal := range refusals {
		if errors.Is(err, refusal.err) {
			if refusal.warn {
				s.logger.Warn(msg, "device", d.Name, "error", refusal.code)
			}
			writeError(w, refusal.status, refusal.code)
			return
		}
	}
	s.internalError(w, r, err)
}

// sha256Digest reads the SHA-256 in a Content-Digest header (RFC 9530), such
// as "sha-256=:<base64>:", among the other algorithms it may list.
func sha256Digest(header string) (sum [32]byte, ok bool) {
	for member := range strings.SplitSeq(header, ",") {
		key, value, found := strings.Cut(strings.TrimSpace(member), "=")
		if !found || key != "sha-256" {
			continue
		}
		value, _, _ = strings.Cut(value, ";") // parameters
		if len(value) < 2 || value[0] != ':' || value[len(value)-1] != ':' {
			return sum, false
		}
		b, err := base64.StdEncoding.DecodeString(value[1 : len(value)-1])
		if err != nil || len(b) != len(sum) {
			return sum, false
		}
		copy(sum[:], b)
		return sum, true
	}
	return sum, false
}
