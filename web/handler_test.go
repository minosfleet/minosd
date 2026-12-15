package web

import (
	"bytes"
	"compress/gzip"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
)

// checkSecurityHeaders fails when a response lacks one of the headers every
// response of the interface carries.
func checkSecurityHeaders(t *testing.T, what string, h http.Header) {
	t.Helper()
	for k, v := range SecurityHeaders {
		if got := h.Values(k); len(got) != 1 || got[0] != v {
			t.Errorf("%s: %s is %q, want %q", what, k, got, v)
		}
	}
}

func get(h http.Handler, method, target string, header ...string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, target, nil)
	for i := 0; i+1 < len(header); i += 2 {
		req.Header.Set(header[i], header[i+1])
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func gunzip(t *testing.T, b []byte) []byte {
	t.Helper()
	zr, err := gzip.NewReader(bytes.NewReader(b))
	if err != nil {
		t.Fatal(err)
	}
	out, err := io.ReadAll(zr)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// TestEveryFileOfTheBuild fetches every embedded file, plain and with gzip,
// and checks its body, its type, its caching and the security headers. With
// the tag webui (make web-embed-test) these are the files of the production
// build; without it, the page that says the interface is not built in.
func TestEveryFileOfTheBuild(t *testing.T) {
	h, err := NewHandler(Files())
	if err != nil {
		t.Fatal(err)
	}
	names := h.Names()
	if len(names) == 0 {
		t.Fatal("no file is served")
	}
	for _, name := range names {
		want, err := fs.ReadFile(Files(), name)
		if err != nil {
			t.Fatal(err)
		}
		for _, enc := range []string{"", "gzip"} {
			what := "/" + name + " (Accept-Encoding " + enc + ")"
			rec := get(h, http.MethodGet, "/"+name, "Accept-Encoding", enc)
			if rec.Code != http.StatusOK {
				t.Errorf("%s: %d", what, rec.Code)
				continue
			}
			hdr, body := unnonced(t, what, name, enc, rec)
			checkSecurityHeaders(t, what, hdr)
			if !bytes.Equal(body, want) {
				t.Errorf("%s: the body differs from the file", what)
			}
			ext := name[strings.LastIndex(name, "."):]
			if got := rec.Header().Get("Content-Type"); got != types[ext] {
				t.Errorf("%s: Content-Type %q, want %q", what, got, types[ext])
			}
			cache := rec.Header().Get("Cache-Control")
			switch {
			case name == "index.html":
				if cache != "no-store" || rec.Header().Get("ETag") != "" {
					t.Errorf("%s: index.html is cached: %q, ETag %q", what, cache, rec.Header().Get("ETag"))
				}
			case strings.HasPrefix(name, "assets/"):
				if cache != "public, max-age=31536000, immutable" {
					t.Errorf("%s: a hashed asset is not kept: %q", what, cache)
				}
			default:
				if cache != "no-cache" {
					t.Errorf("%s: a file without a hash in its name: %q", what, cache)
				}
			}
			if etag := rec.Header().Get("ETag"); etag != "" {
				again := get(h, http.MethodGet, "/"+name, "Accept-Encoding", enc, "If-None-Match", etag)
				if again.Code != http.StatusNotModified {
					t.Errorf("%s: the same ETag again gives %d, want 304", what, again.Code)
				}
				checkSecurityHeaders(t, what+" 304", again.Header())
			}
		}
	}
}

// TestIndexNeedsNothingInline: the page the policy is written for has no
// inline script, no inline style and nothing from another origin, and every
// file it names is served.
func TestIndexNeedsNothingInline(t *testing.T) {
	h, err := NewHandler(Files())
	if err != nil {
		t.Fatal(err)
	}
	index := string(h.index.body)
	for _, re := range []string{`<script(\s[^>]*)?>\s*[^<\s]`, `<style`, `\sstyle=`, `\son[a-z]+=`, `javascript:`, `(src|href)="(https?:)?//`} {
		if m := regexp.MustCompile(re).FindString(index); m != "" {
			t.Errorf("index.html needs what the policy refuses: %q", m)
		}
	}
	scripts := regexp.MustCompile(`<script\b[^>]*>`).FindAllString(index, -1)
	for _, s := range scripts {
		if !strings.Contains(s, ` src="/`) {
			t.Errorf("a script that is not a file of the hub: %s", s)
		}
	}
	for _, m := range regexp.MustCompile(`(?:src|href)="/([^"]*)"`).FindAllStringSubmatch(index, -1) {
		if h.files[m[1]] == nil {
			t.Errorf("index.html names /%s, which is not served", m[1])
		}
	}
	if Built() && len(scripts) < 2 {
		t.Errorf("the built index.html has %d scripts; expected theme-boot.js and the entry", len(scripts))
	}
}

// TestPaths: what each kind of address is answered with.
func TestPaths(t *testing.T) {
	index := []byte("<!doctype html><title>i</title>" + strings.Repeat(" ", 2000))
	h, err := NewHandler(fstest.MapFS{
		"index.html":           {Data: index},
		"theme-boot.js":        {Data: []byte("boot")},
		"assets/index-abc.js":  {Data: []byte(strings.Repeat("x", 4000))},
		"assets/index-abc.css": {Data: []byte("css")},
		".vite/manifest.json":  {Data: []byte("{}")},
		"_hidden.js":           {Data: []byte("x")},
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		method, path string
		code         int
		index        bool
	}{
		{"GET", "/", 200, true},
		{"GET", "/index.html", 200, true},
		{"GET", "/clusters", 200, true},
		{"GET", "/clusters/cl-1/machines", 200, true},
		{"GET", "/access/tokens", 200, true},
		{"GET", "/settings", 200, true},
		{"HEAD", "/machines", 200, false},
		{"GET", "/no/such/screen", 404, true},
		{"GET", "/metrics", 404, true},
		// An empty first segment is the overview only at the root.
		{"GET", "/%2F%2Fevil.example", 404, true},
		{"GET", "/%2Fclusters", 404, true},
		{"GET", "/%2f", 404, true},
		{"GET", "/assets/index-old.js", 404, false},
		{"GET", "/assets/", 404, false},
		{"GET", "/theme-boot.js", 200, false},
		{"GET", "/.vite/manifest.json", 404, true},
		{"GET", "/_hidden.js", 404, true},
		{"POST", "/", 405, false},
		{"DELETE", "/clusters", 405, false},
	} {
		rec := get(h, c.method, c.path)
		what := c.method + " " + c.path
		if rec.Code != c.code {
			t.Errorf("%s: %d, want %d", what, rec.Code, c.code)
		}
		checkSecurityHeaders(t, what, rec.Header())
		if got := bytes.Equal(rec.Body.Bytes(), index); got != c.index {
			t.Errorf("%s: index.html sent: %v, want %v", what, got, c.index)
		}
		if c.code == 404 && c.index && rec.Header().Get("Content-Type") != "text/html; charset=utf-8" {
			t.Errorf("%s: %q", what, rec.Header().Get("Content-Type"))
		}
		if c.code != 200 && rec.Header().Get("Cache-Control") == "" {
			t.Errorf("%s: an answer without Cache-Control", what)
		}
		if c.code == 405 && (rec.Header().Get("Allow") != "GET, HEAD" || !strings.Contains(rec.Header().Get("Content-Type"), "problem+json")) {
			t.Errorf("%s: Allow %q, %q", what, rec.Header().Get("Allow"), rec.Header().Get("Content-Type"))
		}
	}
	if rec := get(h, "HEAD", "/machines"); rec.Header().Get("Content-Type") != "text/html; charset=utf-8" {
		t.Errorf("HEAD of a screen: %q", rec.Header().Get("Content-Type"))
	}

	// gzip only when asked for, and not when refused by its weight.
	for enc, want := range map[string]bool{"": false, "gzip": true, "br, gzip;q=0.5": true, "gzip;q=0": false, "gzip; q=0.000": false, "identity": false, "GZIP": true} {
		rec := get(h, "GET", "/assets/index-abc.js", "Accept-Encoding", enc)
		if got := rec.Header().Get("Content-Encoding") == "gzip"; got != want {
			t.Errorf("Accept-Encoding %q: gzip %v, want %v", enc, got, want)
		}
		if rec.Header().Get("Vary") != "Accept-Encoding" {
			t.Errorf("Accept-Encoding %q: Vary %q", enc, rec.Header().Get("Vary"))
		}
	}
	// A file that gzip does not make smaller is sent as it is.
	if rec := get(h, "GET", "/assets/index-abc.css", "Accept-Encoding", "gzip"); rec.Header().Get("Content-Encoding") != "" || rec.Body.String() != "css" {
		t.Errorf("a tiny file: %q %q", rec.Header().Get("Content-Encoding"), rec.Body.String())
	}
	// A page of the interface for an unknown address, compressed.
	if rec := get(h, "GET", "/nonsense", "Accept-Encoding", "gzip"); rec.Code != 404 || !bytes.Equal(gunzip(t, rec.Body.Bytes()), index) {
		t.Errorf("an unknown address with gzip: %d", rec.Code)
	}
}

func TestRefusals(t *testing.T) {
	if _, err := NewHandler(fstest.MapFS{"app.js": {Data: []byte("x")}}); err == nil {
		t.Error("a build without index.html is accepted")
	}
	if _, err := NewHandler(fstest.MapFS{"index.html": {Data: []byte("x")}, "font.woff2": {Data: []byte("x")}}); err == nil {
		t.Error("a file of an unknown kind (a web font) is accepted")
	}
	if _, err := NewHandler(fstest.MapFS{"index.html": {Data: []byte("x")}, "data.json": {Data: []byte("{}")}}); err == nil {
		t.Error("a .json file outside assets/ is accepted")
	}
}

// TestDataOfTheBuild: the attach inventory the wizards read is a hashed
// file of the build, served as JSON, compressed and kept like the scripts.
func TestDataOfTheBuild(t *testing.T) {
	body := []byte(`{"namespace":"minosd-system","objects":[` + strings.Repeat(`{"ref":"x"},`, 50) + `{"ref":"y"}]}`)
	h, err := NewHandler(fstest.MapFS{"index.html": {Data: []byte("x")}, "assets/attach-inventory.gen-0123abcd.json": {Data: body}})
	if err != nil {
		t.Fatal(err)
	}
	rec := get(h, http.MethodGet, "/assets/attach-inventory.gen-0123abcd.json", "Accept-Encoding", "gzip")
	if rec.Code != http.StatusOK {
		t.Fatalf("%d", rec.Code)
	}
	if got := rec.Header().Get("Content-Type"); got != "application/json; charset=utf-8" {
		t.Errorf("Content-Type %q", got)
	}
	if got := rec.Header().Get("Cache-Control"); got != "public, max-age=31536000, immutable" {
		t.Errorf("Cache-Control %q", got)
	}
	if rec.Header().Get("Content-Encoding") != "gzip" || !bytes.Equal(gunzip(t, rec.Body.Bytes()), body) {
		t.Errorf("not sent compressed, or not the file")
	}
	checkSecurityHeaders(t, "the inventory", rec.Header())
}

// TestScreensMatchTheRoutes: the addresses answered with 200 are those of
// the routes of the interface.
func TestScreensMatchTheRoutes(t *testing.T) {
	src, err := os.ReadFile("src/App.tsx")
	if err != nil {
		t.Fatal(err)
	}
	routes := map[string]bool{}
	for _, m := range regexp.MustCompile(`<Route path="/([^"/]*)`).FindAllStringSubmatch(string(src), -1) {
		routes[m[1]] = true
	}
	if len(routes) < 5 {
		t.Fatalf("found %d routes in src/App.tsx; the pattern no longer reads it", len(routes))
	}
	var missing, extra []string
	for r := range routes {
		if !screens[r] {
			missing = append(missing, r)
		}
	}
	for s := range screens {
		if !routes[s] {
			extra = append(extra, s)
		}
	}
	slices.Sort(missing)
	slices.Sort(extra)
	if len(missing)+len(extra) > 0 {
		t.Errorf("screens in handler.go differ from the routes of src/App.tsx: missing %q, not a route %q", missing, extra)
	}
}

// TestFormOriginsReachOnlyFormAction: an origin given to NewHandler is added
// to form-action and nowhere else; anything that is not a bare https origin
// is refused, so no configuration can widen the policy otherwise.
func TestFormOriginsReachOnlyFormAction(t *testing.T) {
	fsys := fstest.MapFS{"index.html": {Data: []byte("<!doctype html><title>minosd</title>")}}
	h, err := NewHandler(fsys, "https://idp.example.test:8443")
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	want := strings.Replace(ContentSecurityPolicy, "form-action 'self';", "form-action 'self' https://idp.example.test:8443;", 1)
	if got := rec.Header().Get("Content-Security-Policy"); got != want || got == ContentSecurityPolicy {
		t.Errorf("the policy with a form origin:\n%s\nwant\n%s", got, want)
	}
	for _, bad := range []string{"http://idp.example.test", "https://idp.example.test/", "https://idp.example.test/realms/x",
		"https://idp.example.test; script-src *", "https://*.example.test", "'unsafe-inline'", "", "https://u@idp.example.test"} {
		if _, err := NewHandler(fsys, bad); err == nil {
			t.Errorf("NewHandler took the form origin %q", bad)
		}
	}
}

// TestIndexGetsANonceOfItsOwn: a build that marks the place gets a nonce of
// each response's own, the same in style-src and in the page, wherever
// index.html is sent; no other file and no policy of another response
// carries it, and a mark written twice is refused.
func TestIndexGetsANonceOfItsOwn(t *testing.T) {
	page := `<!doctype html><meta property="csp-nonce" ` + nonceMark + ` /><title>minosd</title>` + strings.Repeat(" ", 2000)
	h, err := NewHandler(fstest.MapFS{"index.html": {Data: []byte(page)}, "assets/a.js": {Data: []byte("x")}})
	if err != nil {
		t.Fatal(err)
	}
	re := regexp.MustCompile(`^<!doctype html><meta property="csp-nonce" nonce="([A-Za-z0-9+/_-]{22,})" />`)
	seen := map[string]bool{}
	for _, c := range []struct {
		target, enc string
		code        int
	}{{"/", "", 200}, {"/clusters/x", "gzip", 200}, {"/index.html", "", 200}, {"/no/such/screen", "gzip", 404}} {
		rec := get(h, "GET", c.target, "Accept-Encoding", c.enc)
		if rec.Code != c.code || rec.Header().Get("Cache-Control") != "no-store" || rec.Header().Get("Content-Type") != types[".html"] || rec.Header().Get("ETag") != "" {
			t.Errorf("%s: %d, Cache-Control %q, Content-Type %q, ETag %q; want %d, no-store, %q, none", c.target, rec.Code,
				rec.Header().Get("Cache-Control"), rec.Header().Get("Content-Type"), rec.Header().Get("ETag"), c.code, types[".html"])
		}
		body := rec.Body.Bytes()
		if rec.Header().Get("Content-Encoding") != "" {
			t.Errorf("%s: the page is sent %s, want whole", c.target, rec.Header().Get("Content-Encoding"))
		}
		m := re.FindSubmatch(body)
		if m == nil || bytes.Contains(body, []byte(nonceMark)) {
			t.Fatalf("%s: the page holds no nonce: %.80s", c.target, body)
		}
		nonce := string(m[1])
		want := strings.Replace(ContentSecurityPolicy, "style-src 'self' ", "style-src 'self' 'nonce-"+nonce+"' ", 1)
		if got := rec.Header().Get("Content-Security-Policy"); got != want || got == ContentSecurityPolicy {
			t.Errorf("%s: the policy:\n%s\nwant\n%s", c.target, got, want)
		}
		if seen[nonce] {
			t.Errorf("%s: a nonce sent twice: %s", c.target, nonce)
		}
		seen[nonce] = true
	}
	if rec := get(h, "HEAD", "/clusters"); rec.Code != 200 || rec.Header().Get("Cache-Control") != "no-store" || rec.Header().Get("Content-Type") != types[".html"] || rec.Body.Len() != 0 || !strings.Contains(rec.Header().Get("Content-Security-Policy"), "'nonce-") || rec.Header().Get("Content-Length") != fmt.Sprint(len(page)-len(nonceMark)+len(`nonce=""`)+26) {
		t.Errorf("HEAD of a screen: body %d bytes, policy %q, length %s", rec.Body.Len(), rec.Header().Get("Content-Security-Policy"), rec.Header().Get("Content-Length"))
	}
	for _, target := range []string{"/assets/a.js", "/assets/gone.js"} {
		if got := get(h, "GET", target).Header().Get("Content-Security-Policy"); got != ContentSecurityPolicy {
			t.Errorf("%s has the policy %q", target, got)
		}
	}
	if got := get(h, "POST", "/").Header().Get("Content-Security-Policy"); got != ContentSecurityPolicy {
		t.Errorf("a refused method has the policy %q", got)
	}
	fo, err := NewHandler(fstest.MapFS{"index.html": {Data: []byte(page)}}, "https://idp.example.test")
	if err != nil {
		t.Fatal(err)
	}
	if got := get(fo, "GET", "/").Header().Get("Content-Security-Policy"); !regexp.MustCompile(`style-src 'self' 'nonce-[A-Z2-7]{26}' 'sha256-.*form-action 'self' https://idp\.example\.test;`).MatchString(got) {
		t.Errorf("a nonce beside a form origin: %q", got)
	}
	if rec := get(h, "GET", "/assets/a.js"); rec.Header().Get("Content-Security-Policy") != ContentSecurityPolicy {
		t.Errorf("a file of the build has the policy %q", rec.Header().Get("Content-Security-Policy"))
	}
	if _, err := NewHandler(fstest.MapFS{"index.html": {Data: []byte(page + nonceMark)}}); err == nil {
		t.Error("index.html with the mark twice is accepted")
	}
	// The interface built into this binary marks it, when it is built in.
	built, err := NewHandler(Files())
	if err != nil {
		t.Fatal(err)
	}
	if Built() != (built.nonced != nil) {
		t.Errorf("the embedded index.html: built %v, nonce marked %v", Built(), built.nonced != nil)
	}
}

// unnonced gives a response's headers and body as they were before the
// nonce: the policy without it, the page with the mark back, gunzipped.
func unnonced(t *testing.T, what, name, enc string, rec *httptest.ResponseRecorder) (http.Header, []byte) {
	t.Helper()
	hdr, body := rec.Header().Clone(), rec.Body.Bytes()
	if hdr.Get("Content-Encoding") == "gzip" {
		if enc != "gzip" {
			t.Errorf("%s: gzip sent to a client that did not ask for it", what)
		}
		body = gunzip(t, body)
	}
	if name != "index.html" || !Built() {
		return hdr, body
	}
	csp := hdr.Get("Content-Security-Policy")
	m := regexp.MustCompile(` 'nonce-([A-Z2-7]{26})'`).FindStringSubmatch(csp)
	if m == nil || !bytes.Contains(body, []byte(`nonce="`+m[1]+`"`)) {
		t.Errorf("%s: the policy %q and the page do not share a nonce", what, csp)
		return hdr, body
	}
	hdr.Set("Content-Security-Policy", strings.Replace(csp, m[0], "", 1))
	return hdr, bytes.Replace(body, []byte(`nonce="`+m[1]+`"`), []byte(nonceMark), 1)
}
