// Package agentsig reads the signature bundle of an agent image. The hub
// reads its manage image's (agent-manage-image), which it relays to an agent
// in an agent update; minosctl reads the bundle of the image it applies at
// attach and manage on, and checks it itself. The hub does not judge the bundle: the agent checks it
// against the Sigstore root built into it, and the hub, which could relay
// anything, is not trusted to. What the hub holds to is the form: a Sigstore
// bundle of at most agentimage.MaxBundle bytes, picked among the image's
// referrers as the one cosign's image signature is.
//
// Two sources: the registry (OCI referrers of the image's digest, falling
// back to the sha256-<hex> tag where the registry has no referrers API, as
// ghcr.io does; an anonymous pull, bounded in time and size), or a file the
// operator gives (agent-manage-image-bundle-file) for a registry that
// serves no referrers or a hub without a way out. Neither is ever written.
package agentsig

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"sync"
	"time"

	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/google/go-containerregistry/pkg/name"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/remote"

	"github.com/minosfleet/minosd/internal/agentimage"
	"github.com/minosfleet/minosd/internal/ocisig"
)

// What a cosign 3 image signature is among an image's referrers
// (internal/ocisig).
const (
	BundleType          = ocisig.BundleType
	predicateAnnotation = ocisig.PredicateAnnotation
	SignPredicate       = ocisig.SignPredicate
	createdAnnotation   = ocisig.CreatedAnnotation
)

// FetchTimeout bounds one fetch from the registry.
const FetchTimeout = 30 * time.Second

// retryAfter is how long a failed fetch is answered from memory before
// the registry is asked again.
const retryAfter = time.Minute

// Errors a caller tells apart; their text names no value of the registry's
// answers.
var (
	ErrNoImage     = errors.New("agentsig: this hub has no manage image of the agent (agent-manage-image)")
	ErrNoSignature = ocisig.ErrNoSignature
	ErrTooLarge    = ocisig.ErrTooLarge
	ErrNotBundle   = ocisig.ErrNotBundle
)

// Source gives the bundle of the hub's manage image.
type Source interface {
	// Bundle returns the bundle, or why there is none; it may ask the
	// registry, for up to FetchTimeout.
	Bundle(ctx context.Context) ([]byte, error)
	// Peek returns what is known now without waiting: the bundle, or why
	// there is none; known is false when nothing is known yet, and then a
	// fetch is started in the background. It is what a store transaction
	// asks.
	Peek() (bundle []byte, err error, known bool)
}

// New returns the source of the hub's configuration: the file when one is
// given (read now, and refused now if it is not a bundle), the registry
// otherwise; nil when the hub has no manage image.
func New(image, file string, transport http.RoundTripper) (Source, error) {
	if image == "" {
		if file != "" {
			return nil, errors.New("agent-manage-image-bundle-file needs agent-manage-image")
		}
		return nil, nil
	}
	if agentimage.Valid(image) != nil {
		return nil, agentimage.ErrNotPinned
	}
	if file != "" {
		b, err := ReadFile(file)
		if err != nil {
			return nil, err
		}
		return fixed(b), nil
	}
	return NewRegistry(image, transport), nil
}

// fixed is a bundle the operator gave, or one the hub already holds.
type fixed []byte

// Given is the source of a bundle the hub already holds: the one it read
// and checked when it resolved its own manage image.
func Given(b []byte) Source { return fixed(bytes.Clone(b)) }

func (f fixed) Bundle(context.Context) ([]byte, error) { return bytes.Clone(f), nil }

func (f fixed) Peek() ([]byte, error, bool) { return bytes.Clone(f), nil, true }

// ReadFile reads an operator's bundle file: a Sigstore bundle of at most
// agentimage.MaxBundle bytes.
func ReadFile(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("agent-manage-image-bundle-file: %w", err)
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, agentimage.MaxBundle+1))
	if err != nil {
		return nil, fmt.Errorf("agent-manage-image-bundle-file: %w", err)
	}
	if err := form(b); err != nil {
		return nil, fmt.Errorf("agent-manage-image-bundle-file: %w", err)
	}
	return b, nil
}

