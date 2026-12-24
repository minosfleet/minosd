package upgrade

import (
	"context"
	"errors"
	"slices"
	"time"
)

// The last step of a Kubernetes upgrade, as talosctl upgrade-k8s ends: the
// bootstrap manifests sync. Talos renders the cluster's bootstrap objects
// (kube-proxy, CoreDNS, flannel, their RBAC, the kubelet bootstrap token)
// as Manifest resources on each control plane from its own configuration,
// and applies an object only when it is absent: a change, such as a new
// kube-proxy image, reaches the cluster only by a sync. Once every machine
// ended done or at the version, the engine reads the Manifest resources of
// a control plane it has just read to run the target in every component,
// and has them applied by server-side apply as Talos's field manager, with
// Talos's inventory and its prune (Manifests.Sync, in the command). A later
// talosctl upgrade-k8s then finds nothing to apply.
//
// Before any machine changes (Manifests.Check): the manifests a control
// plane renders now are read and held to the agent's rights and to what the
// sync never deletes, so that a cluster whose manifests the agent cannot
// sync is refused before it changes; and on a minor step the pre-checks talosctl upgrade-k8s runs:
// flags and admission plugins the target removes, on the control planes'
// static pods and the kubelets, and objects of API versions it removes. A
// patch step runs no pre-check.
//
// What the sync reads holds the cluster's kubelet bootstrap token and
// whatever the owner's inline manifests hold: it stays in the command's
// memory. The engine hears one word of ManifestsReasons, never a text of
// Talos or of Kubernetes.

// Manifests runs a Kubernetes upgrade's pre-checks and its manifests sync.
// Its words are closed lists; nothing Talos or Kubernetes says leaves it.
type Manifests interface {
	// Check holds the manifests of every control plane to one set of
	// objects and to the agent's rights, and what the sync would prune to
	// what it may delete (not with Leave), and runs the pre-checks of a
	// minor step: what the target removes and the machines use is named,
	// not refused here. The word is "" when all could be read and fits;
	// ReasonRights, ReasonManifestsOutside, ReasonManifestsUnread,
	// ReasonManifestsDiffer, ReasonPath (a step the checks do not know) or
	// ReasonPreCheckUnread.
	Check(ctx context.Context, p PreCheck) ([]Finding, Reason)
	// Preview is what a sync at target would create, change and delete now,
	// by a dry run of the API server: read is false when it could not be
	// told. Nothing is written.
	Preview(ctx context.Context, target string, controlPlanes []string) (diffs []ManifestDiff, read bool)
	// Sync reads the Manifest resources of the control plane at node,
	// holds them as Check does (with those of every control plane of
	// controlPlanes) right before it applies them, prunes what Talos's
	// inventory holds and they do not, and waits for what changed to be
	// ready: "" when it did; otherwise one word of ManifestsReasons.
	// ReasonManifestsUnread, ReasonManifestsOutside,
	// ReasonManifestsDiffer and ReasonProxyNotOnTarget say that nothing
	// was applied. kube-proxy is applied only as the target version and as
	// one of proxies, the kube-proxy images whose signatures the run
	// checked: another says ReasonImageRepository, nothing applied. nodes
	// is how many members the cluster has: the wait for what changed to be
	// ready grows with it.
	Sync(ctx context.Context, node, target string, controlPlanes []string, nodes int, proxies []string) Reason
}

// PreCheck is what a Kubernetes upgrade's checks look at: the step from the
// lowest version the cluster runs to the target, and its machines by their
// addresses. Leave says that the manifests are left as they are: nothing is
// read for them.
type PreCheck struct {
	From, To               string
	ControlPlanes, Workers []string
	Leave                  bool
}

// setManifests changes the manifests step and reports the run, as set does
// a machine's.
func (r *run) setManifests(change func(m *ManifestsStep)) {
	r.out.Lock()
	defer r.out.Unlock()
	r.mu.Lock()
	change(&r.manifests)
	rep := r.snapshot()
	r.mu.Unlock()
	if r.ctl.Report != nil {
		r.ctl.Report(rep)
	}
}

// endManifests ends the manifests step in state s for why.
func (r *run) endManifests(s State, why Reason) {
	if why != ReasonCanceled && why != ReasonManifestsLeft {
		r.e.cfg.Log.Warn("agent: upgrade: the manifests sync ended", "state", string(s), "reason", string(why))
	}
	r.setManifests(func(m *ManifestsStep) {
		m.State, m.Reason, m.Ended = s, why, r.e.cfg.Now()
		if m.Started.IsZero() {
			m.Started = m.Ended
		}
	})
}

