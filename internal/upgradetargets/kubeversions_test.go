package upgradetargets

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/api/server"
)

func TestParseMarker(t *testing.T) {
	m := Minor{1, 37}
	for _, ok := range []string{"v1.37.3", "v1.37.3\n", " v1.37.0\r\n", "v1.37.12"} {
		if v, err := ParseMarker([]byte(ok), m); err != nil || v != strings.TrimSpace(ok) {
			t.Errorf("%q: %q %v", ok, v, err)
		}
	}
	for name, body := range map[string]string{
		"empty":            "",
		"another minor":    "v1.36.7",
		"another major":    "v2.37.0",
		"a pre-release":    "v1.37.0-rc.1",
		"without the v":    "1.37.3",
		"two lines":        "v1.37.3\nv1.37.2",
		"a page":           "<?xml version=\"1.0\"?><Error><Code>NoSuchKey</Code></Error>",
		"leading zeros":    "v1.37.03",
		"a build":          "v1.37.3+k3s1",
		"past the bound":   "v1.37.3" + strings.Repeat(" ", MaxMarkerBytes),
		"a NUL":            "v1.37.3\x00",
		"text after":       "v1.37.3 latest",
		"a version of ten": "v1.37.1234567890",
	} {
		if v, err := ParseMarker([]byte(body), m); err == nil {
			t.Errorf("%s: taken as %q", name, v)
		}
	}
}

func TestPatches(t *testing.T) {
	for v, want := range map[string][]string{
		"v1.37.3":      {"v1.37.3", "v1.37.2", "v1.37.1", "v1.37.0"},
		"v1.37.0":      {"v1.37.0"},
		"v1.37.0-rc.1": {"v1.37.0-rc.1"},
		"not one":      {"not one"},
	} {
		if got := Patches(v); !slices.Equal(got, want) {
			t.Errorf("%s: %v, want %v", v, got, want)
		}
	}
	if got := Patches("v1.37.999999999"); len(got) != MaxTargets || got[0] != "v1.37.999999999" || got[MaxTargets-1] != "v1.37.999999900" {
		t.Errorf("a huge patch: %d versions, %s..%s", len(got), got[0], got[len(got)-1])
	}
}

// markers serves release markers and counts the reads per path.
type markers struct {
	srv   *httptest.Server
	mu    sync.Mutex
	body  map[string]string // path -> body; absent answers 404; "503" answers 503
	reads map[string]int
}

func newMarkers(t *testing.T, body map[string]string) *markers {
	m := &markers{body: body, reads: map[string]int{}}
	m.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		m.mu.Lock()
		defer m.mu.Unlock()
		m.reads[r.URL.Path]++
		b, ok := m.body[r.URL.Path]
		switch {
		case !ok:
			w.Header().Set("Content-Type", "application/xml")
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`<?xml version='1.0' encoding='UTF-8'?><Error><Code>NoSuchKey</Code></Error>`))
		case b == "503":
			http.Error(w, "down", http.StatusServiceUnavailable)
		default:
			_, _ = w.Write([]byte(b))
		}
	}))
	t.Cleanup(m.srv.Close)
	return m
}

func (m *markers) set(path, body string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if body == "" {
		delete(m.body, path)
		return
	}
	m.body[path] = body
}

func (m *markers) count(path string) int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.reads[path]
}

