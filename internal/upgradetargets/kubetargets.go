package upgradetargets

import (
	"slices"
	"strings"
	"time"

	"github.com/siderolabs/talos/pkg/machinery/compatibility"

	"github.com/minosfleet/minosd/internal/api/server"
)

// The Kubernetes targets of a cluster and the hub's rules for a request of
// kind kubernetes. The path is judged from the lowest Kubernetes the
// cluster runs: every machine's kubelet, and the control plane's
// apiserver, controller manager and scheduler. A target is the same minor
// or the next one, never older than any of those, and supported by the
// Talos of every machine it reaches (the Talos machinery's tables).

// KubeNotChecked is what the hub does not check of a Kubernetes target,
// said in every answer of kind kubernetes: disruption budgets hold the
// agent's drain when the request drains; nobody in minosd checks removed
// APIs or removed flags (the agent checks the images' signatures).
var KubeNotChecked = []server.UpgradeNotChecked{
	server.UpgradeNotCheckedRemovedApis, server.UpgradeNotCheckedDisruptionBudgets,
	server.UpgradeNotCheckedRemovedFlags, server.UpgradeNotCheckedImageSignatures,
}

// running is what the checks read of the Kubernetes a cluster runs.
type running struct {
	// low is the lowest version known; known says there is one.
	low   version
	known bool
	// unknown counts machines whose kubelet's version is not known, and
	// the control planes when the components are not; every machine when
	// the view names no control plane.
	unknown int
	// noControlPlane says that the view names no control plane: the
	// version of the apiserver cannot be told from it (the hub writes
	// role worker for a machine whose role it cannot tell), so nothing is
	// judged from it.
	noControlPlane bool
	// versions are every version known: each kubelet's and the
	// components'.
	versions []version
	// controlPlanes counts the control planes of the view.
	controlPlanes int
}

func runningOf(c Cluster) running {
	var r running
	add := func(v version) {
		r.versions = append(r.versions, v)
		if !r.known || compare(v, r.low) < 0 {
			r.low, r.known = v, true
		}
	}
	for _, m := range c.Machines {
		if m.ControlPlane {
			r.controlPlanes++
		}
		v, ok := parse(m.Kubelet)
		if !ok {
			r.unknown++
			continue
		}
		add(v)
	}
	// The components count whenever they are known, whatever the roles
	// of the view say.
	componentsUnknown := !c.ComponentsKnown
	if c.ComponentsKnown {
		for _, s := range c.ControlPlaneVersions {
			v, ok := parse(s)
			if !ok {
				componentsUnknown = true
				break
			}
			add(v)
		}
	}
	switch {
	case r.controlPlanes == 0:
		r.noControlPlane = true
		r.unknown = len(c.Machines)
	case componentsUnknown:
		r.unknown += r.controlPlanes
	}
	return r
}

// KubernetesAnswer is the read of a cluster's upgrade targets of kind
// kubernetes, from a list of stable Kubernetes versions.
func KubernetesAnswer(clusterID string, l List, c Cluster) server.UpgradeTargets {
	a := server.UpgradeTargets{
		ClusterId: clusterID, Kind: server.UpgradeKindKubernetes, Source: l.Source, ListedAt: l.ListedAt.UTC(), Stale: l.Stale,
		AgentChecks: c.Checks && c.RunsKubernetes,
	}
	var read bool
	a.Budgets, a.BudgetHolds, read = BudgetsCheck(c)
	a.Volumes, a.PinnedPods = VolumesCheck(c)
	a.NotChecked = notCheckedWith(KubeNotChecked, read)
	a.Versions, a.Truncated = kubernetesTargets(l.Versions, c)
	if !c.ObservedAt.IsZero() {
		at := c.ObservedAt.UTC()
		a.ObservedAt = &at
	}
	return a
}

// MinorsAhead is how many minors after the lowest Kubernetes a cluster runs
// its targets read the release markers of: the wizard shows them, the ones
// a request may not name yet greyed. A minor with no stable release yet
// answers 404 and offers nothing.
const MinorsAhead = 5

