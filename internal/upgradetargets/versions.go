// Package upgradetargets gives the hub the Talos versions an upgrade request
// may name for a cluster, and the checks the hub can make of each from what
// it holds (Targets).
//
// The versions come from one of two sources: the image factory's list
// (GET <factory>/versions, a JSON array of version strings, pre-releases
// included), read by the hub and kept for an hour; or a file that the hub's
// operator gives a hub with no way to the factory: either of the same shape,
// or an object {"talos": [...], "kubernetes": [...]} whose lists have that
// shape, the second optional (kubeversions.go says where Kubernetes versions
// come from otherwise). Only stable versions are kept. Nothing here is ever
// written.
package upgradetargets

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/minosfleet/minosd/internal/api/server"
)

// DefaultFactoryURL is the public image factory.
const DefaultFactoryURL = "https://factory.talos.dev"

// Bounds of a list, from the factory or from a file.
const (
	// MaxListBytes bounds the body of the factory's answer and the file.
	// The factory's list held 119 entries of about 15 bytes on 2026-12-03.
	MaxListBytes = 1 << 20
	// MaxEntries bounds the entries of a list.
	MaxEntries = 10_000
	// maxVersionLen bounds one entry, as the contract bounds a version.
	maxVersionLen = 64
)

// FetchTimeout bounds one request to the factory.
const FetchTimeout = 10 * time.Second

// KeepFor is how long a list read from the factory is used before it is
// read again.
const KeepFor = time.Hour

// RetryAfter is how long after a failed read of the factory, or of a
// changed file, the source answers from what it holds before it tries again.
const RetryAfter = time.Minute

// ErrNoList says that the source could not read its list and holds no
// earlier copy. Its text names no value of the factory's answer.
var ErrNoList = errors.New("upgradetargets: the list of Talos versions could not be read and no earlier copy is held")

// ErrNoStable says that a list holds no stable version.
var ErrNoStable = errors.New("upgradetargets: the list holds no stable Talos version")

// maxErrText bounds the text of a failure kept and logged: an error of the
// HTTP client may carry a long address or a part of an answer.
const maxErrText = 256

// cut returns the error's text, at most maxErrText bytes.
func cut(err error) string {
	t := err.Error()
	if len(t) > maxErrText {
		t = t[:maxErrText] + "..."
	}
	return t
}

// List is a list of stable Talos versions as a source holds it.
type List struct {
	// Versions are the stable versions, each once, newest first.
	Versions []string
	Source   server.TalosVersionSource
	// ListedAt is when the list was read from the factory, or when the
	// file was last changed.
	ListedAt time.Time
	// Stale says that a later read failed: this is the last good copy.
	Stale bool
}

// Source gives the list of Talos versions.
type Source interface {
	// Versions returns the list, or ErrNoList (wrapped) when there is none.
	// It may ask the factory, for up to FetchTimeout.
	Versions(ctx context.Context) (List, error)
}

// stable is a stable Talos version: "v" and three numbers without leading
// zeros.
var stable = regexp.MustCompile(`^v(0|[1-9][0-9]{0,8})\.(0|[1-9][0-9]{0,8})\.(0|[1-9][0-9]{0,8})$`)

// version is a parsed version; pre is true for a pre-release, which sorts
// before the release of the same numbers.
type version struct {
	major, minor, patch int
	pre                 bool
}

// anyVersion is a version as a machine may run it: "v" (optional), three
// numbers and an optional pre-release or build suffix.
var anyVersion = regexp.MustCompile(`^v?(0|[1-9][0-9]{0,8})\.(0|[1-9][0-9]{0,8})\.(0|[1-9][0-9]{0,8})([-+].*)?$`)

func parse(s string) (version, bool) {
	m := anyVersion.FindStringSubmatch(s)
	if m == nil {
		return version{}, false
	}
	n := func(x string) int { v, _ := strconv.Atoi(x); return v }
	return version{major: n(m[1]), minor: n(m[2]), patch: n(m[3]), pre: len(m[4]) > 0 && m[4][0] == '-'}, true
}

