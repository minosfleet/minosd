package upgrade

import (
	"cmp"
	"context"
	"errors"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/minosfleet/minosd/internal/agent/observe"
	"github.com/siderolabs/talos/pkg/machinery/api/machine"
	"github.com/siderolabs/talos/pkg/machinery/compatibility"
	"golang.org/x/mod/semver"
)

// A Kubernetes upgrade (Request.Kind KindKubernetes) moves the image
// fields of a machine's configuration, as talosctl upgrade-k8s patches
// them, and ends with the bootstrap manifests sync (msync.go).
//
// Before any machine changes (kubePlan): every member runs Talos 1.13 or
// later (the sync's server-side apply) and its Talos supports the
// target by the machinery's compatibility tables; the target is the same
// minor as the lowest version any API server, controller manager,
// scheduler or kubelet of the cluster runs, or the next; no chosen
// machine runs anything newer than the target; a control plane not chosen
// already runs the target in every component; the bootstrap manifests a
// control plane renders are of the kinds and the namespace the sync
// applies, and on a minor step the pre-checks of talosctl upgrade-k8s pass
// (Manifests.Check); each chosen
// machine's change of each field is built from its own configuration; and
// every image the changes set is of its field's repository and signed by
// that repository's identity (kubeimages.go).
//
// Per machine (kubeMachine), control planes one at a time, a first worker
// alone, workers in batches, the agent's own machine handed to a standby
// or, without one, last: the target
// images are pulled; on a control plane the API server, then the
// controller manager, then the scheduler, each one change waited on until
// its static pod runs the target and is Ready; then the kube-proxy field;
// then, after a check that every control plane's API server runs at least
// the target, a cordon and a drain when the request asks for
// them, and the kubelet, waited on until Talos's kubelet service runs the
// target healthy and the Node says the target, Ready, with a heartbeat
// newer than the one read before the change. A cluster of several chosen
// control planes, or whose agent runs on one of them, first moves the
// API server of every chosen control plane, then the rest of each one's
// static pods and its kube-proxy field (kubeFirst), so that no component
// and no kubelet is ever newer than an API server it talks to.
//
// Each change keeps the image's registry and repository and changes only
// its tag (a kubelet's -fat or -slim kept), in the field the machine holds
// (v1alpha1, or the 1.14 Kube*Config document). It is built from the
// machine's configuration as it runs, read again right before it is sent,
// tried in Talos's try mode, and confirmed only after its gates passed
// Stable reads in a row with the window's margin left; a gate that does not
// pass leaves the try to Talos, which takes it back at the window's end,
// and stops the request. While the try is pending, a terminal signal of a
// closed list (terminal) ends it sooner: the configuration from before the
// try is applied without a reboot (rollBackEarly). Nothing of a
// configuration leaves the engine.

// component is a field a Kubernetes upgrade moves.
type component struct {
	// name is the field's name for Images.
	name  string
	state State
	// pod is the start of the id of the component's static pod; "" for
	// one that is not a static pod.
	pod string
	// cri says that the image is pulled where the kubelet's pods find it.
	cri bool
}

var (
	compAPIServer         = component{"apiServer", UpgradingAPIServer, "kube-system/kube-apiserver-", true}
	compControllerManager = component{"controllerManager", UpgradingControllerManager, "kube-system/kube-controller-manager-", true}
	compScheduler         = component{"scheduler", UpgradingScheduler, "kube-system/kube-scheduler-", true}
	compProxy             = component{"kubeProxy", SettingKubeProxy, "", false}
	compKubelet           = component{"kubelet", UpgradingKubelet, "", false}
)

// controlPlaneComponents are a control plane's static pods, in the order
// they are moved, as talosctl upgrade-k8s moves them.
var controlPlaneComponents = []component{compAPIServer, compControllerManager, compScheduler}

// kubeChange is one field of a machine to move: from the image it names to
// want.
type kubeChange struct {
	c    component
	from string
	want string
}

// Configs reads a machine's configuration and changes it. Its errors are
// classes; nothing Talos says leaves it.
type Configs interface {
	// Active is the configuration the machine runs, secrets included: the
	// owner's part. When the machine holds a document of a name kept for
	// the agent (agentdocs) the error is ErrLeftOut, and the owner's part
	// is given with it, for a read that only looks.
	Active(ctx context.Context, node string) ([]byte, error)
	// Stored is the configuration the machine keeps, as Active; found is
	// false when it keeps none since its boot.
	Stored(ctx context.Context, node string) (raw []byte, found bool, err error)
	// ActiveVersion is the version of the active configuration's
	// resource: 1 after a boot, before any apply.
	ActiveVersion(ctx context.Context, node string) (uint64, error)
	// Apply sends a whole configuration: with try, in Talos's try mode,
	// taken back after window unless an apply without try keeps it;
	// without, in the mode that applies without a reboot and keeps it.
	// ErrConfigLocked when the machine was applying another.
	Apply(ctx context.Context, node string, cfg []byte, try bool, window time.Duration) error
	Close() error
}

// ErrLeftOut is Configs' answer for a machine that holds a document of a
// name kept for the agent, its own or another: the owner's part leaves it
// out, and a change built on that part and sent whole would remove it. A
// machine about to be written is refused with ReasonImageNotBuilt (the
// change would change more than the one image field), and not read again;
// a read that only looks takes the owner's part given with it
// (lookConfig).
var ErrLeftOut = errors.New("upgrade: the machine holds documents of the agent's names, which a change of its configuration would remove")

// ErrConfigLocked is Configs.Apply's answer while the machine applies
// another configuration.
var ErrConfigLocked = errors.New("upgrade: the machine is applying another configuration")

// Images reads and changes the image fields of a configuration, in memory.
type Images interface {
	// Image is the image the configuration names for the field, "" when
	// the field is not set.
	Image(raw []byte, field string) (string, error)
	// Build is the configuration with the field set to image, and nothing
	// else changed.
	Build(raw []byte, field, image string) ([]byte, error)
	// Same says whether two configurations hold the same leaves.
	Same(a, b []byte) bool
	// ProxyOn says whether the configuration runs kube-proxy (it does not
	// disable it).
	ProxyOn(raw []byte) (bool, error)
}

// DefaultProxyRepository is the kube-proxy image's repository that a
// control plane gets when its kube-proxy field is not set: talosctl
// upgrade-k8s's default (its --proxy-image), which sets the field on every
// upgrade, so that Talos renders kube-proxy at the target and not at its
// own default version.
const DefaultProxyRepository = "registry.k8s.io/kube-proxy"

// tried is a change this process tried on a machine and has not seen kept
// or taken back: the configuration before it, the one sent, when, its
// window, the field, and the kubelet heartbeat read before a kubelet
// change. shown says that the static pod's status may say it ready on the
// target without this try: it did before the try, or was not read then, or
// the try is taken up again. In memory only.
type tried struct {
	field     string
	before    []byte
	sent      []byte
	at        time.Time
	window    time.Duration
	heartbeat time.Time
	shown     bool
}

func (e *Engine) triedOn(node string) *tried {
	e.triesMu.Lock()
	defer e.triesMu.Unlock()
	return e.tries[node]
}

// tryOpen says whether a change this process tried on the machine may still
// be pending there. Once its window and the wait for Talos's rollback are
// over it is not: Talos took it back, or another process of the agent kept
// it (a session that took the request over), which this one never hears.
func (e *Engine) tryOpen(node string) bool {
	t := e.triedOn(node)
	return t != nil && !e.cfg.Now().After(t.at.Add(t.window+e.cfg.RollbackWait))
}

func (e *Engine) remember(node string, t *tried) {
	e.triesMu.Lock()
	defer e.triesMu.Unlock()
	e.tries[node] = t
}

func (e *Engine) forget(node string) {
	e.triesMu.Lock()
	defer e.triesMu.Unlock()
	delete(e.tries, node)
}

// minSyncTalos is the oldest Talos line the manifests sync runs on.
const minSyncTalos = "v1.13"

// kubeTagForm is an image tag of a Kubernetes version a change moves: the
// version, and for a kubelet image one of Talos's suffixes.
var kubeTagForm = regexp.MustCompile(`^(v(0|[1-9][0-9]{0,2})\.(0|[1-9][0-9]{0,2})\.(0|[1-9][0-9]{0,2})(-(alpha|beta|rc)\.(0|[1-9][0-9]{0,2}))?)(-fat|-slim)?$`)

// splitImage is an image named by a tag of a version: its registry and
// repository, its version, and its suffix (-fat or -slim). ok is false for
// an image pinned by digest or whose tag is not a version.
func splitImage(image string) (repo, version, suffix string, ok bool) {
	if strings.Contains(image, "@") {
		return "", "", "", false
	}
	i := strings.LastIndex(image, ":")
	if i <= 0 || i < strings.LastIndex(image, "/") {
		return "", "", "", false
	}
	m := kubeTagForm.FindStringSubmatch(image[i+1:])
	if m == nil {
		return "", "", "", false
	}
	return image[:i], m[1], m[8], true
}

// sameRepository says whether image is want's repository, with its
// suffix, on a version not after target: a field the plan read, or one a
// try of this request had moved, that Talos took back since.
func sameRepository(image, want, target string) bool {
	repo, v, suffix, ok := splitImage(image)
	wrepo, _, wsuffix, wok := splitImage(want)
	return ok && wok && repo == wrepo && suffix == wsuffix && semver.Compare(v, target) <= 0
}

// imageVersion is the Kubernetes version an image runs, also one pinned by
// digest: the version of its tag, without a suffix; "" when its tag is not
// a version.
func imageVersion(image string) string {
	i := strings.LastIndex(image, ":v")
	if i < 0 {
		return ""
	}
	tag := image[i+1:]
	if j := strings.Index(tag, "@"); j >= 0 {
		tag = tag[:j]
	}
	m := kubeTagForm.FindStringSubmatch(tag)
	if m == nil {
		return ""
	}
	return m[1]
}

