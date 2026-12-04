package upgradetargets

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/api/server"
)

func TestParseList(t *testing.T) {
	got, err := ParseList([]byte(`["v1.2.0","v1.14.7","v1.15.0-beta.1","v1.14.7","v1.13.13","1.14.8","v01.2.3","v1.14.10"]`))
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"v1.14.10", "v1.14.7", "v1.13.13", "v1.2.0"}; !slices.Equal(got, want) {
		t.Errorf("%v, want %v (pre-releases, other forms and repeats dropped, newest first)", got, want)
	}
	for name, body := range map[string]string{
		"not an array":   `{"versions": ["v1.14.7"]}`,
		"not strings":    `["v1.14.7", 7]`,
		"not JSON":       `v1.14.7`,
		"too many":       "[" + strings.Repeat(`"x",`, MaxEntries) + `"x"]`,
		"too many bytes": `["` + strings.Repeat("v", MaxListBytes) + `"]`,
	} {
		if _, err := ParseList([]byte(body)); err == nil {
			t.Errorf("%s: taken", name)
		}
	}
}

// factory serves a list of versions and counts the reads.
type factory struct {
	srv   *httptest.Server
	reads atomic.Int32
	body  atomic.Value // string; "" answers 503
}

func newFactory(t *testing.T, body string) *factory {
	f := &factory{}
	f.body.Store(body)
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/versions" {
			http.NotFound(w, r)
			return
		}
		f.reads.Add(1)
		b := f.body.Load().(string)
		if b == "" {
			http.Error(w, "down", http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(b))
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func TestFactoryKeepsTheListForAnHour(t *testing.T) {
	f := newFactory(t, `["v1.14.7","v1.15.0-alpha.0","v1.13.13"]`)
	src, err := NewFactory(f.srv.URL+"/", nil)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
	src.now = func() time.Time { return now }
	ctx := context.Background()

	l, err := src.Versions(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(l.Versions, []string{"v1.14.7", "v1.13.13"}) || l.Source != server.TalosVersionSourceFactory || !l.ListedAt.Equal(now) || l.Stale {
		t.Errorf("first read: %+v", l)
	}
	now = now.Add(KeepFor - time.Second)
	if _, err := src.Versions(ctx); err != nil || f.reads.Load() != 1 {
		t.Errorf("within the hour: %v, %d reads, want 1", err, f.reads.Load())
	}

	// After the hour the factory is asked again; when it fails, the last
	// good copy is answered, stale, and the factory is left alone for a
	// minute.
	f.body.Store("")
	now = now.Add(2 * time.Second)
	l, err = src.Versions(ctx)
	if err != nil || !l.Stale || len(l.Versions) != 2 || f.reads.Load() != 2 {
		t.Errorf("after the hour, the factory down: %+v %v, %d reads", l, err, f.reads.Load())
	}
	now = now.Add(RetryAfter - time.Second)
	if l, _ := src.Versions(ctx); !l.Stale || f.reads.Load() != 2 {
		t.Errorf("within a minute of a failure: stale %v, %d reads, want 2", l.Stale, f.reads.Load())
	}
	f.body.Store(`["v1.14.8"]`)
	now = now.Add(2 * time.Second)
	l, err = src.Versions(ctx)
	if err != nil || l.Stale || !slices.Equal(l.Versions, []string{"v1.14.8"}) || f.reads.Load() != 3 {
		t.Errorf("the factory back: %+v %v, %d reads", l, err, f.reads.Load())
	}
}

func TestFactoryWithNoCopy(t *testing.T) {
	for name, body := range map[string]string{"down": "", "not a list": `{"no": 1}`} {
		f := newFactory(t, body)
		src, err := NewFactory(f.srv.URL, nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := src.Versions(context.Background()); !errors.Is(err, ErrNoList) {
			t.Errorf("%s: %v, want ErrNoList", name, err)
		}
	}
}

func TestFactoryTimesOut(t *testing.T) {
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	t.Cleanup(func() { close(release); srv.Close() })
	src, err := NewFactory(srv.URL, &http.Client{Timeout: 50 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	if _, err := src.Versions(context.Background()); !errors.Is(err, ErrNoList) {
		t.Errorf("%v, want ErrNoList", err)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("the read took %s", d)
	}
}

func TestFactoryRefusesABody(t *testing.T) {
	f := newFactory(t, `["`+strings.Repeat("v", MaxListBytes+10)+`"]`)
	src, err := NewFactory(f.srv.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := src.Versions(context.Background()); !errors.Is(err, ErrNoList) {
		t.Errorf("a body over the bound: %v, want ErrNoList", err)
	}
}

func TestNewFactoryRefusesAnAddress(t *testing.T) {
	for _, u := range []string{"", "factory.talos.dev", "ftp://factory.talos.dev", "https://factory.talos.dev/?a=b", "https://u:p@factory.talos.dev"} {
		if _, err := NewFactory(u, nil); err == nil {
			t.Errorf("%q taken", u)
		}
	}
}

func TestFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "versions.json")
	if err := os.WriteFile(path, []byte(`["v1.13.13","v1.14.7","v1.15.0-beta.1"]`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	src, err := NewFile(path)
	if err != nil {
		t.Fatal(err)
	}
	l, err := src.Versions(context.Background())
	if err != nil || !slices.Equal(l.Versions, []string{"v1.14.7", "v1.13.13"}) || l.Source != server.TalosVersionSourceFile || l.Stale {
		t.Errorf("%+v %v", l, err)
	}

	// A change is read; a broken file then answers the last good copy.
	later := time.Now().Add(time.Hour)
	if err := os.WriteFile(path, []byte(`["v1.14.8"]`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, later, later); err != nil {
		t.Fatal(err)
	}
	if l, err := src.Versions(context.Background()); err != nil || !slices.Equal(l.Versions, []string{"v1.14.8"}) || l.ListedAt.Unix() != later.Unix() {
		t.Errorf("after a change: %+v %v", l, err)
	}
	if err := os.WriteFile(path, []byte(`broken`), 0o600); err != nil {
		t.Fatal(err)
	}
	if l, err := src.Versions(context.Background()); err != nil || !l.Stale || !slices.Equal(l.Versions, []string{"v1.14.8"}) {
		t.Errorf("a broken file: %+v %v", l, err)
	}

	// A file that is not a list is refused at the start.
	if _, err := NewFile(path); err == nil {
		t.Error("a broken file taken at the start")
	}
	if _, err := NewFile(filepath.Join(t.TempDir(), "none")); err == nil {
		t.Error("a missing file taken at the start")
	}
}
