package main

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/google/go-containerregistry/pkg/name"
	"github.com/minosfleet/minosd/internal/agent/signature"
	"github.com/minosfleet/minosd/internal/attach"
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
	return checkAgentImage(ctx, imageCheck{
		image: image, trusted: trusted, own: own,
		role: signature.ObserveImage, from: "the hub's link gives",
		hint:         imageHint,
		otherSays:    "the hub serves another release's agent",
		otherRelease: "If the hub is of another release, take minosctl of its release; if the hub was told to serve this image (--agent-image), compare its digest with that release and pass --trust-agent-image IMAGE. Then run attach again with a new link",
	})
}

// checkGivenImage decides whether the image of --agent-image may go into
// the cluster on attach --apply. The console's join token dialog prints
// the hub's image into that command, so it is checked as a link's is.
func checkGivenImage(ctx context.Context, image, trusted, own string) (string, error) {
	return checkAgentImage(ctx, imageCheck{
		image: image, trusted: trusted, own: own,
		role: signature.ObserveImage, from: "--agent-image names",
		hint:         "If you run your own build of the agent, or a mirror of it, compare its digest with your source, then type --trust-agent-image IMAGE yourself: the console never gives it",
		otherSays:    "minosctl attaches only its own release's agent",
		otherRelease: "Run minosctl of the image's release (the hub's), or compare the digest with that release and type --trust-agent-image IMAGE yourself",
	})
}

// imageCheck is one agent image to check, and how to speak of it.
type imageCheck struct {
	image, trusted, own string
	// role is the image's short name in the release's signature:
	// signature.ObserveImage or signature.ManageImage.
	role string
	// from begins a sentence that names where the image came from: "the
	// hub's link gives".
	from string
	// hint is what the owner may do about a refusal; otherRelease about
	// an image of another release, which otherSays ends the refusal with.
	hint, otherRelease, otherSays string
}

// checkAgentImage takes c.image only as the owner's own (c.trusted, which
// it must equal) or as the image of c.role that this project's release
// workflow signed for exactly its digest, at a release, and, from a
// release build of minosctl, at minosctl's own release.
func checkAgentImage(ctx context.Context, c imageCheck) (string, error) {
	refuse := func(format string, a ...any) error {
		return &imageRefused{msg: fmt.Sprintf(format, a...), hint: c.hint}
	}
	image := c.image
	if c.trusted != "" {
		if image != c.trusted {
			return "", refuse("%s the agent image %s, not the one --trust-agent-image names", c.from, image)
		}
		return "NOT CHECKED: taken on --trust-agent-image, its signature not read", nil
	}
	ref, err := name.ParseReference(image)
	if err != nil {
		return "", refuse("%s an agent image of no form a registry takes", c.from)
	}
	// go-containerregistry speaks plain HTTP to a private or local address;
	// the hub chose the address, so only HTTPS is read.
	if ref.Context().Registry.Scheme() != "https" {
		return "", refuse("the agent image %s is in a registry minosctl would read without HTTPS", image)
	}
	_, digest, ok := strings.Cut(image, "@")
	if !ok {
		return "", refuse("%s an agent image that is not pinned by digest", c.from)
	}
	bundle, err := fetchSignature(ctx, image)
	if err != nil {
		return "", refuse("the signature of the agent image %s could not be read from its registry (%s)", image, signatureReadWhy(err))
	}
	checker, err := signature.New()
	if err != nil {
		return "", refuse("the signature check cannot start: this minosctl's built-in trust root is not usable")
	}
	version, refused := checker.Release(bundle, digest, c.role)
	clear(bundle)
	if refused != "" {
		return "", refuse("the agent image %s is not one minosd's release workflow signed as its %s agent (%s)", image, roleWord(c.role), refused)
	}
	if signature.IsRelease(c.own) && version != c.own {
		return "", &imageRefused{
			msg:  fmt.Sprintf("the agent image %s is minosd's release %s, and this minosctl is %s: %s", image, version, c.own, c.otherSays),
			hint: c.otherRelease,
		}
	}
	return "minosd's release " + version + ", its signature checked", nil
}

// roleWord names an image role in the owner's words.
func roleWord(role string) string {
	if role == signature.ManageImage {
		return "manage"
	}
	return "observe"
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
const imageHint = "If you run your own build of the agent, or a mirror of it, compare its digest with your source, then run attach again with a new link and --trust-agent-image IMAGE"

// imageRefused is a refusal of the image a link serves, with what the
// owner may do about it. Attach says itself that nothing in the cluster
// was changed.
type imageRefused struct{ msg, hint string }

func (e *imageRefused) Error() string { return e.msg }

// trustFlag is --trust-agent-image, given up to max times: the images the
// owner vouches for. A second one is taken only where a command puts two
// images into the cluster (manage on, with the observe image of
// manage-off.yaml); elsewhere a repeat is refused rather than one silently
// replacing the other.
type trustFlag struct {
	images []string
	max    int
}

func (f *trustFlag) String() string { return strings.Join(f.images, ",") }

func (f *trustFlag) Set(v string) error {
	// Checked after the flags are read (check), so that a refusal is one
	// line and not the whole help. An empty value is no image.
	if v != "" {
		f.images = append(f.images, v)
	}
	return nil
}

// check refuses more images than the command takes, and an image of no
// form a registry takes.
func (f *trustFlag) check() error {
	if len(f.images) > f.max {
		if f.max == 1 {
			return errors.New("--trust-agent-image is given more than once: this command puts one agent image into the cluster")
		}
		return fmt.Errorf("--trust-agent-image is given more than %d times: this command puts at most %d agent images into the cluster", f.max, f.max)
	}
	for _, t := range f.images {
		if err := attach.ValidAgentImage(t); err != nil {
			return fmt.Errorf("--trust-agent-image: %w", err)
		}
	}
	return nil
}

// one is the image vouched for, or "": for a command of one image.
func (f *trustFlag) one() string {
	if len(f.images) == 0 {
		return ""
	}
	return f.images[0]
}

// of is image when the owner vouched for it, else "": that image's
// signature is then read.
func (f *trustFlag) of(image string) string {
	if slices.Contains(f.images, image) {
		return image
	}
	return ""
}

// unused names an image vouched for that is none of the images given: a
// mistyped digest, never taken silently.
func (f *trustFlag) unused(given ...string) string {
	for _, t := range f.images {
		if !slices.Contains(given, t) {
			return t
		}
	}
	return ""
}