// kubeRunning are the Kubernetes versions a machine runs: its kubelet's,
// as Talos runs it, and on a control plane its static pods'. The error is
// errNoVersion for an image whose tag is not a version, which another read
// does not change; any other is a read that failed or did not show a
// component, as one does while its pod is made again.
func (r *run) kubeRunning(ctx context.Context, t Talos, en *entry) ([]string, error) {
	e := r.e
	rctx, cancel := context.WithTimeout(ctx, e.cfg.ReadTimeout)
	defer cancel()
	image, err := t.KubeletImage(rctx, en.addr)
	switch {
	case err != nil:
		return nil, err
	case image == "":
		return nil, errNotRead
	case imageVersion(image) == "":
		return nil, errNoVersion
	}
	out := []string{imageVersion(image)}
	if !en.cp {
		return out, nil
	}
	pods, err := t.StaticPodStatuses(rctx, en.addr)
	if err != nil {
		return nil, err
	}
	for _, c := range controlPlaneComponents {
		found := false
		for _, p := range pods {
			if !strings.HasPrefix(p.ID, c.pod) {
				continue
			}
			for _, image := range p.Images {
				v := imageVersion(image)
				if v == "" {
					return nil, errNoVersion
				}
				found = true
				out = append(out, v)
			}
		}
		if !found {
			return nil, errNotRead
		}
	}
	return out, nil
}

var (
	errNoVersion = errors.New("upgrade: an image a machine runs names no version")
	errNotRead   = errors.New("upgrade: what the machines run or render was not read")
)

// leftOut says that en is a worker the request does not name, in a run
// taken over that had begun its machines: the session taken over checked it
// before the first of them. Its silence now ends nothing, or a try pending
// elsewhere would be taken back for it. A report from before the plan (every
// machine pending) proves no check, and no try is pending then.
func (r *run) leftOut(en *entry) bool {
	return !en.cp && !en.chosen && slices.ContainsFunc(r.req.Last, func(s MachineStep) bool {
		return s.State != Pending && s.State != NotChosen
	})
}

// kubePlan decides, before any machine changes, the request's path and
// each chosen machine's changes.
func (r *run) kubePlan(ctx context.Context, t Talos) (*entry, Reason) {
	e := r.e
	target := r.req.ToVersion
	if !releaseForm.MatchString(target) || e.cfg.OpenConfigs == nil || e.cfg.Images == nil || e.cfg.Manifests == nil || e.cfg.KubeImages == nil {
		return nil, ReasonBadRequest
	}
	kv, err := compatibility.ParseKubernetesVersion(strings.TrimPrefix(target, "v"))
	if err != nil {
		return nil, ReasonBadRequest
	}
	running := map[*entry][]string{}
	silent := map[*entry]bool{}
	lowest := ""
	for _, en := range r.entries {
		var vs []string
		var unread error
		_ = e.retried(ctx, func(context.Context) error {
			// A machine left out is asked once: the window of a pending
			// try runs meanwhile.
			if vs, unread = r.kubeRunning(ctx, t, en); errors.Is(unread, errNoVersion) || r.leftOut(en) {
				return nil
			}
			return unread
		})
		if r.leftOut(en) && ctx.Err() == nil && !errors.Is(unread, errNoVersion) {
			why := ReasonUnreachable
			if unread == nil {
				_, why = e.version(ctx, t, en.addr)
			}
			if ctx.Err() == nil && (why == ReasonUnreachable || why == ReasonVersionUnknown) {
				e.cfg.Log.Warn("agent: upgrade: a worker the request does not name does not answer; the run taken over goes on without its checks", "machine", en.addr)
				silent[en] = true
				continue
			}
		}
		if unread != nil {
			return en, r.calledOffOr(ctx, ReasonK8sUnknown)
		}
		running[en] = vs
		for _, v := range vs {
			if lowest == "" || semver.Compare(v, lowest) < 0 {
				lowest = v
			}
		}
		var tag string
		if why := e.reread(ctx, func() (why Reason) {
			tag, why = e.version(ctx, t, en.addr)
			return why
		}, ReasonUnreachable, ReasonVersionUnknown); why != "" {
			return en, r.calledOffOr(ctx, why)
		}
		tv, err := compatibility.ParseTalosVersion(&machine.VersionInfo{Tag: tag})
		if err != nil {
			return en, ReasonVersionUnknown
		}
		if semver.Compare(semver.MajorMinor(tag), minSyncTalos) < 0 {
			// The manifests sync applies server-side, as talosctl does
			// from Talos 1.13 on; earlier lines are not supported.
			return en, ReasonTalosTooOld
		}
		if beyondNewest(tag) {
			// A machine of a line not supported yet, which the machinery's
			// tables may know: refused as a Talos they do not support.
			return en, ReasonK8sNotSupported
		}
		if kv.SupportedWith(tv) != nil {
			return en, ReasonK8sNotSupported
		}
	}
	if why := kubePath(lowest, target); why != "" {
		return nil, why
	}
	// The manifests the sync will apply fit it, and, on a minor step,
	// talosctl upgrade-k8s's pre-checks pass on every member: before any
	// machine changes. A patch step runs no pre-check.
	var cps, workers []string
	for _, en := range r.entries {
		switch {
		case silent[en]:
		case en.cp:
			cps = append(cps, en.addr)
		default:
			workers = append(workers, en.addr)
		}
	}
	// Bounded as reads are: one for each control plane's manifests, one
	// for each member in the pre-checks, the inventory and the listing of
	// objects of removed APIs.
	var found []Finding
	why := e.reread(ctx, func() (why Reason) {
		cctx, cancel := context.WithTimeout(ctx, time.Duration(len(cps)+len(r.entries)+2)*e.cfg.ReadTimeout)
		defer cancel()
		found, why = e.cfg.Manifests.Check(cctx, PreCheck{From: lowest, To: target, ControlPlanes: cps, Workers: workers, Leave: r.req.LeaveManifests})
		return why
	}, ReasonManifestsUnread, ReasonPreCheckUnread)
	r.findings = found
	if why == "" && !r.look {
		// What a person did not accept by name refuses the request.
		why = notAccepted(found, r.req.Accepted)
	}
	if why != "" {
		why = r.calledOffOr(ctx, why)
		e.cfg.Log.Warn("agent: upgrade: a check before the Kubernetes upgrade refused the request", "reason", string(why))
		return nil, why
	}
	for _, en := range r.entries {
		for _, v := range running[en] {
			switch {
			case !en.chosen && en.cp && v != target:
				// A kubelet moved by this request could be newer than this
				// control plane's API server.
				return en, ReasonCPsFirst
			case en.chosen && semver.Compare(v, target) > 0:
				return en, ReasonNotNewer
			}
		}
	}
	cs, err := e.openConfigs(ctx)
	if err != nil {
		return nil, ReasonUnreachable
	}
	defer cs.Close() //nolint:errcheck // a reader that does not close has nothing to lose
	for _, en := range r.entries {
		if !en.chosen && en.cp {
			// A control plane the request leaves out must already be at
			// the target in every field the request would move, its
			// kube-proxy field too: the sync that ends the request reads a
			// control plane's rendering of kube-proxy, which only the
			// image step of a control plane brings to the target. Without
			// this a request of the workers alone would change them and
			// then end proxyNotOnTarget. Only looked at: nothing is sent
			// to it.
			raw, why := e.lookConfig(ctx, cs, en.addr)
			if why != "" {
				return en, why
			}
			changes, why := r.kubeChanges(raw, true, target)
			if why != "" {
				return en, why
			}
			for _, ch := range changes {
				if ch.from != ch.want {
					return en, ReasonCPsFirst
				}
			}
			continue
		}
		if !en.chosen || en.step.State == Done || en.step.State == AlreadyAt {
			continue
		}
		raw, why := e.activeConfig(ctx, cs, en.addr)
		if why != "" {
			return en, why
		}
		clean, why := e.clean(ctx, cs, en.addr, raw)
		if why != "" {
			return en, why
		}
		if !clean && len(r.req.Last) == 0 {
			// A new run begins only on machines that keep what they run.
			// At a takeover a try may be pending, perhaps one the session
			// taken over sent before its report said so: settled judges it
			// at the field it changes.
			return en, ReasonTryPending
		}
		changes, why := r.kubeChanges(raw, en.cp, target)
		if why != "" {
			return en, why
		}
		en.kube = changes
		en.clean = clean
		if en.cp {
			en.step.ProxyOff = e.proxyOff(raw, changes)
		}
		from := ""
		at := true
		for _, v := range running[en] {
			if from == "" || semver.Compare(v, from) < 0 {
				from = v
			}
			at = at && v == target
		}
		for _, ch := range changes {
			at = at && ch.from == ch.want
		}
		// A machine keeps what it runs before it is already at the version:
		// a try pending would be taken back by Talos.
		at = at && clean
		if en.step.FromVersion == "" {
			en.step.FromVersion = reportedVersion(from)
		}
		if at && en.step.State == Pending {
			en.step.State = AlreadyAt
			continue
		}
		en.resume = PullingImages
	}
	// Every image the changes set is signed by its repository's identity,
	// before any machine changes.
	return r.kubeImages(ctx, cs)
}

func or(why, otherwise Reason) Reason {
	if why != "" {
		return why
	}
	return otherwise
}

