// Package database opens the server's SQLite database and keeps its schema up to date.
package database

import (
	"context"
	"database/sql"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	_ "modernc.org/sqlite" // registers the "sqlite" driver (pure Go, no CGO)
)

//go:embed migrations/*.sql
var migrationFiles embed.FS

// DB is the server's database.
type DB struct {
	*sql.DB
}

// MigrationResult reports what Open did to the schema.
type MigrationResult struct {
	Applied       int // migrations applied by this Open
	SchemaVersion int // version of the newest migration now in the database
}

// Open opens the SQLite database at path, creating it if needed, and applies
// every embedded migration it does not have yet, in order, each in its own transaction.
func Open(ctx context.Context, path string) (*DB, MigrationResult, error) {
	dsn := "file:" + (&url.URL{Path: path}).EscapedPath() +
		"?_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)"
	sqlDB, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, MigrationResult{}, err
	}
	db := &DB{sqlDB}
	if err := db.PingContext(ctx); err != nil {
		db.Close()
		return nil, MigrationResult{}, fmt.Errorf("opening %s: %w", path, err)
	}
	result, err := db.migrate(ctx)
	if err != nil {
		db.Close()
		return nil, MigrationResult{}, fmt.Errorf("migrating %s: %w", path, err)
	}
	return db, result, nil
}

// Check reports an error if the database cannot be read.
func (db *DB) Check(ctx context.Context) error {
	_, err := db.latestMigration(ctx)
	return err
}

type migration struct {
	version int
	name    string
	sql     string
}

func (db *DB) migrate(ctx context.Context) (MigrationResult, error) {
	all, err := loadMigrations()
	if err != nil {
		return MigrationResult{}, err
	}
	current, err := db.schemaVersion(ctx)
	if err != nil {
		return MigrationResult{}, err
	}
	if current > len(all) {
		return MigrationResult{}, fmt.Errorf("database schema version %d is newer than this server knows (%d): was it run by a newer version?", current, len(all))
	}

	applied := 0
	for _, m := range all[current:] {
		if err := db.apply(ctx, m); err != nil {
			return MigrationResult{}, fmt.Errorf("applying migration %s: %w", m.name, err)
		}
		applied++
	}
	return MigrationResult{Applied: applied, SchemaVersion: len(all)}, nil
}

func (db *DB) schemaVersion(ctx context.Context) (int, error) {
	var tables int
	err := db.QueryRowContext(ctx,
		"SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = 'schema_migrations'").Scan(&tables)
	if err != nil || tables == 0 {
		return 0, err
	}
	return db.latestMigration(ctx)
}

// latestMigration reads the version of the newest applied migration.
func (db *DB) latestMigration(ctx context.Context) (int, error) {
	var v int
	err := db.QueryRowContext(ctx, "SELECT COALESCE(MAX(version), 0) FROM schema_migrations").Scan(&v)
	return v, err
}

// apply runs a migration in a transaction of its own, foreign keys off, as
// SQLite asks to rebuild a table others refer to; they must all hold again
// before it commits.
func (db *DB) apply(ctx context.Context, m migration) error {
	conn, err := db.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, "PRAGMA foreign_keys = OFF"); err != nil {
		return err
	}
	defer conn.ExecContext(context.Background(), "PRAGMA foreign_keys = ON")
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, m.sql); err != nil {
		return err
	}
	rows, err := tx.QueryContext(ctx, "PRAGMA foreign_key_check")
	if err != nil {
		return err
	}
	broken := rows.Next()
	rows.Close()
	if broken {
		return errors.New("foreign keys no longer hold")
	}
	if _, err := tx.ExecContext(ctx,
		"INSERT INTO schema_migrations (version, name, applied_at) VALUES (?, ?, ?)",
		m.version, m.name, time.Now().UTC().Format(time.RFC3339)); err != nil {
		return err
	}
	return tx.Commit()
}

// loadMigrations returns the embedded migrations sorted by version. Files are
// named NNNN_description.sql and versions must run 1, 2, 3… without gaps.
func loadMigrations() ([]migration, error) {
	entries, err := fs.ReadDir(migrationFiles, "migrations")
	if err != nil {
		return nil, err
	}
	var all []migration
	for _, e := range entries {
		prefix, _, ok := strings.Cut(e.Name(), "_")
		version, err := strconv.Atoi(prefix)
		if !ok || err != nil {
			return nil, fmt.Errorf("migration file %s is not named NNNN_description.sql", e.Name())
		}
		body, err := fs.ReadFile(migrationFiles, "migrations/"+e.Name())
		if err != nil {
			return nil, err
		}
		all = append(all, migration{version: version, name: e.Name(), sql: string(body)})
	}
	sort.Slice(all, func(i, j int) bool { return all[i].version < all[j].version })
	for i, m := range all {
		if m.version != i+1 {
			return nil, fmt.Errorf("migration %s has version %d, want %d", m.name, m.version, i+1)
		}
	}
	return all, nil
}
