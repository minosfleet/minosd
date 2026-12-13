package upgradetargets

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"sync"
	"time"

	"github.com/minosfleet/minosd/internal/api/server"
)

// The Kubernetes versions an upgrade request of kind kubernetes may name
// come from one of two sources: the Kubernetes project's release markers
// (GET <base>/stable-<major>.<minor>.txt, the newest stable patch of one
// minor as one line of text, the files kubeadm reads for its version labels
// "stable-1.N"), read by the hub one per minor and kept for an hour; or the
// list "kubernetes" of the operator's versions file. A marker of a minor
// with no stable release yet answers 404: that minor offers nothing.

// DefaultKubernetesReleaseURL is where the Kubernetes project publishes its
// release markers.
const DefaultKubernetesReleaseURL = "https://dl.k8s.io/release"

// MaxMarkerBytes bounds the body of one release marker: "v1.37.3" is 7
// bytes, and the contract bounds a version to 64.
const MaxMarkerBytes = 64

// maxMarkers bounds the minors a Release holds at once: a cluster asks for
// MinorsAhead+1, and every cluster of a fleet for neighbouring ones.
const maxMarkers = 32

// ErrNoKubernetesList says that the source has no list of Kubernetes
// versions: a versions file without one.
var ErrNoKubernetesList = errors.New("upgradetargets: the versions file holds no list of Kubernetes versions")

// Minor is a Kubernetes minor version: its major and minor numbers.
type Minor struct{ Major, Minor int }

func (m Minor) String() string { return fmt.Sprintf("%d.%d", m.Major, m.Minor) }

// KubeSource gives Kubernetes versions.
type KubeSource interface {
	// KubernetesVersions returns stable Kubernetes versions, newest first,
	// that hold the newest patch of each of minors that has a stable
	// release (a file may hold more), or an error that wraps ErrNoList or
	// ErrNoKubernetesList when it has none to give. It may ask the release
	// markers, for up to FetchTimeout.
	KubernetesVersions(ctx context.Context, minors []Minor) (List, error)
}

// ParseMarker reads the body of the release marker of minor m: one stable
// version of that minor ("v1.37.3"), with white space around it at most.
// Anything else is refused: a marker is never taken for another minor, a
// pre-release or a text.
func ParseMarker(body []byte, m Minor) (string, error) {
	if len(body) > MaxMarkerBytes {
		return "", fmt.Errorf("upgradetargets: the release marker of %s is larger than %d bytes", m, MaxMarkerBytes)
	}
	v := string(bytes.TrimSpace(body))
	if !stable.MatchString(v) {
		return "", fmt.Errorf("upgradetargets: the release marker of %s is not a stable version", m)
	}
	p, _ := parse(v)
	if p.major != m.Major || p.minor != m.Minor {
		return "", fmt.Errorf("upgradetargets: the release marker of %s names another minor", m)
	}
	return v, nil
}

// FixedKube is a KubeSource that always gives the same list: for tests and
// the in-memory server.
type FixedKube struct {
	List List
}

// KubernetesVersions returns the fixed list.
func (f FixedKube) KubernetesVersions(context.Context, []Minor) (List, error) {
	l := f.List
	l.Versions = slices.Clone(l.Versions)
	return l, nil
}

// marker is what a Release holds of one minor.
type marker struct {
	// held says that a read succeeded; version is then the newest stable
	// patch, "" for a minor without a stable release (404).
	held     bool
	version  string
	readAt   time.Time
	failedAt time.Time
	lastErr  string
	inflight chan struct{}
}

// Release reads the release markers of the minors it is asked for, and
// keeps each for KeepFor. A read that fails is answered with the last good
// copy of that minor, marked stale, or with ErrNoList; the marker is not
// asked again for RetryAfter. One read per minor is in flight at a time,
// shared by every caller that waits for it, on a context of its own bounded
// by FetchTimeout: a caller that goes away stops waiting, never the read.
type Release struct {
	// Log, when set, gets one line per failed read of a marker.
	Log *slog.Logger

	base    string
	client  *http.Client
	now     func() time.Time
	timeout time.Duration

	mu      sync.Mutex
	markers map[Minor]*marker
}

