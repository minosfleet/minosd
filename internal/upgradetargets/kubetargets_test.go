package upgradetargets

import (
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/api/server"
)

// kube is a cluster of two control planes on Talos 1.14 and a worker on
// Talos 1.13, every kubelet and the control plane's pods on Kubernetes k,
// etcd healthy, its agent ready for upgrades of Kubernetes.
func kube(k string) Cluster {
	return Cluster{
		ViewCurrent: true, ObservedAt: time.Date(2026, 12, 21, 21, 9, 0, 0, time.UTC),
		Machines: []Machine{
			{ID: "cp-1", ControlPlane: true, Talos: "v1.14.5", Kubelet: k},
			{ID: "cp-2", ControlPlane: true, Talos: "v1.14.5", Kubelet: k},
			{ID: "w-1", Talos: "v1.13.12", Kubelet: k},
		},
		Etcd:                 []server.EtcdMember{{MemberId: "a", Healthy: ptr(true)}, {MemberId: "b", Healthy: ptr(true)}},
		ControlPlaneVersions: []string{k}, ComponentsKnown: true,
		ApplyOnRequest: true, Manage: true, RunsUpgrades: true, RunsKubernetes: true,
	}
}

var kubeList = []string{"v1.38.1", "v1.37.3", "v1.37.2", "v1.36.7", "v1.36.8-rc.0", "v1.35.11", "v1.35.2", "v1.34.9"}

func versionsOf(ts []server.UpgradeTarget) []string {
	var out []string
	for _, t := range ts {
		out = append(out, t.Version+" "+string(t.Relation))
	}
	return out
}