func TestReleaseKeepsEachMarkerForAnHour(t *testing.T) {
	m := newMarkers(t, map[string]string{"/release/stable-1.36.txt": "v1.36.7", "/release/stable-1.37.txt": "v1.37.3"})
	src, err := NewRelease(m.srv.URL+"/release/", nil)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC)
	src.now = func() time.Time { return now }
	ctx := context.Background()

	l, err := src.KubernetesVersions(ctx, []Minor{{1, 36}, {1, 37}})
	if err != nil || !slices.Equal(l.Versions, append(Patches("v1.37.3"), Patches("v1.36.7")...)) || l.Source != server.TalosVersionSourceRelease || !l.ListedAt.Equal(now) || l.Stale {
		t.Fatalf("first read: %+v %v", l, err)
	}
	// A minor with no stable release yet is a 404: it offers nothing, and
	// is held like any answer.
	l, err = src.KubernetesVersions(ctx, []Minor{{1, 37}, {1, 38}})
	if err != nil || !slices.Equal(l.Versions, Patches("v1.37.3")) || m.count("/release/stable-1.38.txt") != 1 || m.count("/release/stable-1.37.txt") != 1 {
		t.Errorf("a minor with no release: %+v %v, reads 1.38 %d 1.37 %d", l, err, m.count("/release/stable-1.38.txt"), m.count("/release/stable-1.37.txt"))
	}
	now = now.Add(KeepFor - time.Second)
	if _, err := src.KubernetesVersions(ctx, []Minor{{1, 38}}); err != nil || m.count("/release/stable-1.38.txt") != 1 {
		t.Errorf("within the hour: %v, %d reads", err, m.count("/release/stable-1.38.txt"))
	}

	// After the hour the marker is asked again; when it fails, the last
	// good copy is answered, stale, and the marker is left for a minute.
	m.set("/release/stable-1.37.txt", "503")
	now = now.Add(2 * time.Second)
	l, err = src.KubernetesVersions(ctx, []Minor{{1, 37}})
	if err != nil || !l.Stale || !slices.Equal(l.Versions, Patches("v1.37.3")) || m.count("/release/stable-1.37.txt") != 2 {
		t.Errorf("after the hour, the marker down: %+v %v, %d reads", l, err, m.count("/release/stable-1.37.txt"))
	}
	now = now.Add(RetryAfter - time.Second)
	if l, _ := src.KubernetesVersions(ctx, []Minor{{1, 37}}); !l.Stale || m.count("/release/stable-1.37.txt") != 2 {
		t.Errorf("within a minute of a failure: stale %v, %d reads", l.Stale, m.count("/release/stable-1.37.txt"))
	}
	m.set("/release/stable-1.37.txt", "v1.37.4")
	now = now.Add(2 * time.Second)
	l, err = src.KubernetesVersions(ctx, []Minor{{1, 37}})
	if err != nil || l.Stale || !slices.Equal(l.Versions, Patches("v1.37.4")) || !l.ListedAt.Equal(now) {
		t.Errorf("the marker back: %+v %v", l, err)
	}
}

// A marker that cannot be read and was never held answers ErrNoList: a
// server's failure, a body that is not a stable version of the minor
// asked, a body past the bound.
func TestReleaseWithNoCopy(t *testing.T) {
	for name, body := range map[string]string{
		"down":           "503",
		"another minor":  "v1.36.7",
		"a pre-release":  "v1.37.0-rc.0",
		"a page":         "<html>moved</html>",
		"past the bound": "v1.37.3" + strings.Repeat("\n", 2*MaxMarkerBytes),
	} {
		m := newMarkers(t, map[string]string{"/stable-1.37.txt": body})
		src, err := NewRelease(m.srv.URL, nil)
		if err != nil {
			t.Fatal(err)
		}
		if l, err := src.KubernetesVersions(context.Background(), []Minor{{1, 37}}); !errors.Is(err, ErrNoList) {
			t.Errorf("%s: %+v %v, want ErrNoList", name, l, err)
		}
	}
}

// One read per minor is in flight, whatever the number of callers.
func TestReleaseOneReadForConcurrentCallers(t *testing.T) {
	release := make(chan struct{})
	var reads atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reads.Add(1)
		<-release
		_, _ = w.Write([]byte("v1.37.3"))
	}))
	t.Cleanup(srv.Close)
	src, err := NewRelease(srv.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	errs := make(chan error, 10)
	for range 10 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := src.KubernetesVersions(context.Background(), []Minor{{1, 37}})
			errs <- err
		}()
	}
	time.Sleep(100 * time.Millisecond)
	close(release)
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Error(err)
		}
	}
	if n := reads.Load(); n != 1 {
		t.Errorf("%d reads for 10 callers, want 1", n)
	}
}