// kubePath says whether a cluster whose lowest version is lowest can go
// to target: the same minor or the next, never a lower version.
func kubePath(lowest, target string) Reason {
	if !semver.IsValid(lowest) || !semver.IsValid(target) {
		return ReasonK8sUnknown
	}
	if semver.Major(lowest) != semver.Major(target) {
		return ReasonPath
	}
	lm, tm := minorOf(lowest), minorOf(target)
	switch {
	case semver.Compare(target, lowest) < 0:
		return ReasonNotNewer
	case tm != lm && tm != lm+1:
		return ReasonPath
	}
	return ""
}

func minorOf(v string) int {
	mm := strings.TrimPrefix(semver.MajorMinor(v), semver.Major(v)+".")
	n := 0
	for _, c := range mm {
		n = n*10 + int(c-'0')
	}
	return n
}

// proxyOff says what the run does with the kube-proxy field of a control
// plane whose configuration has kube-proxy off, changes being its fields to
// move; "" where it is on. It only explains the steps: a configuration that
// does not say whether kube-proxy is on is refused where that decides
// something (kubeChanges), not here.
func (e *Engine) proxyOff(raw []byte, changes []kubeChange) string {
	on, err := e.cfg.Images.ProxyOn(raw)
	if err != nil || on {
		return ""
	}
	if slices.ContainsFunc(changes, func(ch kubeChange) bool { return ch.c == compProxy }) {
		return ProxyVersionOnly
	}
	return ProxyNoImage
}

// kubeChanges are a machine's fields to move, in their order, each built
// once on its configuration as a trial: a control plane's three static
// pods and its kube-proxy field, then any machine's kubelet. A kube-proxy
// field that is not set is set as talosctl upgrade-k8s sets it, to
// DefaultProxyRepository at the target, unless the configuration disables
// kube-proxy (then it is left as it is); any other field that is not set
// refuses.
func (r *run) kubeChanges(raw []byte, cp bool, target string) ([]kubeChange, Reason) {
	e := r.e
	comps := []component{compKubelet}
	if cp {
		comps = []component{compAPIServer, compControllerManager, compScheduler, compProxy, compKubelet}
	}
	var out []kubeChange
	for _, c := range comps {
		image, err := e.cfg.Images.Image(raw, c.name)
		switch {
		case err != nil:
			return nil, ReasonConfigUnread
		case image == "" && c == compProxy:
			on, err := e.cfg.Images.ProxyOn(raw)
			if err != nil {
				return nil, ReasonConfigUnread
			}
			if !on {
				continue
			}
			want := DefaultProxyRepository + ":" + target
			if _, err := e.cfg.Images.Build(raw, c.name, want); err != nil {
				return nil, ReasonImageNotBuilt
			}
			out = append(out, kubeChange{c: c, want: want})
			continue
		case image == "":
			return nil, ReasonImageNotSet
		}
		repo, version, suffix, ok := splitImage(image)
		if !ok || (suffix != "" && c != compKubelet) {
			return nil, ReasonImagePinned
		}
		if semver.Compare(version, target) > 0 {
			return nil, ReasonNotNewer
		}
		ch := kubeChange{c: c, from: image, want: repo + ":" + target + suffix}
		if ch.from != ch.want {
			if _, err := e.cfg.Images.Build(raw, c.name, ch.want); err != nil {
				return nil, ReasonImageNotBuilt
			}
		}
		out = append(out, ch)
	}
	return out, ""
}

// retried runs read until it succeeds, for up to ReadRetry, a read every
// Poll; each read is bounded by ReadTimeout.
func (e *Engine) retried(ctx context.Context, read func(context.Context) error) error {
	until := e.cfg.Now().Add(e.cfg.ReadRetry)
	for {
		rctx, cancel := context.WithTimeout(ctx, e.cfg.ReadTimeout)
		err := read(rctx)
		cancel()
		if err == nil || ctx.Err() != nil || !e.cfg.Now().Add(e.cfg.Poll).Before(until) {
			return err
		}
		if serr := e.cfg.Sleep(ctx, e.cfg.Poll); serr != nil {
			return err
		}
	}
}

// reread is retried for a read that ends in a word: again while the word is
// one of unread. It returns the last read's word; a call-off ends the wait.
func (e *Engine) reread(ctx context.Context, read func() Reason, unread ...Reason) (why Reason) {
	_ = e.retried(ctx, func(context.Context) error {
		if why = read(); slices.Contains(unread, why) {
			return errNotRead
		}
		return nil
	})
	return why
}

// activeConfig is the configuration a machine about to be written runs,
// read again for up to ReadRetry while the read fails; ReasonImageNotBuilt
// for one that holds documents of the agent's names.
func (e *Engine) activeConfig(ctx context.Context, cs Configs, node string) ([]byte, Reason) {
	raw, left, why := e.readActive(ctx, cs, node)
	switch {
	case why != "":
		return nil, why
	case left:
		return nil, ReasonImageNotBuilt
	}
	return raw, ""
}

// lookConfig is the configuration a machine runs, for a read that only
// looks: nothing built on it is sent to that machine. It is the owner's
// part, whatever was left out of it.
func (e *Engine) lookConfig(ctx context.Context, cs Configs, node string) ([]byte, Reason) {
	raw, _, why := e.readActive(ctx, cs, node)
	return raw, why
}

// readActive is Configs.Active read again for up to ReadRetry while it
// fails; left says that the owner's part left something out.
func (e *Engine) readActive(ctx context.Context, cs Configs, node string) (_ []byte, left bool, _ Reason) {
	var raw []byte
	err := e.retried(ctx, func(rctx context.Context) error {
		var err error
		raw, err = cs.Active(rctx, node)
		if errors.Is(err, ErrLeftOut) {
			left, err = true, nil
		}
		if err == nil && len(raw) == 0 {
			err = errEmptyConfig
		}
		return err
	})
	if err != nil {
		return nil, false, ReasonConfigUnread
	}
	return raw, left, ""
}

var errEmptyConfig = errors.New("upgrade: an empty configuration")

// storedConfig is the configuration a machine keeps, found false when it
// keeps none since its boot, read again for up to ReadRetry while the
// read fails.
func (e *Engine) storedConfig(ctx context.Context, cs Configs, node string) ([]byte, bool, Reason) {
	var stored []byte
	var found, left bool
	if err := e.retried(ctx, func(rctx context.Context) error {
		var err error
		stored, found, err = cs.Stored(rctx, node)
		if errors.Is(err, ErrLeftOut) {
			left = true
			return nil
		}
		return err
	}); err != nil {
		return nil, false, ReasonConfigUnread
	}
	if left {
		return nil, false, ReasonImageNotBuilt
	}
	return stored, found, ""
}

// openConfigs opens the Talos API for configurations, tried again for up
// to ReadRetry while it fails.
func (e *Engine) openConfigs(ctx context.Context) (Configs, error) {
	var cs Configs
	err := e.retried(ctx, func(rctx context.Context) error {
		var err error
		cs, err = e.cfg.OpenConfigs(rctx)
		return err
	})
	return cs, err
}

// clean says whether a machine keeps what it runs: its stored
// configuration is the active one, or, when it keeps none since its boot,
// nothing was applied since (the apply engine's rule).
func (e *Engine) clean(ctx context.Context, cs Configs, node string, active []byte) (bool, Reason) {
	stored, found, why := e.storedConfig(ctx, cs, node)
	if why != "" {
		return false, why
	}
	if found {
		return e.cfg.Images.Same(active, stored), ""
	}
	var v uint64
	if err := e.retried(ctx, func(rctx context.Context) error {
		var err error
		v, err = cs.ActiveVersion(rctx, node)
		return err
	}); err != nil {
		return false, ReasonConfigUnread
	}
	return v == 1, ""
}

// keepRunning gives a machine that kept nothing since its boot a kept
// configuration right before its first try, exactly the one it runs, so
// that a try Talos takes back does not read as one still pending to every
// later run (the apply engine's rule; its keepRunning says why). It is sent
// only by a process still live and where no try is pending, both asked
// again before each send. A machine that refused it is tried all the same;
// one whose answer did not come is watched for an apply's time first.
func (r *run) keepRunning(ctx context.Context, cs Configs, node string, before []byte) Reason {
	e := r.e
	wait := e.cfg.LockBackoff
	for try := 0; ; try++ {
		if kept, why := e.keeps(ctx, cs, node, before); why != "" || kept {
			return why
		}
		clean, why := e.clean(ctx, cs, node, before)
		switch {
		case why != "":
			return why
		case !clean:
			// Nothing kept, and written to since its boot: this process's
			// own try went back (settled). It is not known to be the last
			// write, so nothing is kept for it.
			return ""
		}
		if why := e.stillRuns(ctx, cs, node, before); why != "" {
			return why
		}
		if ctx.Err() != nil || !r.live() {
			return ReasonCanceled
		}
		actx, cancel := context.WithTimeout(ctx, e.cfg.ApplyTimeout)
		err := cs.Apply(actx, node, before, false, 0)
		cancel()
		switch {
		case err == nil:
			e.cfg.Log.Info("agent: upgrade: the machine kept nothing since its boot; it now keeps the configuration it runs", "machine", node)
		case !errors.Is(err, ErrConfigLocked):
			if why := e.keptLate(ctx, cs, node, before); why != "" {
				return why
			}
		case try >= e.cfg.LockRetries:
			return ReasonConfigLocked
		default:
			if err := e.cfg.Sleep(ctx, wait); err != nil {
				return ReasonCanceled
			}
			wait *= 2
			continue
		}
		return e.stillRuns(ctx, cs, node, before)
	}
}

