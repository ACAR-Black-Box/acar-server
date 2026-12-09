// Command acar-server is the self-hosted ACAR server.
package main

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/acar-black-box/acar-server/internal/database"
)

// shutdownTimeout bounds how long in-flight requests may run after a stop
// signal. It stays under Docker's default 10s stop grace period, so the
// database is closed before Docker would kill the process.
const shutdownTimeout = 8 * time.Second

// Set at build time with -ldflags "-X main.version=... -X main.commit=...".
var (
	version = "dev"
	commit  = "unknown"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Args[1:], os.Getenv, os.Stdout); err != nil {
		slog.New(slog.NewTextHandler(os.Stdout, nil)).Error("exiting", "err", err)
		os.Exit(1)
	}
}

// run is the whole program. Without arguments it serves until ctx is
// cancelled; with "healthcheck" it checks the local server's health once.
func run(ctx context.Context, args []string, getenv func(string) string, stdout io.Writer) error {
	cfg, err := loadConfig(getenv)
	if err != nil {
		return err
	}
	switch {
	case len(args) == 0:
		return serve(ctx, cfg, slog.New(slog.NewTextHandler(stdout, nil)))
	case len(args) == 1 && args[0] == "healthcheck":
		return healthcheck(ctx, cfg, stdout)
	default:
		return fmt.Errorf("unknown arguments %q: run without arguments to serve, or with \"healthcheck\"", args)
	}
}

// serve runs the HTTP server until ctx is cancelled, then shuts it down
// gracefully and closes the database.
func serve(ctx context.Context, cfg config, logger *slog.Logger) error {
	logger.Info("starting", "version", version, "commit", commit, "listen", cfg.listen, "data_dir", cfg.dataDir)

	if err := prepareDataDir(cfg.dataDir); err != nil {
		return err
	}
	// Claim the port before touching the database, so a bad address or a port
	// already in use fails before anything is written.
	ln, err := net.Listen("tcp", cfg.listen)
	if err != nil {
		return fmt.Errorf("listening on ACAR_LISTEN %q: %w", cfg.listen, err)
	}
	defer ln.Close()

	dbPath := filepath.Join(cfg.dataDir, "acar.db")
	db, migrated, err := database.Open(ctx, dbPath)
	if err != nil {
		return err
	}
	defer db.Close()
	logger.Info("database ready", "path", dbPath,
		"migrations_applied", migrated.Applied, "schema_version", migrated.SchemaVersion)

	mux := http.NewServeMux()
	mux.Handle("GET /healthz", healthz(db, logger))

	srv := &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
		ErrorLog:          slog.NewLogLogger(logger.Handler(), slog.LevelError),
	}
	serveErr := make(chan error, 1)
	go func() { serveErr <- srv.Serve(ln) }()
	logger.Info("listening", "addr", ln.Addr().String())

	select {
	case err := <-serveErr:
		return err
	case <-ctx.Done():
	}
	logger.Info("shutting down")
	shutdownCtx, cancel := context.WithTimeout(context.Background(), shutdownTimeout)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		return fmt.Errorf("shutting down: %w", err)
	}
	logger.Info("stopped")
	return nil
}