// KubernetesMinors are the minors whose markers the Kubernetes targets of c
// read: the minor of the lowest Kubernetes it runs and the MinorsAhead
// after it; none when no version is known.
func KubernetesMinors(c Cluster) []Minor {
	r := runningOf(c)
	if !r.known {
		return nil
	}
	out := make([]Minor, 0, MinorsAhead+1)
	for n := 0; n <= MinorsAhead; n++ {
		out = append(out, Minor{r.low.major, r.low.minor + n})
	}
	return out
}

// KubernetesTargets returns the stable versions of the list newer than the
// lowest Kubernetes c runs, newest first, at most MaxTargets, each with its
// checks and, where its path fails on the way, via; none when no version
// is known. Never a pre-release.
func KubernetesTargets(versions []string, c Cluster) []server.UpgradeTarget {
	out, _ := kubernetesTargets(versions, c)
	return out
}

// kubernetesTargets is KubernetesTargets, and whether versions were left
// out by the bound.
func kubernetesTargets(versions []string, c Cluster) ([]server.UpgradeTarget, bool) {
	r := runningOf(c)
	out := []server.UpgradeTarget{}
	if !r.known {
		return out, false
	}
	var vs []string
	newest := map[Minor]string{}
	for _, v := range versions {
		p, ok := parse(v)
		if !ok || p.pre || !stable.MatchString(v) || compare(p, r.low) <= 0 || slices.Contains(vs, v) {
			continue
		}
		vs = append(vs, v)
		m := Minor{p.major, p.minor}
		if cur, ok := newest[m]; !ok || compare(p, mustParse(cur)) > 0 {
			newest[m] = v
		}
	}
	SortNewestFirst(vs)
	etcd, agent, open := etcdCheck(c, server.UpgradeKindKubernetes), KubernetesAgentCheck(c), OpenCheck(c)
	for _, v := range vs {
		if len(out) == MaxTargets {
			return withVia(out), true
		}
		p := mustParse(v)
		out = append(out, server.UpgradeTarget{
			Version: v, Relation: relation(p, r.low, true), NewestPatch: newest[Minor{p.major, p.minor}] == v,
			Checks: server.UpgradeTargetChecks{
				Path: KubernetesPathCheck(v, c), Kubernetes: TalosSupportsCheck(v, c),
				Etcd: etcd, Agent: agent, Open: open,
			},
		})
	}
	return withVia(out), false
}

// withVia sets via on each target of out (newest first) whose path fails
// with skipsMinor or notSupported: the newest older target whose path
// passes.
func withVia(out []server.UpgradeTarget) []server.UpgradeTarget {
	for i := range out {
		pc := out[i].Checks.Path
		if pc.Result != server.UpgradeCheckFail || (pc.Reason != server.UpgradeCheckReasonSkipsMinor && pc.Reason != server.UpgradeCheckReasonNotSupported) {
			continue
		}
		for _, o := range out[i+1:] {
			if o.Checks.Path.Result == server.UpgradeCheckPass {
				v := o.Version
				out[i].Via = &v
				break
			}
		}
	}
	return out
}

// KubernetesPathCheck holds the step from the Kubernetes the cluster runs to
// target: fail when a machine or the control plane runs a newer version
// (wouldDowngrade), then when target is not of the minor of the lowest
// version or the next (skipsMinor); unknown when a version is not known,
// when the view names no control plane (every machine counted), when the
// view is not current, or when it has no machine.
func KubernetesPathCheck(target string, c Cluster) server.UpgradeCheck {
	if !c.ViewCurrent {
		return check(server.UpgradeCheckUnknown, server.UpgradeCheckReasonViewNotCurrent)
	}
	if len(c.Machines) == 0 {
		return check(server.UpgradeCheckUnknown, server.UpgradeCheckReasonNoMachines)
	}
	t, ok := parse(target)
	if !ok {
		return check(server.UpgradeCheckUnknown, server.UpgradeCheckReasonTargetUnknown)
	}
	r := runningOf(c)
	if newer := newerThan(t, c); newer > 0 {
		return counted(server.UpgradeCheckFail, server.UpgradeCheckReasonWouldDowngrade, newer)
	}
	if r.known && skipsMinor(t, r.low) {
		return check(server.UpgradeCheckFail, server.UpgradeCheckReasonSkipsMinor)
	}
	if r.unknown > 0 {
		return counted(server.UpgradeCheckUnknown, server.UpgradeCheckReasonKubernetesUnknown, r.unknown)
	}
	return check(server.UpgradeCheckPass, server.UpgradeCheckReasonSupported)
}