func TestReleaseRedirects(t *testing.T) {
	other := newMarkers(t, map[string]string{"/stable-1.37.txt": "v1.37.9"})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/same/stable-1.37.txt":
			http.Redirect(w, r, "/files/stable-1.37.txt", http.StatusFound)
		case "/files/stable-1.37.txt":
			_, _ = w.Write([]byte("v1.37.3"))
		case "/other/stable-1.37.txt":
			http.Redirect(w, r, other.srv.URL+"/stable-1.37.txt", http.StatusFound)
		}
	}))
	t.Cleanup(srv.Close)
	read := func(base string, transport http.RoundTripper) (List, error) {
		t.Helper()
		src, err := NewRelease(base, transport)
		if err != nil {
			t.Fatal(err)
		}
		return src.KubernetesVersions(context.Background(), []Minor{{1, 37}})
	}
	if l, err := read(srv.URL+"/same", nil); err != nil || !slices.Equal(l.Versions, Patches("v1.37.3")) {
		t.Errorf("a redirect on the same host: %+v %v", l, err)
	}
	if _, err := read(srv.URL+"/other", nil); !errors.Is(err, ErrNoList) || other.count("/stable-1.37.txt") != 0 {
		t.Errorf("a redirect to another host: %v, the other asked %d times", err, other.count("/stable-1.37.txt"))
	}
	var plain atomic.Int32
	both := roundTrip(func(r *http.Request) (*http.Response, error) {
		if r.URL.Scheme == "https" {
			return &http.Response{StatusCode: http.StatusFound, Header: http.Header{"Location": {"http://dl.example.test/release/stable-1.37.txt"}}, Body: http.NoBody, Request: r}, nil
		}
		plain.Add(1)
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader("v1.37.3")), Request: r}, nil
	})
	if _, err := read("https://dl.example.test/release", both); !errors.Is(err, ErrNoList) || plain.Load() != 0 {
		t.Errorf("a redirect from https to http: %v, http asked %d times", err, plain.Load())
	}
}