// NewRelease returns the source of the release markers under base (a
// scheme, a host and a path, without the file name). transport nil uses the
// default. A redirect is followed only to the same scheme and host, at most
// twice.
func NewRelease(base string, transport http.RoundTripper) (*Release, error) {
	u, err := url.Parse(base)
	if err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") || u.RawQuery != "" || u.Fragment != "" || u.User != nil {
		return nil, fmt.Errorf("upgradetargets: the release markers' address %q is not an http(s) address without a query", base)
	}
	client := &http.Client{Transport: transport, Timeout: FetchTimeout, CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if len(via) > 2 || req.URL.Scheme != u.Scheme || req.URL.Host != u.Host {
			return errors.New("upgradetargets: the release markers redirected to another scheme or host, or too often")
		}
		return nil
	}}
	u.Path = trimSlash(u.Path)
	return &Release{base: u.String(), client: client, now: time.Now, timeout: FetchTimeout, markers: map[Minor]*marker{}}, nil
}

// validMinor bounds the minors a Release reads: a version's numbers as the
// contract writes them.
func validMinor(m Minor) bool {
	return m.Major >= 1 && m.Major <= 99 && m.Minor >= 0 && m.Minor <= 9999
}

// KubernetesVersions returns the newest stable patch of each of minors
// that has one, newest first.
func (r *Release) KubernetesVersions(ctx context.Context, minors []Minor) (List, error) {
	minors = slices.Clone(minors)
	slices.SortFunc(minors, func(a, b Minor) int { return cmpInt(a.Major*10000+a.Minor, b.Major*10000+b.Minor) })
	minors = slices.Compact(minors)
	for _, m := range minors {
		if !validMinor(m) {
			return List{}, fmt.Errorf("%w: %s is not a minor version", ErrNoList, m)
		}
	}
	if len(minors) > maxMarkers {
		return List{}, fmt.Errorf("%w: more than %d minors asked at once", ErrNoList, maxMarkers)
	}
	waited := map[Minor]bool{}
	for {
		r.mu.Lock()
		now := r.now()
		var waits []chan struct{}
		var started []Minor
		for _, m := range minors {
			e := r.entry(m, minors)
			switch {
			case e.held && now.Sub(e.readAt) < KeepFor:
				continue
			case waited[m] || (!e.failedAt.IsZero() && now.Sub(e.failedAt) < RetryAfter):
				continue
			}
			if e.inflight == nil {
				e.inflight = make(chan struct{})
				go r.read(context.WithoutCancel(ctx), m, e, e.inflight)
			}
			waits = append(waits, e.inflight)
			started = append(started, m)
		}
		if len(waits) == 0 {
			l, err := r.answer(minors, now)
			r.mu.Unlock()
			return l, err
		}
		r.mu.Unlock()
		for _, w := range waits {
			select {
			case <-w:
			case <-ctx.Done():
				return List{}, ctx.Err()
			}
		}
		for _, m := range started {
			waited[m] = true
		}
	}
}

// entry is the marker of m, made when there is none; the oldest marker not
// in flight and not asked now goes when the bound is reached.
func (r *Release) entry(m Minor, asked []Minor) *marker {
	if e, ok := r.markers[m]; ok {
		return e
	}
	if len(r.markers) >= maxMarkers {
		var oldest *Minor
		for k, e := range r.markers {
			if e.inflight != nil || slices.Contains(asked, k) {
				continue
			}
			if oldest == nil || e.readAt.Before(r.markers[*oldest].readAt) {
				k := k
				oldest = &k
			}
		}
		if oldest != nil {
			delete(r.markers, *oldest)
		}
	}
	e := &marker{}
	r.markers[m] = e
	return e
}

