package hub

import (
	"container/list"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"errors"
	"log/slog"
	"net/http"
	"net/netip"
	"path"
	"strings"
	"sync"
	"time"

	"golang.org/x/time/rate"

	"github.com/minosfleet/minosd/internal/api/httpapi"
	"github.com/minosfleet/minosd/internal/auth"
	"github.com/minosfleet/minosd/internal/hub/apiserver"
	"github.com/minosfleet/minosd/internal/obs"
)

// fetchOperation names a fetch of an attach link in the logs, the metrics
// and the traces. The path is never named: it is the link.
const fetchOperation = "fetchAttachLink"

// attachRefusal is the one answer to every fetch refused for its link, its
// path or its method: an unknown, used, expired or revoked link, a path that
// is not a link, another method. The same status and the same bytes,
// whatever the reason. Only the rate limit and a hub that cannot serve links
// now answer otherwise.
const attachRefusal = "no such attach link: it may have been used, revoked or have expired; create a new one"

// The limits of fetches per source address: a burst of fetchBurst, then one
// every fetchEvery. A person fetches a link once; a few retries fit. The
// limits of at most fetchSources sources are held.
const (
	fetchEvery   = 6 * time.Second
	fetchBurst   = 5
	fetchSources = 10000
)

// isAttachPath reports whether a request is for the fetch of an attach
// link: its path, made clean, starts with /attach/. A path that only
// becomes one once cleaned ("//attach/x", "/a/../attach/x") is answered
// here as well, and never redirected: a redirect would put the link into a
// Location header and into the next request.
//
// "/attach" alone is the console's page.
func isAttachPath(r *http.Request) bool {
	p := r.URL.Path
	if p == "" {
		return false
	}
	clean := path.Clean(p)
	return strings.HasPrefix(clean, apiserver.AttachLinkPath) || clean+"/" == apiserver.AttachLinkPath && p != clean
}

// withAttachLinks serves the fetch of attach links in front of next.
func withAttachLinks(next http.Handler, fetch http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if isAttachPath(r) {
			fetch.ServeHTTP(w, r)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// attachFetch serves GET /attach/<value>. It reads the path as sent and
// nothing else of the request: no query parameter, no header but those that
// name the client for the audit log. It never redirects.
type attachFetch struct {
	srv    *apiserver.Server
	log    *slog.Logger
	limits *sourceLimits
}

func (a *attachFetch) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	obs.SetOperation(r.Context(), fetchOperation)
	h := w.Header()
	h.Set("Cache-Control", "no-store")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("X-Robots-Tag", "noindex, nofollow")
	source, userAgent := auth.RequestClient(r.Context())
	if !a.limits.allow(source) {
		h.Set("Retry-After", "60")
		httpapi.WriteProblem(w, http.StatusTooManyRequests, "too many fetches of attach links from this address; wait a minute")
		return
	}
	// The path as the client sent it: a value written with escapes keeps
	// them here, and is not of the form of a value the hub issued.
	value, ok := strings.CutPrefix(r.URL.EscapedPath(), apiserver.AttachLinkPath)
	if r.Method != http.MethodGet || !ok {
		refuseFetch(w)
		return
	}
	manifest, err := a.srv.FetchAttachLink(r.Context(), value, apiserver.Fetcher{SourceAddress: source, UserAgent: userAgent, RequestID: obs.RequestID(r.Context())})
	switch {
	case errors.Is(err, apiserver.ErrAttachLinkUnavailable):
		h.Set("Retry-After", "30")
		httpapi.WriteProblem(w, http.StatusServiceUnavailable, "attach links cannot be served now; the link was not used, try it again")
		return
	case err != nil:
		refuseFetch(w)
		return
	}
	h.Set("Content-Type", "application/yaml")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(manifest)
}

// refuseFetch writes the one refusal.
func refuseFetch(w http.ResponseWriter) {
	httpapi.WriteProblem(w, http.StatusNotFound, attachRefusal)
}

// sourceLimits holds a rate limiter per source, for at most fetchSources
// sources at once. A source is an IPv4 address, or the /64 of an IPv6
// address: one host commonly holds a whole /64. When the table is full, the
// source seen least recently gives its place up, so that a new address is
// never refused for want of room; finding it takes no scan.
type sourceLimits struct {
	mu    sync.Mutex
	now   func() time.Time
	burst int
	max   int
	held  map[string]*list.Element // of *heldLimit, the least recently seen first
	order *list.List
}

type heldLimit struct {
	source string
	limit  *rate.Limiter
}

// newSourceLimits returns the limits; burst 0 is fetchBurst.
func newSourceLimits(burst int) *sourceLimits {
	if burst <= 0 {
		burst = fetchBurst
	}
	return &sourceLimits{now: time.Now, burst: burst, max: fetchSources, held: map[string]*list.Element{}, order: list.New()}
}

// sourceKey is what a source address is limited under.
func sourceKey(addr string) string {
	ip, err := netip.ParseAddr(addr)
	if err != nil {
		return addr
	}
	ip = ip.Unmap()
	if ip.Is4() {
		return ip.String()
	}
	p, err := ip.WithZone("").Prefix(64)
	if err != nil {
		return addr
	}
	return p.String()
}

func (s *sourceLimits) allow(source string) bool {
	key := sourceKey(source)
	s.mu.Lock()
	defer s.mu.Unlock()
	e, ok := s.held[key]
	if ok {
		s.order.MoveToBack(e)
	} else {
		if s.order.Len() >= s.max {
			oldest := s.order.Front()
			delete(s.held, oldest.Value.(*heldLimit).source)
			s.order.Remove(oldest)
		}
		e = s.order.PushBack(&heldLimit{source: key, limit: rate.NewLimiter(rate.Every(fetchEvery), s.burst)})
		s.held[key] = e
	}
	return e.Value.(*heldLimit).limit.AllowN(s.now(), 1)
}

// tlsPin returns the pin of the certificate of a key pair as curl's
// --pinnedpubkey takes it: sha256// and the base64 of the SHA-256 of the
// leaf's public key.
func tlsPin(certFile, keyFile string) (string, error) {
	pair, err := tls.LoadX509KeyPair(certFile, keyFile)
	if err != nil {
		return "", err
	}
	if len(pair.Certificate) == 0 {
		return "", errors.New("the certificate file holds no certificate")
	}
	leaf, err := x509.ParseCertificate(pair.Certificate[0])
	if err != nil {
		return "", err
	}
	return spkiPin(leaf), nil
}

func spkiPin(cert *x509.Certificate) string {
	sum := sha256.Sum256(cert.RawSubjectPublicKeyInfo)
	return "sha256//" + base64.StdEncoding.EncodeToString(sum[:])
}
