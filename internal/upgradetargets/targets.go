package upgradetargets

import (
	"slices"
	"strings"
	"time"

	"github.com/siderolabs/talos/pkg/machinery/api/machine"
	"github.com/siderolabs/talos/pkg/machinery/compatibility"
	"golang.org/x/mod/semver"

	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/talosline"
)

// MaxTargets is the most versions an answer lists, as the contract bounds
// it.
const MaxTargets = 100

// Machine is what the checks read of one machine of the cluster's view.
type Machine struct {
	// ID is the hub's id of the machine.
	ID           string
	ControlPlane bool
	// Talos is the Talos version the machine runs, "" when not known.
	Talos string
	// Kubelet is the version of its kubelet's image, "" when not known.
	Kubelet string
}

// Cluster is what the checks read of a cluster: its view, and the hub's own
// records.
type Cluster struct {
	// ViewCurrent says that the cluster's agent reports now (its
	// attachment is connected): otherwise the view is of an earlier time,
	// and the checks that read it answer unknown.
	ViewCurrent bool
	// ObservedAt is when the view was reported; zero when never.
	ObservedAt time.Time
	// TalosUpgradeEnded is when the last run of a Talos upgrade ended;
	// zero when none the hub keeps did.
	TalosUpgradeEnded time.Time

	Machines []Machine
	// Etcd are the cluster's etcd members as its view shows them.
	Etcd []server.EtcdMember

	// ControlPlaneVersions are the versions the control plane's
	// apiserver, controller manager and scheduler run, as the view's
	// system components give them for the cluster as a whole; read only
	// when ComponentsKnown, which says that every one of the three is
	// reported, with a version, ready on every control plane.
	ControlPlaneVersions []string
	ComponentsKnown      bool

	// ApplyOnRequest is the cluster's setting apply; Manage that its agent
	// said the manage mode; RunsUpgrades that it said in its current
	// session that it runs upgrade requests; RunsKubernetes that it said,
	// in that session, that it runs those of kind kubernetes.
	ApplyOnRequest, Manage, RunsUpgrades, RunsKubernetes bool
	// Checks says that the agent said, in that session, that it answers
	// checks of upgrades.
	Checks bool

	// ContainerForm says that the cluster's live bindings are of the agent
	// that Talos runs; false when they are of a Kubernetes Deployment, when
	// there is none, and when the hub could not tell: a Talos target of the
	// line of that form or later is then refused (FormMoves).
	ContainerForm bool

	// What is unfinished on the cluster.
	UpgradeOpen, ApplyOpen, AgentUpdateOpen bool

	// HoldsReported says that the cluster's agent reports the pods
	// disruption budgets hold (its session's Hello said that a held drain
	// pauses its runs) and the view holds such a report; HoldsUnread that
	// its last reading failed. Holds are the machines with a pod held, in
	// the order of the cluster's machines.
	HoldsReported, HoldsUnread bool
	Holds                      []server.MachineDrainHolds

	// PinnedReported says that the cluster's agent, in its current
	// session, reports the pods a drain cannot move and the view holds such
	// a report; PinnedUnread that its last reading failed or was not whole.
	// Pinned are the machines with such a pod, in the order of the
	// cluster's machines.
	// PinnedDenied says that the reading failed because the agent's
	// account may not list volumes and claims.
	PinnedReported, PinnedUnread, PinnedDenied bool
	Pinned                                     []server.MachinePinnedPods
}

// VolumesCheck is the volumes check of an answer: the pods a drain cannot
// move, because a volume of theirs only their node can mount.
func VolumesCheck(c Cluster) (server.UpgradeCheck, *[]server.MachinePinnedPods) {
	switch {
	case c.PinnedReported && c.PinnedDenied:
		return check(server.UpgradeCheckUnknown, server.UpgradeCheckReasonPinnedDenied), nil
	case !c.PinnedReported || (c.PinnedUnread && len(c.Pinned) == 0):
		return check(server.UpgradeCheckUnknown, server.UpgradeCheckReasonPinnedUnread), nil
	case !c.ViewCurrent:
		return check(server.UpgradeCheckUnknown, server.UpgradeCheckReasonViewNotCurrent), nil
	case len(c.Pinned) == 0:
		return check(server.UpgradeCheckPass, server.UpgradeCheckReasonNoPinnedPods), nil
	}
	pinned := c.Pinned
	if len(pinned) > MaxHeldMachines {
		pinned = pinned[:MaxHeldMachines]
	}
	pinned = slices.Clone(pinned)
	if c.PinnedUnread {
		// What a reading that was not whole found: other machines may
		// have such pods too, and the answer says so.
		return counted(server.UpgradeCheckWarn, server.UpgradeCheckReasonPodsPinnedNotAll, len(c.Pinned)), &pinned
	}
	return counted(server.UpgradeCheckWarn, server.UpgradeCheckReasonPodsPinned, len(c.Pinned)), &pinned
}