// keptLate watches a machine whose answer to keepRunning was an error, for
// an apply's time: until it keeps what was sent, or the time is over and
// Talos refused it.
func (e *Engine) keptLate(ctx context.Context, cs Configs, node string, before []byte) Reason {
	until := e.cfg.Now().Add(e.cfg.ApplyTimeout)
	for {
		kept, why := e.keeps(ctx, cs, node, before)
		if kept || why != "" {
			return why
		}
		if !e.cfg.Now().Before(until) {
			e.cfg.Log.Warn("agent: upgrade: the machine did not take the configuration it runs as the one it keeps; it is tried all the same", "machine", node)
			return ""
		}
		if err := e.cfg.Sleep(ctx, e.cfg.Poll); err != nil {
			return ReasonCanceled
		}
	}
}

// keeps says whether a machine keeps before: false while it kept nothing
// since its boot, ReasonTryPending when it keeps another configuration.
func (e *Engine) keeps(ctx context.Context, cs Configs, node string, before []byte) (bool, Reason) {
	stored, found, why := e.storedConfig(ctx, cs, node)
	if why == "" && found && !e.cfg.Images.Same(stored, before) {
		return false, ReasonTryPending
	}
	return found, why
}

// stillRuns says ReasonConfigChanged of a machine that runs another
// configuration than before.
func (e *Engine) stillRuns(ctx context.Context, cs Configs, node string, before []byte) Reason {
	now, why := e.activeConfig(ctx, cs, node)
	if why == "" && !e.cfg.Images.Same(now, before) {
		return ReasonConfigChanged
	}
	return why
}

// kubeMachine is one machine of a Kubernetes upgrade: true when it ends
// done.
func (r *run) kubeMachine(ctx context.Context, en *entry) (ok bool) {
	e := r.e
	defer func() {
		if recover() != nil {
			e.cfg.Log.Error("agent: upgrade: a machine's step ended unexpectedly", "machine", en.addr)
			ok = r.fail(en, Failed, ReasonUnexpected)
		}
	}()
	r.set(en, func(s *MachineStep) {
		en.begun = true
		if s.Started.IsZero() {
			s.Started = e.cfg.Now()
		}
		s.Reason = ""
		if en.cp && en.imagesDone && between(s.State) {
			// Its kubelet's turn begins: the page shows it at work on it.
			s.State = PreparingKubelet
		}
		switch {
		case en.uncordon:
			s.Reason = ReasonCordonedByRun
		case en.kept != "":
			s.Reason = en.kept
		case en.takenCordoning:
			// A cordon whose answer the session taken over did not hear
			// keeps its word up to the drain, which says it kept, so that
			// a takeover before the drain knows it too.
			s.Reason = ReasonCordoning
		}
	})
	if !r.pull(ctx, en) {
		return false
	}
	if !r.kubeComponents(ctx, en) {
		return false
	}
	for _, ch := range en.kube {
		if ch.c != compKubelet {
			continue
		}
		if ctx.Err() != nil || !r.live() {
			return r.fail(en, Failed, ReasonCanceled)
		}
		if why := r.apiServersAt(ctx); why != "" {
			return r.fail(en, Failed, r.calledOffOr(ctx, why))
		}
		if r.req.Drain && !r.drain(ctx, en) {
			return false
		}
		if !r.change(ctx, en, ch) {
			return false
		}
	}
	return r.finishMachine(r.toEnd, en)
}

// kubeComponents moves a machine's fields other than its kubelet's, each
// whole before the next.
func (r *run) kubeComponents(ctx context.Context, en *entry) bool {
	for _, ch := range en.kube {
		if ch.c == compKubelet {
			continue
		}
		if ctx.Err() != nil || !r.live() {
			return r.fail(en, Failed, ReasonCanceled)
		}
		if !r.change(ctx, en, ch) {
			return false
		}
	}
	return true
}

// pull has Talos pull every image the machine's changes name, before any
// change: a registry that does not answer stops the machine with nothing
// changed.
func (r *run) pull(ctx context.Context, en *entry) bool {
	e := r.e
	if !en.imagesDone {
		// A control plane in its kubelet's turn, its static pods moved,
		// says preparingKubelet: the page shows no step it has passed as
		// come again.
		r.set(en, func(s *MachineStep) { s.State = PullingImages })
	}
	t, err := e.cfg.Open(ctx)
	if err != nil {
		return r.fail(en, Failed, r.calledOffOr(ctx, ReasonPull))
	}
	defer t.Close() //nolint:errcheck // a reader that does not close has nothing to lose
	for _, ch := range en.kube {
		if ch.c == compProxy || ch.from == ch.want {
			// kube-proxy runs from the manifests, which do not move.
			continue
		}
		if ctx.Err() != nil || !r.live() {
			return r.fail(en, Failed, ReasonCanceled)
		}
		pctx, cancel := context.WithTimeout(ctx, e.cfg.PullTimeout)
		err := t.Pull(pctx, en.addr, ch.want, ch.c.cri)
		cancel()
		if err != nil {
			return r.fail(en, Failed, r.calledOffOr(ctx, ReasonPull))
		}
	}
	return true
}

// apiServersAt says, right before a kubelet change and before every step of
// a control plane's second pass, whether every control plane's API server
// runs at least the target: no kubelet or other component is moved past an
// API server, by a patch either. A read that fails, or shows no API server,
// is made again for up to ReadRetry; an older one is the answer.
func (r *run) apiServersAt(ctx context.Context) Reason {
	return r.e.reread(ctx, func() Reason { return r.apiServersOnce(ctx) }, ReasonNotHealthy)
}

func (r *run) apiServersOnce(ctx context.Context) Reason {
	e := r.e
	t, err := e.cfg.Open(ctx)
	if err != nil {
		return ReasonNotHealthy
	}
	defer t.Close() //nolint:errcheck // a reader that does not close has nothing to lose
	for _, cp := range r.controlPlanes() {
		rctx, cancel := context.WithTimeout(ctx, e.cfg.ReadTimeout)
		pods, err := t.StaticPodStatuses(rctx, cp.addr)
		cancel()
		if err != nil {
			return ReasonNotHealthy
		}
		found := false
		for _, p := range pods {
			if !strings.HasPrefix(p.ID, compAPIServer.pod) {
				continue
			}
			for _, image := range p.Images {
				v := imageVersion(image)
				if v == "" || semver.Compare(v, r.req.ToVersion) < 0 {
					return ReasonAPIServerBehind
				}
				found = true
			}
		}
		if !found {
			return ReasonNotHealthy
		}
	}
	return ""
}

// windowOf is a change's try window: the long one on a control plane,
// where a change can take the Kubernetes API away for minutes.
func (r *run) windowOf(en *entry, c component) time.Duration {
	switch {
	case c == compProxy:
		return r.e.cfg.ProxyWindow
	case en.cp:
		return r.e.cfg.ControlPlaneWindow
	}
	return r.e.cfg.WorkerWindow
}