// skipsMinor says that t is not of low's minor or the next one.
func skipsMinor(t, low version) bool {
	return t.major != low.major || t.minor < low.minor || t.minor > low.minor+1
}

// newerThan counts the machines that run a Kubernetes newer than t: each
// whose kubelet does, and every control plane when a component does.
func newerThan(t version, c Cluster) int {
	n, cp := 0, false
	if c.ComponentsKnown {
		for _, s := range c.ControlPlaneVersions {
			if v, ok := parse(s); ok && compare(v, t) > 0 {
				cp = true
			}
		}
	}
	for _, m := range c.Machines {
		v, ok := parse(m.Kubelet)
		switch {
		case cp && m.ControlPlane:
			n++
		case ok && compare(v, t) > 0:
			n++
		}
	}
	return n
}

// TalosSupportsCheck holds target to the Talos of each machine of c by the
// machinery's tables: fail for any machine whose Talos is of a line the
// agent does not upgrade Kubernetes on (talosTooOld), then for any whose
// Talos does not support it, then for any whose Talos is newer than the tables know (targetUnknown: the agent's
// tables are the same, and it refuses the request); unknown for any whose
// Talos is not known (machineVersionUnknown), for a view that is not
// current, and for no machine.
func TalosSupportsCheck(target string, c Cluster) server.UpgradeCheck {
	if !c.ViewCurrent {
		return check(server.UpgradeCheckUnknown, server.UpgradeCheckReasonViewNotCurrent)
	}
	k, err := compatibility.ParseKubernetesVersion(target)
	if err != nil {
		return check(server.UpgradeCheckUnknown, server.UpgradeCheckReasonTargetUnknown)
	}
	refused, tables, unknown, old := 0, 0, 0, 0
	for _, m := range c.Machines {
		if _, ok := parse(m.Talos); !ok {
			unknown++
			continue
		}
		if tooOldToSync(m.Talos) {
			old++
			continue
		}
		if !KnownTarget(m.Talos) {
			tables++
			continue
		}
		host, err := talosOf(m.Talos)
		if err != nil {
			unknown++
			continue
		}
		if k.SupportedWith(host) != nil {
			refused++
		}
	}
	switch {
	case len(c.Machines) == 0:
		return check(server.UpgradeCheckUnknown, server.UpgradeCheckReasonNoMachines)
	case old+refused+tables > 0 && c.talosNotReadSince():
		return check(server.UpgradeCheckUnknown, server.UpgradeCheckReasonViewNotCurrent)
	case old > 0:
		return counted(server.UpgradeCheckFail, server.UpgradeCheckReasonTalosTooOld, old)
	case refused > 0:
		return counted(server.UpgradeCheckFail, server.UpgradeCheckReasonNotSupported, refused)
	case tables > 0:
		return counted(server.UpgradeCheckFail, server.UpgradeCheckReasonTargetUnknown, tables)
	case unknown > 0:
		return counted(server.UpgradeCheckUnknown, server.UpgradeCheckReasonMachineVersionUnknown, unknown)
	}
	return check(server.UpgradeCheckPass, server.UpgradeCheckReasonSupported)
}

// reportLag is how long after its reading a report may reach the hub.
const reportLag = time.Minute

