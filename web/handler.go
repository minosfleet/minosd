// Package web serves the web interface: the production build of the
// single-page application in this directory, embedded into the binary
// (embed_built.go), or a page that says it was not built in
// (embed_placeholder.go).
//
// The hub serves it on its public listener next to the API, from the same
// origin, so the interface reaches the API with the session cookie and
// nothing else. The development server of the interface serves a build from
// disk through the same handler, so the smoke test runs under the same
// headers.
package web

import (
	"bytes"
	"compress/gzip"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"path"
	"strings"
	"time"

	"github.com/minosfleet/minosd/internal/api/httpapi"
)

// Built reports whether the production build of the interface is embedded
// in this binary, rather than the page that says it is not.
func Built() bool { return built }

// Files returns the embedded files, rooted where index.html is.
func Files() fs.FS {
	sub, err := fs.Sub(embedded, embeddedRoot)
	if err != nil {
		panic(err) // embeddedRoot is a directory of the embed pattern
	}
	return sub
}

// ContentSecurityPolicy is the policy of every response of the interface;
// index.html adds a nonce to style-src (below).
//
//   - Scripts, styles, images and requests come from the hub's own origin
//     only; workers are refused by worker-src 'none' (without it they would
//     fall back to script-src); everything else (fonts, frames, objects,
//     manifests, media) falls to default-src 'none'. So a third-party
//     request or a web font is refused by the browser, and the smoke test
//     sees the refusal.
//   - No inline script and no eval: the theme is applied before the first
//     paint by theme-boot.js, a file.
//   - Two inline style elements of react-aria are allowed by their hashes,
//     each computed from the text in the built bundle. usePress adds
//     "@layer { [data-react-aria-pressable] { touch-action: pan-x pan-y
//     pinch-zoom; } }" wherever a pressable element is shown
//     (sha256-38Rh...). usePreventScroll adds "@layer { * {
//     overscroll-behavior: contain; } }" while a dialog is open, on iPhone
//     and iPad WebKit only (sha256-gYiS...). A new version of the library
//     that changes either text is refused by the browser. The smoke test
//     sees a refusal of the first; the second is never added in its
//     Chromium, so no check sees it change.
//   - Every response of index.html carries a nonce of its own, fresh from
//     the system's random source, in style-src and in the nonce of a
//     <meta property="csp-nonce"> element (Vite's form): the YAML editor
//     mounts its styles in a <style> element with that nonce. A script
//     that could read the nonce could already run, so it guards against
//     an injected style element, not against a script; such a script could
//     also load a stylesheet from another origin with it, which style-src
//     'self' alone refused. Scripts take no nonce.
//   - No data: images: the build has none (vite.config.ts inlines
//     nothing).
//   - The browser submits one form itself: sign-out, a POST to the hub
//     (form-action 'self'). Its answer may redirect to the identity
//     provider's sign-out, and a browser checks every redirect of a form
//     against form-action, so a hub adds its issuer's origin
//     (NewHandler's formOrigins); every other form is handled by script.
//   - Not framed anywhere (frame-ancestors 'none'), no <base> element.
//   - Trusted Types: no string reaches an HTML or script sink, and no
//     policy may be created that would let one through.
const ContentSecurityPolicy = "default-src 'none'; script-src 'self'; " +
	"style-src 'self' 'sha256-38RhXrc7EdReTKsOm23ZPOCUgniTUUcjky8QOOrQx6o=' 'sha256-gYiS/BvZvRcK27JIXTuwhZ3hs2+VJ1X+2gUlE+farlg='; " +
	"img-src 'self'; connect-src 'self'; worker-src 'none'; " +
	"base-uri 'none'; form-action 'self'; frame-ancestors 'none'; " +
	"require-trusted-types-for 'script'; trusted-types 'none'"

// SecurityHeaders are set on every response of the interface, whatever its
// status; index.html adds its nonce to the policy.
var SecurityHeaders = map[string]string{
	"Content-Security-Policy": ContentSecurityPolicy,
	// A file is only ever what its Content-Type says.
	"X-Content-Type-Options": "nosniff",
	// No address of the hub (a cluster's id in a path) goes to another site.
	"Referrer-Policy": "no-referrer",
	// frame-ancestors for browsers that do not read it.
	"X-Frame-Options": "DENY",
	// A window this page opens, or that opened it, gets no handle on it.
	"Cross-Origin-Opener-Policy": "same-origin",
	// Another site cannot load the interface's files into its own page.
	"Cross-Origin-Resource-Policy": "same-origin",
}

// Cache-Control of each kind of response.
const (
	// Vite names every file under assets/ by a hash of its content: a new
	// build gives new names, so a browser keeps them for a year.
	cacheImmutable = "public, max-age=31536000, immutable"
	// index.html names the assets of one build; a browser asks for it
	// every time, so a new build reaches it at once.
	cacheNever = "no-store"
	// Other files keep their name between builds (favicon-light.svg,
	// favicon-dark.svg, theme-boot.js): a browser asks again and gets 304 while they are the
	// same.
	cacheRevalidate = "no-cache"
)

