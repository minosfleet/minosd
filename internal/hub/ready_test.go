package hub

import (
	"context"
	"database/sql"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/store/sqlite"
)

// TestReadyOnlyWhenServing: /readyz says ready only once the public listener
// answers. The start is held in its write of the bootstrap admin, after the
// ops listener serves and before the public one does, by another connection
// that holds the store's write lock (as a second process on the same file
// would). While it is held the hub is live and not ready, and it says in its
// log what it waits for; once it is let go, the first "ready" is followed at
// once by an answer on the public listener.
func TestReadyOnlyWhenServing(t *testing.T) {
	slow := startStepSlow
	startStepSlow = 200 * time.Millisecond
	t.Cleanup(func() { startStepSlow = slow })

	path := filepath.Join(t.TempDir(), "minosd.db")
	// The schema is made first, so that the hub's own start has nothing to
	// migrate: its first write is the bootstrap admin's.
	st, err := sqlite.Open(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	holder, err := sql.Open("sqlite", "file:"+filepath.ToSlash(path)+"?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = holder.Close() })
	conn, err := holder.Conn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.ExecContext(context.Background(), "BEGIN IMMEDIATE"); err != nil {
		t.Fatal(err)
	}
	locked := true
	release := func() {
		if locked {
			locked = false
			if _, err := conn.ExecContext(context.Background(), "ROLLBACK"); err != nil {
				t.Error(err)
			}
			_ = conn.Close()
		}
	}
	t.Cleanup(release)

	listeners, addrs := bound(t)
	public, ops := listeners.Public.Addr().String(), listeners.Ops.Addr().String()
	cfg, err := LoadConfig(append(addrs, "--role", "api", "--store-path", path,
		"--public-url", "https://hub.example.test", "--oidc-issuer", "https://idp.example.test", "--oidc-client-id", "minosd",
		"--bootstrap-admin-subject", "the-admin", "--drain-delay", "0s", "--shutdown-grace", "2s",
	), noEnv, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Listeners = listeners
	logs := &lockedBuffer{}
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	ended := make(chan error, 1)
	go func() { ended <- Run(ctx, cfg, "v0.0.0-test", logs) }()

	// A client that does not wait long: a request to a listener that is
	// bound and not yet served waits in the queue of the socket.
	client := &http.Client{Timeout: time.Second}
	get := func(addr, path string) (int, string) {
		resp, err := client.Get("http://" + addr + path)
		if err != nil {
			return 0, err.Error()
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	alive := func() {
		t.Helper()
		select {
		case err := <-ended:
			t.Fatalf("the hub ended at its start: %v; log:\n%s", err, logs)
		default:
		}
	}

	// The ops listener serves: the hub is live and in its start.
	deadline := time.Now().Add(10 * time.Second)
	for {
		alive()
		if code, _ := get(ops, "/healthz"); code == http.StatusOK {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the ops listener did not answer; log:\n%s", logs)
		}
		time.Sleep(5 * time.Millisecond)
	}
	// Held: never ready, and the log says what the start waits for.
	for held := time.Now().Add(time.Second); time.Now().Before(held); time.Sleep(10 * time.Millisecond) {
		alive()
		if code, body := get(ops, "/readyz"); code != http.StatusServiceUnavailable || body != "starting\n" {
			code2, _ := get(public, "/api/v1alpha1/clusters")
			t.Fatalf("/readyz answered %d %q while the start was held before the public listener served (it answers %d)", code, body, code2)
		}
	}
	// The line comes from a timer of its own: under load it can come later
	// than the second above, so it is looked for until a deadline, and the
	// hub must stay not ready meanwhile. The deadline stays inside the
	// store's busy timeout (5 s from the step's start), after which the hub
	// gives the held write up and ends its start.
	if !logged(logs, "the start waits for the store: enabling the bootstrap admin has not finished", 3*time.Second, func() {
		alive()
		if code, body := get(ops, "/readyz"); code != http.StatusServiceUnavailable || body != "starting\n" {
			t.Fatalf("/readyz answered %d %q while the start was held", code, body)
		}
	}) {
		t.Errorf("the hub did not log what its start waits for; log:\n%s", logs)
	}

	release()
	deadline = time.Now().Add(10 * time.Second)
	for {
		alive()
		if code, _ := get(ops, "/readyz"); code == http.StatusOK {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the hub did not become ready after the lock was let go; log:\n%s", logs)
		}
		time.Sleep(5 * time.Millisecond)
	}
	if code, body := get(public, "/api/v1alpha1/clusters"); code != http.StatusUnauthorized {
		t.Errorf("the public listener after the first ready: %d %s", code, body)
	}
	stop()
	select {
	case err := <-ended:
		if err != nil {
			t.Errorf("Run: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatalf("the hub did not stop; log:\n%s", logs)
	}
}

// TestHealthAnswersWhileTheStoreOpens: a hub whose store does not answer yet
// is live, is not ready, and says in its log what it waits for. The database
// here takes the connection and says nothing, as a proxy without a backend
// does; a schema that another replica is bringing up to date is waited for at
// the same place. The chart's startup probe asks /healthz and would end the
// pod after a minute of silence.
func TestHealthAnswersWhileTheStoreOpens(t *testing.T) {
	slow := startStepSlow
	startStepSlow = 50 * time.Millisecond
	t.Cleanup(func() { startStepSlow = slow })
	db, err := net.Listen("tcp", "127.0.0.1:0") // never accepted: the system takes the connection
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	_, port, _ := net.SplitHostPort(db.Addr().String())
	dsn := filepath.Join(t.TempDir(), "dsn")
	if err := os.WriteFile(dsn, []byte("host=127.0.0.1 port="+port+" dbname=minosd user=minosd sslmode=disable"), 0o600); err != nil {
		t.Fatal(err)
	}
	listeners, addrs := bound(t)
	cfg, err := LoadConfig(append(addrs, "--role", "worker", "--store-dsn-file", dsn), noEnv, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Listeners = listeners
	logs := &lockedBuffer{}
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	ended := make(chan error, 1)
	go func() { ended <- Run(ctx, cfg, "v0.0.0-test", logs) }()

	if !logged(logs, "the start waits for the store", 5*time.Second, nil) {
		t.Errorf("the hub did not log that it waits for its store; log:\n%s", logs)
	}
	client := &http.Client{Timeout: 2 * time.Second}
	for path, want := range map[string]int{"/healthz": http.StatusOK, "/readyz": http.StatusServiceUnavailable, "/metrics": http.StatusOK} {
		resp, err := client.Get("http://" + listeners.Ops.Addr().String() + path)
		if err != nil {
			t.Errorf("%s while the store opens: %v", path, err)
			continue
		}
		b, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != want || path == "/readyz" && string(b) != "starting\n" {
			t.Errorf("%s while the store opens: %d %.80q, want %d", path, resp.StatusCode, b, want)
		}
	}
	stop()
	select {
	case err := <-ended:
		if err == nil {
			t.Error("a hub stopped before its store answered ended without an error")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the hub did not stop while its store opened")
	}
}

// TestAStartStepIsBounded: a step of the start that waits for the store
// longer than its bound fails the start, and says which step and why; one
// cut short by the hub's stop says that instead.
func TestAStartStepIsBounded(t *testing.T) {
	slow, bound := startStepSlow, startStepBound
	startStepSlow, startStepBound = 50*time.Millisecond, 200*time.Millisecond
	t.Cleanup(func() { startStepSlow, startStepBound = slow, bound })
	logs := &lockedBuffer{}
	log := slog.New(slog.NewJSONHandler(logs, nil))
	// A step that waits for its context, and gives up after 3 s, so that a
	// missing bound fails the test instead of hanging it.
	wait := func(ctx context.Context) error {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(3 * time.Second):
			return errors.New("the step was not cut short")
		}
	}

	began := time.Now()
	err := startStep(context.Background(), log, "doing a thing", wait)
	if err == nil || !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "doing a thing did not finish within 200ms") {
		t.Errorf("a step past its bound: %v", err)
	}
	if took := time.Since(began); took > 2*time.Second {
		t.Errorf("the bound was not kept: %v", took)
	}
	// The line is written by the step's timer on a goroutine of its own,
	// which may not have written yet when the step returns.
	if !logged(logs, "the start waits for the store: doing a thing has not finished", 5*time.Second, nil) {
		t.Errorf("no log line for a slow step:\n%s", logs)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := startStep(ctx, log, "doing a thing", wait); err == nil || !strings.Contains(err.Error(), "the hub was stopped during its start, while doing a thing") {
		t.Errorf("a step cut short by the stop: %v", err)
	}
	if err := startStep(context.Background(), log, "doing a thing", func(context.Context) error { return nil }); err != nil {
		t.Errorf("a step that finished: %v", err)
	}
}

// logged reports whether logs come to hold line within the given time,
// looking every few milliseconds and calling each (when set) between looks.
// A line that never comes makes it false at the deadline.
func logged(logs *lockedBuffer, line string, within time.Duration, each func()) bool {
	for deadline := time.Now().Add(within); ; time.Sleep(10 * time.Millisecond) {
		if strings.Contains(logs.String(), line) {
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
		if each != nil {
			each()
		}
	}
}

// TestTheUnitNeverGivesTheHubUp: the systemd unit starts a hub that ended
// with an error again for as long as it takes. A hub whose database is away
// ends its start each time, and must run once the database is back, whatever
// start limit the machine's systemd has by default.
func TestTheUnitNeverGivesTheHubUp(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("..", "..", "deploy", "systemd", "minosd.service"))
	if err != nil {
		t.Fatal(err)
	}
	unit, service, _ := strings.Cut(string(b), "\n[Service]\n")
	if !strings.Contains(unit, "\nStartLimitIntervalSec=0\n") {
		t.Error("the unit's [Unit] section has no StartLimitIntervalSec=0: the machine's start limit applies")
	}
	if !strings.Contains(service, "\nRestart=on-failure\n") {
		t.Error("the unit does not restart a hub that ended with an error")
	}
}