// BudgetsCheck is the budgets check of an answer, and whether the hub read
// them (then the answer does not list disruptionBudgets as not checked).
func BudgetsCheck(c Cluster) (server.UpgradeCheck, *[]server.MachineDrainHolds, bool) {
	switch {
	case !c.HoldsReported || (c.HoldsUnread && len(c.Holds) == 0):
		return check(server.UpgradeCheckUnknown, server.UpgradeCheckReasonBudgetsUnread), nil, false
	case !c.ViewCurrent:
		return check(server.UpgradeCheckUnknown, server.UpgradeCheckReasonViewNotCurrent), nil, true
	case len(c.Holds) == 0:
		return check(server.UpgradeCheckPass, server.UpgradeCheckReasonNoBudgetHolds), nil, true
	}
	holds := c.Holds
	if len(holds) > MaxHeldMachines {
		holds = holds[:MaxHeldMachines]
	}
	holds = slices.Clone(holds)
	// A reading that was not whole names what it found and leaves the
	// budgets among what the agent checks: the list may not be all.
	return counted(server.UpgradeCheckWarn, server.UpgradeCheckReasonBudgetsHold, len(c.Holds)), &holds, !c.HoldsUnread
}

// MaxHeldMachines is the most machines an answer names holds of, as the
// contract bounds it.
const MaxHeldMachines = 256

// notCheckedWith is the list of what the hub does not check, without the
// budgets when it read them.
func notCheckedWith(list []server.UpgradeNotChecked, budgetsRead bool) []server.UpgradeNotChecked {
	out := make([]server.UpgradeNotChecked, 0, len(list))
	for _, k := range list {
		if budgetsRead && k == server.UpgradeNotCheckedDisruptionBudgets {
			continue
		}
		out = append(out, k)
	}
	return out
}

// NotChecked is what the hub never checks, said in every answer.
var NotChecked = []server.UpgradeNotChecked{server.UpgradeNotCheckedInstaller, server.UpgradeNotCheckedDisruptionBudgets}

// Answer is the read of a cluster's upgrade targets.
func Answer(clusterID string, l List, c Cluster) server.UpgradeTargets {
	versions, truncated := targets(l.Versions, c)
	a := server.UpgradeTargets{
		ClusterId: clusterID, Kind: server.UpgradeKindTalos, Source: l.Source, ListedAt: l.ListedAt.UTC(), Stale: l.Stale,
		Versions: versions, Truncated: truncated, AgentChecks: c.Checks,
	}
	var read bool
	a.Budgets, a.BudgetHolds, read = BudgetsCheck(c)
	a.Volumes, a.PinnedPods = VolumesCheck(c)
	a.NotChecked = notCheckedWith(NotChecked, read)
	if !c.ObservedAt.IsZero() {
		at := c.ObservedAt.UTC()
		a.ObservedAt = &at
	}
	return a
}

func check(result server.UpgradeCheckResult, reason server.UpgradeCheckReason) server.UpgradeCheck {
	return server.UpgradeCheck{Result: result, Reason: reason}
}

func counted(result server.UpgradeCheckResult, reason server.UpgradeCheckReason, n int) server.UpgradeCheck {
	c := check(result, reason)
	m := int32(min(n, 1<<30))
	c.Machines = &m
	return c
}

// Targets returns the versions of the list (stable, newest first) newer than
// the oldest Talos version a machine runs, every one of them when no
// machine's version is known, each with its checks and, where its path
// fails on the way, via; at most MaxTargets.
func Targets(versions []string, c Cluster) []server.UpgradeTarget {
	out, _ := targets(versions, c)
	return out
}

