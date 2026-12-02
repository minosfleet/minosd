// Package agentimage holds the one form in which minosd names an image of
// its agent: registry/name[:tag]@sha256:<64 hex digits>, in lower case, at
// most 512 characters. attach writes only such an image into a cluster, the
// hub takes only such an image as its configuration, and the agent in the
// manage mode changes its own image only to one of the same repository.
package agentimage

import (
	"errors"
	"regexp"
	"strings"
)

// MaxLen is the longest image reference taken.
const MaxLen = 512

// MaxBundle is the largest signature bundle of an image the hub relays to
// an agent in an update, and the agent takes from the link. A cosign
// signature bundle is about 11 kB; an SBOM attestation hanging off the same
// image is over 1 MB and is not a signature.
const MaxBundle = 48 << 10

// RE is the form of an image pinned by digest.
var RE = regexp.MustCompile(`^[a-z0-9]+([.-][a-z0-9]+)*(:[0-9]{1,5})?(/[a-z0-9]+([._-]+[a-z0-9]+)*)+(:[A-Za-z0-9_][A-Za-z0-9._-]{0,127})?@sha256:[a-f0-9]{64}$`)

// ErrNotPinned is the refusal of an image of another form.
var ErrNotPinned = errors.New("the agent image must be pinned by digest: registry/name[:tag]@sha256:<64 hex digits>, in lower case")

// Valid says whether image is pinned by digest in the form above.
func Valid(image string) error {
	if len(image) > MaxLen || !RE.MatchString(image) {
		return ErrNotPinned
	}
	return nil
}

// Repository is the registry and the name of a valid image, without its tag
// and its digest; "" for an image that is not valid.
func Repository(image string) string {
	if Valid(image) != nil {
		return ""
	}
	name, _, _ := strings.Cut(image, "@")
	// A tag follows the last "/": a colon before it is the registry's port.
	slash := strings.LastIndexByte(name, '/')
	if i := strings.LastIndexByte(name, ':'); i > slash {
		name = name[:i]
	}
	return name
}

// Digest is the digest of a valid image, "sha256:<64 hex digits>"; "" for
// an image that is not valid.
func Digest(image string) string {
	if Valid(image) != nil {
		return ""
	}
	_, d, _ := strings.Cut(image, "@")
	return d
}