// compare orders versions: numbers first, then a pre-release before its
// release.
func compare(a, b version) int {
	switch {
	case a.major != b.major:
		return cmpInt(a.major, b.major)
	case a.minor != b.minor:
		return cmpInt(a.minor, b.minor)
	case a.patch != b.patch:
		return cmpInt(a.patch, b.patch)
	case a.pre == b.pre:
		return 0
	case a.pre:
		return -1
	}
	return 1
}

func cmpInt(a, b int) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

// ParseList reads a list of versions in the factory's shape: a JSON array of
// strings. It keeps the stable versions, each once, newest first, and drops
// every other entry (pre-releases, and strings that are not versions). A
// body that is not such an array, holds more than MaxEntries entries, or
// holds no stable version is refused: an empty list is a failed read, never
// a list that offers nothing.
func ParseList(body []byte) ([]string, error) {
	if len(body) > MaxListBytes {
		return nil, fmt.Errorf("upgradetargets: the list is larger than %d bytes", MaxListBytes)
	}
	var raw []json.RawMessage
	if err := json.Unmarshal(body, &raw); err != nil {
		return nil, errors.New("upgradetargets: the list is not a JSON array")
	}
	if len(raw) > MaxEntries {
		return nil, fmt.Errorf("upgradetargets: the list has more than %d entries", MaxEntries)
	}
	seen := map[string]bool{}
	var out []string
	for _, r := range raw {
		var s string
		if err := json.Unmarshal(r, &s); err != nil {
			return nil, errors.New("upgradetargets: an entry of the list is not a string")
		}
		if len(s) > maxVersionLen || !stable.MatchString(s) || seen[s] {
			continue
		}
		seen[s] = true
		out = append(out, s)
	}
	if len(out) == 0 {
		return nil, ErrNoStable
	}
	SortNewestFirst(out)
	return out, nil
}

// SortNewestFirst sorts stable versions newest first.
func SortNewestFirst(vs []string) {
	slices.SortFunc(vs, func(a, b string) int {
		pa, _ := parse(a)
		pb, _ := parse(b)
		return compare(pb, pa)
	})
}

// Fixed is a source that always gives the same list: for tests and the
// in-memory server.
type Fixed struct {
	List List
}

// Versions returns the fixed list.
func (f Fixed) Versions(context.Context) (List, error) {
	l := f.List
	l.Versions = slices.Clone(l.Versions)
	return l, nil
}

// Factory reads the image factory's list and keeps it for KeepFor. A read
// that fails is answered with the last good copy, marked stale, or with
// ErrNoList; the factory is not asked again for RetryAfter. One read is in
// flight at a time, shared by every caller that waits for it, and it runs on
// a context of its own, bounded by FetchTimeout: a caller that goes away
// stops waiting, never the read, and is never counted as a failure.
type Factory struct {
	// Log, when set, gets one line per failed read of the factory.
	Log *slog.Logger

	url     string
	client  *http.Client
	now     func() time.Time
	timeout time.Duration

	mu       sync.Mutex
	held     *List
	failedAt time.Time
	lastErr  string
	inflight chan struct{}
}

// NewFactory returns the source of the factory at base (its scheme, host and
// optional path, without /versions). transport nil uses the default. A
// redirect is followed only to the same scheme and host, at most twice.
func NewFactory(base string, transport http.RoundTripper) (*Factory, error) {
	u, err := url.Parse(base)
	if err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") || u.RawQuery != "" || u.Fragment != "" || u.User != nil {
		return nil, fmt.Errorf("upgradetargets: the factory's address %q is not an http(s) address without a query", base)
	}
	client := &http.Client{Transport: transport, Timeout: FetchTimeout, CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if len(via) > 2 || req.URL.Scheme != u.Scheme || req.URL.Host != u.Host {
			return errors.New("upgradetargets: the factory redirected to another scheme or host, or too often")
		}
		return nil
	}}
	u.Path = trimSlash(u.Path) + "/versions"
	return &Factory{url: u.String(), client: client, now: time.Now, timeout: FetchTimeout}, nil
}

func trimSlash(p string) string {
	for len(p) > 0 && p[len(p)-1] == '/' {
		p = p[:len(p)-1]
	}
	return p
}

