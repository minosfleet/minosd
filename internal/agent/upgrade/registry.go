package upgrade

import (
	"context"
	"errors"
	"net/http"

	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/remote/transport"

	"github.com/minosfleet/minosd/internal/ocisig"
)

// MaxBundle is the largest signature bundle read of an installer: the
// factory's are about 7 kB.
const MaxBundle = 64 << 10

// registry reads installers and their signatures from their registry,
// anonymously, with the bounds of the shared fetch (internal/ocisig).
type registry struct {
	transport http.RoundTripper
}

// NewRegistry returns the registry reader; transport nil is
// go-containerregistry's default (the proxy of the environment).
func NewRegistry(rt http.RoundTripper) Registry {
	if rt == nil {
		rt = remote.DefaultTransport
	}
	return &registry{transport: rt}
}

func (r *registry) opts(ctx context.Context) []remote.Option {
	return []remote.Option{remote.WithContext(ctx), remote.WithAuth(authn.Anonymous), remote.WithTransport(r.transport)}
}

func (r *registry) Resolve(ctx context.Context, repo, tag string) (string, error) {
	ref, err := name.NewTag(repo+":"+tag, name.StrictValidation)
	if err != nil {
		return "", ErrNotFound
	}
	d, err := ocisig.Resolve(ctx, ref, r.opts(ctx)...)
	if err != nil {
		var te *transport.Error
		if errors.As(err, &te) && te.StatusCode == http.StatusNotFound {
			return "", ErrNotFound
		}
		return "", ErrRegistryUnreachable
	}
	return d, nil
}

func (r *registry) Bundles(ctx context.Context, repo, digest string, n int) ([][]byte, error) {
	d, err := name.NewDigest(repo+"@"+digest, name.StrictValidation)
	if err != nil {
		return nil, ErrRegistryUnreachable
	}
	bs, err := ocisig.Bundles(d, n, MaxBundle, r.opts(ctx)...)
	switch {
	case errors.Is(err, ocisig.ErrNoSignature):
		return nil, ErrNoSignature
	case err != nil && len(bs) == 0:
		return nil, ErrRegistryUnreachable
	}
	// Bundles read before a later referrer failed are judged.
	return bs, nil
}