func TestKubernetesTargets(t *testing.T) {
	for _, c := range []struct {
		name string
		c    Cluster
		want []string
	}{
		{"every version after the lowest", kube("v1.35.2"), []string{"v1.38.1 other", "v1.37.3 other", "v1.37.2 other", "v1.36.7 nextMinor", "v1.35.11 patch"}},
		{"no patch when the newest is what runs", kube("v1.35.11"), []string{"v1.38.1 other", "v1.37.3 other", "v1.37.2 other", "v1.36.7 nextMinor"}},
		{"never a pre-release", kube("v1.36.7"), []string{"v1.38.1 other", "v1.37.3 nextMinor", "v1.37.2 nextMinor"}},
		{"none past the list", kube("v1.38.1"), nil},
	} {
		if got := versionsOf(KubernetesTargets(kubeList, c.c)); !slices.Equal(got, c.want) {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}

	// The lowest version decides: one worker behind holds the cluster to
	// its minor.
	c := kube("v1.36.7")
	c.Machines[2].Kubelet = "v1.35.2"
	if got := versionsOf(KubernetesTargets(kubeList, c)); !slices.Equal(got, []string{"v1.38.1 other", "v1.37.3 other", "v1.37.2 other", "v1.36.7 nextMinor", "v1.35.11 patch"}) {
		t.Errorf("a worker behind: %v", got)
	}
	// A control plane's pods behind decide as well.
	c = kube("v1.36.7")
	c.ControlPlaneVersions = []string{"v1.35.11", "v1.36.7"}
	if got := versionsOf(KubernetesTargets(kubeList, c)); !slices.Equal(got, []string{"v1.38.1 other", "v1.37.3 other", "v1.37.2 other", "v1.36.7 nextMinor"}) {
		t.Errorf("a pod behind: %v", got)
	}
	// No version known: nothing offered, no minor asked.
	c = kube("")
	c.ComponentsKnown = false
	if got := KubernetesTargets(kubeList, c); len(got) != 0 || KubernetesMinors(c) != nil {
		t.Errorf("nothing known: %v, minors %v", got, KubernetesMinors(c))
	}
	if got := KubernetesMinors(kube("v1.35.2")); !slices.Equal(got, []Minor{{1, 35}, {1, 36}, {1, 37}, {1, 38}, {1, 39}, {1, 40}}) {
		t.Errorf("minors %v", got)
	}
}

// TestKubernetesTargetsVia: a version two minors on names the newest of
// the next minor as its first step; one the cluster may name now names
// none; the checks of each say why it is greyed.
func TestKubernetesTargetsVia(t *testing.T) {
	got := KubernetesTargets(kubeList, kube("v1.35.2"))
	want := map[string]string{"v1.38.1": "v1.36.7", "v1.37.3": "v1.36.7", "v1.37.2": "v1.36.7", "v1.36.7": "", "v1.35.11": ""}
	for _, g := range got {
		via := ""
		if g.Via != nil {
			via = *g.Via
		}
		if via != want[g.Version] {
			t.Errorf("%s: via %q, want %q", g.Version, via, want[g.Version])
		}
		skips := g.Checks.Path.Reason == server.UpgradeCheckReasonSkipsMinor && g.Checks.Path.Result == server.UpgradeCheckFail
		if skips != (want[g.Version] != "") {
			t.Errorf("%s: path %v", g.Version, g.Checks.Path)
		}
	}
	// No passing version on the way: no via.
	c := kube("v1.35.2")
	c.Machines[2].Kubelet = "v1.36.7"
	c.ControlPlaneVersions = []string{"v1.36.7"}
	c.Machines[0].Kubelet = "v1.36.7"
	c.Machines[1].Kubelet = "v1.36.7"
	for _, g := range KubernetesTargets([]string{"v1.38.1"}, c) {
		if g.Via != nil {
			t.Errorf("%s: via %q with nothing on the way", g.Version, *g.Via)
		}
	}
}

// TestKubernetesTargetsBound: at most MaxTargets, the newest, and the
// answer says some were left out.
func TestKubernetesTargetsBound(t *testing.T) {
	var many []string
	for n := 150; n > 0; n-- {
		many = append(many, Patches("v1.36." + strconv.Itoa(n))[0])
	}
	a := KubernetesAnswer("cl-1", List{Versions: many}, kube("v1.36.0"))
	if len(a.Versions) != MaxTargets || a.Versions[0].Version != "v1.36.150" || !a.Truncated {
		t.Errorf("%d targets, first %s, truncated %v", len(a.Versions), a.Versions[0].Version, a.Truncated)
	}
}

func TestKubernetesPathCheck(t *testing.T) {
	wantCheck(t, "the next minor", KubernetesPathCheck("v1.36.7", kube("v1.35.2")), server.UpgradeCheckPass, server.UpgradeCheckReasonSupported, -1)
	wantCheck(t, "a patch", KubernetesPathCheck("v1.35.11", kube("v1.35.2")), server.UpgradeCheckPass, server.UpgradeCheckReasonSupported, -1)
	wantCheck(t, "two minors on", KubernetesPathCheck("v1.37.3", kube("v1.35.2")), server.UpgradeCheckFail, server.UpgradeCheckReasonSkipsMinor, -1)
	wantCheck(t, "older", KubernetesPathCheck("v1.35.1", kube("v1.35.2")), server.UpgradeCheckFail, server.UpgradeCheckReasonWouldDowngrade, 3)

	c := kube("v1.35.2")
	c.Machines[2].Kubelet = "v1.36.1"
	wantCheck(t, "one kubelet newer", KubernetesPathCheck("v1.36.0", c), server.UpgradeCheckFail, server.UpgradeCheckReasonWouldDowngrade, 1)
	c = kube("v1.35.2")
	c.ControlPlaneVersions = []string{"v1.35.2", "v1.36.1"}
	wantCheck(t, "a pod newer counts every control plane", KubernetesPathCheck("v1.36.0", c), server.UpgradeCheckFail, server.UpgradeCheckReasonWouldDowngrade, 2)

	c = kube("v1.35.2")
	c.Machines[2].Kubelet = ""
	wantCheck(t, "a kubelet not known", KubernetesPathCheck("v1.36.7", c), server.UpgradeCheckUnknown, server.UpgradeCheckReasonKubernetesUnknown, 1)
	c = kube("v1.35.2")
	c.ComponentsKnown = false
	wantCheck(t, "the pods not known", KubernetesPathCheck("v1.36.7", c), server.UpgradeCheckUnknown, server.UpgradeCheckReasonKubernetesUnknown, 2)
	// No machine is a control plane (the hub writes worker for a role it
	// cannot tell): the apiserver's version cannot be told, with or
	// without the components.
	c = kube("v1.36.7")
	c.Machines = []Machine{{ID: "w-1", Talos: "v1.14.5", Kubelet: "v1.36.7"}}
	c.ComponentsKnown, c.ControlPlaneVersions = false, nil
	wantCheck(t, "no control plane, no components", KubernetesPathCheck("v1.37.3", c), server.UpgradeCheckUnknown, server.UpgradeCheckReasonKubernetesUnknown, 1)
	c = kube("v1.36.7")
	c.Machines = []Machine{{ID: "w-1", Talos: "v1.14.5", Kubelet: "v1.36.7"}}
	wantCheck(t, "no control plane, components known", KubernetesPathCheck("v1.37.3", c), server.UpgradeCheckUnknown, server.UpgradeCheckReasonKubernetesUnknown, 1)
	// The components count whenever they are known: one older than every
	// kubelet sets the lowest version.
	c = kube("v1.36.7")
	c.Machines = []Machine{{ID: "w-1", Talos: "v1.14.5", Kubelet: "v1.36.7"}}
	c.ControlPlaneVersions = []string{"v1.35.2"}
	wantCheck(t, "no control plane, an older component", KubernetesPathCheck("v1.37.3", c), server.UpgradeCheckFail, server.UpgradeCheckReasonSkipsMinor, -1)
	c = kube("v1.35.2")
	c.ViewCurrent = false
	wantCheck(t, "a view not current", KubernetesPathCheck("v1.36.7", c), server.UpgradeCheckUnknown, server.UpgradeCheckReasonViewNotCurrent, -1)
	c = kube("v1.35.2")
	c.Machines = nil
	wantCheck(t, "no machine", KubernetesPathCheck("v1.36.7", c), server.UpgradeCheckUnknown, server.UpgradeCheckReasonNoMachines, -1)
}

func TestTalosSupportsCheck(t *testing.T) {
	// Talos 1.13 supports Kubernetes up to 1.36, 1.14 up to 1.37, 1.14 from 1.32.
	wantCheck(t, "both lines", TalosSupportsCheck("v1.36.7", kube("v1.35.2")), server.UpgradeCheckPass, server.UpgradeCheckReasonSupported, -1)
	wantCheck(t, "not the worker's", TalosSupportsCheck("v1.37.3", kube("v1.36.7")), server.UpgradeCheckFail, server.UpgradeCheckReasonNotSupported, 1)
	wantCheck(t, "too old for 1.14", TalosSupportsCheck("v1.31.0", kube("v1.31.0")), server.UpgradeCheckFail, server.UpgradeCheckReasonNotSupported, 2)

	// Talos 1.12 supports Kubernetes 1.35, and the agent does not upgrade
	// Kubernetes on it.
	c := kube("v1.34.2")
	c.Machines[0].Talos = "v1.12.9"
	wantCheck(t, "a Talos before 1.13", TalosSupportsCheck("v1.35.2", c), server.UpgradeCheckFail, server.UpgradeCheckReasonTalosTooOld, 1)
	// The other machines' Talos 1.13 does not support 1.37 either: the one
	// too old is said first, as minosd cannot upgrade it.
	wantCheck(t, "a Talos before 1.13 beside one that does not support it", TalosSupportsCheck("v1.37.3", c), server.UpgradeCheckFail, server.UpgradeCheckReasonTalosTooOld, 1)

	c = kube("v1.36.7")
	c.Machines[0].Talos = "v1.99.0"
	wantCheck(t, "a Talos past the tables", TalosSupportsCheck("v1.36.7", c), server.UpgradeCheckFail, server.UpgradeCheckReasonTargetUnknown, 1)
	c = kube("v1.36.7")
	c.Machines[0].Talos = ""
	wantCheck(t, "a Talos not known", TalosSupportsCheck("v1.36.7", c), server.UpgradeCheckUnknown, server.UpgradeCheckReasonMachineVersionUnknown, 1)
	wantCheck(t, "no machine", TalosSupportsCheck("v1.36.7", Cluster{ViewCurrent: true}), server.UpgradeCheckUnknown, server.UpgradeCheckReasonNoMachines, -1)
	wantCheck(t, "not a version", TalosSupportsCheck("1.x", kube("v1.36.7")), server.UpgradeCheckUnknown, server.UpgradeCheckReasonTargetUnknown, -1)
}

func TestKubernetesAgentAndEtcdChecks(t *testing.T) {
	c := kube("v1.35.2")
	wantCheck(t, "the word said", KubernetesAgentCheck(c), server.UpgradeCheckPass, server.UpgradeCheckReasonRunsUpgrades, -1)
	c.RunsKubernetes = false
	wantCheck(t, "no word", KubernetesAgentCheck(c), server.UpgradeCheckFail, server.UpgradeCheckReasonAgentCannotUpgradeKubernetes, -1)
	c.ApplyOnRequest = false
	wantCheck(t, "the setting first", KubernetesAgentCheck(c), server.UpgradeCheckFail, server.UpgradeCheckReasonApplyOff, -1)

	// Two control planes: said for Talos, which reboots them; healthy for
	// Kubernetes, which does not.
	c = kube("v1.35.2")
	wantCheck(t, "talos", etcdCheck(c, server.UpgradeKindTalos), server.UpgradeCheckWarn, server.UpgradeCheckReasonTwoControlPlanes, -1)
	wantCheck(t, "kubernetes", etcdCheck(c, server.UpgradeKindKubernetes), server.UpgradeCheckPass, server.UpgradeCheckReasonHealthy, -1)
	c.Etcd[1].Healthy = ptr(false)
	if e := etcdCheck(c, server.UpgradeKindKubernetes); e.Result == server.UpgradeCheckPass {
		t.Errorf("an unhealthy member passes for kubernetes: %+v", e)
	}
	a := KubernetesAnswer("cl-1", List{Versions: kubeList}, kube("v1.35.2"))
	if a.Kind != server.UpgradeKindKubernetes || !slices.Equal(a.NotChecked, KubeNotChecked) || a.Versions[0].Checks.Etcd.Result != server.UpgradeCheckPass {
		t.Errorf("the answer: %+v", a)
	}
}

func TestKubernetesRule(t *testing.T) {
	for _, c := range []struct {
		name   string
		target string
		c      func() Cluster
		chosen []string
		want   server.UpgradeCreateRule
	}{
		{"every machine, the next minor", "v1.36.7", func() Cluster { return kube("v1.35.2") }, nil, ""},
		{"a patch", "v1.35.11", func() Cluster { return kube("v1.35.2") }, nil, ""},
		{"older", "v1.35.1", func() Cluster { return kube("v1.35.2") }, nil, server.UpgradeRuleWouldDowngrade},
		{"two minors on", "v1.37.3", func() Cluster { return kube("v1.35.2") }, nil, server.UpgradeRuleSkipsMinor},
		{"the worker's Talos", "v1.37.3", func() Cluster { return kube("v1.36.7") }, nil, server.UpgradeRuleTalosNotSupported},
		{"the control planes alone, beside the worker's Talos", "v1.37.3", func() Cluster { return kube("v1.36.7") }, []string{"cp-1", "cp-2"}, server.UpgradeRuleTalosNotSupported},
		{"the control planes alone", "v1.36.7", func() Cluster { return kube("v1.35.2") }, []string{"cp-1", "cp-2"}, ""},
		{"a Talos past the tables", "v1.36.7", func() Cluster { c := kube("v1.35.2"); c.Machines[0].Talos = "v1.99.0"; return c }, nil, server.UpgradeRuleTalosNotSupported},
		{"the worker first", "v1.36.7", func() Cluster { return kube("v1.35.2") }, []string{"w-1"}, server.UpgradeRuleControlPlanesFirst},
		{"one control plane left out", "v1.36.7", func() Cluster { return kube("v1.35.2") }, []string{"cp-1", "w-1"}, server.UpgradeRuleControlPlanesFirst},
		{"the worker after its control planes", "v1.36.7", func() Cluster {
			c := kube("v1.36.7")
			c.Machines[2].Kubelet = "v1.35.2"
			return c
		}, []string{"w-1"}, ""},
		{"a control plane's kubelet behind", "v1.36.7", func() Cluster {
			c := kube("v1.36.7")
			c.Machines[1].Kubelet, c.Machines[2].Kubelet = "v1.35.2", "v1.35.2"
			return c
		}, []string{"w-1"}, server.UpgradeRuleControlPlanesFirst},
		{"the pods not all on the target", "v1.36.7", func() Cluster {
			c := kube("v1.36.7")
			c.ControlPlaneVersions = []string{"v1.35.2", "v1.36.7"}
			c.Machines[2].Kubelet = "v1.35.2"
			return c
		}, []string{"w-1"}, server.UpgradeRuleControlPlanesFirst},
		{"a view not current", "v1.36.7", func() Cluster { c := kube("v1.35.2"); c.ViewCurrent = false; return c }, nil, server.UpgradeRuleVersionsUnknown},
		{"no control plane, no components", "v1.37.3", func() Cluster {
			c := kube("v1.36.7")
			c.Machines = []Machine{{ID: "w-1", Talos: "v1.14.5", Kubelet: "v1.36.7"}}
			c.ComponentsKnown, c.ControlPlaneVersions = false, nil
			return c
		}, nil, server.UpgradeRuleVersionsUnknown},
		{"no control plane, components known", "v1.37.3", func() Cluster {
			c := kube("v1.36.7")
			c.Machines = []Machine{{ID: "w-1", Talos: "v1.14.5", Kubelet: "v1.36.7"}}
			return c
		}, []string{"w-1"}, server.UpgradeRuleVersionsUnknown},
		{"no machine", "v1.36.7", func() Cluster { c := kube("v1.35.2"); c.Machines = nil; return c }, nil, server.UpgradeRuleVersionsUnknown},
		{"a kubelet not known", "v1.36.7", func() Cluster { c := kube("v1.35.2"); c.Machines[2].Kubelet = ""; return c }, nil, server.UpgradeRuleVersionsUnknown},
		{"the pods not known", "v1.36.7", func() Cluster { c := kube("v1.35.2"); c.ComponentsKnown = false; return c }, nil, server.UpgradeRuleVersionsUnknown},
		{"a Talos not known", "v1.36.7", func() Cluster { c := kube("v1.35.2"); c.Machines[2].Talos = ""; return c }, nil, server.UpgradeRuleVersionsUnknown},
		{"a Talos read before its upgrade ended", "v1.37.3", func() Cluster { c := kube("v1.36.7"); c.TalosUpgradeEnded = c.ObservedAt.Add(time.Second); return c }, nil, server.UpgradeRuleVersionsUnknown},
		{"a Talos reported just after its upgrade", "v1.37.3", func() Cluster {
			c := kube("v1.36.7")
			c.TalosUpgradeEnded = c.ObservedAt.Add(-59 * time.Second)
			return c
		}, nil, server.UpgradeRuleVersionsUnknown},
		{"a Talos read since its upgrade", "v1.37.3", func() Cluster { c := kube("v1.36.7"); c.TalosUpgradeEnded = c.ObservedAt.Add(-time.Minute); return c }, nil, server.UpgradeRuleTalosNotSupported},
		{"past the tables, read before its upgrade ended", "v1.36.7", func() Cluster {
			c := kube("v1.35.2")
			c.Machines[0].Talos = "v1.99.0"
			c.TalosUpgradeEnded = c.ObservedAt
			return c
		}, nil, server.UpgradeRuleVersionsUnknown},
		{"a supported Talos, read before its upgrade ended", "v1.36.7", func() Cluster { c := kube("v1.35.2"); c.TalosUpgradeEnded = c.ObservedAt; return c }, nil, ""},
		{"not a version", "1.36", func() Cluster { return kube("v1.35.2") }, nil, server.UpgradeRuleVersionsUnknown},
	} {
		if got := KubernetesRule(c.target, c.c(), c.chosen); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
	for _, rule := range []server.UpgradeCreateRule{server.UpgradeRuleVersionsUnknown, server.UpgradeRuleWouldDowngrade, server.UpgradeRuleSkipsMinor,
		server.UpgradeRuleTalosNotSupported, server.UpgradeRuleControlPlanesFirst} {
		if KubernetesRuleDetail[rule] == "" {
			t.Errorf("no words for %s", rule)
		}
	}
}

func TestControlPlaneVersionsOf(t *testing.T) {
	pod := func(name string, versions []string, ready, desired int32, state server.HealthStatus) server.Component {
		return server.Component{Name: name, Kind: server.StaticPod, Versions: versions, Ready: ready, Desired: desired, State: state}
	}
	all := func() []server.Component {
		return []server.Component{
			pod("kube-apiserver", []string{"v1.36.7"}, 3, 3, server.HealthStatusHealthy),
			pod("kube-controller-manager", []string{"v1.36.7", "v1.35.2"}, 3, 3, server.HealthStatusHealthy),
			pod("kube-scheduler", []string{"v1.36.7"}, 3, 3, server.HealthStatusHealthy),
			{Name: "coredns", Kind: server.Deployment, Versions: []string{"v1.12.4"}, Ready: 2, Desired: 2},
		}
	}
	v, ok := ControlPlaneVersionsOf(server.ClusterComponents{Components: all()})
	if !ok || !slices.Equal(v, []string{"v1.35.2", "v1.36.7"}) {
		t.Errorf("all three: %v %v", v, ok)
	}
	for name, change := range map[string]func([]server.Component) []server.Component{
		"a pod missing":       func(cs []server.Component) []server.Component { return cs[1:] },
		"a pod not ready":     func(cs []server.Component) []server.Component { cs[0].Ready = 2; return cs },
		"no pod desired":      func(cs []server.Component) []server.Component { cs[0].Ready, cs[0].Desired = 0, 0; return cs },
		"a pod's state":       func(cs []server.Component) []server.Component { cs[2].State = server.HealthStatusUnknown; return cs },
		"a pod with no image": func(cs []server.Component) []server.Component { cs[2].Versions = nil; return cs },
		"not a static pod":    func(cs []server.Component) []server.Component { cs[0].Kind = server.Deployment; return cs },
	} {
		if v, ok := ControlPlaneVersionsOf(server.ClusterComponents{Components: change(all())}); ok {
			t.Errorf("%s: known, %v", name, v)
		}
	}
}
