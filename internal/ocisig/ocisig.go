// Package ocisig reads the cosign signatures of an image from its
// registry: the Sigstore bundles that hang off the image's digest as OCI
// referrers (or, where the registry has no referrers API, under the
// sha256-<hex> tag), picked among the referrers by the predicate type of an
// image signature, so that SBOM attestations are never fetched. Every read
// is anonymous and bounded in time and size. Nothing here judges a bundle:
// whoever takes one checks it against a trusted root of its own.
//
// The hub reads the signature of its manage image of the agent with it
// (internal/hub/agentsig), the agent the signature of a Talos installer
// (internal/agent/upgrade).
package ocisig

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"sort"

	"github.com/google/go-containerregistry/pkg/name"
	v1 "github.com/google/go-containerregistry/pkg/v1"
	"github.com/google/go-containerregistry/pkg/v1/remote"
)

// What a cosign 3 image signature is among an image's referrers.
const (
	// BundleType is the artifact type, and the layer's media type, of a
	// Sigstore bundle.
	BundleType = "application/vnd.dev.sigstore.bundle.v0.3+json"
	// PredicateAnnotation names the bundle's predicate type on the
	// referrer's descriptor.
	PredicateAnnotation = "dev.sigstore.bundle.predicateType"
	// SignPredicate is the predicate type of an image signature; an SBOM
	// attestation hangs off the same image with another (and is about a
	// hundred times larger).
	SignPredicate = "https://sigstore.dev/cosign/sign/v1"
	// CreatedAnnotation is the referrer's creation time.
	CreatedAnnotation = "org.opencontainers.image.created"
	// maxManifest is the largest signature manifest a referrer may name: a
	// cosign signature's is under a kilobyte.
	maxManifest = 64 << 10
)

// Errors a caller tells apart. Their text names no value of the registry's
// answers; an error that wraps none of them is the registry not answering
// as asked (it wraps go-containerregistry's error, which may name the
// registry's address and the image, and never a credential: every read is
// anonymous).
var (
	ErrNoSignature = errors.New("ocisig: the registry lists no cosign signature of the image")
	ErrTooLarge    = errors.New("ocisig: the signature bundle is larger than the bound")
	ErrNotBundle   = errors.New("ocisig: the signature is not a Sigstore bundle")
)

// Form holds a bundle to the form a signature is taken in: a JSON object of
// the bundle media type, of at most max bytes.
func Form(b []byte, max int) error {
	if len(b) > max {
		return ErrTooLarge
	}
	var head struct {
		MediaType string `json:"mediaType"`
	}
	if err := json.Unmarshal(b, &head); err != nil || head.MediaType != BundleType {
		return ErrNotBundle
	}
	return nil
}

// Pick orders cosign's image signatures among the referrers: those whose
// predicate type, as the referrer's annotation says it, is an image
// signature, of a manifest within its bound; the newest by its creation
// time first, then by digest. SBOM attestations are left out. The artifact
// type is not read here: registries give it from the manifest's
// artifactType or from its config's media type; that the referrer holds
// one Sigstore bundle is held when its manifest is read.
func Pick(ds []v1.Descriptor) []v1.Descriptor {
	var sigs []v1.Descriptor
	for _, d := range ds {
		if d.Annotations[PredicateAnnotation] == SignPredicate && d.Size > 0 && d.Size <= maxManifest {
			sigs = append(sigs, d)
		}
	}
	sort.Slice(sigs, func(i, j int) bool {
		a, b := sigs[i].Annotations[CreatedAnnotation], sigs[j].Annotations[CreatedAnnotation]
		if a != b {
			return a > b
		}
		return sigs[i].Digest.String() < sigs[j].Digest.String()
	})
	return sigs
}

// Bundles reads up to n of the image's signature bundles, in Pick's order,
// each of at most max bytes and in Form; opts are the remote options of the
// read (its context, an anonymous authenticator, a transport). A referrer
// that is not a bundle, or too large, ends the read with its error: the
// caller decides from the bundles it has, or from none. ErrNoSignature when
// the referrers list none.
func Bundles(d name.Digest, n, max int, opts ...remote.Option) ([][]byte, error) {
	idx, err := remote.Referrers(d, opts...)
	if err != nil {
		return nil, fmt.Errorf("ocisig: the referrers of the image could not be read from its registry: %w", err)
	}
	m, err := idx.IndexManifest()
	if err != nil {
		return nil, fmt.Errorf("ocisig: the referrers of the image do not read: %w", err)
	}
	sigs := Pick(m.Manifests)
	if len(sigs) == 0 {
		return nil, ErrNoSignature
	}
	var out [][]byte
	for _, desc := range sigs[:min(n, len(sigs))] {
		b, err := bundle(d, desc, max, opts)
		if err != nil {
			return out, err
		}
		out = append(out, b)
	}
	return out, nil
}

// bundle reads the one bundle of a signature referrer.
func bundle(d name.Digest, desc v1.Descriptor, max int, opts []remote.Option) ([]byte, error) {
	sig, err := remote.Get(d.Context().Digest(desc.Digest.String()), opts...)
	if err != nil {
		return nil, fmt.Errorf("ocisig: the signature's manifest could not be read: %w", err)
	}
	var sm v1.Manifest
	if err := json.Unmarshal(sig.Manifest, &sm); err != nil {
		return nil, ErrNotBundle
	}
	if len(sm.Layers) != 1 || string(sm.Layers[0].MediaType) != BundleType {
		return nil, ErrNotBundle
	}
	if sm.Layers[0].Size > int64(max) {
		return nil, ErrTooLarge
	}
	layer, err := remote.Layer(d.Context().Digest(sm.Layers[0].Digest.String()), opts...)
	if err != nil {
		return nil, fmt.Errorf("ocisig: the signature bundle could not be read: %w", err)
	}
	rc, err := layer.Compressed()
	if err != nil {
		return nil, fmt.Errorf("ocisig: the signature bundle could not be read: %w", err)
	}
	defer rc.Close()
	// The reader checks the blob's digest when it reaches its end.
	b, err := io.ReadAll(io.LimitReader(rc, int64(max)+1))
	if err != nil {
		return nil, fmt.Errorf("ocisig: the signature bundle could not be read: %w", err)
	}
	if _, err := io.Copy(io.Discard, rc); err != nil {
		return nil, fmt.Errorf("ocisig: the signature bundle is not its digest: %w", err)
	}
	if err := Form(b, max); err != nil {
		return nil, err
	}
	return b, nil
}

// hexDigest is a sha256 digest's hex, as an image is pinned by it.
var hexDigest = regexp.MustCompile(`^[0-9a-f]{64}$`)

// Resolve reads the digest of the image ref names (a tag) from its
// registry, with a HEAD of its manifest; nothing of the manifest is read.
// The registry's word is not trusted for more than a name: whoever takes
// the digest holds it to a signature that names it.
func Resolve(ctx context.Context, ref name.Tag, opts ...remote.Option) (string, error) {
	desc, err := remote.Head(ref, append([]remote.Option{remote.WithContext(ctx)}, opts...)...)
	if err != nil {
		return "", err
	}
	if desc.Digest.Algorithm != "sha256" || !hexDigest.MatchString(desc.Digest.Hex) {
		return "", errors.New("ocisig: the registry named the image by a digest of another form")
	}
	return desc.Digest.String(), nil
}