// change moves one field of a machine: true when the machine runs and
// keeps it.
func (r *run) change(ctx context.Context, en *entry, ch kubeChange) bool {
	e := r.e
	if !r.checked[ch.want] {
		// No check of this run passed the image: nothing applies or
		// keeps it, a try of the session taken over included.
		e.cfg.Log.Warn("agent: upgrade: a field's change names an image this run did not check; refused",
			"machine", en.addr, "field", ch.c.name)
		return r.fail(en, Failed, ReasonImageRepository)
	}
	if !en.imagesDone || ch.c == compKubelet {
		// A control plane's static pods, moved before the kubelets, are
		// read again in its kubelet's turn: nothing of them is tried
		// then, and the report keeps saying preparingKubelet.
		r.set(en, func(s *MachineStep) { s.State = ch.c.state })
	}
	cs, err := e.openConfigs(ctx)
	if err != nil {
		return r.fail(en, Failed, r.calledOffOr(ctx, ReasonConfigUnread))
	}
	defer cs.Close() //nolint:errcheck // a reader that does not close has nothing to lose
	window := r.windowOf(en, ch.c)
	wait := e.cfg.LockBackoff
	var rec *tried
	for try := 0; ; try++ {
		before, adopted, why := r.settled(ctx, cs, en, ch)
		if why != "" {
			return r.fail(en, Failed, r.calledOffOr(ctx, why))
		}
		if adopted != nil {
			e.cfg.Log.Info("agent: upgrade: a change this process tried is still pending; its gates are read", "machine", en.addr, "field", ch.c.name)
			r.set(en, func(s *MachineStep) { s.State = ch.c.state })
			rec = adopted
			rec.shown = true
			if ch.c == compKubelet {
				// The kubelet runs the try: its node is not given back
				// unless the try is kept or known never to have run.
				en.rebootAsked = true
			}
			break
		}
		image, err := e.cfg.Images.Image(before, ch.c.name)
		if err != nil {
			return r.fail(en, Failed, ReasonConfigUnread)
		}
		if image == ch.want {
			// Moved already (by the session taken over): read that it runs.
			return r.verify(ctx, en, ch)
		}
		unsetProxy := false
		if image == "" && ch.c == compProxy {
			// A kube-proxy field not set, which the plan sets as talosctl
			// upgrade-k8s does: also when the plan read it set to that
			// value, from a try of the session taken over that Talos has
			// taken back since. Set only where kube-proxy is not disabled:
			// disabled since the plan, the configuration changed beside
			// the request.
			on, err := e.cfg.Images.ProxyOn(before)
			if err != nil {
				return r.fail(en, Failed, ReasonConfigUnread)
			}
			if !on {
				return r.fail(en, Failed, ReasonConfigChanged)
			}
			unsetProxy = ch.want == DefaultProxyRepository+":"+r.req.ToVersion
		}
		if !(ch.from == "" && image == "") && !unsetProxy && !sameRepository(image, ch.want, r.req.ToVersion) {
			// The field changed since the plan to another image (a field
			// not set then, and still not set, is set now).
			return r.fail(en, Failed, ReasonConfigChanged)
		}
		sent, err := e.cfg.Images.Build(before, ch.c.name, ch.want)
		if err != nil {
			return r.fail(en, Failed, ReasonImageNotBuilt)
		}
		var hb time.Time
		if ch.c == compKubelet {
			why, g, _ := r.checkSettled(ctx, en, func() (Reason, failedGate) {
				rctx, cancel := context.WithTimeout(ctx, e.cfg.ReadTimeout)
				defer cancel()
				k, err := e.cfg.Nodes.Kubelet(rctx, Machine{Address: en.addr, Hostname: en.hostname})
				if err != nil {
					return ReasonNotHealthy, failedGate{gate: gateAPIRefused}
				}
				hb = k.Heartbeat
				return "", failedGate{}
			})
			if why != "" {
				r.failedAt(en, g)
				return r.fail(en, Failed, r.calledOffOr(ctx, why))
			}
		}
		shown := ch.c.pod != "" && r.shownBefore(ctx, en, ch)
		// Read again right before the try: a configuration changed since
		// it was read would be overwritten by it.
		again, why := e.activeConfig(ctx, cs, en.addr)
		if why != "" {
			return r.fail(en, Failed, r.calledOffOr(ctx, why))
		}
		if !e.cfg.Images.Same(before, again) {
			return r.fail(en, Failed, ReasonConfigChanged)
		}
		if ctx.Err() != nil || !r.live() {
			return r.fail(en, Failed, ReasonCanceled)
		}
		if why := r.keepRunning(ctx, cs, en.addr, before); why != "" {
			return r.fail(en, Failed, r.calledOffOr(ctx, why))
		}
		// The field is tried: the report says it, also on a re-read.
		r.set(en, func(s *MachineStep) { s.State = ch.c.state })
		if ctx.Err() != nil || !r.live() {
			return r.fail(en, Failed, ReasonCanceled)
		}
		rec = &tried{field: ch.c.name, before: before, sent: sent, at: e.cfg.Now(), window: window, heartbeat: hb, shown: shown}
		if ch.c == compKubelet {
			// From the kubelet's try on, the node's cordon is given back
			// only when the machine ends done.
			en.rebootAsked = true
		}
		e.remember(en.addr, rec)
		e.cfg.Log.Info("agent: upgrade: trying a field's change", "machine", en.addr, "field", ch.c.name, "window", window)
		actx, cancel := context.WithTimeout(ctx, e.cfg.ApplyTimeout)
		err = cs.Apply(actx, en.addr, sent, true, window)
		cancel()
		switch {
		case err == nil:
		case errors.Is(err, ErrConfigLocked) && try < e.cfg.LockRetries:
			// Talos took nothing: the node may be given back again.
			r.notTried(en, rec)
			if err := e.cfg.Sleep(ctx, wait); err != nil {
				return r.fail(en, Failed, ReasonCanceled)
			}
			wait *= 2
			continue
		case errors.Is(err, ErrConfigLocked):
			r.notTried(en, rec)
			return r.fail(en, Failed, ReasonConfigLocked)
		default:
			return r.refusedOrLost(cs, en, rec)
		}
		break
	}
	// The change runs to its end, a call-off included: its gates, and its
	// confirmation or Talos's rollback. Only the fence ends it sooner.
	ctx = r.toEnd
	passed, signal := r.kubeGates(ctx, en, ch, rec, rec.at.Add(rec.window-e.cfg.Margin))
	if signal != "" {
		return r.rollBackEarly(cs, en, ch, rec, signal)
	}
	if !passed {
		if !r.live() {
			return r.fail(en, Failed, ReasonCanceled)
		}
		e.cfg.Log.Warn("agent: upgrade: a field's change did not pass its gates; Talos takes it back", "machine", en.addr, "field", ch.c.name)
		return r.afterWindow(cs, en, rec, ReasonTryRolledBack)
	}
	return r.confirm(cs, en, ch, rec)
}

// settled is a machine's configuration ready for a change: the active
// one, when the machine keeps it. A try pending of any field this request
// plans for the machine is judged at that field:
//
//   - one this process made: at its own field, adopted while its window
//     still lets it confirm and the machine keeps nothing but what it ran
//     before the try (its gates are then read and it is kept); too late,
//     waited out until Talos takes it back. A field the plan moves before
//     the pending one was moved already: its configuration is the one
//     from before the try.
//   - one another process made (a session of another pod, which cannot
//     know when it was made): waited out until Talos takes it back, then
//     the change is made again.
//
// Anything else pending refuses.
func (r *run) settled(ctx context.Context, cs Configs, en *entry, ch kubeChange) ([]byte, *tried, Reason) {
	e := r.e
	active, why := e.activeConfig(ctx, cs, en.addr)
	if why != "" {
		return nil, nil, why
	}
	clean, why := e.clean(ctx, cs, en.addr, active)
	if why != "" {
		return nil, nil, why
	}
	rec := e.triedOn(en.addr)
	if clean {
		e.forget(en.addr)
		return active, nil, ""
	}
	if rec != nil {
		switch {
		case e.cfg.Images.Same(active, rec.sent) && rec.field == ch.c.name &&
			e.cfg.Now().Before(rec.at.Add(rec.window-e.cfg.Margin)):
			// The machine must keep what it ran before the try, or
			// nothing since its boot: a configuration staged or kept
			// since is not this run's, and keeping the try would keep it.
			stored, found, why := e.storedConfig(ctx, cs, en.addr)
			if why != "" {
				return nil, nil, why
			}
			if found && !e.cfg.Images.Same(stored, rec.before) {
				return nil, nil, ReasonTryPending
			}
			return rec.before, rec, ""
		case e.cfg.Images.Same(active, rec.sent) && rec.field != ch.c.name && r.movedBefore(rec, ch):
			// The pending try is of a later field; this one was moved
			// before it.
			return rec.before, nil, ""
		case e.cfg.Images.Same(active, rec.sent):
			return r.awaitRollback(ctx, cs, en, rec.before, rec.at.Add(rec.window+e.cfg.RollbackWait))
		case e.cfg.Images.Same(active, rec.before):
			// Talos took this process's try back. The change is made
			// again only when the machine keeps what it ran before the
			// try, or nothing since its boot: a configuration staged
			// since is not this run's, and the next apply would replace it.
			stored, found, why := e.storedConfig(ctx, cs, en.addr)
			if why != "" {
				return nil, nil, why
			}
			if found && !e.cfg.Images.Same(stored, rec.before) {
				return nil, nil, ReasonTryPending
			}
			e.forget(en.addr)
			return active, nil, ""
		}
		return nil, nil, ReasonTryPending
	}
	stored, found, why := e.storedConfig(ctx, cs, en.addr)
	if why != "" {
		return nil, nil, why
	}
	if found {
		for _, f := range en.kube {
			if b, err := e.cfg.Images.Build(stored, f.c.name, f.want); err == nil && e.cfg.Images.Same(active, b) {
				// This request's try of one of its fields, made by another
				// process: no window it could have is longer than the
				// control plane's.
				return r.awaitRollback(ctx, cs, en, stored, e.cfg.Now().Add(e.cfg.ControlPlaneWindow+e.cfg.RollbackWait))
			}
		}
	}
	return nil, nil, ReasonTryPending
}

// movedBefore says whether ch's field was moved before rec's try: the
// configuration from before the try names ch's target.
func (r *run) movedBefore(rec *tried, ch kubeChange) bool {
	image, err := r.e.cfg.Images.Image(rec.before, ch.c.name)
	return err == nil && image == ch.want
}

// notTried forgets a try Talos did not take (it refused it, or the
// configuration was locked): the machine runs what it ran, and a kubelet
// that was not tried leaves its node to be given back when the machine
// ends, as a reboot Talos refused does.
func (r *run) notTried(en *entry, rec *tried) {
	r.e.forget(en.addr)
	if rec.field == compKubelet.name {
		en.rebootAsked = false
	}
}

// awaitRollback reads the machine until it runs before again, up to until.
func (r *run) awaitRollback(ctx context.Context, cs Configs, en *entry, before []byte, until time.Time) ([]byte, *tried, Reason) {
	e := r.e
	e.cfg.Log.Info("agent: upgrade: a try of this request is pending; waiting for Talos to take it back", "machine", en.addr)
	for {
		if now, why := e.activeConfig(ctx, cs, en.addr); why == "" && e.cfg.Images.Same(now, before) {
			e.forget(en.addr)
			return now, nil, ""
		}
		if !e.cfg.Now().Before(until) {
			return nil, nil, ReasonRollbackNotSeen
		}
		if err := e.cfg.Sleep(ctx, e.cfg.Poll); err != nil {
			return nil, nil, ReasonCanceled
		}
	}
}

// refusedOrLost decides a try that did not answer well: seen holding its
// configuration from before for the whole of an apply's time, Talos
// refused it; otherwise the answer was lost and the window decides.
func (r *run) refusedOrLost(cs Configs, en *entry, rec *tried) bool {
	e := r.e
	ctx := r.toEnd
	until := e.cfg.Now().Add(e.cfg.ApplyTimeout)
	for {
		now, why := e.activeConfig(ctx, cs, en.addr)
		if why != "" || !e.cfg.Images.Same(now, rec.before) {
			return r.afterWindow(cs, en, rec, ReasonRollbackNotSeen)
		}
		if !e.cfg.Now().Before(until) {
			r.notTried(en, rec)
			return r.fail(en, Failed, ReasonApplyRefused)
		}
		if err := e.cfg.Sleep(ctx, e.cfg.Poll); err != nil {
			return r.fail(en, Failed, ReasonCanceled)
		}
	}
}