// targets is Targets, and whether versions were left out by the bound.
func targets(versions []string, c Cluster) ([]server.UpgradeTarget, bool) {
	oldest, known := oldestTalos(c.Machines)
	// The newest version of each minor in the list.
	newest := map[[2]int]string{}
	for _, v := range versions {
		p, ok := parse(v)
		if !ok || p.pre {
			continue
		}
		key := [2]int{p.major, p.minor}
		if cur, ok := newest[key]; !ok || compare(p, mustParse(cur)) > 0 {
			newest[key] = v
		}
	}
	etcd, agent, open := EtcdCheck(c), AgentCheck(c), OpenCheck(c)
	out := []server.UpgradeTarget{}
	for _, v := range versions {
		p, ok := parse(v)
		if !ok || p.pre || !stable.MatchString(v) {
			continue
		}
		if known && compare(p, oldest) <= 0 {
			continue
		}
		if len(out) == MaxTargets {
			return withVia(out), true
		}
		out = append(out, server.UpgradeTarget{
			Version:     v,
			Relation:    relation(p, oldest, known),
			NewestPatch: newest[[2]int{p.major, p.minor}] == v,
			Checks: server.UpgradeTargetChecks{
				Path: PathCheck(v, c), Kubernetes: KubernetesCheck(v, c),
				Etcd: etcd, Agent: agent, Open: open,
			},
		})
	}
	return withVia(out), false
}

func mustParse(s string) version {
	v, _ := parse(s)
	return v
}

// oldestTalos is the oldest Talos version a machine runs; known is false
// when no machine's version can be read.
func oldestTalos(ms []Machine) (oldest version, known bool) {
	for _, m := range ms {
		v, ok := parse(m.Talos)
		if !ok {
			continue
		}
		if !known || compare(v, oldest) < 0 {
			oldest, known = v, true
		}
	}
	return oldest, known
}

func relation(target, oldest version, known bool) server.UpgradeRelation {
	switch {
	case !known || target.major != oldest.major:
		return server.UpgradeRelationOther
	case target.minor == oldest.minor:
		return server.UpgradeRelationPatch
	case target.minor == oldest.minor+1:
		return server.UpgradeRelationNextMinor
	}
	return server.UpgradeRelationOther
}

// talosOf parses a version for the machinery's tables.
func talosOf(v string) (*compatibility.TalosVersion, error) {
	return compatibility.ParseTalosVersion(&machine.VersionInfo{Tag: v})
}

// KnownTarget says that the target is of no line newer than the supported
// ones and that the
// Talos machinery this hub was built with has tables for its minor version.
// The machinery may be of a line not supported yet: its tables know that
// line, and the agent refuses it all the same. The tables have no call that
// says so: a version is known when its tables take the step from the
// version itself, which every table the machinery has does (none denies a
// version of its own minor, and every one allows a host of its own minor).
func KnownTarget(target string) bool {
	if talosline.BeyondNewest("v" + strings.TrimPrefix(target, "v")) {
		return false
	}
	t, err := talosOf(target)
	if err != nil {
		return false
	}
	return t.UpgradeableFrom(t) == nil
}

// The oldest Talos the agent upgrades, which Talos's tables say nothing of:
// its Talos upgrade needs an API that came after noLifecycle, and its
// Kubernetes upgrade a machine of the line of oldestSync. The agent holds the
// same two (internal/agent/upgrade), and a test there holds the two sides to
// each other.
const (
	noLifecycle = "v1.13.0-alpha.2"
	oldestSync  = "v1.13"
)

// tooOldToUpgrade says that the agent refuses to upgrade the Talos of a
// machine of version v.
func tooOldToUpgrade(v string) bool {
	return semver.Compare("v"+strings.TrimPrefix(v, "v"), noLifecycle) <= 0
}

// tooOldToSync says that the agent refuses a Kubernetes upgrade of a cluster
// with a machine of Talos version v.
func tooOldToSync(v string) bool {
	return semver.Compare(semver.MajorMinor("v"+strings.TrimPrefix(v, "v")), oldestSync) < 0
}

