package upgradetargets

import (
	"github.com/siderolabs/talos/pkg/machinery/api/machine"
	"github.com/siderolabs/talos/pkg/machinery/compatibility"

	"github.com/minosfleet/minosd/internal/api/server"
)

// MaxTargets is the most versions an answer lists, as the contract bounds
// it.
const MaxTargets = 100

// Machine is what the checks read of one machine of the cluster's view.
type Machine struct {
	ControlPlane bool
	// Talos is the Talos version the machine runs, "" when not known.
	Talos string
	// Kubelet is the version of its kubelet's image, "" when not known.
	Kubelet string
}

// Cluster is what the checks read of a cluster: its view, and the hub's own
// records.
type Cluster struct {
	Machines []Machine
	// Etcd are the cluster's etcd members as its view shows them.
	Etcd []server.EtcdMember

	// ApplyOnRequest is the cluster's setting apply; Manage that its agent
	// said the manage mode; RunsUpgrades that it said in its current
	// session that it runs upgrade requests.
	ApplyOnRequest, Manage, RunsUpgrades bool

	// What is unfinished on the cluster.
	UpgradeOpen, ApplyOpen, AgentUpdateOpen bool
}

// NotChecked is what the hub never checks, said in every answer.
var NotChecked = []server.UpgradeNotChecked{server.UpgradeNotCheckedInstaller, server.UpgradeNotCheckedDisruptionBudgets}

// Answer is the read of a cluster's upgrade targets.
func Answer(clusterID string, l List, c Cluster) server.UpgradeTargets {
	return server.UpgradeTargets{
		ClusterId: clusterID, Source: l.Source, ListedAt: l.ListedAt.UTC(), Stale: l.Stale,
		Versions: Targets(l.Versions, c), NotChecked: append([]server.UpgradeNotChecked(nil), NotChecked...),
	}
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
// machine's version is known, each with its checks; at most MaxTargets.
func Targets(versions []string, c Cluster) []server.UpgradeTarget {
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
			break
		}
		out = append(out, server.UpgradeTarget{
			Version:     v,
			Relation:    relation(p, oldest, known),
			NewestPatch: newest[[2]int{p.major, p.minor}] == v,
			Checks: server.UpgradeTargetChecks{
				Path: PathCheck(v, c.Machines), Kubernetes: KubernetesCheck(v, c.Machines),
				Etcd: etcd, Agent: agent, Open: open,
			},
		})
	}
	return out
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

// KnownTarget says that the Talos machinery this hub was built with has
// tables for the target's minor version. The tables have no call that says
// so: a version is known when its tables take the step from the version
// itself, which every table the machinery has does (none denies a version
// of its own minor, and every one allows a host of its own minor).
func KnownTarget(target string) bool {
	t, err := talosOf(target)
	if err != nil {
		return false
	}
	return t.UpgradeableFrom(t) == nil
}

// PathCheck holds the step from each machine's Talos version to target to
// the machinery's tables: fail for any machine whose step they refuse, then
// unknown for any machine whose version is not known; unknown for a target
// the tables do not know.
func PathCheck(target string, ms []Machine) server.UpgradeCheck {
	if len(ms) == 0 {
		return check(server.UpgradeCheckUnknown, server.UpgradeCheckReasonNoMachines)
	}
	if !KnownTarget(target) {
		return check(server.UpgradeCheckUnknown, server.UpgradeCheckReasonTargetUnknown)
	}
	t, _ := talosOf(target)
	refused, unknown := 0, 0
	for _, m := range ms {
		if _, ok := parse(m.Talos); !ok {
			unknown++
			continue
		}
		host, err := talosOf(m.Talos)
		if err != nil {
			unknown++
			continue
		}
		if t.UpgradeableFrom(host) != nil {
			refused++
		}
	}
	switch {
	case refused > 0:
		return counted(server.UpgradeCheckFail, server.UpgradeCheckReasonNotSupported, refused)
	case unknown > 0:
		return counted(server.UpgradeCheckUnknown, server.UpgradeCheckReasonMachineVersionUnknown, unknown)
	}
	return check(server.UpgradeCheckPass, server.UpgradeCheckReasonSupported)
}

// KubernetesCheck holds the Kubernetes each machine runs (its kubelet's
// version) to the target's tables: fail for any machine whose Kubernetes
// they do not support, then unknown for any machine whose Kubernetes is not
// known; unknown for a target the tables do not know.
func KubernetesCheck(target string, ms []Machine) server.UpgradeCheck {
	if len(ms) == 0 {
		return check(server.UpgradeCheckUnknown, server.UpgradeCheckReasonNoMachines)
	}
	if !KnownTarget(target) {
		return check(server.UpgradeCheckUnknown, server.UpgradeCheckReasonTargetUnknown)
	}
	t, _ := talosOf(target)
	refused, unknown := 0, 0
	for _, m := range ms {
		if _, ok := parse(m.Kubelet); !ok {
			unknown++
			continue
		}
		k, err := compatibility.ParseKubernetesVersion(m.Kubelet)
		if err != nil {
			unknown++
			continue
		}
		if k.SupportedWith(t) != nil {
			refused++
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
// or two control planes.
func EtcdCheck(c Cluster) server.UpgradeCheck {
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