// afterWindow waits, past the try's window, for the machine to run its
// configuration from before: seen, the machine ends failed for why; not
// seen, rollbackNotSeen. The fence ends the wait: the session that takes
// the run over judges the machine.
func (r *run) afterWindow(cs Configs, en *entry, rec *tried, why Reason) bool {
	e := r.e
	ctx := r.toEnd
	until := rec.at.Add(rec.window + e.cfg.RollbackWait)
	for {
		if now, rwhy := e.activeConfig(ctx, cs, en.addr); rwhy == "" && e.cfg.Images.Same(now, rec.before) {
			e.forget(en.addr)
			return r.fail(en, Failed, why)
		}
		if !e.cfg.Now().Before(until) {
			return r.fail(en, Failed, ReasonRollbackNotSeen)
		}
		if !r.live() {
			return r.fail(en, Failed, ReasonCanceled)
		}
		if err := e.cfg.Sleep(ctx, e.cfg.Poll); err != nil {
			return r.fail(en, Failed, ReasonCanceled)
		}
	}
}

// confirm keeps a change whose gates passed: the machine still runs
// exactly what was tried, and the window has its margin left; then what
// runs and what is kept are read back.
func (r *run) confirm(cs Configs, en *entry, ch kubeChange, rec *tried) bool {
	e := r.e
	ctx := r.toEnd
	wait := e.cfg.LockBackoff
	for try := 0; ; try++ {
		now, why := e.activeConfig(ctx, cs, en.addr)
		switch {
		case why != "":
			return r.afterWindow(cs, en, rec, ReasonRollbackNotSeen)
		case !e.cfg.Images.Same(now, rec.sent):
			if e.cfg.Images.Same(now, rec.before) {
				e.forget(en.addr)
				return r.fail(en, Failed, ReasonTryRolledBack)
			}
			return r.fail(en, Failed, ReasonConfigChanged)
		case !e.cfg.Now().Before(rec.at.Add(rec.window - e.cfg.Margin)):
			return r.afterWindow(cs, en, rec, ReasonTryRolledBack)
		case !r.live():
			return r.fail(en, Failed, ReasonCanceled)
		}
		actx, cancel := context.WithTimeout(ctx, e.cfg.ApplyTimeout)
		err := cs.Apply(actx, en.addr, rec.sent, false, 0)
		cancel()
		if errors.Is(err, ErrConfigLocked) && try < e.cfg.LockRetries {
			if err := e.cfg.Sleep(ctx, wait); err != nil {
				return r.fail(en, Failed, ReasonCanceled)
			}
			wait *= 2
			continue
		}
		if err != nil {
			return r.afterWindow(cs, en, rec, ReasonRollbackNotSeen)
		}
		break
	}
	back, why := e.activeConfig(ctx, cs, en.addr)
	if why != "" {
		return r.fail(en, Failed, why)
	}
	stored, found, why := e.storedConfig(ctx, cs, en.addr)
	if why != "" {
		return r.fail(en, Failed, why)
	}
	if !found || !e.cfg.Images.Same(back, rec.sent) || !e.cfg.Images.Same(stored, rec.sent) {
		return r.fail(en, Failed, ReasonConfigChanged)
	}
	e.forget(en.addr)
	e.cfg.Log.Info("agent: upgrade: a field's change is kept", "machine", en.addr, "field", ch.c.name)
	return true
}

// saidReady says whether the statuses of a machine's static pods say ch's
// ready on version.
func saidReady(pods []observe.StaticPodStatus, ch kubeChange, version string) bool {
	return slices.ContainsFunc(pods, func(p observe.StaticPodStatus) bool {
		return p.Ready && strings.HasPrefix(p.ID, ch.c.pod) &&
			slices.ContainsFunc(p.Images, func(image string) bool { return imageVersion(image) == version })
	})
}

// shownBefore says whether the status says ch's static pod ready on the
// target before the change is tried, or cannot be read.
func (r *run) shownBefore(ctx context.Context, en *entry, ch kubeChange) bool {
	rctx, cancel := context.WithTimeout(ctx, r.e.cfg.ReadTimeout)
	defer cancel()
	t, err := r.e.cfg.Open(rctx)
	if err != nil {
		return true
	}
	defer t.Close() //nolint:errcheck // a reader that does not close has nothing to lose
	pods, err := t.StaticPodStatuses(rctx, en.addr)
	return err != nil || saidReady(pods, ch, r.req.ToVersion)
}

// verify waits for a field moved already to run: its gates within
// GateWait.
func (r *run) verify(ctx context.Context, en *entry, ch kubeChange) bool {
	if passed, _ := r.kubeGates(ctx, en, ch, nil, r.e.cfg.Now().Add(r.e.cfg.GateWait)); !passed {
		return r.fail(en, Failed, r.cutBy(ReasonGates))
	}
	return true
}

// kubeGates waits, up to until, for a field's change to pass its gates
// Stable reads in a row. With rec (the try of the change, pending), each
// read first looks for a terminal signal of the change: one found ends the
// wait with its word, and the gates are not passed.
//
// The status of a static pod may be an older one (statusAge): from before
// the try, when a try that Talos took back a moment ago left it naming the
// target, or from before the Kubernetes API was away. So with rec a read
// counts only once the status cannot be from then: statusAge after a try
// that found the pod said ready on the target, after a try taken up again,
// and after the last read that found it said so while another gate was
// closed. That last one is a poll earlier than where statusAge begins, and
// the two reads more a keep needs make up for it.
func (r *run) kubeGates(ctx context.Context, en *entry, ch kubeChange, rec *tried, until time.Time) (bool, string) {
	e := r.e
	passed := 0
	var heartbeat, counts time.Time
	ages := rec != nil && ch.c.pod != ""
	if rec != nil {
		heartbeat = rec.heartbeat
	}
	if ages && rec.shown {
		counts = e.cfg.Now().Add(statusAge)
	}
	var w watched
	var last failedGate
	for {
		g, old := failedGate{gate: gateUnreachable}, ages
		if t, err := e.cfg.Open(ctx); err == nil {
			signal := ""
			if rec != nil {
				signal = r.terminal(ctx, t, en, ch, &w)
			}
			if signal == "" {
				g = r.kubeGateOnce(ctx, t, en, ch, heartbeat)
				old = ages && w.saidReady
			}
			t.Close() //nolint:errcheck // a reader that does not close has nothing to lose
			if signal != "" {
				return false, signal
			}
		}
		switch {
		case g.gate != "":
			passed, last = 0, g
			if old {
				counts = e.cfg.Now().Add(statusAge)
			}
		case e.cfg.Now().Before(counts):
			passed, last = 0, failedGate{gatePod, en.addr}
		default:
			passed++
			if passed >= e.cfg.Stable {
				return true, ""
			}
		}
		if !e.cfg.Now().Add(e.cfg.Poll).Before(until) || !r.live() {
			r.failedAt(en, last)
			return false, ""
		}
		if err := e.cfg.Sleep(ctx, e.cfg.Poll); err != nil {
			return false, ""
		}
	}
}

// The words of the terminal signals, for the agent's log: which one
// matched, never what Talos said.
const (
	// A static pod's container runs the target image, was restarted at
	// least minRestarts times, its last run ended with a code that is not
	// 0, and the kubelet waits to start it again (CrashLoopBackOff,
	// RunContainerError). A controller manager's and a scheduler's restarts
	// count only from when the Kubernetes API answers (terminal).
	signalCrashing = "containerCrashing"
	// A static pod's container of the target image cannot be started from
	// it at all (InvalidImageName, ErrImageNeverPull).
	signalImage = "imageNotRunnable"
	// Talos's kubelet service read Failed twice in a row, after it was
	// seen in another state since the try.
	signalKubelet = "kubeletFailed"
)

// minRestarts is the restart count from which a crashing container of the
// target image is a signal: a new API server may exit once while etcd or
// its port settle.
const minRestarts = 2

// kubeletFailedReads is how many reads in a row must find the kubelet
// service Failed: on Talos 1.13 an error stopping the service can show it
// Failed for a moment.
const kubeletFailedReads = 2

// watched is what a watch for terminal signals has seen since the try.
type watched struct {
	// kubeletLeft says that the kubelet service was read in a state other
	// than Failed: a Failed state read before that may be the kubelet's
	// from before the try. kubeletFailed counts the reads in a row since
	// that found it Failed.
	kubeletLeft   bool
	kubeletFailed int
	// containers are the static pod's containers read since the try, by
	// pod id and position.
	containers map[string]*seenContainer
	// away is the last read at which the Kubernetes API did not answer, or
	// the first at which it did again, as asked for a controller manager and
	// a scheduler; zero when it always answered. silent says that it did not
	// at the last read. said says that the log names a crash that was not
	// counted for it.
	away   time.Time
	silent bool
	said   bool
	// saidReady says that the last read of the static pod's status, or a
	// read that failed, may say it ready on the target.
	saidReady bool
}

// statusAge is how long after the first read at which the Kubernetes API
// answers again a static pod's status may still be one from while it was
// away: Talos reads it through the kubelet every 15 s, and keeps the last
// one while that read fails, as it can while the API is away. As much again
// is for a read of Talos's that comes late.
const statusAge = 30 * time.Second

// seenContainer is what the watch read of one container since the try: its
// restart count at the first read, and whether a read found no signal.
type seenContainer struct {
	restarts int
	clear    bool
	// last is the restart count at the read before. needs is the one from
	// which a crash is a signal once the Kubernetes API was away; 0 while
	// it was not.
	last, needs int
}