// form holds a bundle to what the hub relays: a JSON object of the bundle
// media type, within the size.
func form(b []byte) error { return ocisig.Form(b, agentimage.MaxBundle) }

// Registry reads the bundle from the registry of the image, and keeps it:
// the image is pinned by digest, and its signature does not change.
type Registry struct {
	image     string
	transport http.RoundTripper
	now       func() time.Time

	// mu guards the fields below and is never held across a fetch: Peek,
	// which a store transaction asks, never waits on the registry.
	mu       sync.Mutex
	bundle   []byte
	failed   error
	failedAt time.Time
	// inflight is closed when the fetch that is going ends; nil when none
	// is going. At most one fetch goes at a time.
	inflight chan struct{}
}

// NewRegistry returns the registry source of image; transport nil is
// go-containerregistry's default (the proxy of the environment).
func NewRegistry(image string, transport http.RoundTripper) *Registry {
	if transport == nil {
		transport = remote.DefaultTransport
	}
	return &Registry{image: image, transport: transport, now: time.Now}
}

// known answers from memory: the kept bundle, or the kept failure of the
// last minute. Called with mu held.
func (r *Registry) known() ([]byte, error, bool) {
	switch {
	case r.bundle != nil:
		return bytes.Clone(r.bundle), nil, true
	case r.failed != nil && r.now().Sub(r.failedAt) < retryAfter:
		return nil, r.failed, true
	}
	return nil, nil, false
}

// start begins a fetch unless one is going, and returns the channel closed
// when the going fetch ends. Called with mu held. The fetch has its own
// deadline (FetchTimeout) and no caller's context: a caller that goes
// away does not end it, and its end is never kept as the registry's.
func (r *Registry) start() chan struct{} {
	if r.inflight != nil {
		return r.inflight
	}
	done := make(chan struct{})
	r.inflight = done
	go func() {
		b, err := r.fetch(context.Background())
		r.mu.Lock()
		if err != nil {
			r.failed, r.failedAt = err, r.now()
		} else {
			r.bundle, r.failed = b, nil
		}
		r.inflight = nil
		r.mu.Unlock()
		close(done)
	}()
	return done
}

// Bundle returns the bundle, fetching it once; a failure is answered from
// memory for a minute. It waits for the fetch only until ctx ends.
func (r *Registry) Bundle(ctx context.Context) ([]byte, error) {
	r.mu.Lock()
	if b, err, ok := r.known(); ok {
		r.mu.Unlock()
		return b, err
	}
	done := r.start()
	r.mu.Unlock()
	select {
	case <-done:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if b, err, ok := r.known(); ok {
		return b, err
	}
	return nil, ErrNoSignature
}

// Peek returns the kept bundle, or the kept failure of the last minute;
// otherwise it starts one fetch in the background and says nothing is
// known yet. It never waits on the registry.
func (r *Registry) Peek() ([]byte, error, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if b, err, ok := r.known(); ok {
		return b, err, true
	}
	r.start()
	return nil, nil, false
}

func (r *Registry) fetch(ctx context.Context) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, FetchTimeout)
	defer cancel()
	d, err := name.NewDigest(agentimage.Repository(r.image)+"@"+agentimage.Digest(r.image), name.StrictValidation)
	if err != nil {
		return nil, ErrNoImage
	}
	bs, err := ocisig.Bundles(d, 1, agentimage.MaxBundle, remote.WithContext(ctx), remote.WithAuth(authn.Anonymous), remote.WithTransport(r.transport))
	if err != nil {
		return nil, fmt.Errorf("agentsig: the hub's manage image: %w", err)
	}
	return bs[0], nil
}

// pick chooses cosign's image signature among the referrers: the first of
// ocisig.Pick's order, the newest.
func pick(ds []v1.Descriptor) (v1.Descriptor, bool) {
	sigs := ocisig.Pick(ds)
	if len(sigs) == 0 {
		return v1.Descriptor{}, false
	}
	return sigs[0], true
}
