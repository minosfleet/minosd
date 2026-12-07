package upgrade

import (
	"context"
	"errors"
	"io"
	"net/http"

	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/remote/transport"

	"github.com/minosfleet/minosd/internal/agent/signature"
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

// Schematic reads the factory's text of the schematic id
// (GET <factory>/schematics/<id>, the image factory's API), anonymously,
// at most MaxSchematic bytes, following no redirect.
func (r *registry) Schematic(ctx context.Context, id string) ([]byte, error) {
	if !schematicForm.MatchString(id) {
		return nil, ErrNotFound
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, FactoryURL+"/schematics/"+id, nil)
	if err != nil {
		return nil, ErrRegistryUnreachable
	}
	req.Header.Set("Accept", "application/yaml")
	c := &http.Client{Transport: r.transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err := c.Do(req)
	if err != nil {
		return nil, ErrRegistryUnreachable
	}
	defer func() { _ = resp.Body.Close() }()
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusNotFound:
		return nil, ErrNotFound
	default:
		return nil, ErrRegistryUnreachable
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, MaxSchematic+1))
	switch {
	case err != nil:
		return nil, ErrRegistryUnreachable
	case len(b) > MaxSchematic:
		return nil, ErrSchematicTooLarge
	}
	return b, nil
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

// MaxLegacyPayload is the largest simple-signing payload read of a
// Kubernetes image's ".sig" tag: the promoter's are about 300 bytes.
const MaxLegacyPayload = 4 << 10

func (r *registry) Legacy(ctx context.Context, repo, digest string) ([]signature.LegacyLayer, error) {
	d, err := name.NewDigest(repo+"@"+digest, name.StrictValidation)
	if err != nil {
		return nil, ErrRegistryUnreachable
	}
	ls, err := ocisig.LegacySignatures(d, signature.MaxLegacyLayers, MaxLegacyPayload, r.opts(ctx)...)
	if err != nil {
		return nil, signatureReadError(err)
	}
	out := make([]signature.LegacyLayer, 0, len(ls))
	for _, l := range ls {
		out = append(out, signature.LegacyLayer{Payload: l.Payload, Annotations: l.Annotations})
	}
	return out, nil
}

func (r *registry) TagBundles(ctx context.Context, repo, digest string, n int) ([][]byte, error) {
	d, err := name.NewDigest(repo+"@"+digest, name.StrictValidation)
	if err != nil {
		return nil, ErrRegistryUnreachable
	}
	bs, err := ocisig.ManifestBundles(d, n, MaxBundle, r.opts(ctx)...)
	if err != nil && len(bs) == 0 {
		return nil, signatureReadError(err)
	}
	// Bundles read before a later referrer failed are judged.
	return bs, nil
}

// signatureReadError is the class of a failed read of a signature.
func signatureReadError(err error) error {
	switch {
	case errors.Is(err, ocisig.ErrNoSignature):
		return ErrNoSignature
	case errors.Is(err, ocisig.ErrTooLarge), errors.Is(err, ocisig.ErrNotBundle), errors.Is(err, ErrResponseTooLarge):
		return ErrSignatureForm
	}
	return ErrRegistryUnreachable
}

// MaxKubeResponse is the most the Kubernetes images' check reads of any
// one answer of a registry, whatever size the registry says, a HEAD's
// included: twice the 64 KiB the readers above take of a manifest or a
// bundle. A referrers list has no bound of its own (go-containerregistry
// reads it whole): this is its bound.
const MaxKubeResponse = 128 << 10

// ErrResponseTooLarge is an answer of a registry longer than its bound.
var ErrResponseTooLarge = errors.New("upgrade: a registry's answer is longer than its bound")

// boundedTransport ends every answer's body past max bytes with
// ErrResponseTooLarge, and refuses an answer that says it is longer: the
// bounds of the readers above it (go-containerregistry buffers a manifest
// or a referrers list whole) hold against a registry that lies about a
// size.
type boundedTransport struct {
	rt  http.RoundTripper
	max int64
}

func (b boundedTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := b.rt.RoundTrip(req)
	if err != nil {
		return nil, err
	}
	if req.Method != http.MethodHead && resp.ContentLength > b.max {
		_ = resp.Body.Close()
		return nil, ErrResponseTooLarge
	}
	resp.Body = &boundedBody{rc: resp.Body, left: b.max}
	return resp, nil
}

type boundedBody struct {
	rc   io.ReadCloser
	left int64
}

func (b *boundedBody) Read(p []byte) (int, error) {
	if b.left <= 0 {
		// One byte past the bound tells a longer answer from one that
		// ends exactly there; nothing more is read.
		var one [1]byte
		n, err := b.rc.Read(one[:])
		if n > 0 {
			return 0, ErrResponseTooLarge
		}
		return 0, err
	}
	if int64(len(p)) > b.left {
		p = p[:b.left]
	}
	n, err := b.rc.Read(p)
	b.left -= int64(n)
	return n, err
}

func (b *boundedBody) Close() error { return b.rc.Close() }