// Versions returns the list, reading it from the factory when the held copy
// is older than KeepFor. It waits for the read at most as long as ctx lets
// it, and then returns ctx's error.
func (f *Factory) Versions(ctx context.Context) (List, error) {
	waited := false
	for {
		f.mu.Lock()
		now := f.now()
		switch {
		case f.held != nil && now.Sub(f.held.ListedAt) < KeepFor:
			l := f.copyHeld()
			f.mu.Unlock()
			return l, nil
		case waited || (!f.failedAt.IsZero() && now.Sub(f.failedAt) < RetryAfter):
			l, err := f.fallback()
			f.mu.Unlock()
			return l, err
		}
		if f.inflight == nil {
			f.inflight = make(chan struct{})
			go f.read(context.WithoutCancel(ctx), f.inflight)
		}
		done := f.inflight
		f.mu.Unlock()
		select {
		case <-done:
			waited = true
		case <-ctx.Done():
			return List{}, ctx.Err()
		}
	}
}

// read reads the factory once and records what came of it.
func (f *Factory) read(ctx context.Context, done chan struct{}) {
	ctx, cancel := context.WithTimeout(ctx, f.timeout)
	defer cancel()
	versions, err := f.fetch(ctx)
	f.mu.Lock()
	defer f.mu.Unlock()
	defer close(done)
	f.inflight = nil
	now := f.now()
	if err != nil {
		f.failedAt, f.lastErr = now, cut(err)
		if f.Log != nil {
			if f.held != nil {
				f.Log.Warn("the list of Talos versions could not be read again from the image factory: the last copy is answered, marked stale, and the factory is asked again in a minute",
					"listedAt", f.held.ListedAt, "error", f.lastErr)
			} else {
				f.Log.Warn("the list of Talos versions could not be read from the image factory: the upgrade targets answer 502 until it can be (it is asked again in a minute); give talos-versions-file to a hub with no way to it",
					"error", f.lastErr)
			}
		}
		return
	}
	f.failedAt, f.lastErr = time.Time{}, ""
	f.held = &List{Versions: versions, Source: server.TalosVersionSourceFactory, ListedAt: now}
}

func (f *Factory) copyHeld() List {
	l := *f.held
	l.Versions = slices.Clone(l.Versions)
	return l
}

func (f *Factory) fallback() (List, error) {
	if f.held == nil {
		return List{}, fmt.Errorf("%w: %s", ErrNoList, f.lastErr)
	}
	l := f.copyHeld()
	l.Stale = true
	return l, nil
}

