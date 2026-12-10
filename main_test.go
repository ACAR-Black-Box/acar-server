package main

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	_ "modernc.org/sqlite"
)

// syncBuffer is an io.Writer safe to read while run writes its logs to it.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// client makes the tests' requests. Without keep-alives it never pools a
// spare connection, which would make the server's graceful shutdown wait for it.
var client = &http.Client{Transport: &http.Transport{DisableKeepAlives: true}}

// freeAddr returns a loopback address with a port that was free a moment ago.
func freeAddr(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	l.Close()
	return addr
}

// fakeClock is the server's clock in tests: it stands still until advanced.
type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func newFakeClock() *fakeClock {
	return &fakeClock{now: time.Date(2026, 3, 1, 9, 0, 0, 0, time.UTC)}
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

// envFrom builds a getenv function from a map, ignoring the real environment.
func envFrom(vars map[string]string) func(string) string {
	return func(key string) string { return vars[key] }
}

type runningServer struct {
	addr   string
	url    string
	clock  *fakeClock
	stdout *syncBuffer
	cancel context.CancelFunc
	done   chan struct{} // closed when run returns
	err    error         // what run returned, valid once done is closed
}

// stop cancels the server's context (as SIGTERM would) and returns what run returned.
func (s *runningServer) stop(t *testing.T) error {
	t.Helper()
	s.cancel()
	select {
	case <-s.done:
		return s.err
	case <-time.After(15 * time.Second):
		t.Fatal("run did not return after its context was cancelled")
		return nil
	}
}

// startServer runs the server on dataDir, with a clock of its own, and waits
// until /healthz answers.
func startServer(t *testing.T, dataDir string) *runningServer {
	t.Helper()
	return startServerWithClock(t, dataDir, newFakeClock())
}

// startServerWithClock runs the server on dataDir with the given clock, so a
// restart can keep the time where the previous run left it.
func startServerWithClock(t *testing.T, dataDir string, clock *fakeClock) *runningServer {
	t.Helper()
	addr := freeAddr(t)
	ctx, cancel := context.WithCancel(context.Background())
	s := &runningServer{
		addr:   addr,
		url:    "http://" + addr,
		clock:  clock,
		stdout: &syncBuffer{},
		cancel: cancel,
		done:   make(chan struct{}),
	}
	env := envFrom(map[string]string{"ACAR_DATA_DIR": dataDir, "ACAR_LISTEN": addr})
	go func() {
		s.err = run(ctx, nil, env, s.stdout, clock.Now)
		close(s.done)
	}()

	deadline := time.Now().Add(10 * time.Second)
	for {
		select {
		case <-s.done:
			t.Fatalf("run returned before the server was up: %v\nlogs:\n%s", s.err, s.stdout)
		default:
		}
		resp, err := client.Get(s.url + "/healthz")
		if err == nil {
			resp.Body.Close()
			break
		}
		if time.Now().After(deadline) {
			cancel()
			t.Fatalf("server did not answer on %s: %v\nlogs:\n%s", addr, err, s.stdout)
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Cleanup(func() {
		cancel()
		select {
		case <-s.done:
		case <-time.After(15 * time.Second):
		}
	})
	return s
}

type healthBody struct {
	Status  string `json:"status"`
	Version string `json:"version"`
	Commit  string `json:"commit"`
}

func getHealth(t *testing.T, url string) (int, healthBody) {
	t.Helper()
	resp, err := client.Get(url + "/healthz")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if ct := resp.Header.Get("Content-Type"); ct != "application/json" {
		t.Errorf("Content-Type = %q, want application/json", ct)
	}
	var body healthBody
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		t.Fatalf("decoding /healthz body: %v", err)
	}
	return resp.StatusCode, body
}

func TestHealthzReportsOKWithFallbackVersion(t *testing.T) {
	s := startServer(t, t.TempDir())

	status, body := getHealth(t, s.url)

	want := healthBody{Status: "ok", Version: "dev", Commit: "unknown"}
	if status != http.StatusOK || body != want {
		t.Fatalf("GET /healthz = %d %+v, want 200 %+v", status, body, want)
	}
}

func TestCancellingContextStopsServerCleanly(t *testing.T) {
	s := startServer(t, t.TempDir())

	start := time.Now()
	if err := s.stop(t); err != nil {
		t.Fatalf("run returned %v after cancellation, want nil", err)
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Errorf("run took %v to return after cancellation", elapsed)
	}
	if _, err := client.Get(s.url + "/healthz"); err == nil {
		t.Error("server still answers after run returned")
	}
}

func TestInvalidConfigurationFailsImmediatelyNamingTheVariable(t *testing.T) {
	aFile := filepath.Join(t.TempDir(), "not-a-dir")
	if err := os.WriteFile(aFile, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	readOnlyDir := t.TempDir()
	if err := os.Chmod(readOnlyDir, 0o500); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name    string
		env     map[string]string
		wantVar string
	}{
		{"listen without port", map[string]string{"ACAR_LISTEN": "localhost"}, "ACAR_LISTEN"},
		{"listen with non-numeric port", map[string]string{"ACAR_LISTEN": ":abc"}, "ACAR_LISTEN"},
		{"listen with out-of-range port", map[string]string{"ACAR_LISTEN": ":70000"}, "ACAR_LISTEN"},
		{"data dir is a file", map[string]string{"ACAR_DATA_DIR": aFile}, "ACAR_DATA_DIR"},
		{"data dir is not writable", map[string]string{"ACAR_DATA_DIR": readOnlyDir}, "ACAR_DATA_DIR"},
		{"listen host is invalid", map[string]string{"ACAR_LISTEN": "bad host:8080"}, "ACAR_LISTEN"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if tc.env["ACAR_DATA_DIR"] == readOnlyDir && os.Geteuid() == 0 {
				t.Skip("root can write to a read-only directory")
			}
			if tc.env["ACAR_LISTEN"] == "" {
				tc.env["ACAR_LISTEN"] = freeAddr(t)
			}
			if tc.env["ACAR_DATA_DIR"] == "" {
				tc.env["ACAR_DATA_DIR"] = t.TempDir()
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			done := make(chan error, 1)
			go func() { done <- run(ctx, nil, envFrom(tc.env), &syncBuffer{}, time.Now) }()

			select {
			case err := <-done:
				if err == nil || !strings.Contains(err.Error(), tc.wantVar) {
					t.Fatalf("run returned %v, want an error naming %s", err, tc.wantVar)
				}
			case <-time.After(2 * time.Second):
				t.Fatal("run did not fail immediately on invalid configuration")
			}
		})
	}
}

var migrationLog = regexp.MustCompile(`migrations_applied=(\d+) schema_version=(\d+)`)

// migrationsFromLogs reads how many migrations the server applied at startup,
// and the schema version it ended on, from its startup logs.
func migrationsFromLogs(t *testing.T, logs string) (applied, schemaVersion int) {
	t.Helper()
	m := migrationLog.FindStringSubmatch(logs)
	if m == nil {
		t.Fatalf("no migration summary in startup logs:\n%s", logs)
	}
	applied, _ = strconv.Atoi(m[1])
	schemaVersion, _ = strconv.Atoi(m[2])
	return applied, schemaVersion
}

func TestFirstStartOnEmptyDataDirCreatesAndMigratesDatabase(t *testing.T) {
	dataDir := filepath.Join(t.TempDir(), "data") // does not exist yet

	s := startServer(t, dataDir)

	if _, err := os.Stat(filepath.Join(dataDir, "acar.db")); err != nil {
		t.Fatalf("acar.db was not created in the data dir: %v", err)
	}
	applied, schemaVersion := migrationsFromLogs(t, s.stdout.String())
	if applied == 0 || schemaVersion != applied {
		t.Fatalf("applied %d migrations up to schema version %d, want every migration applied", applied, schemaVersion)
	}
}

func TestRestartOnSameDataDirReappliesNoMigration(t *testing.T) {
	dataDir := t.TempDir()
	first := startServer(t, dataDir)
	_, firstVersion := migrationsFromLogs(t, first.stdout.String())
	if err := first.stop(t); err != nil {
		t.Fatalf("first run returned %v", err)
	}

	second := startServer(t, dataDir)

	applied, schemaVersion := migrationsFromLogs(t, second.stdout.String())
	if applied != 0 || schemaVersion != firstVersion {
		t.Fatalf("second start applied %d migrations, schema version %d; want 0 applied, version %d", applied, schemaVersion, firstVersion)
	}
	if status, body := getHealth(t, second.url); status != http.StatusOK || body.Status != "ok" {
		t.Fatalf("GET /healthz after restart = %d %+v, want 200 ok", status, body)
	}
}

// lockDatabase takes an exclusive lock on the server's database file from
// another connection, so the server can no longer read it, until the test ends.
func lockDatabase(t *testing.T, dataDir string) {
	t.Helper()
	ctx := context.Background()
	db, err := sql.Open("sqlite", filepath.Join(dataDir, "acar.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	conn, err := db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	if _, err := conn.ExecContext(ctx, "BEGIN EXCLUSIVE"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.ExecContext(ctx, "ROLLBACK") })
}

func TestHealthzFailsWhenDatabaseIsUnreachable(t *testing.T) {
	dataDir := t.TempDir()
	s := startServer(t, dataDir)
	lockDatabase(t, dataDir)

	start := time.Now()
	status, body := getHealth(t, s.url)

	if status != http.StatusServiceUnavailable || body.Status == "ok" {
		t.Fatalf("GET /healthz = %d %+v, want 503 with a status other than ok", status, body)
	}
	if body.Version != "dev" || body.Commit != "unknown" {
		t.Errorf("GET /healthz version/commit = %q/%q, want dev/unknown", body.Version, body.Commit)
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Errorf("GET /healthz took %v, want a bounded answer", elapsed)
	}
}

// runHealthcheck runs the healthcheck mode against listen and returns its result.
func runHealthcheck(t *testing.T, listen string) error {
	t.Helper()
	done := make(chan error, 1)
	go func() {
		done <- run(context.Background(), []string{"healthcheck"},
			envFrom(map[string]string{"ACAR_LISTEN": listen}), &syncBuffer{}, time.Now)
	}()
	select {
	case err := <-done:
		return err
	case <-time.After(10 * time.Second):
		t.Fatal("healthcheck did not return")
		return nil
	}
}

func TestHealthcheckSucceedsAgainstHealthyServer(t *testing.T) {
	s := startServer(t, t.TempDir())
	_, port, _ := net.SplitHostPort(s.addr)

	for _, listen := range []string{s.addr, ":" + port} {
		if err := runHealthcheck(t, listen); err != nil {
			t.Errorf("healthcheck with ACAR_LISTEN=%q returned %v, want success", listen, err)
		}
	}
}

func TestHealthcheckFailsWithoutServer(t *testing.T) {
	if err := runHealthcheck(t, freeAddr(t)); err == nil {
		t.Fatal("healthcheck succeeded with no server listening")
	}
}

func TestHealthcheckFailsAgainstUnhealthyServer(t *testing.T) {
	dataDir := t.TempDir()
	s := startServer(t, dataDir)
	lockDatabase(t, dataDir)

	if err := runHealthcheck(t, s.addr); err == nil {
		t.Fatal("healthcheck succeeded while the database is unreachable")
	}
}

func TestHealthcheckDoesNotTouchDataDir(t *testing.T) {
	dataDir := filepath.Join(t.TempDir(), "data")
	env := envFrom(map[string]string{"ACAR_LISTEN": freeAddr(t), "ACAR_DATA_DIR": dataDir})

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	run(ctx, []string{"healthcheck"}, env, &syncBuffer{}, time.Now)

	if _, err := os.Stat(dataDir); !os.IsNotExist(err) {
		t.Fatalf("healthcheck created or touched the data dir (stat: %v)", err)
	}
}
