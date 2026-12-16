package hub

import (
	"container/list"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/netip"
	"path"
	"strings"
	"sync"
	"time"

	"golang.org/x/time/rate"

	"github.com/minosfleet/minosd/internal/api/httpapi"
	"github.com/minosfleet/minosd/internal/attach"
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
// whatever the reason. Otherwise answer only the rate limit, a hub that
// cannot serve links now, and a run's requests on a link it claimed: 409
// for a request its run did not sign, 400 for a claim or report of
// another form, 413 for a body over 4 KiB.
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

// attachFetch serves GET /attach/<value>, and a run's POST
// /attach/<value>/claim and /attach/<value>/progress. It reads the path as
// sent, the body of a POST and the run's two headers, nothing else of the
// request: no query parameter, no header but those that name the client
// for the audit log. It never redirects.
type attachFetch struct {
	srv    *apiserver.Server
	log    *slog.Logger
	limits *sourceLimits
	// reports holds the limits of progress reports, apart from fetches:
	// a run reports a few steps.
	reports *sourceLimits
}

// The ends of a run's requests on a link, and the largest body either
// takes.
const (
	claimSuffix    = "/claim"
	progressSuffix = "/progress"
	runBodyMax     = 4 << 10
	reportsBurst   = 20
)

func (a *attachFetch) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	obs.SetOperation(r.Context(), fetchOperation)
	h := w.Header()
	h.Set("Cache-Control", "no-store")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("X-Robots-Tag", "noindex, nofollow")
	source, userAgent := auth.RequestClient(r.Context())
	// The path as the client sent it: a value written with escapes keeps
	// them here, and is not of the form of a value the hub issued.
	escaped := r.URL.EscapedPath()
	value, ok := strings.CutPrefix(escaped, apiserver.AttachLinkPath)
	limits := a.limits
	if ok && r.Method == http.MethodPost && strings.HasSuffix(value, progressSuffix) && a.reports != nil {
		limits = a.reports
	}
	if !limits.allow(source) {
		h.Set("Retry-After", "60")
		httpapi.WriteProblem(w, http.StatusTooManyRequests, "too many fetches of attach links from this address; wait a minute")
		return
	}
	if !ok {
		refuseFetch(w)
		return
	}
	who := apiserver.Fetcher{SourceAddress: source, UserAgent: userAgent, RequestID: obs.RequestID(r.Context())}
	var run *apiserver.RunRequest
	if r.Method == http.MethodPost {
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, runBodyMax))
		if err != nil {
			httpapi.WriteProblem(w, http.StatusRequestEntityTooLarge, "a run's request on an attach link is at most 4 KiB")
			return
		}
		run = &apiserver.RunRequest{Method: r.Method, Path: escaped, Header: r.Header, Body: body}
	}
	switch {
	case r.Method == http.MethodPost && strings.HasSuffix(value, claimSuffix):
		a.claim(w, r, strings.TrimSuffix(value, claimSuffix), run, who)
		return
	case r.Method == http.MethodPost && strings.HasSuffix(value, progressSuffix):
		a.progress(w, r, strings.TrimSuffix(value, progressSuffix), run, who)
		return
	case r.Method != http.MethodGet:
		refuseFetch(w)
		return
	}
	if r.Header.Get(attach.RunTimeHeader) != "" || r.Header.Get(attach.RunSignatureHeader) != "" {
		// A run signs its GET; the signature covers no body.
		run = &apiserver.RunRequest{Method: r.Method, Path: escaped, Header: r.Header}
	}
	who.Run = run
	manifest, err := a.srv.FetchAttachLink(r.Context(), value, who)
	var claimed *apiserver.ClaimedError
	switch {
	case errors.As(err, &claimed):
		httpapi.WriteProblem(w, http.StatusConflict, claimed.Error())
		return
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

// claim answers a run's claim of a link.
func (a *attachFetch) claim(w http.ResponseWriter, r *http.Request, value string, run *apiserver.RunRequest, who apiserver.Fetcher) {
	answer, err := a.srv.ClaimAttachLink(r.Context(), value, *run, who)
	if a.runError(w, err) {
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(answer)
}

// progress keeps a step a run reports.
func (a *attachFetch) progress(w http.ResponseWriter, r *http.Request, value string, run *apiserver.RunRequest, who apiserver.Fetcher) {
	if a.runError(w, a.srv.ReportAttachProgress(r.Context(), value, *run, who)) {
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// runError writes the answer to a run's request that failed, and says
// whether it did.
func (a *attachFetch) runError(w http.ResponseWriter, err error) bool {
	var claimed *apiserver.ClaimedError
	switch {
	case err == nil:
		return false
	case errors.As(err, &claimed):
		httpapi.WriteProblem(w, http.StatusConflict, claimed.Error())
	case errors.Is(err, apiserver.ErrRunSignature):
		httpapi.WriteProblem(w, http.StatusBadRequest, err.Error())
	case errors.Is(err, apiserver.ErrBadAttachRequest):
		httpapi.WriteProblem(w, http.StatusBadRequest, "not a claim or a report of the attach line this hub takes")
	case errors.Is(err, apiserver.ErrAttachLinkUnavailable):
		w.Header().Set("Retry-After", "30")
		httpapi.WriteProblem(w, http.StatusServiceUnavailable, "attach links cannot be served now; try it again")
	default:
		refuseFetch(w)
	}
	return true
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