// screens are the first segments of the interface's addresses (src/App.tsx;
// a test compares the two). Any other address that is not a file is
// answered with index.html too, so that the interface shows its "not
// found" screen, but with the status 404.
var screens = map[string]bool{
	"": true, "signed-out": true, "clusters": true, "machines": true,
	"changes": true, "attach": true, "access": true, "settings": true,
}

// types are the content types of the files a build has. A file of another
// kind is refused when the handler is made: a new kind of file is a
// decision, not a guess.
var types = map[string]string{
	".html": "text/html; charset=utf-8",
	".js":   "text/javascript; charset=utf-8",
	".css":  "text/css; charset=utf-8",
	".svg":  "image/svg+xml",
	".png":  "image/png",
	".ico":  "image/x-icon",
	".txt":  "text/plain; charset=utf-8",
	// The attach inventory, which the wizards read as data when they open.
	".json": "application/json; charset=utf-8",
}

// compressible are the types worth sending gzip.
var compressible = map[string]bool{".html": true, ".js": true, ".css": true, ".svg": true, ".txt": true, ".json": true}

// file is one file of the build, read once.
type file struct {
	name        string
	contentType string
	cache       string
	body        []byte
	gzip        []byte // nil when compressing does not make it smaller
	etag        string
}

// Handler serves the interface. It holds every file in memory.
type Handler struct {
	files map[string]*file
	index *file
	csp   string
	// nonced holds index.html cut where the build left nonceMark, when it
	// did: each response joins the two halves around a fresh nonce.
	nonced *[2][]byte
}

// nonceMark is the attribute index.html holds once where the hub writes
// the nonce of a response.
const nonceMark = `nonce="MINOSD_CSP_NONCE"`

// NewHandler reads every file of fsys, which must hold index.html, and
// returns the handler that serves them. formOrigins are origins
// ("https://host[:port]") that a form of the interface may lead to besides
// the hub itself: the identity provider's, for sign-out.
func NewHandler(fsys fs.FS, formOrigins ...string) (*Handler, error) {
	h := &Handler{files: map[string]*file{}, csp: ContentSecurityPolicy}
	for _, o := range formOrigins {
		u, err := url.Parse(o)
		if err != nil || u.Scheme != "https" || u.Host == "" || u.Scheme+"://"+u.Host != o || strings.ContainsAny(o, " ;,'*") {
			return nil, fmt.Errorf("web: a form origin must be https://host[:port], not %q", o)
		}
		h.csp = strings.Replace(h.csp, "form-action 'self'", "form-action 'self' "+o, 1)
	}
	err := fs.WalkDir(fsys, ".", func(name string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		// What go:embed leaves out is left out of a build on disk too:
		// Vite's manifest (.vite/) is not served.
		if base := path.Base(name); name != "." && (strings.HasPrefix(base, ".") || strings.HasPrefix(base, "_")) {
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			return nil
		}
		ext := path.Ext(name)
		ct, ok := types[ext]
		if !ok {
			return fmt.Errorf("web: %s: no content type is known for %q files", name, ext)
		}
		// Data is served only as a hashed file of the build: never a name a
		// page could be pointed at, nor one that changes under a cache.
		if ext == ".json" && !strings.HasPrefix(name, "assets/") {
			return fmt.Errorf("web: %s: a .json file is served only from assets/", name)
		}
		body, err := fs.ReadFile(fsys, name)
		if err != nil {
			return err
		}
		sum := sha256.Sum256(body)
		f := &file{name: name, contentType: ct, body: body, etag: `"` + hex.EncodeToString(sum[:16]) + `"`}
		switch {
		case name == "index.html":
			f.cache = cacheNever
		case strings.HasPrefix(name, "assets/"):
			f.cache = cacheImmutable
		default:
			f.cache = cacheRevalidate
		}
		if compressible[ext] {
			if gz := compress(body); len(gz) < len(body) {
				f.gzip = gz
			}
		}
		h.files[name] = f
		return nil
	})
	if err != nil {
		return nil, err
	}
	if h.index = h.files["index.html"]; h.index == nil {
		return nil, errors.New("web: the interface has no index.html")
	}
	switch n := bytes.Count(h.index.body, []byte(nonceMark)); n {
	case 0:
	case 1:
		before, after, _ := bytes.Cut(h.index.body, []byte(nonceMark))
		h.nonced = &[2][]byte{before, after}
	default:
		return nil, fmt.Errorf("web: index.html holds %s %d times, not once", nonceMark, n)
	}
	return h, nil
}

