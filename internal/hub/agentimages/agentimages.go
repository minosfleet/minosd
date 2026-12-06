// Package agentimages gives the hub the agent images it hands to clusters:
// the observe image that attach links serve, and the manage image that the
// manage switch names and that agent updates move an agent to.
//
// A hub of a release version knows its own: the images of the same version
// in this project's repositories (DefaultRegistry, or a mirror that holds
// the same names). It resolves the tag of its version to a digest and
// checks that digest's signature itself, with the agent's own check
// (internal/agent/signature: this project's release workflow at that tag,
// the root built into the binary, the signed image name, the signed
// version equal to the hub's). Only an image that passes is handed out;
// until one does, the hub has no image of that kind, says why, and tries
// again. A tag the registry moves gets a digest whose signature does not
// name it, and is refused.
//
// The settings agent-image and agent-manage-image override. An override is
// used as it is given; the hub reads its signature as well, and says (in
// its log, and on the console through OlderSettings) when it names an
// older release than the hub. An override that this project's release
// signed as the other agent image is not used.
//
// A build that is not of a release version has no images of its own.
package agentimages

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/go-containerregistry/pkg/authn"
	"github.com/google/go-containerregistry/pkg/name"
	"github.com/google/go-containerregistry/pkg/v1/remote"
	"github.com/google/go-containerregistry/pkg/v1/remote/transport"
	"golang.org/x/mod/semver"

	"github.com/minosfleet/minosd/internal/agent/signature"
	"github.com/minosfleet/minosd/internal/agentimage"
	"github.com/minosfleet/minosd/internal/hub/agentsig"
	"github.com/minosfleet/minosd/internal/ocisig"
)

// DefaultRegistry is where the release publishes the agent images.
const DefaultRegistry = "ghcr.io/minosfleet"

// The settings that override, as the hub's flags name them.
const (
	ObserveSetting = "agent-image"
	ManageSetting  = "agent-manage-image"
)

// maxBundles is how many signatures of one image are read: a re-run of a
// release may have signed it twice.
const maxBundles = 4

// Set is the hub's agent images as they are now.
type Set struct {
	// Observe is the observe image, pinned by digest; "" for none.
	Observe string
	// Manage is the manage image, pinned by digest; "" for none.
	Manage string
	// ManageBundle gives the signature bundle of Manage, which an agent
	// update relays; nil when there is no manage image.
	ManageBundle agentsig.Source
	// ObserveWhy and ManageWhy say why there is no image of that kind; ""
	// when there is one, or nothing to say.
	ObserveWhy, ManageWhy string
	// ManagePending: the hub is still resolving its own manage image; what
	// waits on it waits rather than failing.
	ManagePending bool
	// OlderSettings names the settings whose image is of an older release
	// than the hub: clearing them lets the hub hand out its own.
	OlderSettings []string
}

// Source gives the hub's agent images as they are now.
type Source interface{ Current() Set }

// Fixed is a Set that does not change: tests, and hubs given both images.
type Fixed Set

// Current returns the set.
func (f Fixed) Current() Set { return Set(f) }

// Config is what the resolver is made of.
type Config struct {
	// Version is the hub's version: a release version gives defaults.
	Version string
	// Registry is where the images of Version are, registry/path without a
	// trailing slash; "" is DefaultRegistry.
	Registry string
	// Observe and Manage are the overrides; "" for none.
	Observe, Manage string
	// ManageBundleFile is the operator's bundle of the manage image's
	// signature, read instead of the registry's.
	ManageBundleFile string
	// Transport is the registry's; nil is go-containerregistry's default.
	Transport http.RoundTripper
	// Log is where the resolver says what it found.
	Log *slog.Logger
	// Checker checks signatures; nil is the one of the built-in root.
	Checker *signature.Checker
	// RetryMin and RetryMax bound the wait between two tries; zero is
	// 10 s and 5 min.
	RetryMin, RetryMax time.Duration
}

// Resolver resolves and checks the hub's images, and keeps them.
type Resolver struct {
	cfg      Config
	registry string
	release  bool
	checker  *signature.Checker
	file     []byte
	// observeSig and manageSig read the signatures of the overrides (the
	// manage override's is the one relayed in updates).
	observeSig, manageSig agentsig.Source

	mu  sync.Mutex
	set Set
	// The jobs not yet done.
	observeDefault, manageDefault, observeOverride, manageOverride bool
}