// terminal is one read of a change's terminal signals while its try is
// pending: the word of the signal found, "" for none. Only the change's
// own component is read, and only what the closed list names: for a static
// pod, its containers that run the target image; for the kubelet, Talos's
// service. A read that fails, a status without the target image (a status
// Talos has not refreshed since the try, which can still show the old pod
// Ready), or anything else is no signal: the try waits for its gates or
// its window.
//
// A container's signal counts only when it is this try's: a read of this
// watch found that container without a signal, or its restart count grew
// since this watch's first read. A status that still shows an earlier try
// of the same change (a takeover that makes the change again) is not taken
// for this one's. So a signal already present at this watch's first read
// counts only when it grows: a crash at its next restart, an image signal
// never; such a try (adopted, or made again by a takeover) waits for its
// gates or Talos's window. The kubelet counts only after it was read in
// another state during this watch.
//
// A controller manager and a scheduler end by themselves, of any image, when
// the Kubernetes API does not answer them as they start. So a crash of
// theirs counts only for a container started after the last status that may
// be from while the API was away (statusAge): the one that status shows may
// still end for it, a later one may not. The try of a scheduler takes
// the API away itself on Talos 1.13, where the API server's pod carries the
// version of the scheduler's configuration and starts anew with it. On a
// single control plane that costs the agent its Lease before such a crash
// counts: Talos's window ends the try, unless the same agent takes the
// request up again before that.
func (r *run) terminal(ctx context.Context, t Talos, en *entry, ch kubeChange, w *watched) string {
	rctx, cancel := context.WithTimeout(ctx, r.e.cfg.ReadTimeout)
	defer cancel()
	switch {
	case ch.c.pod != "":
		// The status before the API: an API that gives no answer until the
		// bound of a read costs the status none of its own.
		pods, err := t.StaticPodStatuses(rctx, en.addr)
		if ch.c != compAPIServer {
			silent := !r.apiAnswers(ctx, t, en)
			if silent || w.silent {
				w.away = r.e.cfg.Now()
			}
			w.silent = silent
		}
		w.saidReady = err != nil || saidReady(pods, ch, r.req.ToVersion)
		if err != nil {
			return ""
		}
		if w.containers == nil {
			w.containers = map[string]*seenContainer{}
		}
		away := !w.away.IsZero() && r.e.cfg.Now().Before(w.away.Add(statusAge))
		for _, p := range pods {
			if !strings.HasPrefix(p.ID, ch.c.pod) {
				continue
			}
			for i, c := range p.Containers {
				signal := containerSignal(c, ch.want)
				key := p.ID + "#" + strconv.Itoa(i)
				seen := w.containers[key]
				first := seen == nil
				if first {
					seen = &seenContainer{restarts: c.Restarts, clear: signal == ""}
					w.containers[key] = seen
				}
				// A count that fell is a new pod's, which is held to its own
				// restarts and not to those of the pod before it.
				if away || (seen.needs > 0 && c.Restarts < seen.last) {
					seen.needs = c.Restarts + 1
				}
				seen.last = c.Restarts
				if first {
					continue
				}
				if signal == "" {
					seen.clear = true
					continue
				}
				if signal == signalCrashing && c.Restarts < seen.needs {
					if !w.said {
						w.said = true
						r.e.cfg.Log.Info("agent: upgrade: a component ended while the Kubernetes API was away or soon after; a later end counts",
							"machine", en.addr, "field", ch.c.name, "restarts", c.Restarts)
					}
					continue
				}
				if seen.clear || c.Restarts > seen.restarts {
					return signal
				}
			}
		}
	case ch.c == compKubelet:
		services, err := t.Services(rctx, en.addr)
		if err != nil {
			return ""
		}
		for _, s := range services {
			if s.ID != "kubelet" {
				continue
			}
			if s.State != "Failed" {
				w.kubeletLeft, w.kubeletFailed = true, 0
				continue
			}
			if !w.kubeletLeft {
				continue
			}
			if w.kubeletFailed++; w.kubeletFailed >= kubeletFailedReads {
				return signalKubelet
			}
		}
	}
	return ""
}

// apiAnswers says whether the Kubernetes API answers now: the machine's own
// API server is ready, and the API answers the agent. The watch of a
// controller manager and of a scheduler asks it at each of its reads, since
// a crash read later may come from an outage that is over by then.
func (r *run) apiAnswers(ctx context.Context, t Talos, en *entry) bool {
	rctx, cancel := context.WithTimeout(ctx, r.e.cfg.ReadTimeout)
	defer cancel()
	return r.e.apiServerReady(rctx, t, en) && r.apiGate(rctx).gate == ""
}

// containerSignal is the terminal signal a container's status gives for a
// change to want, "" for none.
func containerSignal(c observe.ContainerStatus, want string) string {
	if c.Image != want {
		return ""
	}
	switch c.Waiting {
	case observe.WaitingInvalidImageName, observe.WaitingErrImageNeverPull:
		return signalImage
	case observe.WaitingCrashLoop, observe.WaitingRunContainerError:
		if c.Restarts >= minRestarts && c.LastFailed {
			return signalCrashing
		}
	}
	return ""
}

// rollBackEarly ends a try that clearly cannot run, as Talos's timer would
// and sooner: the machine must still run exactly what was tried; then the
// configuration from before the try is applied without a reboot (never a
// try of it, which on some Talos lines would keep the failed change, and
// never Talos's rollback, which reboots into the other boot slot) and read
// back. The machine ends failed in every case: rolledBackEarly when it is
// read running and keeping the configuration from before; configChanged
// when Talos took the apply and keeps another configuration, configUnread
// when what it keeps cannot be read, or configChanged when the
// machine ran neither what was tried nor what was before it; an apply
// Talos refused, whose answer was lost, or after which the machine is not
// read running the configuration from before, is decided by
// restoreNotHeard.
//
// A fenced process applies nothing: another session may have adopted the
// same try and be about to keep it, and a read followed by an apply cannot
// be made one step with it. A try whose agent lost its Lease (a single
// control plane's API server down) is taken back by Talos's window.
func (r *run) rollBackEarly(cs Configs, en *entry, ch kubeChange, rec *tried, signal string) bool {
	e := r.e
	ctx := r.toEnd
	e.cfg.Log.Warn("agent: upgrade: a field's change cannot run; the configuration from before its try is applied",
		"machine", en.addr, "field", ch.c.name, "signal", signal)
	wait := e.cfg.LockBackoff
	for try := 0; ; try++ {
		now, why := e.activeConfig(ctx, cs, en.addr)
		switch {
		case why != "":
			// Nothing was sent: Talos's timer takes the try back.
			return r.afterWindow(cs, en, rec, ReasonTryRolledBack)
		case !e.cfg.Images.Same(now, rec.sent):
			if e.cfg.Images.Same(now, rec.before) {
				e.forget(en.addr)
				return r.fail(en, Failed, ReasonTryRolledBack)
			}
			return r.fail(en, Failed, ReasonConfigChanged)
		case !r.live():
			return r.fail(en, Failed, ReasonCanceled)
		}
		actx, cancel := context.WithTimeout(ctx, e.cfg.ApplyTimeout)
		err := cs.Apply(actx, en.addr, rec.before, false, 0)
		cancel()
		if errors.Is(err, ErrConfigLocked) && try < e.cfg.LockRetries {
			if err := e.cfg.Sleep(ctx, wait); err != nil {
				return r.fail(en, Failed, ReasonCanceled)
			}
			wait *= 2
			continue
		}
		if err != nil {
			return r.restoreNotHeard(cs, en, rec)
		}
		break
	}
	back, why := e.activeConfig(ctx, cs, en.addr)
	if why != "" || !e.cfg.Images.Same(back, rec.before) {
		return r.restoreNotHeard(cs, en, rec)
	}
	return r.restoredEarly(cs, en, rec)
}

// restoredEarly ends a machine read running the configuration from before
// its try after the agent's apply of it: what the machine keeps decides, as
// confirm does. Keeping the configuration from before, it ends
// rolledBackEarly; keeping another, or none since its boot, configChanged;
// when what it keeps cannot be read, configUnread: the machine runs the
// configuration from before, and what a reboot would bring is not known.
func (r *run) restoredEarly(cs Configs, en *entry, rec *tried) bool {
	e := r.e
	stored, found, why := e.storedConfig(r.toEnd, cs, en.addr)
	if why != "" {
		return r.fail(en, Failed, why)
	}
	if !found || !e.cfg.Images.Same(stored, rec.before) {
		return r.fail(en, Failed, ReasonConfigChanged)
	}
	e.forget(en.addr)
	e.cfg.Log.Info("agent: upgrade: the configuration from before a field's try runs again", "machine", en.addr, "field", rec.field)
	return r.fail(en, Failed, ReasonRolledBackEarly)
}

// restoreNotHeard decides an apply of the configuration from before a try
// that Talos refused, whose answer was lost, or after which the machine was
// not read running that configuration (also when Talos answered that it
// took it). A machine read running it during the wait ends tryRolledBack:
// Talos's timer, or the apply, took the try back.
// On Talos 1.13 and 1.14.0 a refused apply also ends the try's timer, so
// the window cannot be trusted to take the try back. The machine read
// running the configuration from before at once is decided by
// restoredEarly, on what it keeps; otherwise
// the try's window is waited out as after a failed gate, and at its end a
// machine still not running it ends rollbackUnconfirmed, never done.
func (r *run) restoreNotHeard(cs Configs, en *entry, rec *tried) bool {
	e := r.e
	ctx := r.toEnd
	if now, why := e.activeConfig(ctx, cs, en.addr); why == "" && e.cfg.Images.Same(now, rec.before) {
		return r.restoredEarly(cs, en, rec)
	}
	e.cfg.Log.Warn("agent: upgrade: the configuration from before a field's try was not seen applied; waiting for the try's window",
		"machine", en.addr, "field", rec.field)
	until := rec.at.Add(rec.window + e.cfg.RollbackWait)
	for {
		if !r.live() {
			return r.fail(en, Failed, ReasonCanceled)
		}
		if err := e.cfg.Sleep(ctx, e.cfg.Poll); err != nil {
			return r.fail(en, Failed, ReasonCanceled)
		}
		if now, why := e.activeConfig(ctx, cs, en.addr); why == "" && e.cfg.Images.Same(now, rec.before) {
			// Talos's timer, or the apply whose answer was lost.
			e.forget(en.addr)
			return r.fail(en, Failed, ReasonTryRolledBack)
		}
		if !e.cfg.Now().Before(until) {
			return r.fail(en, Failed, ReasonRollbackUnconfirmed)
		}
	}
}