func (f *Factory) fetch(ctx context.Context) ([]string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, f.url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	resp, err := f.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("upgradetargets: reading the factory's versions: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("upgradetargets: the factory answered %d to its versions", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, MaxListBytes+1))
	if err != nil {
		return nil, fmt.Errorf("upgradetargets: reading the factory's versions: %w", err)
	}
	return ParseList(body)
}

// File reads a list from a file of the factory's shape, or an object with
// a list of Talos versions and, optionally, one of Kubernetes versions
// (ParseFile), again whenever its modification time or size changes. A file that cannot be read, is not a
// list or holds no stable version after a good read is answered with the
// last good copy, marked stale; the failure is logged once.
type File struct {
	// Log, when set, gets one line per failed read of a changed file.
	Log *slog.Logger

	path string
	now  func() time.Time

	mu   sync.Mutex
	held *List
	// kube is the file's list of Kubernetes versions; nil when it has none.
	kube     []string
	heldMod  time.Time
	heldSize int64
	failedAt time.Time
	lastErr  string
}

// NewFile reads the file at path once and refuses it when it is not a list
// with a stable version: an operator's mistake is said at the hub's start.
func NewFile(path string) (*File, error) {
	f := &File{path: path, now: time.Now}
	if err := f.read(); err != nil {
		return nil, err
	}
	return f, nil
}

func (f *File) read() error {
	st, err := os.Stat(f.path)
	if err != nil {
		return fmt.Errorf("upgradetargets: talos-versions-file: %w", err)
	}
	if !st.Mode().IsRegular() {
		return fmt.Errorf("upgradetargets: talos-versions-file %s is not a regular file", f.path)
	}
	if f.held != nil && st.ModTime().Equal(f.heldMod) && st.Size() == f.heldSize {
		return nil
	}
	fh, err := os.Open(f.path)
	if err != nil {
		return fmt.Errorf("upgradetargets: talos-versions-file: %w", err)
	}
	defer fh.Close()
	body, err := io.ReadAll(io.LimitReader(fh, MaxListBytes+1))
	if err != nil {
		return fmt.Errorf("upgradetargets: talos-versions-file: %w", err)
	}
	versions, kube, err := ParseFile(bytes.TrimSpace(body))
	if err != nil {
		return fmt.Errorf("talos-versions-file %s: %w", f.path, err)
	}
	f.held = &List{Versions: versions, Source: server.TalosVersionSourceFile, ListedAt: st.ModTime().UTC()}
	f.kube = kube
	f.heldMod, f.heldSize = st.ModTime(), st.Size()
	return nil
}

// Versions returns the file's list, read again when the file changed.
func (f *File) Versions(context.Context) (List, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	l, err := f.current()
	if err != nil {
		return List{}, err
	}
	l.Versions = slices.Clone(f.held.Versions)
	return l, nil
}

// KubernetesVersions returns the file's list of Kubernetes versions, all of
// them whatever minors are asked, read again when the file changed;
// ErrNoKubernetesList when the file holds none.
func (f *File) KubernetesVersions(context.Context, []Minor) (List, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	l, err := f.current()
	if err != nil {
		return List{}, err
	}
	if f.kube == nil {
		return List{}, ErrNoKubernetesList
	}
	l.Versions = slices.Clone(f.kube)
	return l, nil
}

// current reads the file again when it changed and returns the list's
// source, time and staleness, without versions; f.mu is held.
func (f *File) current() (List, error) {
	now := f.now()
	stale := false
	if f.failedAt.IsZero() || now.Sub(f.failedAt) >= RetryAfter {
		if err := f.read(); err != nil {
			if f.lastErr == "" && f.Log != nil {
				f.Log.Warn("talos-versions-file could not be read again: the last good copy is answered, marked stale, until it can be", "file", f.path, "error", cut(err))
			}
			f.failedAt, f.lastErr = now, cut(err)
			stale = true
		} else {
			f.failedAt, f.lastErr = time.Time{}, ""
		}
	} else {
		stale = true
	}
	if f.held == nil {
		return List{}, fmt.Errorf("%w: %s", ErrNoList, f.lastErr)
	}
	l := *f.held
	l.Versions = nil
	l.Stale = stale
	return l, nil
}

// ParseFile reads an operator's versions file: a list in the factory's
// shape (ParseList), which gives Talos versions only (kube is nil), or an
// object {"talos": [...], "kubernetes": [...]} whose lists are read as
// ParseList reads one. "talos" must be there; "kubernetes" may be left out
// (kube is then nil); any other key is refused, so that a misspelt one is
// said at the hub's start instead of being a list that is not used.
func ParseFile(body []byte) (talos, kube []string, err error) {
	if len(body) > MaxListBytes {
		return nil, nil, fmt.Errorf("upgradetargets: the list is larger than %d bytes", MaxListBytes)
	}
	if t := bytes.TrimSpace(body); len(t) == 0 || t[0] != '{' {
		talos, err = ParseList(body)
		return talos, nil, err
	}
	var obj struct {
		Talos      json.RawMessage `json:"talos"`
		Kubernetes json.RawMessage `json:"kubernetes"`
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&obj); err != nil {
		return nil, nil, errors.New("upgradetargets: the file is neither a JSON array nor an object of the keys talos and kubernetes")
	}
	if dec.More() {
		return nil, nil, errors.New("upgradetargets: the file holds more than one JSON value")
	}
	if obj.Talos == nil {
		return nil, nil, errors.New("upgradetargets: the file's object has no list talos")
	}
	if talos, err = ParseList(obj.Talos); err != nil {
		return nil, nil, fmt.Errorf("talos: %w", err)
	}
	if obj.Kubernetes != nil {
		if kube, err = ParseList(obj.Kubernetes); err != nil {
			return nil, nil, fmt.Errorf("kubernetes: %w", err)
		}
	}
	return talos, kube, nil
}