// CheckRegistry refuses a registry the images cannot be named under.
func CheckRegistry(r string) error {
	if r == "" {
		return nil
	}
	for _, n := range []string{signature.ObserveImage, signature.ManageImage} {
		ref := r + "/" + n + ":v0.0.0@sha256:" + strings.Repeat("0", 64)
		if _, err := name.NewRepository(r+"/"+n, name.StrictValidation); err != nil || agentimage.Valid(ref) != nil || strings.Contains(r, "://") {
			return errors.New("agent-registry must be a registry and a path in lower case, as registry.example/minosfleet, with no scheme, tag or trailing slash")
		}
	}
	return nil
}

// releaseForm is the form of this project's release tags: vX.Y.Z, or with
// one pre-release of alpha, beta or rc and a number. A version git describe
// gives a build from the tree (v0.2.0-alpha.7-12-g9798072, -dirty) is a
// valid semantic version with a pre-release, so semantic validity alone
// would take it for a release.
var releaseForm = regexp.MustCompile(`^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(-(alpha|beta|rc)\.(0|[1-9][0-9]*))?$`)

// Release says whether v is the version of a release of this project, whose
// agent images the hub reads; any other build has none of its own.
func Release(v string) bool { return releaseForm.MatchString(v) && signature.IsRelease(v) }

// New returns the resolver of cfg. Overrides hold at once; the hub's own
// images wait for Run. An operator's bundle file is read now, and refused
// now when it is not a bundle.
func New(cfg Config) (*Resolver, error) {
	if cfg.Log == nil {
		cfg.Log = slog.New(slog.DiscardHandler)
	}
	if cfg.RetryMin <= 0 {
		cfg.RetryMin = 10 * time.Second
	}
	if cfg.RetryMax < cfg.RetryMin {
		cfg.RetryMax = max(5*time.Minute, cfg.RetryMin)
	}
	if err := CheckRegistry(cfg.Registry); err != nil {
		return nil, err
	}
	r := &Resolver{cfg: cfg, registry: cfg.Registry, release: Release(cfg.Version), checker: cfg.Checker}
	if r.registry == "" {
		r.registry = DefaultRegistry
	}
	if r.checker == nil {
		c, err := signature.New()
		if err != nil {
			return nil, err
		}
		r.checker = c
	}
	if cfg.ManageBundleFile != "" {
		b, err := agentsig.ReadFile(cfg.ManageBundleFile)
		if err != nil {
			return nil, err
		}
		r.file = b
	}
	if cfg.Observe != "" {
		if agentimage.Valid(cfg.Observe) != nil {
			return nil, fmt.Errorf("%s: %w", ObserveSetting, agentimage.ErrNotPinned)
		}
		r.set.Observe = cfg.Observe
		r.observeSig = agentsig.NewRegistry(cfg.Observe, cfg.Transport)
		r.observeOverride = true
	}
	if cfg.Manage != "" {
		src, err := agentsig.New(cfg.Manage, cfg.ManageBundleFile, cfg.Transport)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", ManageSetting, err)
		}
		r.set.Manage, r.set.ManageBundle = cfg.Manage, src
		r.manageSig = src
		r.manageOverride = true
	}
	dev := fmt.Sprintf("this hub is a build of no release (version %q), which has no agent images of its own", cfg.Version)
	if cfg.Observe == "" {
		if r.release {
			r.observeDefault = true
			r.set.ObserveWhy = r.waiting(signature.ObserveImage)
		} else {
			r.set.ObserveWhy = dev + ": give it " + ObserveSetting
		}
	}
	if cfg.Manage == "" {
		if r.release {
			r.manageDefault = true
			r.set.ManagePending = true
			r.set.ManageWhy = r.waiting(signature.ManageImage)
		} else {
			r.set.ManageWhy = dev + ": give it " + ManageSetting
		}
	}
	return r, nil
}

func (r *Resolver) waiting(image string) string {
	return fmt.Sprintf("the hub has not yet read and checked its agent image %s/%s:%s (see the hub's log)", r.registry, image, r.cfg.Version)
}

