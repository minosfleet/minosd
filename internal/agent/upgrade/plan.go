package upgrade

import (
	"context"
	"errors"
	"regexp"
	"strings"

	"github.com/siderolabs/talos/pkg/machinery/api/machine"
	"github.com/siderolabs/talos/pkg/machinery/compatibility"
	"golang.org/x/mod/semver"

	"github.com/minosfleet/minosd/internal/agent/observe"
	"github.com/minosfleet/minosd/internal/agent/signature"
	"github.com/minosfleet/minosd/internal/talosline"
)

// The image factory the installers come from, and the names it gives them.
const (
	// FactoryRegistry is the factory's registry.
	FactoryRegistry = "factory.talos.dev"
	// FactoryURL is the factory as a machine names the one that made it.
	FactoryURL = "https://factory.talos.dev"
	// EmptySchematic is the image factory's schematic without
	// customizations: the SHA-256 of its canonical form "customization:
	// {}\n". Talos names its default installer with it
	// (DefaultInstallerImageSchematic in pkg/images/images.go of
	// siderolabs/talos v1.14.6, the default image of talosctl upgrade).
	EmptySchematic = "376567988ad370138ad8b2698212367b8edcb69b5fd68c80be1f2ec7d603b4ba"
	// lifecycleFrom is the last version whose Talos API has no
	// LifecycleService: the engine installs only through it.
	lifecycleFrom = "v1.13.0-alpha.2"
)

var (
	schematicForm = regexp.MustCompile(`^[0-9a-f]{64}$`)
	platformForm  = regexp.MustCompile(`^[a-z0-9]{1,24}(-[a-z0-9]{1,24}){0,2}$`)
	digestForm    = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
)

// installerRepo is the factory's installer of a machine's platform and
// schematic, as Talos itself names it
// (<factory>/<platform>-installer/<schematic>).
func installerRepo(s Source) string {
	return FactoryRegistry + "/" + s.Platform + "-installer/" + s.Schematic
}

// plan decides, for every chosen machine, before any machine changes:
// where the run takes it (resume), its version's path to the target, the
// Kubernetes it runs, that the target's installer takes its configuration,
// and its installer, resolved and verified. The first
// machine that refuses ends the plan with its reason. A read that fails is
// made again for up to ReadRetry, as a Kubernetes request's plan does: one
// that Talos or the factory missed says nothing of the machine.
func (r *run) plan(ctx context.Context, t Talos) (*entry, Reason) {
	if r.req.Kind == KindKubernetes {
		return r.kubePlan(ctx, t)
	}
	e := r.e
	target := r.req.ToVersion
	tv, err := compatibility.ParseTalosVersion(&machine.VersionInfo{Tag: target})
	if err != nil || !semver.IsValid(target) {
		return nil, ReasonBadRequest
	}
	cps := 0
	for _, en := range r.entries {
		if en.cp {
			cps++
		}
	}
	// Two control planes lose etcd's quorum while one reboots.
	if cps == 2 && !r.req.AllowTwoControlPlanes {
		return nil, ReasonTwoCPs
	}
	var work []*entry
	for _, en := range r.entries {
		if !en.chosen {
			continue
		}
		switch en.step.State {
		case Done, AlreadyAt:
			continue
		case Rebooting, Checking:
			// Judged before the plan (inflight); never planned.
			return en, ReasonUnexpected
		}
		var tag string
		if why := e.reread(ctx, func() (why Reason) {
			tag, why = e.version(ctx, t, en.addr)
			return why
		}, ReasonUnreachable, ReasonVersionUnknown); why != "" {
			return en, why
		}
		en.from = tag
		if en.step.FromVersion == "" {
			en.step.FromVersion = reportedVersion(tag)
		}
		if tag == target && en.takenHeld {
			en.heldAtTarget = true
			continue
		}
		if tag == target {
			// One the session taken over left installed was judged before
			// the plan: this one runs the version without this request.
			en.step.State = AlreadyAt
			continue
		}
		if why := path(tag, target, tv); why != "" {
			return en, why
		}
		en.resume = Installing
		work = append(work, en)
	}
	if len(work) == 0 {
		return nil, ""
	}
	if en, why := r.kubernetes(ctx, t, tv, work); why != "" {
		return en, why
	}
	if en, why := r.configs(ctx, t, work); why != "" {
		return en, why
	}
	return r.installers(ctx, t, work)
}

// beyondNewest says whether a version is of a line newer than the newest
// supported one (talosline). Only a test of what a supported line's own
// machinery would decide replaces it.
var beyondNewest = talosline.BeyondNewest

