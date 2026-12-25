package hub

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/minosfleet/minosd/internal/auth"
	"github.com/minosfleet/minosd/internal/obs"
	"github.com/minosfleet/minosd/web"
)

// newTestAPI assembles the public side as Run does, with the interface or
// without it. The identity provider cannot be reached: its client fails at
// once.
func newTestAPI(t *testing.T, ui http.Handler) http.Handler {
	t.Helper()
	tracing, err := obs.NewTracing(context.Background(), "", "test")
	if err != nil {
		t.Fatal(err)
	}
	noIdP := &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		return nil, errors.New("no identity provider in this test")
	})}
	api, err := NewAPI(APIOptions{
		Store: openStore(t), Log: quiet(), Metrics: obs.NewMetrics("test"), Tracing: tracing,
		Auth:      auth.Config{Issuer: "https://idp.example.test", SessionLifetime: time.Hour, SessionIdle: time.Hour, GroupsMaxAge: time.Hour},
		OIDC:      auth.OIDCConfig{Issuer: "https://idp.example.test", ClientID: "minosd", PublicURL: "https://hub.example.test", HTTPClient: noIdP},
		Interface: ui,
	})
	if err != nil {
		t.Fatal(err)
	}
	return api.Handler
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func serve(h http.Handler, method, target string, header ...string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, target, nil)
	for i := 0; i+1 < len(header); i += 2 {
		req.Header.Set(header[i], header[i+1])
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

// TestInterfaceThroughTheHub fetches every file of the interface embedded in
// this binary through the hub's whole handler (request ids, cross-site
// protection, routing) and checks the security headers of each. Run with
// the tag webui (make web-embed-test) it covers every file of the
// production build.
func TestInterfaceThroughTheHub(t *testing.T) {
	ui, err := web.NewHandler(web.Files())
	if err != nil {
		t.Fatal(err)
	}
	h := newTestAPI(t, ui)
	names := ui.Names()
	if web.Built() && len(names) < 5 {
		t.Fatalf("the built interface has %d files", len(names))
	}
	paths := []string{"/", "/clusters", "/clusters/cl-1/attachment", "/access/audit", "/no/such/screen"}
	for _, n := range names {
		paths = append(paths, "/"+n)
	}
	for _, p := range paths {
		for _, enc := range []string{"", "gzip"} {
			rec := serve(h, http.MethodGet, p, "Accept-Encoding", enc, "Sec-Fetch-Site", "same-origin")
			want := http.StatusOK
			if p == "/no/such/screen" {
				want = http.StatusNotFound
			}
			if rec.Code != want {
				t.Errorf("GET %s: %d, want %d", p, rec.Code, want)
			}
			for k, v := range web.SecurityHeaders {
				got := rec.Header().Values(k)
				if k == "Content-Security-Policy" && len(got) == 1 && servesPage(p) && web.Built() {
					// The page adds a nonce of its own to style-src, the
					// same as in its body.
					m := nonced.FindStringSubmatch(got[0])
					if m == nil || !strings.Contains(rec.Body.String(), `nonce="`+m[1]+`"`) {
						t.Errorf("GET %s: the policy %q and the page do not share a nonce", p, got[0])
					} else {
						got = []string{strings.Replace(got[0], m[0], "", 1)}
					}
				}
				if len(got) != 1 || got[0] != v {
					t.Errorf("GET %s (Accept-Encoding %q): %s is %q, want %q", p, enc, k, got, v)
				}
			}
		}
	}
	index, _ := fs.ReadFile(web.Files(), "index.html")
	if rec := serve(h, http.MethodGet, "/clusters/cl-1"); regexp.MustCompile(`nonce="[A-Z2-7]{26}"`).ReplaceAllString(rec.Body.String(), `nonce="MINOSD_CSP_NONCE"`) != string(index) || rec.Header().Get("Cache-Control") != "no-store" {
		t.Errorf("a direct link to a screen is not index.html, never cached: %q", rec.Header().Get("Cache-Control"))
	}
}

// TestInterfaceLeavesTheAPIAndSignIn: with the interface, every path under
// /api and /auth is answered exactly as without it: status, content type and
// body. An unknown path of the API stays problem details, never a page.
func TestInterfaceLeavesTheAPIAndSignIn(t *testing.T) {
	ui, err := web.NewHandler(web.Files())
	if err != nil {
		t.Fatal(err)
	}
	with, without := newTestAPI(t, ui), newTestAPI(t, nil)
	for _, c := range []struct{ method, path string }{
		{"GET", "/api"},
		{"GET", "/api/"},
		{"GET", "/api/v1alpha1"},
		{"GET", "/api/v1alpha1/clusters"},
		{"GET", "/api/v1alpha1/nothing"},
		{"GET", "/api/v2/clusters"},
		{"GET", "/api/v1alpha1/clusters/x/nothing"},
		{"DELETE", "/api/v1alpha1/clusters"},
		{"POST", "/api/v1alpha1/nothing"},
		{"GET", "/api/index.html"},
		{"GET", "/auth"},
		{"GET", "/auth/"},
		{"GET", "/auth/login"},
		{"GET", "/auth/login?return_to=/clusters"},
		{"POST", "/auth/login"},
		{"GET", "/auth/callback"},
		{"GET", "/auth/callback?state=x&code=y"},
		{"GET", "/auth/logout"},
		{"POST", "/auth/logout"},
		{"GET", "/auth/nothing"},
		{"GET", "/auth/assets/index.js"},
		// A slash sent encoded: the decoded first segment is still api or
		// auth, so the answer is still the API's.
		{"GET", "/api%2Fv1alpha1%2Fclusters"},
		{"GET", "/api%2fv1alpha1%2fclusters"},
		{"GET", "/api%2Fv1alpha1/clusters%2fx"},
		{"GET", "/api%2F"},
		{"POST", "/api%2Fv1alpha1%2Fclusters"},
		{"POST", "/api%2fv1alpha1/clusters"},
		{"GET", "/auth%2Flogin"},
		{"GET", "/auth%2flogin?return_to=/clusters"},
		{"GET", "/auth%2Fcallback?state=x&code=y"},
		{"GET", "/auth%2F"},
		{"POST", "/auth%2Flogin"},
		{"POST", "/auth%2fcallback"},
		{"POST", "/auth%2Flogout"},
	} {
		a := serve(with, c.method, c.path, "Sec-Fetch-Site", "same-origin")
		b := serve(without, c.method, c.path, "Sec-Fetch-Site", "same-origin")
		what := c.method + " " + c.path
		if a.Code != b.Code || a.Header().Get("Content-Type") != b.Header().Get("Content-Type") || a.Body.String() != b.Body.String() {
			t.Errorf("%s: with the interface %d %q %q; without %d %q %q", what,
				a.Code, a.Header().Get("Content-Type"), a.Body.String(), b.Code, b.Header().Get("Content-Type"), b.Body.String())
		}
		if a.Header().Get("Content-Security-Policy") != "" {
			t.Errorf("%s: answered by the interface", what)
		}
		if strings.Contains(a.Body.String(), "<html") {
			t.Errorf("%s: a page", what)
		}
	}
	if rec := serve(with, "GET", "/api/v1alpha1/nothing"); rec.Code != http.StatusNotFound || !strings.Contains(rec.Header().Get("Content-Type"), "problem+json") {
		t.Errorf("an unknown path of the API: %d %q", rec.Code, rec.Header().Get("Content-Type"))
	}
	// A cross-site request that would change something is refused on the
	// interface's paths as on any other.
	if rec := serve(with, "POST", "/clusters", "Sec-Fetch-Site", "cross-site"); rec.Code != http.StatusForbidden {
		t.Errorf("a cross-site POST to an address of the interface: %d", rec.Code)
	}
	// What a browser does after sign-in: it is sent to a path of the
	// interface, which is now a page.
	rec := serve(with, "GET", "/")
	if b, _ := io.ReadAll(rec.Body); rec.Code != http.StatusOK || !strings.Contains(string(b), "<html") {
		t.Errorf("GET / after sign-in: %d", rec.Code)
	}
}

// wantSecurityHeaders are the headers of every response of the interface,
// written out here rather than read from package web, so that a change of
// any of them in the code fails this test until it is made here too.
var wantSecurityHeaders = map[string]string{
	"Content-Security-Policy": "default-src 'none'; script-src 'self'; " +
		"style-src 'self' 'sha256-38RhXrc7EdReTKsOm23ZPOCUgniTUUcjky8QOOrQx6o=' 'sha256-gYiS/BvZvRcK27JIXTuwhZ3hs2+VJ1X+2gUlE+farlg='; " +
		"img-src 'self'; connect-src 'self'; worker-src 'none'; " +
		"base-uri 'none'; form-action 'self'; frame-ancestors 'none'; " +
		"require-trusted-types-for 'script'; trusted-types 'none'",
	"X-Content-Type-Options":       "nosniff",
	"Referrer-Policy":              "no-referrer",
	"X-Frame-Options":              "DENY",
	"Cross-Origin-Opener-Policy":   "same-origin",
	"Cross-Origin-Resource-Policy": "same-origin",
}

// TestDocsAndTheSecurityHeadersOfTheInterface checks the literal value of every
// security header on a 200, a 404, a 405 and a 304 of the interface,
// through the hub's whole handler, and that docs/hub.md lists the same.
func TestDocsAndTheSecurityHeadersOfTheInterface(t *testing.T) {
	ui, err := web.NewHandler(fstest.MapFS{
		"index.html":  {Data: []byte("<!doctype html><title>minosd</title>")},
		"favicon.svg": {Data: []byte("<svg xmlns=\"http://www.w3.org/2000/svg\"/>")},
	})
	if err != nil {
		t.Fatal(err)
	}
	h := newTestAPI(t, ui)
	etag := serve(h, "GET", "/favicon.svg").Header().Get("ETag")
	if etag == "" {
		t.Fatal("favicon.svg has no ETag")
	}
	for _, c := range []struct {
		method, path string
		header       []string
		status       int
	}{
		{"GET", "/", nil, http.StatusOK},
		{"GET", "/favicon.svg", []string{"Accept-Encoding", "gzip"}, http.StatusOK},
		{"GET", "/no/such/screen", nil, http.StatusNotFound},
		{"GET", "/%2F%2Fevil.example", nil, http.StatusNotFound},
		{"GET", "/assets/missing.js", nil, http.StatusNotFound},
		{"POST", "/clusters", nil, http.StatusMethodNotAllowed},
		{"GET", "/favicon.svg", []string{"If-None-Match", etag}, http.StatusNotModified},
	} {
		rec := serve(h, c.method, c.path, append([]string{"Sec-Fetch-Site", "same-origin"}, c.header...)...)
		what := c.method + " " + c.path
		if rec.Code != c.status {
			t.Errorf("%s: %d, want %d", what, rec.Code, c.status)
		}
		for k, v := range wantSecurityHeaders {
			if got := rec.Header().Values(k); len(got) != 1 || got[0] != v {
				t.Errorf("%s: %s is %q, want %q", what, k, got, v)
			}
		}
	}
	if len(web.SecurityHeaders) != len(wantSecurityHeaders) {
		t.Errorf("package web sets %d security headers, this test knows %d", len(web.SecurityHeaders), len(wantSecurityHeaders))
	}

	// The table of docs/hub.md says the same.
	doc, err := os.ReadFile("../../docs/hub.md")
	if err != nil {
		t.Fatal(err)
	}
	_, table, ok := strings.Cut(string(doc), "Every response of the interface carries these headers:")
	if !ok {
		t.Fatal("docs/hub.md has no table of the interface's headers")
	}
	table, _, _ = strings.Cut(strings.TrimLeft(table, "\n"), "\n\n")
	row := regexp.MustCompile("(?m)^  \\| `([A-Za-z-]+)` \\| `([^`]+)` \\|")
	documented := map[string]string{}
	for _, m := range row.FindAllStringSubmatch(table, -1) {
		documented[m[1]] = m[2]
	}
	if !maps.Equal(documented, wantSecurityHeaders) {
		t.Errorf("docs/hub.md lists %q, want %q", documented, wantSecurityHeaders)
	}
}

// TestNoSniffOnEveryAnswer: every answer of the public listener, of the
// API, of sign-in, of the cross-site refusal and of the interface, carries
// nosniff, with the interface built in and without it.
func TestNoSniffOnEveryAnswer(t *testing.T) {
	ui, err := web.NewHandler(web.Files())
	if err != nil {
		t.Fatal(err)
	}
	for _, h := range []http.Handler{newTestAPI(t, ui), newTestAPI(t, nil)} {
		for _, c := range []struct{ method, path, site string }{
			{"GET", "/api/v1alpha1/clusters", "same-origin"},
			{"GET", "/api/v1alpha1/events", "same-origin"},
			{"GET", "/api/v1alpha1/nothing", "same-origin"},
			{"DELETE", "/api/v1alpha1/clusters", "same-origin"},
			{"POST", "/api/v1alpha1/clusters", "cross-site"},
			{"GET", "/auth/login", "same-origin"},
			{"GET", "/auth/callback?state=x&code=y", "same-origin"},
			{"POST", "/auth/logout", "same-origin"},
			{"PUT", "/auth/login", "same-origin"},
			{"GET", "/", "same-origin"},
			{"GET", "/clusters", "same-origin"},
		} {
			rec := serve(h, c.method, c.path, "Sec-Fetch-Site", c.site)
			if got := rec.Header().Values("X-Content-Type-Options"); len(got) != 1 || got[0] != "nosniff" {
				t.Errorf("%s %s (%d): X-Content-Type-Options is %q", c.method, c.path, rec.Code, got)
			}
		}
	}
}

// nonced is the nonce index.html adds to the policy.
var nonced = regexp.MustCompile(` 'nonce-([A-Z2-7]{26})'`)

// servesPage says whether the interface answers p with index.html.
func servesPage(p string) bool {
	return p == "/index.html" || !strings.Contains(p, ".")
}