// talosNotReadSince says that the view may still show the machines' Talos
// as it was before the last Talos upgrade: it was reported before the end
// of the run, or so soon after that it may have been read before it.
func (c Cluster) talosNotReadSince() bool {
	return !c.TalosUpgradeEnded.IsZero() && c.ObservedAt.Before(c.TalosUpgradeEnded.Add(reportLag))
}

// TwoControlPlanesRule is the rule of the contract a request of kind talos
// that does not allow two control planes breaks: the view, current, shows
// exactly two, and as many etcd members. A machine whose role the view
// could not tell is shown as a worker, so the members are asked too; where
// they disagree the request is made, and the agent counts.
func TwoControlPlanesRule(c Cluster) server.UpgradeCreateRule {
	n := 0
	for _, m := range c.Machines {
		if m.ControlPlane {
			n++
		}
	}
	if c.ViewCurrent && n == 2 && len(c.Etcd) == 2 {
		return server.UpgradeRuleTwoControlPlanes
	}
	return ""
}

// TwoControlPlanesDetail says it in the words of a refusal.
const TwoControlPlanesDetail = "the cluster has two control planes: etcd loses its quorum, and the Kubernetes API is down, while one of them reboots; set allowTwoControlPlanes to upgrade it so"

// KubernetesAgentCheck is AgentCheck for kind kubernetes: the agent must
// also have said that it runs upgrades of Kubernetes.
func KubernetesAgentCheck(c Cluster) server.UpgradeCheck {
	if a := AgentCheck(c); a.Result != server.UpgradeCheckPass {
		return a
	}
	if !c.RunsKubernetes {
		return check(server.UpgradeCheckFail, server.UpgradeCheckReasonAgentCannotUpgradeKubernetes)
	}
	return check(server.UpgradeCheckPass, server.UpgradeCheckReasonRunsUpgrades)
}

// onTarget says that a control plane runs target as far as the view shows:
// its kubelet, and the components of the control plane as a whole.
func onTarget(m Machine, target string, c Cluster) bool {
	if !c.ComponentsKnown || len(c.ControlPlaneVersions) == 0 || !sameVersion(m.Kubelet, target) {
		return false
	}
	for _, v := range c.ControlPlaneVersions {
		if !sameVersion(v, target) {
			return false
		}
	}
	return true
}

// sameVersion compares two versions as written, with or without the "v".
func sameVersion(a, b string) bool {
	return a != "" && strings.TrimPrefix(a, "v") == strings.TrimPrefix(b, "v")
}

// KubernetesRule is the rule of the contract a request of kind kubernetes
// to target breaks against what the hub holds of the cluster, "" for none.
// chosen are the ids of the machines the request names; nil for every
// machine. The hub refuses what it cannot judge (versionsUnknown, also for
// a view that names no control plane), then a target older than what some
// machine of the cluster runs, reached or not (wouldDowngrade), more than a
// minor after the cluster's lowest version (skipsMinor): the cluster is
// judged as a whole, so no request moves a machine far behind the others
// alone, and the agent asks the Talos of every machine; not supported by
// the Talos of some machine, or a Talos newer than the tables know or
// before 1.13 (talosNotSupported); and a list of
// machines that leaves out a control plane not on target yet
// (controlPlanesFirst), so that no kubelet is made newer than an apiserver.
func KubernetesRule(target string, c Cluster, chosen []string) server.UpgradeCreateRule {
	if !c.ViewCurrent || len(c.Machines) == 0 {
		return server.UpgradeRuleVersionsUnknown
	}
	t, ok := parse(target)
	if !ok {
		return server.UpgradeRuleVersionsUnknown
	}
	r := runningOf(c)
	var reach map[string]bool
	if chosen != nil {
		reach = map[string]bool{}
		for _, id := range chosen {
			reach[id] = true
		}
	}
	switch s := TalosSupportsCheck(target, c); {
	case r.unknown > 0 || !r.known || r.noControlPlane:
		return server.UpgradeRuleVersionsUnknown
	case s.Reason == server.UpgradeCheckReasonMachineVersionUnknown || s.Reason == server.UpgradeCheckReasonNoMachines || s.Reason == server.UpgradeCheckReasonViewNotCurrent:
		return server.UpgradeRuleVersionsUnknown
	case newerThan(t, c) > 0:
		return server.UpgradeRuleWouldDowngrade
	case skipsMinor(t, r.low):
		return server.UpgradeRuleSkipsMinor
	case s.Result != server.UpgradeCheckPass:
		return server.UpgradeRuleTalosNotSupported
	}
	if chosen != nil {
		for _, m := range c.Machines {
			if m.ControlPlane && !reach[m.ID] && !onTarget(m, target, c) {
				return server.UpgradeRuleControlPlanesFirst
			}
		}
	}
	return ""
}

