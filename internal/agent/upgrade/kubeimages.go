package upgrade

import (
	"context"
	"errors"
	"net/http"

	"github.com/minosfleet/minosd/internal/agent/signature"
)

// Before any machine changes, a Kubernetes request's plan checks every
// image it would set (each change whose image differs from the one the
// machine names): the image's repository must be the one whose signatures
// the agent checks for its field, the tag is resolved to its digest in
// that registry, and the digest's signature is checked offline against
// the agent's trusted root, by the identity of the repository. Any image
// that does not pass refuses the whole request, with its word: there is no
// override, because the hub relays the request and a compromised hub
// could send one. Each check is bounded by FetchTimeout; one whose
// registry did not answer is asked again every Poll for up to ReadRetry.
//
// Stated limits: the agent checks the digest the tag names in the upstream
// registry; the machine pulls the tag itself, perhaps through a registry
// mirror, and nothing here ties the two (Talos's own image verification,
// off by default, is the guard on the machine). The images the bootstrap
// manifests name (CoreDNS, flannel) are Talos's rendering and are not
// checked here.

// The repositories whose signatures the agent checks, each the only one
// taken for its field.
const (
	RepoAPIServer         = "registry.k8s.io/kube-apiserver"
	RepoControllerManager = "registry.k8s.io/kube-controller-manager"
	RepoScheduler         = "registry.k8s.io/kube-scheduler"
	RepoProxy             = DefaultProxyRepository
	RepoKubelet           = "ghcr.io/siderolabs/kubelet"
)

// signedRepository is the repository taken for each field a Kubernetes
// upgrade moves.
var signedRepository = map[string]string{
	compAPIServer.name:         RepoAPIServer,
	compControllerManager.name: RepoControllerManager,
	compScheduler.name:         RepoScheduler,
	compProxy.name:             RepoProxy,
	compKubelet.name:           RepoKubelet,
}

// ImageChecker resolves an image named by a tag to its digest in its
// registry and checks its signature.
type ImageChecker interface {
	// Check is the image's digest and "" when its signature passes, or
	// one word of the image checks (ReasonImage...). ReasonImageRegistry
	// when the registry did not answer as asked: the plan asks again.
	Check(ctx context.Context, image string) (digest string, why Reason)
}

// KubeVerifier checks the signatures of the Kubernetes images
// (signature.KubeChecker): "" or one word of signature.KubeRefusals.
type KubeVerifier interface {
	CheckLegacy(layers []signature.LegacyLayer, digest, repository string) string
	CheckKubelet(bundle []byte, digest string) string
}

// kubeRegistry reads the Kubernetes images' digests and signatures.
type kubeRegistry interface {
	Resolve(ctx context.Context, repo, tag string) (string, error)
	// Legacy are the layers of the ".sig" tag of repo@digest:
	// ErrRegistryUnreachable, ErrNoSignature, ErrSignatureForm.
	Legacy(ctx context.Context, repo, digest string) ([]signature.LegacyLayer, error)
	// TagBundles are up to n Sigstore bundles of an image signature of
	// repo@digest, picked by their own manifests: ErrRegistryUnreachable,
	// ErrNoSignature, ErrSignatureForm.
	TagBundles(ctx context.Context, repo, digest string, n int) ([][]byte, error)
}

// ErrSignatureForm is a signature the registry holds that is not of the
// form one is read in: over its bound, or not a manifest or bundle of its
// kind.
var ErrSignatureForm = errors.New("upgrade: the registry holds a signature of another form")

// kubeImages is the ImageChecker of the agent: the registries read
// anonymously, the signatures checked by v.
type kubeImages struct {
	reg        kubeRegistry
	v          KubeVerifier
	maxBundles int
}

// NewKubeImages returns the agent's ImageChecker: the registries read
// through rt (nil for go-containerregistry's default), anonymously, the
// signatures checked by v.
func NewKubeImages(rt http.RoundTripper, v KubeVerifier) ImageChecker {
	return &kubeImages{reg: NewRegistry(rt).(*registry), v: v, maxBundles: DefaultMaxBundles}
}