// PathCheck holds the step from each machine's Talos version to target to
// the machinery's tables, after the form of the cluster's agent: fail first
// for a target its form is not taken to (FormMoves), whatever the view; then
// fail for any machine that runs a newer version
// (the target would take it back), then for any machine of a Talos the
// agent does not upgrade (talosTooOld), then for any whose step the tables
// refuse, then unknown for any machine whose version is not known; unknown
// for a view that is not current. A target the tables do not know fails
// whatever the cluster runs: the agent holds the same tables, and refuses
// it on every machine.
func PathCheck(target string, c Cluster) server.UpgradeCheck {
	ms := c.Machines
	if !c.ContainerForm && FormMoves(target) {
		return check(server.UpgradeCheckFail, server.UpgradeCheckReasonAgentFormMove)
	}
	if !KnownTarget(target) {
		return check(server.UpgradeCheckFail, server.UpgradeCheckReasonTargetUnknown)
	}
	if !c.ViewCurrent {
		return check(server.UpgradeCheckUnknown, server.UpgradeCheckReasonViewNotCurrent)
	}
	if len(ms) == 0 {
		return check(server.UpgradeCheckUnknown, server.UpgradeCheckReasonNoMachines)
	}
	t, _ := talosOf(target)
	tv, _ := parse(target)
	refused, unknown, newer, old := 0, 0, 0, 0
	for _, m := range ms {
		mv, ok := parse(m.Talos)
		if !ok {
			unknown++
			continue
		}
		host, err := talosOf(m.Talos)
		if err != nil {
			unknown++
			continue
		}
		switch {
		case compare(mv, tv) > 0:
			newer++
		case !sameVersion(m.Talos, target) && tooOldToUpgrade(m.Talos):
			old++
		case t.UpgradeableFrom(host) != nil:
			refused++
		}
	}
	switch {
	case newer > 0:
		return counted(server.UpgradeCheckFail, server.UpgradeCheckReasonWouldDowngrade, newer)
	case old > 0:
		return counted(server.UpgradeCheckFail, server.UpgradeCheckReasonTalosTooOld, old)
	case refused > 0:
		return counted(server.UpgradeCheckFail, server.UpgradeCheckReasonNotSupported, refused)
	case unknown > 0:
		return counted(server.UpgradeCheckUnknown, server.UpgradeCheckReasonMachineVersionUnknown, unknown)
	}
	return check(server.UpgradeCheckPass, server.UpgradeCheckReasonSupported)
}

// KubernetesCheck holds the Kubernetes each machine runs (its kubelet's
// version, and on a control plane the versions of its components) to the
// target's tables: fail for any machine whose Kubernetes they do not
// support, then unknown for any machine whose Kubernetes is not known, which
// is every control plane while the view does not know the components', and
// every machine while it names no control plane; unknown for a target the tables do not know, and for a view that
// is not current.
func KubernetesCheck(target string, c Cluster) server.UpgradeCheck {
	ms := c.Machines
	if !c.ViewCurrent {
		return check(server.UpgradeCheckUnknown, server.UpgradeCheckReasonViewNotCurrent)
	}
	if len(ms) == 0 {
		return check(server.UpgradeCheckUnknown, server.UpgradeCheckReasonNoMachines)
	}
	if !KnownTarget(target) {
		return check(server.UpgradeCheckUnknown, server.UpgradeCheckReasonTargetUnknown)
	}
	t, _ := talosOf(target)
	// The view gives the components' versions for the cluster as a whole:
	// one that is not supported counts every control plane, and so does one
	// that is not known: the agent reads each, and refuses what it cannot.
	componentRefused, componentUnknown := false, !c.ComponentsKnown || len(c.ControlPlaneVersions) == 0
	if c.ComponentsKnown {
		for _, v := range c.ControlPlaneVersions {
			switch k, err := compatibility.ParseKubernetesVersion(v); {
			case err != nil:
				componentUnknown = true
			case k.SupportedWith(t) != nil:
				componentRefused = true
			}
		}
	}
	refused, unknown := 0, 0
	// A view that names no control plane tells nothing of the API server.
	named := slices.ContainsFunc(ms, func(m Machine) bool { return m.ControlPlane })
	for _, m := range ms {
		if componentRefused && (m.ControlPlane || !named) {
			refused++
			continue
		}
		if _, ok := parse(m.Kubelet); !ok {
			unknown++
			continue
		}
		k, err := compatibility.ParseKubernetesVersion(m.Kubelet)
		if err != nil {
			unknown++
			continue
		}
		switch {
		case k.SupportedWith(t) != nil:
			refused++
		case !named, componentUnknown && m.ControlPlane:
			unknown++
		}
	}
	switch {
	case refused > 0:
		return counted(server.UpgradeCheckFail, server.UpgradeCheckReasonNotSupported, refused)
	case unknown > 0:
		return counted(server.UpgradeCheckUnknown, server.UpgradeCheckReasonKubernetesUnknown, unknown)
	}
	return check(server.UpgradeCheckPass, server.UpgradeCheckReasonSupported)
}

