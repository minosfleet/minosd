package main

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/minosfleet/minosd/internal/agent/signature"
	"github.com/minosfleet/minosd/internal/hub/agentsig"
)

// fetchSignature reads the signature bundle of image from its own registry,
// anonymously. Tests replace it.
var fetchSignature = func(ctx context.Context, image string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, agentsig.FetchTimeout)
	defer cancel()
	return agentsig.NewRegistry(image, nil).Bundle(ctx)
}

// checkServedImage decides whether the agent image a one-time link serves
// may go into the cluster, before anything there changes. The hub chose
// that image; minosctl does not take its word for it:
//
//   - with trusted (--trust-agent-image) the served image must be exactly
//     that one, and its signature is not read: the owner vouches for a
//     private build or a mirror;
//   - otherwise the image's signature is read from its registry and must
//     be this project's release workflow's, for exactly that digest, of
//     the observe agent's image, at a release; a release build of
//     minosctl also wants that release to be its own version.
//
// It returns what to tell the owner about the image.
func checkServedImage(ctx context.Context, image, trusted, own string) (string, error) {
	if trusted != "" {
		if image != trusted {
			return "", fmt.Errorf("the hub's link gives the agent image %s, not the one --trust-agent-image names", image)
		}
		return "yours (--trust-agent-image), its signature not read", nil
	}
	_, digest, ok := strings.Cut(image, "@")
	if !ok {
		return "", errors.New("the hub's link gives an agent image that is not pinned by digest")
	}
	bundle, err := fetchSignature(ctx, image)
	if err != nil {
		return "", fmt.Errorf("the signature of the agent image %s could not be read from its registry (%s)", image, signatureReadWhy(err))
	}
	checker, err := signature.New()
	if err != nil {
		return "", errors.New("the signature check cannot start: this minosctl's built-in trust root is not usable")
	}
	version, refused := checker.Release(bundle, digest, signature.ObserveImage)
	clear(bundle)
	if refused != "" {
		return "", fmt.Errorf("the agent image %s is not one minosd's release workflow signed as its observe agent (%s)", image, refused)
	}
	if signature.IsRelease(own) && version != own {
		return "", fmt.Errorf("the agent image %s is minosd's release %s, and this minosctl is %s: the hub serves another release's agent", image, version, own)
	}
	return "minosd's release " + version + ", its signature checked", nil
}

// signatureReadWhy names why a signature was not read, in words of the
// registry source's own classes; nothing of the registry's answer.
func signatureReadWhy(err error) string {
	switch {
	case errors.Is(err, agentsig.ErrNoSignature):
		return "the registry holds no signature for it"
	case errors.Is(err, agentsig.ErrTooLarge), errors.Is(err, agentsig.ErrNotBundle):
		return "what the registry holds is not a signature bundle"
	case errors.Is(err, context.DeadlineExceeded):
		return "the registry did not answer in time"
	default:
		return "the registry could not be reached or refused the read"
	}
}

// imageHint is what the owner may do when the served image is refused.
const imageHint = "Nothing in the cluster was changed. If you run your own build of the agent, or a mirror of it, compare its digest with your source, then run attach again with a new link and --trust-agent-image IMAGE"
