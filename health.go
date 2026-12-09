package main

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"time"

	"github.com/acar-black-box/acar-server/internal/database"
)

// healthTimeout bounds how long /healthz waits for the database before calling it unreachable.
const healthTimeout = 2 * time.Second

type healthResponse struct {
	Status  string `json:"status"`
	Version string `json:"version"`
	Commit  string `json:"commit"`
}

// healthz answers GET /healthz: public, unauthenticated, 200 when the
// server and its database respond, 503 otherwise.
func healthz(db *database.DB, logger *slog.Logger) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), healthTimeout)
		defer cancel()

		resp := healthResponse{Status: "ok", Version: version, Commit: commit}
		code := http.StatusOK
		if err := db.Check(ctx); err != nil {
			logger.Error("health check: database unreachable", "err", err)
			resp.Status = "unavailable"
			code = http.StatusServiceUnavailable
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		json.NewEncoder(w).Encode(resp)
	})
}