// Current returns the images as they are now.
func (r *Resolver) Current() Set {
	r.mu.Lock()
	defer r.mu.Unlock()
	s := r.set
	s.OlderSettings = slices.Clone(r.set.OlderSettings)
	return s
}

// Run resolves the hub's own images and reads the overrides' signatures,
// trying again until each has an answer, or ctx ends.
func (r *Resolver) Run(ctx context.Context) {
	wait := r.cfg.RetryMin
	for {
		if !r.round(ctx) {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		wait = min(2*wait, r.cfg.RetryMax)
	}
}

// round does each job left once; it says whether any is left.
func (r *Resolver) round(ctx context.Context) bool {
	r.mu.Lock()
	jobs := []bool{r.observeDefault, r.manageDefault, r.observeOverride, r.manageOverride}
	r.mu.Unlock()
	if jobs[0] {
		r.own(ctx, signature.ObserveImage)
	}
	if jobs[1] {
		r.own(ctx, signature.ManageImage)
	}
	if jobs[2] {
		r.override(ctx, ObserveSetting, signature.ObserveImage, r.cfg.Observe, r.observeSig)
	}
	if jobs[3] {
		r.override(ctx, ManageSetting, signature.ManageImage, r.cfg.Manage, r.manageSig)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.observeDefault || r.manageDefault || r.observeOverride || r.manageOverride
}

// errRefused is a signature the check refused; its word is in the error.
type errRefused string

func (e errRefused) Error() string { return "the signature is refused: " + string(e) }

// own resolves the hub's own image of the short name image, and keeps it
// when its signature holds.
func (r *Resolver) own(ctx context.Context, image string) {
	ref, bundle, err := r.resolve(ctx, image)
	r.mu.Lock()
	defer r.mu.Unlock()
	manage := image == signature.ManageImage
	if err != nil {
		why := fmt.Sprintf("the hub could not use its agent image %s/%s:%s: %s; it tries again", r.registry, image, r.cfg.Version, plain(err))
		if manage {
			r.set.ManageWhy = why
		} else {
			r.set.ObserveWhy = why
		}
		r.cfg.Log.WarnContext(ctx, "the hub's own agent image is not used yet: "+plain(err)+"; it is tried again", "image", r.registry+"/"+image+":"+r.cfg.Version, "error", err.Error())
		return
	}
	if manage {
		r.set.Manage, r.set.ManageBundle, r.set.ManageWhy, r.set.ManagePending = ref, agentsig.Given(bundle), "", false
		r.manageDefault = false
	} else {
		r.set.Observe, r.set.ObserveWhy = ref, ""
		r.observeDefault = false
	}
	r.cfg.Log.InfoContext(ctx, "the hub's own agent image was resolved and its release signature checked", "image", ref)
}

// resolve reads the digest of the image's tag of the hub's version, and a
// signature bundle of that digest that the check passes with the hub's
// version. It returns the image pinned by digest and that bundle.
func (r *Resolver) resolve(ctx context.Context, image string) (string, []byte, error) {
	ctx, cancel := context.WithTimeout(ctx, agentsig.FetchTimeout)
	defer cancel()
	tag, err := name.NewTag(r.registry+"/"+image+":"+r.cfg.Version, name.StrictValidation)
	if err != nil {
		return "", nil, err
	}
	opts := []remote.Option{remote.WithContext(ctx), remote.WithAuth(authn.Anonymous), remote.WithTransport(r.transport())}
	digest, err := ocisig.Resolve(ctx, tag, opts...)
	if err != nil {
		return "", nil, fmt.Errorf("the registry did not name the tag's digest: %w", err)
	}
	ref := tag.Context().Name() + ":" + r.cfg.Version + "@" + digest
	if agentimage.Valid(ref) != nil {
		return "", nil, errors.New("the image is not of the form the hub hands out")
	}
	var bundles [][]byte
	if image == signature.ManageImage && r.file != nil {
		bundles = [][]byte{r.file}
	} else {
		bundles, err = ocisig.Bundles(tag.Context().Digest(digest), maxBundles, agentimage.MaxBundle, opts...)
		if len(bundles) == 0 {
			if err == nil {
				err = ocisig.ErrNoSignature
			}
			return "", nil, err
		}
	}
	refused := ""
	for _, b := range bundles {
		v, why := r.checker.Release(b, digest, image)
		switch {
		case why == "" && v == r.cfg.Version:
			return ref, b, nil
		case why == "":
			why = signature.VersionNotSigned
		}
		if refused == "" {
			refused = why
		}
	}
	return "", nil, errRefused(refused)
}

func (r *Resolver) transport() http.RoundTripper {
	if r.cfg.Transport == nil {
		return remote.DefaultTransport
	}
	return r.cfg.Transport
}

// override reads the signature of an override, to say when it names an
// older release than the hub, and to refuse one signed as the other image.
func (r *Resolver) override(ctx context.Context, setting, image, ref string, src agentsig.Source) {
	ctx, cancel := context.WithTimeout(ctx, agentsig.FetchTimeout)
	defer cancel()
	b, err := src.Bundle(ctx)
	switch {
	case err != nil && (errors.Is(err, agentsig.ErrNoSignature) || errors.Is(err, agentsig.ErrNotBundle) || errors.Is(err, agentsig.ErrTooLarge)):
		r.done(setting)
		r.unknown(ctx, setting, ref, plain(err))
		return
	case err != nil:
		// Not answered: asked again.
		r.cfg.Log.InfoContext(ctx, "the signature of "+setting+" could not be read yet; it is tried again", "image", ref, "error", err.Error())
		return
	}
	v, refused := r.checker.Release(b, agentimage.Digest(ref), image)
	r.done(setting)
	switch {
	case refused == signature.OtherAgentImage:
		other := signature.ManageImage
		if image == signature.ManageImage {
			other = signature.ObserveImage
		}
		why := fmt.Sprintf("%s is signed by this project's release as %s, not as %s: the hub does not hand it out", setting, other, image)
		r.mu.Lock()
		if setting == ObserveSetting {
			r.set.Observe, r.set.ObserveWhy = "", why
		} else {
			r.set.Manage, r.set.ManageBundle, r.set.ManageWhy = "", nil, why
		}
		r.mu.Unlock()
		r.cfg.Log.ErrorContext(ctx, why, "image", ref)
	case refused != "":
		r.unknown(ctx, setting, ref, "its signature is refused ("+refused+")")
	case r.release && semver.Compare(v, r.cfg.Version) < 0:
		r.mu.Lock()
		r.set.OlderSettings = append(r.set.OlderSettings, setting)
		slices.Sort(r.set.OlderSettings)
		r.mu.Unlock()
		r.cfg.Log.WarnContext(ctx, fmt.Sprintf("%s names an image of %s, older than this hub (%s): the hub hands it out as set; clear %s to hand out the hub's own", setting, v, r.cfg.Version, setting), "image", ref)
	default:
		r.cfg.Log.InfoContext(ctx, "the release of "+setting+" was read from its signature", "image", ref, "version", v)
	}
}

func (r *Resolver) done(setting string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if setting == ObserveSetting {
		r.observeOverride = false
	} else {
		r.manageOverride = false
	}
}

// unknown says that an override's release could not be read.
func (r *Resolver) unknown(ctx context.Context, setting, ref, why string) {
	say := r.cfg.Log.InfoContext
	if r.release {
		say = r.cfg.Log.WarnContext
	}
	say(ctx, "the release of "+setting+" is not known: "+why+"; the hub hands it out as set and cannot say whether it is older than the hub", "image", ref)
}

// plain says an error of the resolution in words of the hub's own: none of
// the registry's answer.
func plain(err error) string {
	var refused errRefused
	var answer *transport.Error
	switch {
	case errors.As(err, &answer) && answer.StatusCode == http.StatusNotFound:
		return "the registry has no image of that tag"
	case errors.As(err, &refused):
		return "its signature is not this project's release signature of this version (" + string(refused) + ")"
	case errors.Is(err, ocisig.ErrNoSignature):
		return "the registry lists no signature of it"
	case errors.Is(err, ocisig.ErrTooLarge), errors.Is(err, ocisig.ErrNotBundle):
		return "its signature is not a Sigstore bundle the hub reads"
	case errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled):
		return "the registry did not answer in time"
	}
	return "the registry could not be read"
}