// path says whether a machine of version tag can go to the target: a
// version it never goes back from, through the LifecycleService, by the
// machinery's compatibility tables.
func path(tag, target string, tv *compatibility.TalosVersion) Reason {
	if !semver.IsValid(tag) {
		return ReasonVersionUnknown
	}
	if semver.Compare(target, tag) <= 0 {
		// The same version is alreadyAt; an older one is never installed.
		return ReasonNotNewer
	}
	if semver.Compare(tag, lifecycleFrom) <= 0 {
		return ReasonTalosTooOld
	}
	if beyondNewest(target) {
		// The machinery's tables may know a line minosd does not support
		// yet: the step is refused as one the tables refuse.
		return ReasonPath
	}
	host, err := compatibility.ParseTalosVersion(&machine.VersionInfo{Tag: tag})
	if err != nil {
		return ReasonVersionUnknown
	}
	if err := tv.UpgradeableFrom(host); err != nil {
		return ReasonPath
	}
	return ""
}

// version is a machine's version tag.
func (e *Engine) version(ctx context.Context, t Talos, node string) (string, Reason) {
	rctx, cancel := context.WithTimeout(ctx, e.cfg.ReadTimeout)
	defer cancel()
	v, err := t.Version(rctx, node)
	switch {
	case err != nil:
		return "", ReasonUnreachable
	case v.Tag == "":
		return "", ReasonVersionUnknown
	}
	return v.Tag, ""
}

// The control plane's static pods whose images say the Kubernetes version
// it runs.
var controlPlanePods = []string{"kube-system/kube-apiserver-", "kube-system/kube-controller-manager-", "kube-system/kube-scheduler-"}

// kubernetes says whether the target supports the Kubernetes the cluster
// runs: the kubelet of every machine the run installs, and the API server,
// controller manager and scheduler of every control plane, chosen or not.
func (r *run) kubernetes(ctx context.Context, t Talos, tv *compatibility.TalosVersion, work []*entry) (*entry, Reason) {
	e := r.e
	supported := func(image string) Reason {
		kv, err := compatibility.KubernetesVersionFromImageRef(image)
		if err != nil {
			return ReasonK8sUnknown
		}
		if err := kv.SupportedWith(tv); err != nil {
			return ReasonK8sNotSupported
		}
		return ""
	}
	for _, en := range work {
		var image string
		if err := e.retried(ctx, func(rctx context.Context) (err error) {
			image, err = t.KubeletImage(rctx, en.addr)
			return err
		}); err != nil {
			return en, ReasonK8sUnknown
		}
		if why := supported(image); why != "" {
			return en, why
		}
	}
	for _, en := range r.entries {
		if !en.cp {
			continue
		}
		var pods []observe.StaticPodStatus
		if err := e.retried(ctx, func(rctx context.Context) (err error) {
			pods, err = t.StaticPodStatuses(rctx, en.addr)
			return err
		}); err != nil {
			return en, ReasonK8sUnknown
		}
		for _, prefix := range controlPlanePods {
			found := false
			for _, p := range pods {
				if !strings.HasPrefix(p.ID, prefix) {
					continue
				}
				for _, image := range p.Images {
					found = true
					if why := supported(image); why != "" {
						return en, why
					}
				}
			}
			if !found {
				return en, ReasonK8sUnknown
			}
		}
	}
	return nil, ""
}

// installers names each machine's installer from its own source, resolves
// each installer once to a digest, and checks its signature: the first of
// up to MaxBundles of the factory's signatures that passes. A machine's
// installer is set only when it passed.
func (r *run) installers(ctx context.Context, t Talos, work []*entry) (*entry, Reason) {
	e := r.e
	if r.req.Schematic != "" && len(work) > 0 {
		// A named schematic is read and checked once, before any machine:
		// official system extensions only.
		if why := r.namedSchematic(ctx); why != "" {
			return nil, why
		}
	}
	byRepo := map[string]*installer{}
	// The machines' own schematics a named one replaces, each read and
	// checked once.
	ownRead := map[string]Reason{}
	for _, en := range work {
		var src Source
		if err := e.retried(ctx, func(rctx context.Context) (err error) {
			src, err = t.Source(rctx, en.addr, en.from)
			return err
		}); err != nil {
			return en, ReasonUnreachable
		}
		own, why := ownSchematic(src)
		switch named := r.req.Schematic; {
		case named == "":
			// Each machine's own.
			if why != "" {
				return en, why
			}
			if src.NoSchematic {
				e.cfg.Log.Info("agent: upgrade: a machine with no schematic and no extension is taken as installed from Talos's own installer",
					"machine", en.addr, "schematic", own, "arch", src.Arch)
			}
			src.Schematic = own
		case why == ReasonSchematic:
			// What the named schematic would change cannot be told.
			return en, why
		case (why == "" || why == ReasonNotFactory) && own != named && r.ownOnlyExtensions(ctx, own, ownRead) != "":
			// The machine's own schematic holds more than official
			// extensions (an overlay, kernel arguments, a configuration):
			// installing the named one would take them away. Never, also
			// with the acknowledgement. Ids name content, so the public
			// factory's text of the id is the machine's schematic also when
			// another factory built its image; one it does not have refuses.
			return en, ownRead[own]
		case (why != "" || own != named) && !r.req.SchematicOverride:
			// The named schematic is not the machine's own (or the
			// machine's own cannot be named): its extensions change, which
			// the owner did not acknowledge.
			return en, ReasonSchematicNotAck
		default:
			src.Schematic = named
		}
		switch {
		case src.SecureBoot:
			return en, ReasonSecureBoot
		case !platformForm.MatchString(src.Platform):
			return en, ReasonPlatform
		}
		repo := installerRepo(src)
		if inst, ok := byRepo[repo]; ok {
			en.inst = inst
			continue
		}
		var inst *installer
		if why := e.reread(ctx, func() (why Reason) {
			inst, why = r.verified(ctx, repo, src.Platform+"-installer/"+src.Schematic)
			return why
		}, ReasonRegistry); why != "" {
			return en, why
		}
		byRepo[repo], en.inst = inst, inst
	}
	return nil, ""
}