// answer is the list of the minors as held; r.mu is held.
func (r *Release) answer(minors []Minor, now time.Time) (List, error) {
	l := List{Source: server.TalosVersionSourceRelease}
	for _, m := range minors {
		e := r.markers[m]
		if e == nil || !e.held {
			text := ""
			if e != nil {
				text = e.lastErr
			}
			return List{}, fmt.Errorf("%w: the release marker of %s: %s", ErrNoList, m, text)
		}
		if l.ListedAt.IsZero() || e.readAt.Before(l.ListedAt) {
			l.ListedAt = e.readAt
		}
		if now.Sub(e.readAt) >= KeepFor {
			l.Stale = true
		}
		if e.version != "" {
			l.Versions = append(l.Versions, Patches(e.version)...)
		}
	}
	SortNewestFirst(l.Versions)
	return l, nil
}

// Patches are the stable versions of v's minor up to v: v1.37.0 to v1.37.3
// for v1.37.3. Kubernetes numbers its patches without a gap (the
// registry holds v1.X.0 to the marker's patch for every minor since 1.28),
// so the marker of a minor names all of them. A patch that were ever
// withdrawn is refused by the agent's signature check before any machine
// changes. At most MaxTargets, the newest; v itself when it is not a
// stable version.
func Patches(v string) []string {
	p, ok := parse(v)
	if !ok || p.pre || !stable.MatchString(v) {
		return []string{v}
	}
	low := max(0, p.patch-MaxTargets+1)
	out := make([]string, 0, p.patch-low+1)
	for n := p.patch; n >= low; n-- {
		out = append(out, fmt.Sprintf("v%d.%d.%d", p.major, p.minor, n))
	}
	return out
}

// read reads the marker of m once and records what came of it.
func (r *Release) read(ctx context.Context, m Minor, e *marker, done chan struct{}) {
	ctx, cancel := context.WithTimeout(ctx, r.timeout)
	defer cancel()
	version, err := r.fetch(ctx, m)
	r.mu.Lock()
	defer r.mu.Unlock()
	defer close(done)
	e.inflight = nil
	now := r.now()
	if err != nil {
		e.failedAt, e.lastErr = now, cut(err)
		if r.Log != nil {
			if e.held {
				r.Log.Warn("a Kubernetes release marker could not be read again: the last copy is answered, marked stale, and the marker is asked again in a minute",
					"minor", m.String(), "listedAt", e.readAt, "error", e.lastErr)
			} else {
				r.Log.Warn("a Kubernetes release marker could not be read: the Kubernetes upgrade targets answer 502 until it can be (it is asked again in a minute); give a hub with no way to it a kubernetes list in talos-versions-file",
					"minor", m.String(), "error", e.lastErr)
			}
		}
		return
	}
	e.failedAt, e.lastErr = time.Time{}, ""
	e.held, e.version, e.readAt = true, version, now
}

// fetch reads the marker of m: its version, or "" when the minor has no
// stable release (404).
func (r *Release) fetch(ctx context.Context, m Minor) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, fmt.Sprintf("%s/stable-%d.%d.txt", r.base, m.Major, m.Minor), nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Accept", "text/plain")
	resp, err := r.client.Do(req)
	if err != nil {
		return "", fmt.Errorf("upgradetargets: reading the release marker of %s: %w", m, err)
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusNotFound:
		return "", nil
	default:
		return "", fmt.Errorf("upgradetargets: the release marker of %s answered %d", m, resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, MaxMarkerBytes+1))
	if err != nil {
		return "", fmt.Errorf("upgradetargets: reading the release marker of %s: %w", m, err)
	}
	return ParseMarker(body, m)
}

// SourceOf is where k reads its versions, as an answer names it.
func SourceOf(k KubeSource) server.TalosVersionSource {
	switch v := k.(type) {
	case *File:
		return server.TalosVersionSourceFile
	case FixedKube:
		return v.List.Source
	}
	return server.TalosVersionSourceRelease
}