// The minors asked are bounded, each read is asked under its own path, and
// a failure is logged once.
func TestReleaseBounds(t *testing.T) {
	var paths []string
	var mu sync.Mutex
	src, err := NewRelease("https://dl.example.test/release", roundTrip(func(r *http.Request) (*http.Response, error) {
		mu.Lock()
		paths = append(paths, r.URL.Path)
		mu.Unlock()
		return nil, errors.New("no route")
	}))
	if err != nil {
		t.Fatal(err)
	}
	var logs strings.Builder
	src.Log = slog.New(slog.NewTextHandler(&logs, nil))
	ctx := context.Background()
	for _, bad := range [][]Minor{{{0, 1}}, {{1, -1}}, {{100, 1}}} {
		if _, err := src.KubernetesVersions(ctx, bad); !errors.Is(err, ErrNoList) {
			t.Errorf("%v: %v", bad, err)
		}
	}
	var many []Minor
	for i := range maxMarkers + 1 {
		many = append(many, Minor{1, i})
	}
	if _, err := src.KubernetesVersions(ctx, many); !errors.Is(err, ErrNoList) {
		t.Errorf("%d minors at once: %v", len(many), err)
	}
	if len(paths) != 0 {
		t.Errorf("asked %v for minors refused", paths)
	}
	for range 3 {
		if _, err := src.KubernetesVersions(ctx, []Minor{{1, 37}}); !errors.Is(err, ErrNoList) {
			t.Fatal(err)
		}
	}
	if !slices.Equal(paths, []string{"/release/stable-1.37.txt"}) {
		t.Errorf("asked %v, want the marker of 1.37 once", paths)
	}
	if n := strings.Count(logs.String(), "level=WARN"); n != 1 {
		t.Errorf("%d log lines for one failure, want 1:\n%s", n, logs.String())
	}

	// The held markers are bounded: one more minor drops the oldest.
	m := newMarkers(t, map[string]string{})
	held, err := NewRelease(m.srv.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	for i := range maxMarkers + 5 {
		if _, err := held.KubernetesVersions(ctx, []Minor{{1, i}}); err != nil {
			t.Fatal(err)
		}
	}
	if n := len(held.markers); n > maxMarkers {
		t.Errorf("%d markers held, the bound is %d", n, maxMarkers)
	}
}

func TestNewReleaseRefusesAnAddress(t *testing.T) {
	for _, bad := range []string{"", "dl.k8s.io/release", "ftp://dl.k8s.io/release", "https://dl.k8s.io/release?x=1", "https://user@dl.k8s.io/release", "https:///release"} {
		if _, err := NewRelease(bad, nil); err == nil {
			t.Errorf("%q taken", bad)
		}
	}
	if _, err := NewRelease(DefaultKubernetesReleaseURL, nil); err != nil {
		t.Error(err)
	}
}

func TestParseFile(t *testing.T) {
	talos, kube, err := ParseFile([]byte(`["v1.14.7","v1.13.13"]`))
	if err != nil || len(talos) != 2 || kube != nil {
		t.Errorf("the array: %v %v %v", talos, kube, err)
	}
	talos, kube, err = ParseFile([]byte(`{"talos":["v1.14.7"],"kubernetes":["v1.36.7","v1.37.0-rc.0","v1.35.11"]}`))
	if err != nil || !slices.Equal(talos, []string{"v1.14.7"}) || !slices.Equal(kube, []string{"v1.36.7", "v1.35.11"}) {
		t.Errorf("the object: %v %v %v", talos, kube, err)
	}
	if _, kube, err := ParseFile([]byte(`{"talos":["v1.14.7"]}`)); err != nil || kube != nil {
		t.Errorf("no kubernetes: %v %v", kube, err)
	}
	for name, body := range map[string]string{
		"no talos":           `{"kubernetes":["v1.36.7"]}`,
		"a key misspelt":     `{"talos":["v1.14.7"],"kubernets":["v1.36.7"]}`,
		"kubernetes empty":   `{"talos":["v1.14.7"],"kubernetes":[]}`,
		"kubernetes no list": `{"talos":["v1.14.7"],"kubernetes":"v1.36.7"}`,
		"two values":         `{"talos":["v1.14.7"]} {"talos":["v1.14.8"]}`,
		"talos null":         `{"talos":null}`,
		"not JSON":           `{talos}`,
	} {
		if _, _, err := ParseFile([]byte(body)); err == nil {
			t.Errorf("%s: taken", name)
		}
	}
}

// A versions file serves both kinds; one without a kubernetes list says so,
// and a hub given it never asks the markers.
func TestFileServesKubernetes(t *testing.T) {
	path := filepath.Join(t.TempDir(), "versions.json")
	if err := os.WriteFile(path, []byte(`["v1.14.7"]`), 0o600); err != nil {
		t.Fatal(err)
	}
	src, err := NewFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := src.KubernetesVersions(context.Background(), []Minor{{1, 36}}); !errors.Is(err, ErrNoKubernetesList) {
		t.Errorf("an array: %v, want ErrNoKubernetesList", err)
	}
	later := time.Now().Add(time.Hour)
	if err := os.WriteFile(path, []byte(`{"talos":["v1.14.7"],"kubernetes":["v1.36.7","v1.35.11"]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, later, later); err != nil {
		t.Fatal(err)
	}
	l, err := src.KubernetesVersions(context.Background(), []Minor{{1, 36}})
	if err != nil || !slices.Equal(l.Versions, []string{"v1.36.7", "v1.35.11"}) || l.Source != server.TalosVersionSourceFile || SourceOf(src) != server.TalosVersionSourceFile {
		t.Errorf("the object: %+v %v", l, err)
	}
	if t2, err := src.Versions(context.Background()); err != nil || !slices.Equal(t2.Versions, []string{"v1.14.7"}) {
		t.Errorf("the Talos list of the object: %+v %v", t2, err)
	}
}