// ownSchematic is the public factory's schematic a machine was installed
// from: its own (ImageFactorySchematic, or the extension "schematic"), or,
// for an amd64 machine with no schematic and no extension at all, which
// Talos's own installer made, the empty schematic (what talosctl upgrade
// installs by default on metal). why says when there is none: the
// schematic cannot be read or is not of its form (schematicUnknown), the
// machine runs extensions without one (extensionsNoSchematic), it has
// neither and is not amd64 (stockOtherArch), or another factory made it,
// or the machine does not name its factory (notFactory, with its
// schematic).
func ownSchematic(src Source) (schematic string, why Reason) {
	switch {
	case src.NoSchematic && (src.Schematic != "" || src.Factory != ""):
		return "", ReasonSchematic
	case src.NoSchematic && src.Extensions != 0:
		return "", ReasonExtensionsNoSchematic
	case src.NoSchematic && src.Arch != "amd64":
		// Only on amd64 is a machine with neither taken as stock: an image
		// built with an overlay (a single-board computer) has neither too.
		return "", ReasonStockArch
	case src.NoSchematic:
		return EmptySchematic, ""
	case !schematicForm.MatchString(src.Schematic):
		return "", ReasonSchematic
	case strings.TrimSuffix(src.Factory, "/") != FactoryURL:
		// A machine that does not name its factory is not taken to be the
		// public one's.
		return src.Schematic, ReasonNotFactory
	}
	return src.Schematic, ""
}

// verified resolves repo at the target to a digest and checks that the
// factory signed exactly that digest.
func (r *run) verified(ctx context.Context, repo, image string) (*installer, Reason) {
	e := r.e
	rctx, cancel := context.WithTimeout(ctx, e.cfg.FetchTimeout)
	digest, err := e.cfg.Registry.Resolve(rctx, repo, r.req.ToVersion)
	cancel()
	switch {
	case errors.Is(err, ErrNotFound):
		return nil, ReasonNoInstaller
	case err != nil || !digestForm.MatchString(digest):
		return nil, ReasonRegistry
	}
	rctx, cancel = context.WithTimeout(ctx, e.cfg.FetchTimeout)
	bundles, err := e.cfg.Registry.Bundles(rctx, repo, digest, e.cfg.MaxBundles)
	cancel()
	switch {
	case errors.Is(err, ErrNoSignature):
		return nil, ReasonSigMissing
	case err != nil && len(bundles) == 0:
		return nil, ReasonRegistry
	case len(bundles) == 0:
		return nil, ReasonSigMissing
	}
	first := ""
	for i, b := range bundles {
		if i == e.cfg.MaxBundles {
			break
		}
		refused := e.cfg.Verifier.Check(b, digest, image)
		if refused == "" {
			return &installer{repo: repo, digest: digest}, ""
		}
		if first == "" {
			first = refused
		}
	}
	return nil, signatureReason(first)
}

// signatureReason is the reason of a refusal of the signature check.
func signatureReason(word string) Reason {
	switch word {
	case signature.SignatureMissing:
		return ReasonSigMissing
	case signature.SignerNotFactory:
		return ReasonSigner
	case signature.OtherDigest:
		return ReasonOtherDigest
	case signature.NotSignature:
		return ReasonNotSignature
	case signature.OtherInstaller:
		return ReasonOtherInstaller
	}
	return ReasonSigInvalid
}