// etcdCheck is EtcdCheck for a kind: an upgrade of Kubernetes reboots no
// machine, so two control planes pass as healthy.
func etcdCheck(c Cluster, kind server.UpgradeKind) server.UpgradeCheck {
	e := EtcdCheck(c)
	if kind == server.UpgradeKindKubernetes && e.Reason == server.UpgradeCheckReasonTwoControlPlanes {
		return check(server.UpgradeCheckPass, server.UpgradeCheckReasonHealthy)
	}
	return e
}

// controlPlanePods are the static pods whose versions say the control
// plane's Kubernetes.
var controlPlanePods = []string{"kube-apiserver", "kube-controller-manager", "kube-scheduler"}

// ControlPlaneVersionsOf reads the versions of the control plane's
// components from the cluster's system components: known only when each of
// the three is reported, its state read, ready on every control plane
// that wants it, with at least one version. A component that some control
// plane does not run ready may hide that control plane's version.
func ControlPlaneVersionsOf(cc server.ClusterComponents) (versions []string, known bool) {
	seen := map[string]bool{}
	for _, name := range controlPlanePods {
		i := slices.IndexFunc(cc.Components, func(c server.Component) bool { return c.Name == name && c.Kind == server.StaticPod })
		if i < 0 {
			return nil, false
		}
		c := cc.Components[i]
		if c.State == server.HealthStatusUnknown || len(c.Versions) == 0 || c.Desired == 0 || c.Ready != c.Desired {
			return nil, false
		}
		for _, v := range c.Versions {
			if !seen[v] {
				seen[v] = true
				versions = append(versions, v)
			}
		}
	}
	slices.Sort(versions)
	return versions, true
}

// KubernetesRuleDetail says each rule of KubernetesRule in the words of a
// refusal: the hub and the in-memory server answer with the same text.
var KubernetesRuleDetail = map[server.UpgradeCreateRule]string{
	server.UpgradeRuleVersionsUnknown:    "the hub cannot judge the request from the cluster's view: the agent does not report now, the view names no control plane, or the Talos or Kubernetes version of a machine, or the versions of the control plane's components, are not known, or the Talos versions were not read since the last Talos upgrade ended; try again when the view is current",
	server.UpgradeRuleWouldDowngrade:     "a machine of the cluster runs a Kubernetes newer than toVersion, whether the request reaches it or not: the hub moves the cluster from its lowest version; bring machines more than one minor apart within one minor of each other first, outside minosd",
	server.UpgradeRuleSkipsMinor:         "toVersion is more than one minor after the lowest Kubernetes a machine of the cluster runs, whether the request reaches it or not: upgrade one minor at a time, from the lowest",
	server.UpgradeRuleTalosNotSupported:  "the Talos of a machine of the cluster, whether the request reaches it or not, does not support toVersion, is before 1.13, or is newer than the tables of this hub know: the upgrade targets of kind kubernetes say which; upgrade that Talos first, with talosctl where it is before 1.13, or this hub",
	server.UpgradeRuleControlPlanesFirst: "the request names machines and leaves out a control plane that is not on toVersion yet: a kubelet is never made newer than an apiserver; name every such control plane too, or leave the list out",
}