// EtcdCheck reads the cluster's etcd as its view shows it: every member
// healthy, voting, and one per control plane passes, with a warning on one
// or two control planes; unknown for a view that is not current.
func EtcdCheck(c Cluster) server.UpgradeCheck {
	if !c.ViewCurrent {
		return check(server.UpgradeCheckUnknown, server.UpgradeCheckReasonViewNotCurrent)
	}
	controlPlanes := 0
	for _, m := range c.Machines {
		if m.ControlPlane {
			controlPlanes++
		}
	}
	if controlPlanes == 0 || len(c.Etcd) == 0 {
		return check(server.UpgradeCheckUnknown, server.UpgradeCheckReasonNotReported)
	}
	unhealthy, unknown, learners := 0, 0, 0
	for _, m := range c.Etcd {
		switch {
		case m.Learner:
			learners++
		case m.Healthy == nil:
			unknown++
		case !*m.Healthy:
			unhealthy++
		}
	}
	switch {
	case learners > 0:
		return counted(server.UpgradeCheckFail, server.UpgradeCheckReasonLearner, learners)
	case unhealthy > 0:
		return counted(server.UpgradeCheckFail, server.UpgradeCheckReasonMemberUnhealthy, unhealthy)
	case len(c.Etcd) != controlPlanes:
		return check(server.UpgradeCheckFail, server.UpgradeCheckReasonMembersNotControlPlanes)
	case unknown > 0:
		return counted(server.UpgradeCheckUnknown, server.UpgradeCheckReasonMemberUnknown, unknown)
	case controlPlanes == 1:
		return check(server.UpgradeCheckWarn, server.UpgradeCheckReasonOneControlPlane)
	case controlPlanes == 2:
		return check(server.UpgradeCheckWarn, server.UpgradeCheckReasonTwoControlPlanes)
	}
	return check(server.UpgradeCheckPass, server.UpgradeCheckReasonHealthy)
}

// AgentCheck says whether the cluster's setting and agent take an upgrade
// request, in the order the hub refuses a create.
func AgentCheck(c Cluster) server.UpgradeCheck {
	switch {
	case !c.ApplyOnRequest:
		return check(server.UpgradeCheckFail, server.UpgradeCheckReasonApplyOff)
	case !c.Manage:
		return check(server.UpgradeCheckFail, server.UpgradeCheckReasonAgentObserves)
	case !c.RunsUpgrades:
		return check(server.UpgradeCheckFail, server.UpgradeCheckReasonAgentCannotUpgrade)
	}
	return check(server.UpgradeCheckPass, server.UpgradeCheckReasonRunsUpgrades)
}

// OpenCheck says whether anything unfinished holds the cluster's one place,
// in the order the hub refuses a create.
func OpenCheck(c Cluster) server.UpgradeCheck {
	switch {
	case c.UpgradeOpen:
		return check(server.UpgradeCheckFail, server.UpgradeCheckReasonUpgradeOpen)
	case c.ApplyOpen:
		return check(server.UpgradeCheckFail, server.UpgradeCheckReasonApplyOpen)
	case c.AgentUpdateOpen:
		return check(server.UpgradeCheckFail, server.UpgradeCheckReasonAgentUpdateOpen)
	}
	return check(server.UpgradeCheckPass, server.UpgradeCheckReasonNothingOpen)
}