func (k *kubeImages) Check(ctx context.Context, image string) (string, Reason) {
	repo, version, suffix, ok := splitImage(image)
	if !ok {
		return "", ReasonImageRepository
	}
	legacy := false
	switch repo {
	case RepoAPIServer, RepoControllerManager, RepoScheduler, RepoProxy:
		// The control-plane images have no suffix.
		if suffix != "" {
			return "", ReasonImageRepository
		}
		legacy = true
	case RepoKubelet:
	default:
		return "", ReasonImageRepository
	}
	digest, err := k.reg.Resolve(ctx, repo, version+suffix)
	switch {
	case errors.Is(err, ErrNotFound):
		return "", ReasonImageNotFound
	case err != nil || !digestForm.MatchString(digest):
		return "", ReasonImageRegistry
	}
	if legacy {
		layers, err := k.reg.Legacy(ctx, repo, digest)
		if why := readReason(err); why != "" {
			return "", why
		}
		return digest, imageReason(k.v.CheckLegacy(layers, digest, repo))
	}
	bundles, err := k.reg.TagBundles(ctx, repo, digest, k.maxBundles)
	if why := readReason(err); why != "" && len(bundles) == 0 {
		return "", why
	}
	first := ""
	for i, b := range bundles {
		if i == k.maxBundles {
			break
		}
		w := k.v.CheckKubelet(b, digest)
		if w == "" {
			return digest, ""
		}
		if first == "" {
			first = w
		}
	}
	if first == "" {
		return "", ReasonImageSigMissing
	}
	return "", imageReason(first)
}

// readReason is the word of a failed read of a signature.
func readReason(err error) Reason {
	switch {
	case err == nil:
		return ""
	case errors.Is(err, ErrNoSignature):
		return ReasonImageSigMissing
	case errors.Is(err, ErrSignatureForm):
		return ReasonImageSigInvalid
	}
	return ReasonImageRegistry
}

// imageReason is the word of a refusal of the Kubernetes images' check.
func imageReason(word string) Reason {
	switch word {
	case "":
		return ""
	case signature.SignatureMissing:
		return ReasonImageSigMissing
	case signature.SignerOther:
		return ReasonImageSigner
	case signature.OtherDigest:
		return ReasonImageOtherDigest
	}
	return ReasonImageSigInvalid
}

// kubeImages checks, before any machine changes, every image the plan's
// changes set: each once, in the order the machines and their fields
// come. The first that does not pass refuses the request, named on the
// first machine whose change sets it. The log names the field, the
// machine and the word, never the image: its registry and repository come
// from the machine's configuration (a private registry's name, for one).
func (r *run) kubeImages(ctx context.Context) (*entry, Reason) {
	e := r.e
	checked := map[string]bool{}
	for _, en := range r.entries {
		for _, ch := range en.kube {
			if ch.from == ch.want {
				continue
			}
			if repo, _, _, ok := splitImage(ch.want); !ok || repo != signedRepository[ch.c.name] {
				e.cfg.Log.Warn("agent: upgrade: an image of the Kubernetes upgrade is not of a repository whose signatures the agent checks",
					"machine", en.addr, "field", ch.c.name, "reason", string(ReasonImageRepository))
				return en, ReasonImageRepository
			}
			if checked[ch.want] {
				continue
			}
			digest, why := e.checkImage(ctx, ch.want)
			if why != "" {
				e.cfg.Log.Warn("agent: upgrade: an image of the Kubernetes upgrade did not pass its signature check",
					"machine", en.addr, "field", ch.c.name, "reason", string(why))
				return en, why
			}
			e.cfg.Log.Info("agent: upgrade: an image's signature was checked", "field", ch.c.name, "version", r.req.ToVersion, "digest", digest)
			checked[ch.want] = true
		}
	}
	return nil, ""
}

// checkImage checks one image, asked again every Poll for up to ReadRetry
// while its registry does not answer; each check is bounded by
// FetchTimeout.
func (e *Engine) checkImage(ctx context.Context, image string) (string, Reason) {
	until := e.cfg.Now().Add(e.cfg.ReadRetry)
	for {
		cctx, cancel := context.WithTimeout(ctx, e.cfg.FetchTimeout)
		digest, why := e.cfg.KubeImages.Check(cctx, image)
		cancel()
		if why != ReasonImageRegistry || ctx.Err() != nil || !e.cfg.Now().Add(e.cfg.Poll).Before(until) {
			return digest, why
		}
		if err := e.cfg.Sleep(ctx, e.cfg.Poll); err != nil {
			return digest, why
		}
	}
}