// manifestsDue says whether the run ends with the manifests sync: a
// Kubernetes upgrade whose machines all ended done or at the version.
func (r *run) manifestsDue() bool {
	if r.req.Kind != KindKubernetes {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, en := range r.entries {
		switch en.step.State {
		case Done, AlreadyAt, NotChosen:
		default:
			return false
		}
	}
	return true
}

// syncManifests is the run's last step. The step mode pauses before it as
// before a machine; the pause after the first worker does not. A call-off
// before it begins, or while a control plane to sync from is still looked
// for, skips it with nothing synced; a sync from a control plane, once
// begun, runs to its end, bounded by SyncTimeout and SyncPerNode for each
// member, unless the fence ends first.
// Neither bound reaches the library's wait for the CRDs and ClusterRoles
// it applied first (it waits on a context of its own, up to five
// minutes): the sync can end that much after the bound or the fence,
// reading those objects and writing nothing. Each control plane is read
// again to run the target in every component before its Manifest
// resources are read; one that renders kube-proxy at another version, or
// whose resources cannot be read, is passed over for the next, since
// nothing was applied from it. When none could be read, or none was read to
// run the target, all are read again for up to ReadRetry; a call-off ends
// that wait at once, nothing applied.
func (r *run) syncManifests(ctx context.Context) {
	if r.req.LeaveManifests {
		r.e.cfg.Log.Info("agent: upgrade: the bootstrap manifests are left as they are, as the request asks")
		r.endManifests(Skipped, ReasonManifestsLeft)
		return
	}
	if r.e.cfg.Manifests == nil {
		r.endManifests(Skipped, ReasonBadRequest)
		return
	}
	cps := r.controlPlanes()
	if len(cps) == 0 {
		r.endManifests(Failed, ReasonNoCPOnTarget)
		return
	}
	next := Step{Machine: cps[0].addr, Part: PartManifests}
	if !r.pauseBefore(ctx, next, false, func() { r.endManifests(Skipped, ReasonUnexpected) }) {
		return
	}
	if !r.begin(ctx, nil) {
		return
	}
	if !r.live() {
		r.endManifests(Skipped, ReasonHalted)
		return
	}
	r.setManifests(func(m *ManifestsStep) { m.State, m.Started = SyncingManifests, r.e.cfg.Now() })
	// The renderings compared are those of the control planes the run
	// read in the member list at its start (r.entries). A control plane
	// the member list did not name (discovery off, a machine past the
	// list's time to live) is neither compared nor synced from: its
	// configuration could render other objects, and the prune would then
	// delete what only it renders. The plan refuses nothing for it; this
	// is the same reading of the members the rest of the run trusts.
	addrs := make([]string, 0, len(cps))
	for _, cp := range cps {
		addrs = append(addrs, cp.addr)
	}
	why := r.e.reread(ctx, func() Reason { return r.syncFrom(ctx, cps, addrs) }, ReasonNoCPOnTarget, ReasonManifestsUnread)
	waited := why == ReasonNoCPOnTarget || why == ReasonManifestsUnread
	switch {
	case why == "":
		r.e.cfg.Log.Info("agent: upgrade: the bootstrap manifests are synced")
		r.setManifests(func(m *ManifestsStep) { m.State, m.Ended = Done, r.e.cfg.Now() })
	case waited && !r.live():
		r.endManifests(Failed, ReasonHalted)
	case waited && ctx.Err() != nil:
		// Called off while a control plane was still waited for: nothing
		// was applied.
		r.endManifests(Skipped, ReasonCanceled)
	default:
		r.endManifests(Failed, why)
	}
}

// syncFrom syncs from the first control plane of cps that can be: "" when it
// did, else a word of ManifestsReasons. ReasonManifestsUnread also when no
// control plane could be read at all; ReasonNoCPOnTarget only when one was
// read and does not run the target.
func (r *run) syncFrom(ctx context.Context, cps []*entry, addrs []string) Reason {
	why, tried := ReasonManifestsUnread, false
	for _, cp := range cps {
		on, err := r.onTarget(ctx, cp)
		if !on {
			if err == nil && !tried {
				why = ReasonNoCPOnTarget
			}
			continue
		}
		if !r.live() {
			return ReasonHalted
		}
		tried = true
		r.setManifests(func(m *ManifestsStep) { m.Machine = cp.addr })
		r.e.cfg.Log.Info("agent: upgrade: syncing the bootstrap manifests", "machine", cp.addr)
		// What is begun runs to its end whatever a call-off says, and
		// ends with the fence.
		sctx, cancel := context.WithTimeout(r.toEnd, r.e.cfg.SyncTimeout+time.Duration(len(r.entries))*r.e.cfg.SyncPerNode)
		why = r.e.cfg.Manifests.Sync(sctx, cp.addr, r.req.ToVersion, addrs, len(r.entries), slices.Clone(r.proxies))
		cancel()
		if why != ReasonProxyNotOnTarget && why != ReasonManifestsUnread {
			return why
		}
	}
	return why
}

// onTarget reads a control plane, now, to run the target in its static
// pods and its kubelet; an error says that it was not read.
func (r *run) onTarget(ctx context.Context, en *entry) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, 2*r.e.cfg.ReadTimeout+time.Second)
	defer cancel()
	t, err := r.e.cfg.Open(ctx)
	if err != nil {
		return false, err
	}
	defer t.Close() //nolint:errcheck // a reader that does not close has nothing to lose
	vs, err := r.kubeRunning(ctx, t, en)
	if err != nil && !errors.Is(err, errNoVersion) {
		return false, err
	}
	for _, v := range vs {
		if v != r.req.ToVersion {
			return false, nil
		}
	}
	return len(vs) > 0, nil
}
