// Package api serves the JSON API the phones use, under /api/v1/. It never
// reads the web interface's Session cookie, and the web interface never
// accepts a Device's Upload token. Every error is a JSON object with a stable
// code: {"error": "pairing_invalid"}.
package api

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"

	"github.com/acar-black-box/acar-server/internal/devices"
)

const maxBodyBytes = 16 << 10

type server struct {
	devices *devices.Service
	logger  *slog.Logger
}

// Handler serves the API for Devices.
func Handler(devs *devices.Service, logger *slog.Logger) http.Handler {
	s := &server{devices: devs, logger: logger}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/v1/pairing", s.pair)
	mux.HandleFunc("/api/", func(w http.ResponseWriter, r *http.Request) {
		writeError(w, http.StatusNotFound, "not_found")
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		if r.Body != nil {
			r.Body = http.MaxBytesReader(w, r.Body, maxBodyBytes)
		}
		mux.ServeHTTP(w, r)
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
