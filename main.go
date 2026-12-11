// Command acar-server is the self-hosted ACAR server.
package main

import (
	"context"
	"errors"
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
	_ "time/tzdata" // so that TZ works in a container without time zone files

	"github.com/acar-black-box/acar-server/internal/api"
	"github.com/acar-black-box/acar-server/internal/audit"
	"github.com/acar-black-box/acar-server/internal/auth"
	"github.com/acar-black-box/acar-server/internal/database"
	"github.com/acar-black-box/acar-server/internal/devices"
	"github.com/acar-black-box/acar-server/internal/recordings"
	"github.com/acar-black-box/acar-server/internal/web"
)

// shutdownTimeout bounds how long in-flight requests may run after a stop
// signal. It stays under Docker's default 10s stop grace period, so the
// database is closed before Docker would kill the process.
const shutdownTimeout = 8 * time.Second

// purgeEvery is how often the server deletes expired Sessions and Pairings,
// and purges the Recordings that have waited long enough in the Trash.
const purgeEvery = time.Hour

// Set at build time with -ldflags "-X main.version=... -X main.commit=...".
var (
	version = "dev"
	commit  = "unknown"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, os.Args[1:], os.Getenv, os.Stdout, time.Now); err != nil {
		slog.New(slog.NewTextHandler(os.Stdout, nil)).Error("exiting", "err", err)
		os.Exit(1)
	}
}

// run is the whole program. Without arguments it serves until ctx is
// cancelled; with "healthcheck" it checks the local server's health once;
// with "reset-password <username>" it gives that account a temporary
// password. now is its clock: every decision that depends on the time asks it.
func run(ctx context.Context, args []string, getenv func(string) string, stdout io.Writer, now func() time.Time) error {
	cfg, err := loadConfig(getenv)
	if err != nil {
		return err
	}
	logger := slog.New(slog.NewTextHandler(stdout, nil))
	switch {
	case len(args) == 0:
		return serve(ctx, cfg, logger, now)
	case len(args) == 1 && args[0] == "healthcheck":
		return healthcheck(ctx, cfg, stdout)
	case len(args) == 2 && args[0] == "reset-password":
		return resetPassword(ctx, cfg, args[1], logger, now, stdout)
	case len(args) >= 1 && args[0] == "reset-password":
		return errors.New("usage: reset-password <username>")
	default:
		return fmt.Errorf("unknown arguments %q: run without arguments to serve, with \"healthcheck\", or with \"reset-password <username>\"", args)
	}
}

// serve runs the HTTP server until ctx is cancelled, then shuts it down
// gracefully and closes the database.
func serve(ctx context.Context, cfg config, logger *slog.Logger, now func() time.Time) error {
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

	db, err := openDatabase(ctx, cfg, logger)
	if err != nil {
		return err
	}
	defer db.Close()

	accounts := auth.New(db, now, logger)
	if err := accounts.OpenSetup(ctx); err != nil {
		return fmt.Errorf("checking for accounts: %w", err)
	}
	devs, err := devices.Open(ctx, db, now, logger)
	if err != nil {
		return err
	}
	recs, err := recordings.Open(ctx, db, cfg.dataDir, devs.PrivateKey(), now, freeSpace, logger)
	if err != nil {
		return err
	}
	purgeDone := make(chan struct{})
	go func() {
		defer close(purgeDone)
		purge(ctx, accounts, devs, recs, logger)
	}()
	defer func() { <-purgeDone }() // before the database closes

	mux := http.NewServeMux()
	mux.Handle("GET /healthz", healthz(db, logger))
	mux.Handle("/api/", api.Handler(devs, recs, logger))
	mux.Handle("/", web.Handler(audit.New(db), accounts, devs, recs, now, logger))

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

func openDatabase(ctx context.Context, cfg config, logger *slog.Logger) (*database.DB, error) {
	dbPath := filepath.Join(cfg.dataDir, "acar.db")
	db, migrated, err := database.Open(ctx, dbPath)
	if err != nil {
		return nil, err
	}
	logger.Info("database ready", "path", dbPath,
		"migrations_applied", migrated.Applied, "schema_version", migrated.SchemaVersion)
	return db, nil
}

// purge deletes expired Sessions and Pairings and purges the Recordings due,
// now, then every purgeEvery, until ctx is cancelled.
func purge(ctx context.Context, accounts *auth.Service, devs *devices.Service, recs *recordings.Service, logger *slog.Logger) {
	ticker := time.NewTicker(purgeEvery)
	defer ticker.Stop()
	for {
		if err := accounts.PurgeSessions(ctx); err != nil && ctx.Err() == nil {
			logger.Error("purging expired sessions", "err", err)
		}
		if err := devs.PurgePairings(ctx); err != nil && ctx.Err() == nil {
			logger.Error("purging expired pairings", "err", err)
		}
		if err := recs.Purge(ctx); err != nil && ctx.Err() == nil {
			logger.Error("purging recordings from the trash", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// resetPassword gives the account named username a temporary password, to
// change at its next login, and prints it. It works while the server runs.
func resetPassword(ctx context.Context, cfg config, username string, logger *slog.Logger, now func() time.Time, stdout io.Writer) error {
	if err := prepareDataDir(cfg.dataDir); err != nil {
		return err
	}
	db, err := openDatabase(ctx, cfg, logger)
	if err != nil {
		return err
	}
	defer db.Close()

	password, name, err := auth.New(db, now, logger).ResetPassword(ctx, username)
	if errors.Is(err, auth.ErrNoAccount) {
		return fmt.Errorf("no account named %q: nothing was reset", username)
	} else if err != nil {
		return err
	}
	fmt.Fprintf(stdout, "Mot de passe temporaire de %s : %s\nIl devra être changé à la prochaine connexion.\n", name, password)
	return nil
}