func compress(b []byte) []byte {
	var buf bytes.Buffer
	zw, _ := gzip.NewWriterLevel(&buf, gzip.BestCompression) // a valid level
	_, _ = zw.Write(b)                                       // writes to memory
	_ = zw.Close()
	return buf.Bytes()
}

// Names returns the paths of the files served, without the leading slash.
func (h *Handler) Names() []string {
	names := make([]string, 0, len(h.files))
	for n := range h.files {
		names = append(names, n)
	}
	return names
}

// ServeHTTP answers GET and HEAD:
//   - a file of the build by its path;
//   - index.html for an address of a screen, so that a direct link opens
//     it, and with 404 for an address outside the screens; the interface
//     routes on the client and says "not found" itself;
//   - 404 for a missing file under /assets/: a script of another build
//     must not be answered with a page.
//
// The paths of the API and of sign-in never reach it: the hub routes them
// first.
func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	hdr := w.Header()
	for k, v := range SecurityHeaders {
		hdr.Set(k, v)
	}
	hdr.Set("Content-Security-Policy", h.csp)
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		hdr.Set("Allow", "GET, HEAD")
		hdr.Set("Cache-Control", cacheNever)
		httpapi.WriteProblem(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	name := strings.TrimPrefix(r.URL.Path, "/")
	if f := h.files[name]; f != nil && name != "" {
		if f == h.index {
			h.serveIndex(w, r, http.StatusOK)
			return
		}
		h.serve(w, r, f, http.StatusOK)
		return
	}
	if strings.HasPrefix(name, "assets/") {
		hdr.Set("Cache-Control", cacheNever)
		http.Error(w, "no such file", http.StatusNotFound)
		return
	}
	first, _, _ := strings.Cut(name, "/")
	status := http.StatusOK
	// An empty first segment is a screen only for the root itself: "//x"
	// (sent as /%2F%2Fx) is outside the screens.
	if !screens[first] || first == "" && name != "" {
		status = http.StatusNotFound
	}
	h.serveIndex(w, r, status)
}

// serveIndex sends index.html. A build that marked the place gets a nonce
// of this response's own there and in style-src; it is never cached, as
// index.html never is.
func (h *Handler) serveIndex(w http.ResponseWriter, r *http.Request, status int) {
	if h.nonced == nil {
		h.serve(w, r, h.index, status)
		return
	}
	// 128 bits from the system's source, in base32: letters and digits,
	// all inside CSP's base64-value. rand.Text never fails.
	nonce := rand.Text()
	w.Header().Set("Content-Security-Policy", strings.Replace(h.csp, "style-src 'self'", "style-src 'self' 'nonce-"+nonce+"'", 1))
	hdr := w.Header()
	hdr.Set("Content-Type", h.index.contentType)
	hdr.Set("Cache-Control", cacheNever)
	// About 1 kB, sent whole and uncompressed: no Range, no condition and
	// no compressing per response.
	attr := `nonce="` + nonce + `"`
	hdr.Set("Content-Length", fmt.Sprint(len(h.nonced[0])+len(attr)+len(h.nonced[1])))
	w.WriteHeader(status)
	if r.Method != http.MethodHead {
		_, _ = w.Write(h.nonced[0])
		_, _ = io.WriteString(w, attr)
		_, _ = w.Write(h.nonced[1])
	}
}

func (h *Handler) serve(w http.ResponseWriter, r *http.Request, f *file, status int) {
	hdr := w.Header()
	hdr.Set("Content-Type", f.contentType)
	hdr.Set("Cache-Control", f.cache)
	body, etag := f.body, f.etag
	if f.gzip != nil {
		hdr.Add("Vary", "Accept-Encoding")
		if acceptsGzip(r) {
			hdr.Set("Content-Encoding", "gzip")
			body, etag = f.gzip, strings.TrimSuffix(f.etag, `"`)+`-gz"`
		}
	}
	if status != http.StatusOK {
		// ServeContent knows only 200, 206 and 304; a page of the
		// interface for an unknown address is sent whole.
		hdr.Set("Content-Length", fmt.Sprint(len(body)))
		w.WriteHeader(status)
		if r.Method != http.MethodHead {
			_, _ = w.Write(body)
		}
		return
	}
	if f.cache != cacheNever {
		hdr.Set("ETag", etag)
	}
	http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(body))
}

// acceptsGzip reports whether the request accepts gzip with a weight above
// zero.
func acceptsGzip(r *http.Request) bool {
	for _, v := range r.Header.Values("Accept-Encoding") {
		for _, part := range strings.Split(v, ",") {
			coding, params, _ := strings.Cut(strings.TrimSpace(part), ";")
			if !strings.EqualFold(strings.TrimSpace(coding), "gzip") {
				continue
			}
			q := strings.ReplaceAll(strings.ToLower(params), " ", "")
			return !strings.HasPrefix(q, "q=0") || strings.HasPrefix(q, "q=0.") && strings.Trim(q[4:], "0") != ""
		}
	}
	return false
}
