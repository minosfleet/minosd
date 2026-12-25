package hub

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/store"
	"github.com/minosfleet/minosd/internal/store/sqlite"
)

func noEnv(string) string { return "" }

func TestConfigPrecedence(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "minosd.json")
	if err := os.WriteFile(file, []byte(`{
		"oidc-issuer": "https://from-file.example.test", "oidc-client-id": "from-file", "public-url": "https://hub.example.test",
		"listen": ":1111", "ops-listen": ":2222", "oidc-scopes": ["profile", "groups"], "session-idle": "30m"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	env := map[string]string{"MINOSD_CONFIG": file, "MINOSD_LISTEN": ":3333", "MINOSD_OIDC_CLIENT_ID": "from-env", "MINOSD_ROLE": "api"}
	c, err := LoadConfig([]string{"--listen", ":4444"}, func(k string) string { return env[k] }, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	for what, got := range map[string][2]string{
		"a flag wins over the environment and the file": {c.Listen, ":4444"},
		"the environment wins over the file":            {c.OIDCClientID, "from-env"},
		"the file wins over the default":                {c.OpsListen, ":2222"},
		"a setting only in the file":                    {c.OIDCIssuer, "https://from-file.example.test"},
		"a setting only in the environment":             {string(c.Role), "api"},
		"a default":                                     {c.StorePath, "minosd.db"},
		"a list in the file":                            {strings.Join(c.OIDCScopes, " "), "profile groups"},
		"a duration in the file":                        {c.SessionIdle.String(), "30m0s"},
		"a default duration":                            {c.SessionLifetime.String(), "12h0m0s"},
	} {
		if got[0] != got[1] {
			t.Errorf("%s: %q, want %q", what, got[0], got[1])
		}
	}
	if c.OTLPEndpoint != "" {
		t.Errorf("traces are on by default: %q", c.OTLPEndpoint)
	}
}

// TestAnEmptyVariableIsNotSet: an empty variable leaves a setting to the file
// or the default; the flag and the file can empty it. The help says so, since
// some settings mean something when empty.
func TestAnEmptyVariableIsNotSet(t *testing.T) {
	file := filepath.Join(t.TempDir(), "minosd.json")
	if err := os.WriteFile(file, []byte(`{"role": "worker", "kubernetes-release-url": ""}`), 0o600); err != nil {
		t.Fatal(err)
	}
	env := map[string]string{"MINOSD_CONFIG": file, "MINOSD_TALOS_FACTORY_URL": "", "MINOSD_ROLE": ""}
	getenv := func(k string) string { return env[k] }
	c, err := LoadConfig(nil, getenv, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if c.TalosFactoryURL != "https://factory.talos.dev" || c.Role != RoleWorker || c.KubernetesReleaseURL != "" {
		t.Errorf("factory %q, role %q, Kubernetes releases %q; want the default, the file's worker, and the file's empty value", c.TalosFactoryURL, c.Role, c.KubernetesReleaseURL)
	}
	if c, err := LoadConfig([]string{"--talos-factory-url", ""}, getenv, io.Discard); err != nil || c.TalosFactoryURL != "" {
		t.Errorf("an empty flag does not empty the setting: %v", err)
	}
	var help strings.Builder
	if _, err := LoadConfig([]string{"-h"}, noEnv, &help); err == nil || !strings.Contains(help.String(), "An empty variable counts as not set") || !strings.Contains(help.String(), "-talos-factory-url") {
		t.Errorf("the help does not say what an empty variable does, or lists no setting: %v", err)
	}
}

// The defaults show a quiet agent's cluster stale after two minutes and
// disconnected after three; both can be moved together, and the hub looks
// for changes by time at a tenth of the first of them, at most every ten
// seconds.
func TestAgentTimes(t *testing.T) {
	api := []string{"--public-url", "https://hub.example.test", "--oidc-issuer", "https://idp.example.test", "--oidc-client-id", "minosd",
		"--link-public-address", "hub.example.test:8443"}
	c, err := LoadConfig(api, noEnv, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if c.AgentStale != 2*time.Minute || c.AgentSilence != 3*time.Minute {
		t.Errorf("defaults: stale %s, silence %s; want 2m and 3m", c.AgentStale, c.AgentSilence)
	}
	c, err = LoadConfig(append([]string{"--agent-stale", "20s", "--agent-silence", "30s"}, api...), noEnv, io.Discard)
	if err != nil || c.AgentStale != 20*time.Second || c.AgentSilence != 30*time.Second {
		t.Errorf("the shortest times are not taken: %v", err)
	}
	c, err = LoadConfig(append([]string{"--agent-stale", "23h", "--agent-silence", "24h"}, api...), noEnv, io.Discard)
	if err != nil || c.AgentStale != 23*time.Hour {
		t.Errorf("the longest times: %v", err)
	}
	for stale, want := range map[time.Duration]time.Duration{20 * time.Second: 2 * time.Second, 2 * time.Minute: 10 * time.Second, time.Hour: 10 * time.Second} {
		if got := attachmentWatchEvery(stale); got != want {
			t.Errorf("watch every %s for a stale time of %s, want %s", got, stale, want)
		}
	}
}

func TestConfigRefusals(t *testing.T) {
	dir := t.TempDir()
	write := func(name, content string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	api := []string{"--public-url", "https://hub.example.test", "--oidc-issuer", "https://idp.example.test", "--oidc-client-id", "minosd",
		"--link-public-address", "hub.example.test:8443"}
	if _, err := LoadConfig(api, noEnv, io.Discard); err != nil {
		t.Fatalf("a good configuration is refused: %v", err)
	}
	if c, err := LoadConfig([]string{"--role", "worker"}, noEnv, io.Discard); err != nil || c.Has(RoleAPI) || !c.Has(RoleWorker) {
		t.Errorf("a worker needs no sign-in: %v", err)
	}
	for name, args := range map[string][]string{
		"the API without sign-in":              {"--link-public-address", "hub.example.test:8443"},
		"the API without a public URL":         {"--oidc-issuer", "https://idp.example.test", "--oidc-client-id", "minosd", "--link-public-address", "hub.example.test:8443"},
		"an unknown role":                      append([]string{"--role", "everything"}, api...),
		"an agent silence below a period":      append([]string{"--agent-silence", "10s"}, api...),
		"an agent silence of days":             append([]string{"--agent-silence", "48h"}, api...),
		"a stale time equal to the silence":    append([]string{"--agent-stale", "3m"}, api...),
		"a stale time above the silence":       append([]string{"--agent-stale", "5m", "--agent-silence", "4m"}, api...),
		"a silence below the default stale":    append([]string{"--agent-silence", "1m"}, api...),
		"a stale time below two periods":       append([]string{"--agent-stale", "10s", "--agent-silence", "30s"}, api...),
		"groups that are believed for ever":    append([]string{"--groups-max-age", "0s"}, api...),
		"groups never read again":              append([]string{"--groups-refresh", "0s"}, api...),
		"offline access that is not a boolean": append([]string{"--oidc-offline-access", "no"}, api...),
		"groups read again when too old":       append([]string{"--groups-refresh", "12h"}, api...),
		"groups read again after the max age":  append([]string{"--groups-max-age", "30m"}, api...),
		"a certificate without its key":        append([]string{"--tls-cert-file", "/x/tls.crt"}, api...),
		"a duration that is not one":           append([]string{"--session-idle", "soon"}, api...),
		"a negative duration":                  append([]string{"--session-idle", "-1h"}, api...),
		"sessions that never go idle":          append([]string{"--session-idle", "0"}, api...),
		"an unknown flag":                      append([]string{"--oidc-client-secret", "value"}, api...),
		"an argument that is not a flag":       append([]string{"serve"}, api...),
		"a config file that is not there":      append([]string{"--config", filepath.Join(dir, "missing.json")}, api...),
		"a config file with an unknown key":    append([]string{"--config", write("a.json", `{"oidc-client-secret": "value"}`)}, api...),
		"a config file with a number":          append([]string{"--config", write("b.json", `{"listen": 8080}`)}, api...),
		"a config file that is not an object":  append([]string{"--config", write("c.json", `["listen"]`)}, api...),
		"a config file with a second object":   append([]string{"--config", write("d.json", `{"log-level": "info"} {"session-lifetime": "1h"}`)}, api...),
		"a config file closed too early":       append([]string{"--config", write("e.json", `{"log-level": "info"}, "session-lifetime": "1h"}`)}, api...),
		"a config file that is cut off":        append([]string{"--config", write("f.json", `{"log-level": "info"`)}, api...),
		"a config file with a setting twice":   append([]string{"--config", write("g.json", `{"session-lifetime": "1h", "session-lifetime": "100h"}`)}, api...),
		"no store":                             append([]string{"--store-path", ""}, api...),
		"two stores":                           append([]string{"--store-path", "minosd.db", "--store-dsn-file", "/run/secrets/dsn"}, api...),
		"a store password without PostgreSQL":  append([]string{"--store-password-file", "/run/secrets/password"}, api...),
		"a store user without PostgreSQL":      append([]string{"--store-user-file", "/run/secrets/user"}, api...),
		"an agent image without a digest":      append([]string{"--agent-image", "registry.example/minosd/minosd-agent:v0.1.0"}, api...),
		"a manage image without a digest":      append([]string{"--agent-manage-image", "registry.example/minosd/minosd-agent-manage:v0.1.0"}, api...),
		"one image for both modes":             append([]string{"--agent-image", "registry.example/minosd/minosd-agent:v0.1.0@sha256:" + strings.Repeat("ab", 32) + "", "--agent-manage-image", "registry.example/minosd/minosd-agent:v0.1.0@sha256:" + strings.Repeat("ab", 32) + ""}, api...),
		"a bundle file without a manage image": append([]string{"--agent-manage-image-bundle-file", "/x/bundle.json"}, api...),
		"a registry with a scheme":             append([]string{"--agent-registry", "https://mirror.example/minosfleet"}, api...),
		"a registry with a tag":                append([]string{"--agent-registry", "mirror.example/minosfleet:v1"}, api...),
		"a registry beside both images": append([]string{"--agent-registry", "mirror.example/minosfleet",
			"--agent-image", "registry.example/minosd/minosd-agent:v0.1.0@sha256:" + strings.Repeat("ab", 32),
			"--agent-manage-image", "registry.example/minosd/minosd-agent-manage:v0.1.0@sha256:" + strings.Repeat("cd", 32)}, api...),
		"a pin that is not a SHA-256":  append([]string{"--public-tls-pin", "sha256//abc="}, api...),
		"a pin in hexadecimal":         append([]string{"--public-tls-pin", "sha256//" + strings.Repeat("ab", 32)}, api...),
		"trust that is not a boolean":  append([]string{"--public-tls-trusted", "yes"}, api...),
		"a factory over http":          append([]string{"--talos-factory-url", "http://factory.example.test"}, api...),
		"a factory with a query":       append([]string{"--talos-factory-url", "https://factory.example.test/?x=1"}, api...),
		"a factory with a user":        append([]string{"--talos-factory-url", "https://u@factory.example.test"}, api...),
		"release markers over http":    append([]string{"--kubernetes-release-url", "http://dl.example.test/release"}, api...),
		"release markers with a query": append([]string{"--kubernetes-release-url", "https://dl.example.test/release?x=1"}, api...),
		"release markers with a user":  append([]string{"--kubernetes-release-url", "https://u@dl.example.test/release"}, api...),
	} {
		if _, err := LoadConfig(args, noEnv, io.Discard); err == nil {
			t.Errorf("%s is accepted", name)
		}
	}
	if c, err := LoadConfig(append([]string{"--config", write("good.json", "{\"session-lifetime\": \"3h\"}\n\n")}, api...), noEnv, io.Discard); err != nil || c.SessionLifetime != 3*time.Hour {
		t.Errorf("a config file that ends in empty lines: %v", err)
	}
	// A mirror of the release's registry takes the bundle file of the
	// manage image: the hub's own manage image is read from the mirror.
	if c, err := LoadConfig(append([]string{"--agent-registry", "mirror.example:5000/minosfleet", "--agent-manage-image-bundle-file", "/x/bundle.json"}, api...), noEnv, io.Discard); err != nil || c.AgentRegistry != "mirror.example:5000/minosfleet" {
		t.Errorf("a mirror with a bundle file: %+v %v", c, err)
	}
	// The factory is the default; a versions file stands in for it, and an
	// empty factory leaves the hub without a list.
	if c, err := LoadConfig(api, noEnv, io.Discard); err != nil || c.TalosFactoryURL != "https://factory.talos.dev" || c.TalosVersionsFile != "" {
		t.Errorf("the default source of Talos versions: %+v %v", c, err)
	}
	if c, err := LoadConfig(api, noEnv, io.Discard); err != nil || c.KubernetesReleaseURL != "https://dl.k8s.io/release" {
		t.Errorf("the default source of Kubernetes versions: %+v %v", c, err)
	}
	if _, err := LoadConfig(append([]string{"--talos-factory-url", "", "--talos-versions-file", "/x/versions.json"}, api...), noEnv, io.Discard); err != nil {
		t.Errorf("a versions file without a factory is refused: %v", err)
	}
	// A value that is refused is not repeated: a mistyped setting may hold
	// what was meant for another.
	_, err := LoadConfig(append([]string{"--session-idle", "s3cr3t-typed-into-the-wrong-flag"}, api...), noEnv, io.Discard)
	if err == nil || strings.Contains(err.Error(), "s3cr3t") {
		t.Errorf("the refusal of a value repeats it: %v", err)
	}
	// The SQLite file is named wherever it is named, and PostgreSQL is
	// then refused with it; left at its default, it gives way.
	for _, env := range []map[string]string{{"MINOSD_STORE_PATH": "minosd.db"}, {"MINOSD_CONFIG": write("d.json", `{"store-path": "minosd.db"}`)}} {
		if _, err := LoadConfig(append([]string{"--store-dsn-file", "/run/secrets/dsn"}, api...), func(k string) string { return env[k] }, io.Discard); err == nil {
			t.Errorf("store-path in %v is accepted with store-dsn-file", env)
		}
	}
	if c, err := LoadConfig(append([]string{"--store-dsn-file", "/run/secrets/dsn"}, api...), noEnv, io.Discard); err != nil || c.StoreDSNFile != "/run/secrets/dsn" {
		t.Errorf("PostgreSQL alone is refused: %v", err)
	}
	if _, err := LoadConfig([]string{"--version"}, noEnv, io.Discard); !IsVersionRequest(err) {
		t.Errorf("--version: %v", err)
	}
}

// TestNoSettingTakesASecret: a setting whose name says it is about a secret
// is the path of a file, never the value. The environment and the arguments
// of a process are visible to others on the machine and end up in logs.
func TestNoSettingTakesASecret(t *testing.T) {
	secretLike := regexp.MustCompile(`secret|password|passphrase|token|credential|key|cert|private|dsn|connection`)
	for _, s := range settings {
		if secretLike.MatchString(s.name) && !strings.HasSuffix(s.name, "-file") {
			t.Errorf("setting %s looks like it takes a secret; a secret is given as the path of a file (%s-file)", s.name, s.name)
		}
	}
	seen := 0
	for _, s := range settings {
		if strings.HasSuffix(s.name, "-file") {
			seen++
		}
	}
	if seen < 3 {
		t.Errorf("only %d settings are paths of files: the test does not see the settings it is about", seen)
	}
}

func openStore(t *testing.T) *sqlite.Store {
	t.Helper()
	s, err := sqlite.Open(context.Background(), filepath.Join(t.TempDir(), "minosd.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func quiet() *slog.Logger { return slog.New(slog.DiscardHandler) }

// TestLeaseElectorHasOneLeader: of two replicas one leads; when it stops, the
// other takes over, and never while the first still leads.
func TestLeaseElectorHasOneLeader(t *testing.T) {
	st := openStore(t)
	var mu sync.Mutex
	leading := map[string]bool{}
	both := false
	lead := func(name string) func(ctx context.Context) {
		return func(ctx context.Context) {
			mu.Lock()
			leading[name] = true
			if leading["a"] && leading["b"] {
				both = true
			}
			mu.Unlock()
			<-ctx.Done()
			mu.Lock()
			leading[name] = false
			mu.Unlock()
		}
	}
	who := func() string {
		mu.Lock()
		defer mu.Unlock()
		out := ""
		for _, n := range []string{"a", "b"} {
			if leading[n] {
				out += n
			}
		}
		return out
	}
	wait := func(want string) {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for who() != want {
			if time.Now().After(deadline) {
				t.Fatalf("leading: %q, want %q", who(), want)
			}
			time.Sleep(5 * time.Millisecond)
		}
	}
	elector := func(name string) *LeaseElector {
		return &LeaseElector{Store: st, Holder: name, Log: quiet(), TTL: 300 * time.Millisecond, Renew: 20 * time.Millisecond}
	}
	ctxA, stopA := context.WithCancel(context.Background())
	ctxB, stopB := context.WithCancel(context.Background())
	defer stopB()
	doneA, doneB := make(chan struct{}), make(chan struct{})
	go func() { defer close(doneA); elector("a").Lead(ctxA, "jobs", lead("a")) }()
	wait("a")
	go func() { defer close(doneB); elector("b").Lead(ctxB, "jobs", lead("b")) }()
	time.Sleep(150 * time.Millisecond) // several rounds in which b could take the lease
	wait("a")
	stopA()
	<-doneA
	wait("b")
	stopB()
	<-doneB
	wait("")
	if both {
		t.Error("both replicas led at the same time")
	}
}

// leaders says who leads, and whether two ever did at once.
type leaders struct {
	mu   sync.Mutex
	now  map[string]bool
	both bool
}

func (l *leaders) set(name string, leading bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.now == nil {
		l.now = map[string]bool{}
	}
	if leading {
		l.both = l.both || len(l.now) > 0
		l.now[name] = true
	} else {
		delete(l.now, name)
	}
}

func (l *leaders) wait(t *testing.T, want string) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		l.mu.Lock()
		ok := len(l.now) == 1 && l.now[want]
		l.mu.Unlock()
		if ok {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s does not lead", want)
		}
	}
}

// A lease written by a clock that was an hour ahead, whose holder died and
// whose clock was put right, is over when it was not renewed for the length
// of a lease: the jobs do not wait for the hour. A holder that is there
// keeps its lease from replicas whose clocks are behind its own or ahead of
// it, however far: two never lead at once.
func TestALeaseIsOverOnlyWhenNobodyRenewsIt(t *testing.T) {
	const ttl, renew = 300 * time.Millisecond, 20 * time.Millisecond
	st := openStore(t)
	var led leaders
	lead := func(name string, ahead time.Duration) (stop func()) {
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		e := &LeaseElector{Store: st, Holder: name, Log: quiet(), TTL: ttl, Renew: renew, now: func() time.Time { return time.Now().Add(ahead) }}
		go func() {
			defer close(done)
			e.Lead(ctx, "jobs", func(ctx context.Context) {
				led.set(name, true)
				<-ctx.Done()
				led.set(name, false)
			})
		}()
		return func() { cancel(); <-done }
	}

	// The lease of a hub that is gone.
	dead := time.Now().Add(time.Hour)
	if err := st.Write(context.Background(), func(q store.Queries) error {
		_, err := q.AcquireLease(context.Background(), "jobs", "dead", store.Micros(dead), store.Micros(dead.Add(ttl)))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	stopAhead := lead("ahead", 30*time.Minute)
	led.wait(t, "ahead")

	// Now that one leads, half an hour ahead of the next and behind another.
	stopRight := lead("right", 0)
	stopFurther := lead("further", time.Hour)
	time.Sleep(4 * ttl)
	led.wait(t, "ahead")
	led.mu.Lock()
	both := led.both
	led.mu.Unlock()
	if both {
		t.Error("two led at once")
	}
	stopFurther()
	stopAhead()
	led.wait(t, "right")
	stopRight()
}

// leaseLooks notes when the lease was first seen as it is now.
type leaseLooks struct {
	store.Store
	mu    sync.Mutex
	lease store.Lease
	first time.Time
}

type leaseQueries struct {
	store.Queries
	l *leaseLooks
}

func (l *leaseLooks) Write(ctx context.Context, fn func(store.Queries) error) error {
	return l.Store.Write(ctx, func(q store.Queries) error { return fn(leaseQueries{q, l}) })
}

func (q leaseQueries) GetLease(ctx context.Context, name string) (store.Lease, error) {
	at := time.Now()
	lease, err := q.Queries.GetLease(ctx, name)
	q.l.mu.Lock()
	defer q.l.mu.Unlock()
	if err == nil && lease != q.l.lease {
		q.l.lease, q.l.first = lease, at
	}
	return lease, err
}

func (l *leaseLooks) seen() (store.Lease, time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.lease, l.first
}

// A lease is taken no sooner than its length after it was first seen as it
// is, and a renewal in that time starts the wait anew. Only "not before" is
// asserted: a slow machine takes it later.
func TestALeaseIsTakenNoSoonerThanItsLength(t *testing.T) {
	const ttl, renew = 600 * time.Millisecond, 10 * time.Millisecond
	st := openStore(t)
	// The other's hold, written by a clock that is behind: its time has
	// passed by any other clock, and says nothing.
	hold := func(expires int64) (held bool) {
		t.Helper()
		if err := st.Write(context.Background(), func(q store.Queries) (err error) {
			held, err = q.AcquireLease(context.Background(), "jobs", "other", 0, expires)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return held
	}
	hold(1)
	looks := &leaseLooks{Store: st}
	ctx, cancel := context.WithCancel(context.Background())
	took, done := make(chan time.Time, 1), make(chan struct{})
	go func() {
		defer close(done)
		e := &LeaseElector{Store: looks, Holder: "waits", Log: quiet(), TTL: ttl, Renew: renew}
		e.Lead(ctx, "jobs", func(ctx context.Context) { took <- time.Now(); <-ctx.Done() })
	}()
	defer func() { cancel(); <-done }()

	first := time.Time{}
	for first.IsZero() {
		time.Sleep(time.Millisecond)
		_, first = looks.seen()
	}
	time.Sleep(ttl / 2)
	renewed := hold(2)
	if after := time.Since(first); !renewed && after < ttl {
		t.Fatalf("the lease was taken within %s of the first look; its length is %s", after, ttl)
	}
	at := <-took
	lease, since := looks.seen()
	if renewed && lease.ExpiresAt != 2 {
		t.Errorf("the lease was taken as %+v, before its renewal was seen", lease)
	}
	if waited := at.Sub(since); waited < ttl {
		t.Errorf("the lease was taken %s after it was first seen as it was; want no sooner than %s", waited, ttl)
	}
}

type recorded struct {
	mu     sync.Mutex
	events []string
}

func (r *recorded) Publish(kind server.ResourceKind, id string, action server.ResourceAction, _ string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.events = append(r.events, fmt.Sprintf("%s %s %s", kind, id, action))
}

// TestJobsCarryOutOperations: a refresh ends, with a reason when it fails. A
// hub without an agent gateway says so and does not claim a refresh it could
// not make.
func TestJobsCarryOutOperations(t *testing.T) {
	ctx := context.Background()
	st := openStore(t)
	if err := st.Write(ctx, func(q store.Queries) error {
		for _, c := range []store.Cluster{
			{ID: "cl-connected", Name: "connected", AttachmentState: "connected"},
			{ID: "cl-pending", Name: "pending", AttachmentState: "pending"},
		} {
			if err := q.InsertCluster(ctx, c); err != nil {
				return err
			}
		}
		for id, o := range map[string]store.Operation{
			"op-connected": {Kind: "refresh", TargetType: "clusters", TargetID: "cl-connected", State: "pending", CreatedAt: 1},
			"op-pending":   {Kind: "refresh", TargetType: "clusters", TargetID: "cl-pending", State: "pending", CreatedAt: 2},
			"op-gone":      {Kind: "refresh", TargetType: "clusters", TargetID: "cl-gone", State: "pending", CreatedAt: 3},
			"op-unknown":   {Kind: "upgrade", TargetType: "clusters", TargetID: "cl-connected", State: "pending", CreatedAt: 4},
			"op-abandoned": {Kind: "refresh", TargetType: "clusters", TargetID: "cl-connected", State: "running", CreatedAt: 5},
		} {
			o.ID = id
			if err := q.InsertOperation(ctx, o); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	events := &recorded{}
	finished := map[string]int{}
	jobs := &Jobs{Store: st, Events: events, Refresher: noRefresh{}, Log: quiet(), Poll: time.Hour, Wake: make(chan struct{}),
		Sweep: time.Hour, SessionIdle: time.Hour, IdempotencyTTL: time.Hour, OnFinished: func(kind, state string) { finished[kind+" "+state]++ }}
	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() { defer close(done); jobs.Run(runCtx) }()
	deadline := time.Now().Add(5 * time.Second)
	for {
		var left []store.Operation
		_ = st.Read(ctx, func(q store.Queries) (err error) {
			pending, err := q.ListOperationsInState(ctx, "pending")
			running, _ := q.ListOperationsInState(ctx, "running")
			left = append(pending, running...)
			return err
		})
		if len(left) == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("operations left: %+v", left)
		}
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	<-done

	want := map[string]int{"op-connected": 503, "op-pending": 409, "op-gone": 404, "op-unknown": 501, "op-abandoned": 503}
	_ = st.Read(ctx, func(q store.Queries) error {
		ops, err := q.ListOperations(ctx)
		for _, o := range ops {
			var p server.Problem
			if o.State != "failed" || !o.Error.Valid || json.Unmarshal([]byte(o.Error.String), &p) != nil || int(p.Status) != want[o.ID] || o.UpdatedAt == 0 {
				t.Errorf("%s: state %s, error %s; want failed with status %d", o.ID, o.State, o.Error.String, want[o.ID])
			}
		}
		return err
	})
	if finished["refresh failed"] != 4 || finished["upgrade failed"] != 1 {
		t.Errorf("finished: %v", finished)
	}
	if len(events.events) < 5 {
		t.Errorf("events: %v", events.events)
	}

	// With an agent that answers, the refresh of the connected cluster
	// succeeds.
	if err := st.Write(ctx, func(q store.Queries) error {
		return q.InsertOperation(ctx, store.Operation{ID: "op-again", Kind: "refresh", TargetType: "clusters", TargetID: "cl-connected", State: "pending"})
	}); err != nil {
		t.Fatal(err)
	}
	jobs.Refresher = answering{}
	jobs.operations(ctx)
	_ = st.Read(ctx, func(q store.Queries) error {
		o, err := q.GetOperation(ctx, "op-again")
		if o.State != "succeeded" || o.Error.Valid {
			t.Errorf("a refresh an agent answered: %+v", o)
		}
		return err
	})
}

// TestTheSweepDeletesLoginTokensThatEnded: every minosctl login issues a
// token of some hours. Once it has ended it is deleted, as a session is, and
// those who list tokens are told; one that still works stays, and so does a
// token its owner made, which the owner deletes.
func TestTheSweepDeletesLoginTokensThatEnded(t *testing.T) {
	ctx := context.Background()
	st := openStore(t)
	at := now()
	if err := st.Write(ctx, func(q store.Queries) error {
		if err := q.InsertUser(ctx, store.User{ID: "us-1", Issuer: "https://idp.example", Subject: "s", Etag: "e"}); err != nil {
			return err
		}
		for id, k := range map[string]struct {
			kind string
			ends time.Duration
		}{
			"tk-login-ended": {store.TokenKindLogin, -time.Second},
			"tk-login-works": {store.TokenKindLogin, time.Hour},
			"tk-api-ended":   {"api", -time.Hour},
		} {
			if err := q.InsertToken(ctx, store.Token{ID: id, Kind: k.kind, SecretHash: id, Role: "admin", Scope: "fleet", ClusterIds: "[]",
				ExpiresAt: store.Micros(at.Add(k.ends)), CreatedBy: "us-1"}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	events, emptied := &recorded{}, 0
	jobs := &Jobs{Store: st, Events: events, Refresher: noRefresh{}, Log: quiet(), SessionIdle: time.Hour, IdempotencyTTL: time.Hour,
		EmptyLog: func(context.Context) error { emptied++; return nil }}
	jobs.sweep(ctx)
	jobs.sweep(ctx)
	if emptied != 2 {
		t.Errorf("the store's log was emptied %d times after 2 sweeps", emptied)
	}
	var left []string
	if err := st.Read(ctx, func(q store.Queries) error {
		tokens, err := q.ListTokens(ctx)
		for _, k := range tokens {
			left = append(left, k.ID)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if want := []string{"tk-api-ended", "tk-login-works"}; !slices.Equal(left, want) {
		t.Errorf("tokens after the sweep: %v, want %v", left, want)
	}
	if want := []string{"token tk-login-ended deleted"}; !slices.Equal(events.events, want) {
		t.Errorf("events: %v, want %v", events.events, want)
	}
}

// TestTheSweepDeletesOperationsFinishedLongAgo: each refresh leaves an
// operation; without this they stay for ever, also of clusters long gone.
func TestTheSweepDeletesOperationsFinishedLongAgo(t *testing.T) {
	ctx := context.Background()
	st := openStore(t)
	at := now()
	if err := st.Write(ctx, func(q store.Queries) error {
		for id, age := range map[string]time.Duration{"op-old": operationsKept + time.Hour, "op-kept": operationsKept - time.Hour} {
			if err := q.InsertOperation(ctx, store.Operation{ID: id, Kind: "refresh", TargetType: "clusters", TargetID: "cl-gone", State: "failed",
				UpdatedAt: store.Micros(at.Add(-age))}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	jobs := &Jobs{Store: st, Events: &recorded{}, Refresher: noRefresh{}, Log: quiet(), SessionIdle: time.Hour, IdempotencyTTL: time.Hour}
	jobs.sweep(ctx)
	if err := st.Read(ctx, func(q store.Queries) error {
		ops, err := q.ListOperations(ctx)
		if len(ops) != 1 || ops[0].ID != "op-kept" {
			t.Errorf("operations after the sweep: %+v", ops)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

type answering struct{}

func (answering) Refresh(context.Context, string) error { return nil }

func TestLocalRegistry(t *testing.T) {
	ctx := context.Background()
	r := NewLocalRegistry()
	if _, ok, _ := r.Holder(ctx, "cl-1"); ok {
		t.Error("an empty registry names a holder")
	}
	if err := r.Register(ctx, "", "replica-a"); err == nil {
		t.Error("a registration without a cluster is accepted")
	}
	_ = r.Register(ctx, "cl-1", "replica-a")
	_ = r.Register(ctx, "cl-1", "replica-b") // the agent reconnected elsewhere
	_ = r.Unregister(ctx, "cl-1", "replica-a")
	if holder, ok, _ := r.Holder(ctx, "cl-1"); !ok || holder != "replica-b" {
		t.Errorf("a former holder removed the record of the present one: %q, %v", holder, ok)
	}
	_ = r.Unregister(ctx, "cl-1", "replica-b")
	if _, ok, _ := r.Holder(ctx, "cl-1"); ok {
		t.Error("the record is still there after the holder removed it")
	}
}

// bound binds the hub's three listeners on the loopback address for a test
// and returns them with the flags that name their addresses. The hub serves
// on these listeners: no other process can take a port between the test's
// look and the hub's bind, and nothing else can answer on it. Run closes
// them; so does the end of the test, for a hub that was never run.
func bound(t *testing.T) (Listeners, []string) {
	t.Helper()
	listen := func() net.Listener {
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = l.Close() })
		return l
	}
	l := Listeners{Public: listen(), Ops: listen(), Link: listen()}
	return l, []string{"--listen", l.Public.Addr().String(), "--ops-listen", l.Ops.Addr().String(), "--link-listen", l.Link.Addr().String()}
}

type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// TestRun starts the hub as the binary does, looks at what it serves on its
// two listeners, and stops it.
func TestRun(t *testing.T) {
	listeners, addrs := bound(t)
	public, ops := listeners.Public.Addr().String(), listeners.Ops.Addr().String()
	linkDir := t.TempDir()
	cfg, err := LoadConfig(append(addrs,
		"--store-path", filepath.Join(t.TempDir(), "minosd.db"), "--link-public-address", "hub.example.test:8443",
		"--link-ca-cert-file", filepath.Join(linkDir, "link-ca.crt"), "--link-ca-key-file", filepath.Join(linkDir, "link-ca.key"),
		"--public-url", "https://hub.example.test", "--oidc-issuer", "https://idp.example.test", "--oidc-client-id", "minosd",
		"--drain-delay", "100ms", "--shutdown-grace", "2s",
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

	get := func(addr, path string) (int, string) {
		resp, err := http.Get("http://" + addr + path)
		if err != nil {
			return 0, err.Error()
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	// Ready, and the one replica has taken the jobs. Readiness does not wait
	// for the leadership (a replica that is not the leader is ready too), so
	// the gauge is waited for on its own: on a loaded machine it comes later.
	// Ready means the public listener answers (TestReadyOnlyWhenServing).
	const leader = `minosd_leader{job="jobs"} 1`
	deadline := time.Now().Add(10 * time.Second)
	for {
		if code, _ := get(ops, "/readyz"); code == http.StatusOK {
			if code, body := get(public, "/api/v1alpha1/clusters"); code == 0 {
				t.Fatalf("/readyz said ready and the public listener does not answer: %s", body)
			}
			if _, metrics := get(ops, "/metrics"); strings.Contains(metrics, leader) {
				break
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("the hub did not become ready and the leader of its jobs; log:\n%s", logs)
		}
		time.Sleep(10 * time.Millisecond)
	}

	if code, body := get(ops, "/healthz"); code != http.StatusOK || body != "ok\n" {
		t.Errorf("/healthz: %d %q", code, body)
	}
	// The API is there and closed; health and metrics are not on the public
	// listener, and the API is not on the other.
	if code, body := get(public, "/api/v1alpha1/clusters"); code != http.StatusUnauthorized || !strings.Contains(body, "the session or token is missing, invalid or expired; sign in again") {
		t.Errorf("the API without a credential: %d %s", code, body)
	}
	// The interface (or the page that says it is not built in) is on the
	// public listener.
	if code, body := get(public, "/"); code != http.StatusOK || !strings.Contains(body, "<title>minosd") {
		t.Errorf("/ on the public listener: %d %.80q", code, body)
	}
	for _, path := range []string{"/metrics", "/healthz", "/readyz", "/debug/pprof/"} {
		if code, _ := get(public, path); code != http.StatusNotFound {
			t.Errorf("%s on the public listener: %d, want 404", path, code)
		}
	}
	if code, _ := get(ops, "/api/v1alpha1/clusters"); code != http.StatusNotFound {
		t.Errorf("the API on the listener of health and metrics: %d", code)
	}
	if code, _ := get(ops, "/debug/pprof/"); code != http.StatusNotFound {
		t.Errorf("pprof is served: %d", code)
	}
	_, metrics := get(ops, "/metrics")
	for _, want := range []string{
		`minosd_build_info{version="v0.0.0-test"} 1`,
		`minosd_http_requests_total{code="401",method="GET",operation="none"}`,
		`minosd_auth_refused_total{kind="none"}`,
		leader,
		`minosd_store_up 1`,
		`minosd_audit_write_failures_total 0`,
		`go_goroutines`,
	} {
		if !strings.Contains(metrics, want) {
			t.Errorf("/metrics lacks %s", want)
		}
	}
	// The hub has written (its link CA, the lease of its jobs): the store's
	// times reach the metrics.
	for _, name := range []string{"minosd_store_writer_wait_duration_seconds_count", "minosd_store_commit_duration_seconds_count"} {
		if !regexp.MustCompile(`(?m)^` + name + ` [1-9]`).MatchString(metrics) {
			t.Errorf("/metrics has no write in %s", name)
		}
	}

	// An open event stream must not keep the hub from stopping. Without a
	// credential there is none to open, so this is a slow request instead:
	// the listener is closed while the hub is still answering.
	stop()
	select {
	case err := <-ended:
		if err != nil {
			t.Errorf("Run: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatalf("the hub did not stop; log:\n%s", logs)
	}
	if code, _ := get(public, "/api/v1alpha1/clusters"); code != 0 {
		t.Errorf("the public listener still answers after the hub stopped: %d", code)
	}

	// Every log line is one JSON object, and the request lines carry an id.
	lines := strings.Split(strings.TrimSpace(logs.String()), "\n")
	sawRequest := false
	for _, line := range lines {
		var entry map[string]any
		if err := json.Unmarshal([]byte(line), &entry); err != nil {
			t.Errorf("a log line is not JSON: %s", line)
			continue
		}
		for _, key := range []string{"time", "level", "msg"} {
			if _, ok := entry[key]; !ok {
				t.Errorf("a log line without %q: %s", key, line)
			}
		}
		if entry["msg"] == "request" {
			sawRequest = true
			if id, _ := entry["requestId"].(string); len(id) < 16 || entry["operation"] == nil || entry["status"] == nil {
				t.Errorf("a request line without its id, operation or status: %s", line)
			}
		}
	}
	if !sawRequest || !strings.Contains(logs.String(), "minosd starts") || !strings.Contains(logs.String(), "minosd stops") {
		t.Errorf("the log lacks the start, a request or the stop:\n%s", logs)
	}
}

// TestRunRefusesABrokenStart: a hub that cannot do what it was asked to does
// not start half.
func TestRunRefusesABrokenStart(t *testing.T) {
	linkDir := t.TempDir()
	base := []string{"--public-url", "https://hub.example.test",
		"--oidc-issuer", "https://idp.example.test", "--oidc-client-id", "minosd",
		"--link-public-address", "hub.example.test:8443",
		"--link-ca-cert-file", filepath.Join(linkDir, "link-ca.crt"), "--link-ca-key-file", filepath.Join(linkDir, "link-ca.key")}
	orphan := filepath.Join(t.TempDir(), "link-ca.key")
	if err := os.WriteFile(orphan, []byte("a key file without its certificate"), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, more := range map[string][]string{
		"a link CA key without its certificate": {"--store-path", filepath.Join(t.TempDir(), "e.db"), "--link-ca-key-file", orphan,
			"--link-ca-cert-file", filepath.Join(filepath.Dir(orphan), "link-ca.crt")},
		"a link CA in a directory that is not there": {"--store-path", filepath.Join(t.TempDir(), "f.db"),
			"--link-ca-cert-file", filepath.Join(linkDir, "missing", "link-ca.crt"), "--link-ca-key-file", filepath.Join(linkDir, "missing", "link-ca.key")},
		"a link port that is taken":                {"--store-path", filepath.Join(t.TempDir(), "h.db"), "--link-listen", taken(t)},
		"a store in a directory that is not there": {"--store-path", filepath.Join(t.TempDir(), "missing", "minosd.db")},
		"an unknown log level":                     {"--store-path", filepath.Join(t.TempDir(), "a.db"), "--log-level", "chatty"},
		"an OTLP endpoint that is not a URL":       {"--store-path", filepath.Join(t.TempDir(), "b.db"), "--otlp-endpoint", "collector:4318"},
		"an issuer over plain HTTP":                {"--store-path", filepath.Join(t.TempDir(), "c.db"), "--oidc-issuer", "http://idp.example.test"},
		"a TLS certificate that is not there":      {"--store-path", filepath.Join(t.TempDir(), "d.db"), "--tls-cert-file", "/nonexistent/tls.crt", "--tls-key-file", "/nonexistent/tls.key"},
		"a PostgreSQL that is not there":           {"--store-dsn-file", filepath.Join(t.TempDir(), "missing-dsn")},
	} {
		listeners, addrs := bound(t)
		cfg, err := LoadConfig(append(append(addrs, base...), more...), noEnv, io.Discard)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		cfg.Listeners = listeners
		if cfg.LinkListen != listeners.Link.Addr().String() {
			// The case names a link address of its own: the hub binds it.
			cfg.Listeners.Link = nil
		}
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		err = Run(ctx, cfg, "test", io.Discard)
		cancel()
		if err == nil {
			t.Errorf("a hub with %s started and ran", name)
		}
	}
}

// TestTheStoreFilesNeverReachALogOrAnError: the password and the user of
// their own files, given with a connection string that names no server, a
// string that gives a password too, or a password file that is empty, stop
// the start; neither value is in its error or in any line the hub logged.
// The hub logs that it opens the store and what it waits for: the log is
// scanned as the error is, which the binary prints.
func TestTheStoreFilesNeverReachALogOrAnError(t *testing.T) {
	const marker = "pw-marker-e4a90d"
	dir := t.TempDir()
	write := func(name, content string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	_, port, _ := net.SplitHostPort(l.Addr().String())
	_ = l.Close()
	password, user := write("password", marker+"-password\n"), write("user", marker+"-user\n")
	base := []string{"--public-url", "https://hub.example.test", "--oidc-issuer", "https://idp.example.test", "--oidc-client-id", "minosd",
		"--link-public-address", "hub.example.test:8443", "--log-level", "debug",
		"--link-ca-cert-file", filepath.Join(dir, "link-ca.crt"), "--link-ca-key-file", filepath.Join(dir, "link-ca.key")}
	for name, more := range map[string][]string{
		"no server": {"--store-dsn-file", write("dsn", "host=127.0.0.1 port="+port+" dbname=minosd sslmode=disable connect_timeout=2"),
			"--store-password-file", password, "--store-user-file", user},
		"a password in the string too": {"--store-dsn-file", write("dsn2", "host=127.0.0.1 port="+port+" dbname=minosd password="+marker+"-string sslmode=disable"),
			"--store-password-file", password},
		"an empty password file": {"--store-dsn-file", write("dsn3", "host=127.0.0.1 port="+port+" dbname=minosd sslmode=disable"),
			"--store-password-file", write("empty", "")},
	} {
		listeners, addrs := bound(t)
		cfg, err := LoadConfig(append(append(addrs, base...), more...), noEnv, io.Discard)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		cfg.Listeners = listeners
		var logs bytes.Buffer
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		err = Run(ctx, cfg, "test", &logs)
		cancel()
		if err == nil {
			t.Errorf("%s: the hub started", name)
			continue
		}
		if strings.Contains(err.Error(), marker) {
			t.Errorf("%s: the error holds a value of a file: %v", name, err)
		}
		if strings.Contains(logs.String(), marker) {
			t.Errorf("%s: the log holds a value of a file", name)
		}
	}
}