// kubeGateOnce is one read of a change's gates: the machine's and every
// control plane's gates (as for a Talos upgrade), the Kubernetes API
// answering the agent, and the field's own: a static pod that runs the
// target and is Ready; a kubelet Talos runs on the target, whose Node says
// the target and Ready with a heartbeat after heartbeat.
func (r *run) kubeGateOnce(ctx context.Context, t Talos, en *entry, ch kubeChange, heartbeat time.Time) failedGate {
	e := r.e
	if g := r.everyGate(ctx, t, en); g.gate != "" {
		return g
	}
	rctx, cancel := context.WithTimeout(ctx, e.cfg.ReadTimeout)
	defer cancel()
	target := r.req.ToVersion
	switch {
	case ch.c.pod != "":
		pods, err := t.StaticPodStatuses(rctx, en.addr)
		if err != nil {
			return failedGate{gatePod, en.addr}
		}
		found := false
		for _, p := range pods {
			if !strings.HasPrefix(p.ID, ch.c.pod) {
				continue
			}
			if !p.Ready || len(p.Images) == 0 {
				return failedGate{gatePod, en.addr}
			}
			for _, image := range p.Images {
				if imageVersion(image) != target {
					return failedGate{gatePod, en.addr}
				}
			}
			found = true
		}
		if !found {
			return failedGate{gatePod, en.addr}
		}
	case ch.c == compKubelet:
		image, err := t.KubeletImage(rctx, en.addr)
		if err != nil || imageVersion(image) != target {
			return failedGate{gateKubelet, en.addr}
		}
		k, err := e.cfg.Nodes.Kubelet(rctx, Machine{Address: en.addr, Hostname: en.hostname})
		if err != nil || k.Version != target || !k.Ready || !k.Heartbeat.After(heartbeat) {
			return failedGate{gateKubelet, en.addr}
		}
	}
	return r.apiGate(rctx)
}

// kubeFirst moves, before any kubelet, the static pods of every chosen
// control plane when more than one control plane is chosen or the agent's
// own machine is one of them: each control plane is otherwise whole before
// the next, and the agent's own machine may be put off after the others
// (ownTurn), so a kubelet moved before would be newer than an API server
// not yet moved, a patch step included. turnGo when every static pods'
// step ended done; turnHanded or turnStop as the run returns.
//
// It goes in two passes, as talosctl upgrade-k8s moves a component on
// every control plane before the next component: first the API server of
// every control plane, then each control plane's controller manager,
// scheduler and kube-proxy field. A controller manager or a scheduler
// reaches the API through KubePrism, which balances over every API
// server: moved before every API server, it would be newer than one it
// talks to, which the version skew policy does not allow (a new
// scheduler lists kinds an older API server does not serve and never gets
// Ready). Each pass on each control plane is a step of its own.
func (r *run) kubeFirst(ctx context.Context) turn {
	var cps []*entry
	own := false
	changes := false
	for _, en := range r.entries {
		if !en.cp || en.resume == "" {
			continue
		}
		own = own || en.own
		cps = append(cps, en)
		changes = changes || len(en.kube) > 0
	}
	// A control plane the session taken over left in its static pods'
	// step goes first, so that its step ends before any pause.
	slices.SortStableFunc(cps, func(a, b *entry) int {
		return cmp.Compare(b2i(!r.inFlight(a)), b2i(!r.inFlight(b)))
	})
	if !changes || (len(cps) < 2 && !own) {
		return turnGo
	}
	// A control plane the session taken over left past its API server, in
	// the second pass, ends that step first: a step in flight goes on to
	// its end before any pause. Every API server runs the target before it
	// goes on (read again in the second pass); one left behind by an
	// earlier agent's order stops the run.
	var past []*entry
	for _, en := range cps {
		if r.inFlight(en) && r.pastAPIServer(en) {
			past = append(past, en)
		}
	}
	if t := r.kubePass(ctx, past, false); t != turnGo {
		return t
	}
	for _, apiServers := range []bool{true, false} {
		if t := r.kubePass(ctx, slices.Clone(cps), apiServers); t != turnGo {
			return t
		}
	}
	return turnGo
}

// kubePass is one pass of kubeFirst over the control planes cps, in their
// order: their API servers (apiServers), or the rest of their static pods
// and their kube-proxy field. A control plane whose step of the pass ended
// already (by this run or the session taken over) is passed over.
func (r *run) kubePass(ctx context.Context, cps []*entry, apiServers bool) turn {
	for i := 0; i < len(cps); i++ {
		en := cps[i]
		if en.imagesDone || apiServers && en.apiMoved || apiServers && r.pastAPIServer(en) {
			continue
		}
		// The agent's own machine: handed over, or put off after the other
		// control planes of the pass (once: taken again at the end).
		last := slices.Index(cps, en) < i
		switch r.ownTurn(ctx, en, last) {
		case turnHanded:
			return turnHanded
		case turnStop:
			return turnStop
		case turnPutOff:
			cps = append(cps, en)
			continue
		}
		if !r.holdPart(ctx, en, PartImages) || !r.begin(ctx, en) || !r.before(ctx, en) {
			return turnStop
		}
		r.mu.Lock()
		en.apiMoved = false
		r.mu.Unlock()
		r.set(en, func(s *MachineStep) {
			en.begun = true
			if s.Started.IsZero() {
				s.Started = r.e.cfg.Now()
			}
		})
		if !apiServers {
			// Read from the cluster, not from the order: every control
			// plane's API server runs the target before a controller
			// manager, scheduler or kube-proxy field moves (an earlier
			// agent's session taken over may have left them behind).
			if why := r.apiServersAt(ctx); why != "" {
				r.fail(en, Failed, r.calledOffOr(ctx, why))
				return turnStop
			}
		}
		if apiServers {
			if !r.pull(ctx, en) || !r.kubeOnly(ctx, en, compAPIServer) {
				return turnStop
			}
			// It waits for the other control planes' API servers, in no
			// step: the next pass takes it again.
			r.mu.Lock()
			en.apiMoved = true
			r.mu.Unlock()
			en.begun = false
			continue
		}
		// Its API server was moved and kept in the first pass, by this
		// run or the session taken over.
		for _, c := range []component{compControllerManager, compScheduler, compProxy} {
			if !r.kubeOnly(ctx, en, c) {
				return turnStop
			}
		}
		// The machine is taken again in its turn, its kubelet's step: its
		// moved fields are read to run, its kubelet moved.
		en.begun = false
		en.imagesDone = true
	}
	return turnGo
}

// kubeOnly moves one field of a machine, c, when the machine's changes
// name it.
func (r *run) kubeOnly(ctx context.Context, en *entry, c component) bool {
	for _, ch := range en.kube {
		if ch.c != c {
			continue
		}
		if ctx.Err() != nil || !r.live() {
			return r.fail(en, Failed, ReasonCanceled)
		}
		if !r.change(ctx, en, ch) {
			return false
		}
	}
	return true
}

// pastAPIServer says that the session taken over left a control plane in
// a step past its API server (its controller manager, scheduler or
// kube-proxy field): its API server was moved and kept, and the first
// pass does not take it again, which would report it going back.
func (r *run) pastAPIServer(en *entry) bool {
	switch r.state(en) {
	case UpgradingControllerManager, UpgradingScheduler, SettingKubeProxy:
		return true
	}
	return false
}

// kubeletStep says whether a control plane's state is one of its kubelet's
// step, after its static pods and kube-proxy: begun, not ended and not
// between the two steps.
func kubeletStep(s State) bool {
	return s != Pending && !s.final() && !between(s)
}

// kubeTaken marks, at a takeover, the control planes whose static pods'
// step the session taken over ended. One it left between its static pods
// and its kubelet, keeping what it runs with every field but its kubelet
// at the target, had its static pods' step: it waits for its kubelet's,
// also when no static pod is left to move first. Taking it as a step in
// flight would move its kubelet before a pause the hub holds, and taking
// the static pods' step again would report it moving, which that pause
// refuses. One left in its kubelet's step had its static pods' step too:
// that step is in flight and goes on to its end before any pause.
func (r *run) kubeTaken() {
	if len(r.req.Last) == 0 {
		return
	}
	for _, en := range r.entries {
		if !en.cp || en.resume == "" {
			continue
		}
		if !imagesAt(en) {
			// One left between kubeFirst's two passes, keeping what it runs
			// with its API server at the target, ended its first step: it
			// waits for its second, as in the session taken over. Taking it
			// as a step in flight would report it moving before a pause the
			// hub holds, which that pause refuses.
			if en.clean && en.step.State == UpgradingAPIServer && apiServerAt(en) {
				r.mu.Lock()
				en.apiMoved = true
				r.mu.Unlock()
			}
			continue
		}
		if s := en.step.State; en.clean && between(s) || kubeletStep(s) {
			en.imagesDone = true
		}
	}
}

// apiServerAt says whether the machine's API server field names the
// target already.
func apiServerAt(en *entry) bool {
	for _, ch := range en.kube {
		if ch.c == compAPIServer {
			return ch.from == ch.want
		}
	}
	return false
}

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}

// imagesAt says whether every field of the machine but its kubelet's names
// the target already.
func imagesAt(en *entry) bool {
	for _, ch := range en.kube {
		if ch.c != compKubelet && ch.from != ch.want {
			return false
		}
	}
	return true
}
