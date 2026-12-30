package upgradetargets

import (
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/api/server"
)

func ptr[T any](v T) *T { return &v }

// three is a cluster of three control planes and one worker on Talos 1.13,
// Kubernetes 1.35, etcd healthy, its agent ready and nothing open: every
// check passes for v1.14.7.
func three() Cluster {
	cp := Machine{ControlPlane: true, Talos: "v1.13.12", Kubelet: "v1.35.2"}
	return Cluster{
		ViewCurrent: true,
		Machines:    []Machine{cp, cp, cp, {Talos: "v1.13.12", Kubelet: "v1.35.2"}},
		Etcd: []server.EtcdMember{
			{MemberId: "a", Healthy: ptr(true)}, {MemberId: "b", Healthy: ptr(true)}, {MemberId: "c", Healthy: ptr(true)},
		},
		ControlPlaneVersions: []string{"v1.35.2"}, ComponentsKnown: true,
		ApplyOnRequest: true, Manage: true, RunsUpgrades: true,
	}
}

func wantCheck(t *testing.T, what string, got server.UpgradeCheck, result server.UpgradeCheckResult, reason server.UpgradeCheckReason, machines int) {
	t.Helper()
	if got.Result != result || got.Reason != reason {
		t.Errorf("%s: %s %s, want %s %s", what, got.Result, got.Reason, result, reason)
	}
	switch {
	case machines < 0 && got.Machines != nil:
		t.Errorf("%s: a count of %d where none is said", what, *got.Machines)
	case machines >= 0 && (got.Machines == nil || int(*got.Machines) != machines):
		t.Errorf("%s: the count is %v, want %d", what, got.Machines, machines)
	}
}

func TestPathCheck(t *testing.T) {
	c := three()
	wantCheck(t, "1.13 to 1.14", PathCheck("v1.14.7", c), server.UpgradeCheckPass, server.UpgradeCheckReasonSupported, -1)

	// Talos 1.14 takes a host from 1.12.0 on, so two machines on 1.11 are
	// refused. The agent upgrades none before 1.13: no other target helps.
	old := three()
	old.Machines[0].Talos, old.Machines[3].Talos = "v1.11.6", "v1.11.6"
	wantCheck(t, "1.11 to 1.14", PathCheck("v1.14.7", old), server.UpgradeCheckFail, server.UpgradeCheckReasonTalosTooOld, 2)

	// A machine whose version is not known makes the path unknown, not passed.
	quiet := three()
	quiet.Machines[1].Talos = ""
	wantCheck(t, "a version not known", PathCheck("v1.14.7", quiet), server.UpgradeCheckUnknown, server.UpgradeCheckReasonMachineVersionUnknown, 1)

	// A refused machine wins over an unknown one.
	both := three()
	both.Machines[0].Talos, both.Machines[1].Talos = "v1.10.0", "not a version"
	wantCheck(t, "refused and unknown", PathCheck("v1.14.7", both), server.UpgradeCheckFail, server.UpgradeCheckReasonTalosTooOld, 1)

	// A minor the machinery's tables do not know fails: the agent's tables
	// are the same, and it refuses every machine. So it is, whatever is
	// known of the cluster. Its agent is a container Talos runs: of the
	// form of a Deployment, the form says it first (TestTheFormIsSaidFirst).
	container := three()
	container.ContainerForm = true
	wantCheck(t, "a minor newer than the tables", PathCheck("v1.99.0", container), server.UpgradeCheckFail, server.UpgradeCheckReasonTargetUnknown, -1)
	wantCheck(t, "the same, of an old view", PathCheck("v1.99.0", Cluster{Machines: c.Machines, ContainerForm: true}), server.UpgradeCheckFail, server.UpgradeCheckReasonTargetUnknown, -1)

	// A target older than a machine's version would take it back.
	newer := three()
	newer.Machines[0].Talos, newer.Machines[1].Talos = "v1.14.8", "v1.14.8"
	wantCheck(t, "1.14.8 to 1.14.7", PathCheck("v1.14.7", newer), server.UpgradeCheckFail, server.UpgradeCheckReasonWouldDowngrade, 2)
	same := three()
	same.Machines[0].Talos = "v1.14.7"
	wantCheck(t, "a machine at the target", PathCheck("v1.14.7", same), server.UpgradeCheckPass, server.UpgradeCheckReasonSupported, -1)

	// Talos's own tables take the step from 1.12, and the agent does not
	// make it: it upgrades from Talos 1.13 on.
	early := three()
	early.Machines[1].Talos = "v1.12.9"
	wantCheck(t, "1.12 to 1.14", PathCheck("v1.14.7", early), server.UpgradeCheckFail, server.UpgradeCheckReasonTalosTooOld, 1)

	wantCheck(t, "no machine", PathCheck("v1.14.7", Cluster{ViewCurrent: true}), server.UpgradeCheckUnknown, server.UpgradeCheckReasonNoMachines, -1)
}

func TestKubernetesCheck(t *testing.T) {
	c := three()
	wantCheck(t, "1.35 on Talos 1.14", KubernetesCheck("v1.14.7", c), server.UpgradeCheckPass, server.UpgradeCheckReasonSupported, -1)

	// Talos 1.14 supports Kubernetes from 1.32.0: a kubelet of 1.31 is refused.
	old := three()
	old.Machines[3].Kubelet = "v1.31.4"
	wantCheck(t, "1.31 on Talos 1.14", KubernetesCheck("v1.14.7", old), server.UpgradeCheckFail, server.UpgradeCheckReasonNotSupported, 1)

	// Talos 1.13 supports Kubernetes below 1.37.
	newer := three()
	for i := range newer.Machines {
		newer.Machines[i].Kubelet = "v1.37.1"
	}
	wantCheck(t, "1.37 on Talos 1.13", KubernetesCheck("v1.13.13", newer), server.UpgradeCheckFail, server.UpgradeCheckReasonNotSupported, 4)

	// An API server the target does not support, under kubelets it does:
	// the view does not say which control plane runs it, so all three count.
	mixed := three()
	mixed.ComponentsKnown, mixed.ControlPlaneVersions = true, []string{"v1.31.4", "v1.35.2"}
	wantCheck(t, "an API server of 1.31 on Talos 1.14", KubernetesCheck("v1.14.7", mixed), server.UpgradeCheckFail, server.UpgradeCheckReasonNotSupported, 3)
	mixed.ControlPlaneVersions = []string{"v1.35.2"}
	wantCheck(t, "every component supported", KubernetesCheck("v1.14.7", mixed), server.UpgradeCheckPass, server.UpgradeCheckReasonSupported, -1)

	// The components not known, as while one of them is not ready: no pass
	// for the three control planes, whose API server may be one the target
	// does not support. A kubelet it does not support is still told.
	hidden := three()
	hidden.ComponentsKnown, hidden.ControlPlaneVersions = false, nil
	wantCheck(t, "the components not known", KubernetesCheck("v1.14.7", hidden), server.UpgradeCheckUnknown, server.UpgradeCheckReasonKubernetesUnknown, 3)
	hidden.Machines[3].Kubelet = "v1.31.4"
	wantCheck(t, "the same beside a kubelet of 1.31", KubernetesCheck("v1.14.7", hidden), server.UpgradeCheckFail, server.UpgradeCheckReasonNotSupported, 1)
	// Only workers in the view: whose API server it is cannot be told.
	headless := three()
	headless.Machines = headless.Machines[3:]
	wantCheck(t, "no control plane named", KubernetesCheck("v1.14.7", headless), server.UpgradeCheckUnknown, server.UpgradeCheckReasonKubernetesUnknown, 1)
	headless.ControlPlaneVersions = []string{"v1.31.4"}
	wantCheck(t, "the same, a component of 1.31", KubernetesCheck("v1.14.7", headless), server.UpgradeCheckFail, server.UpgradeCheckReasonNotSupported, 1)
	strange := three()
	strange.ControlPlaneVersions = []string{"v1.35.2", "latest"}
	wantCheck(t, "a component's version that is none", KubernetesCheck("v1.14.7", strange), server.UpgradeCheckUnknown, server.UpgradeCheckReasonKubernetesUnknown, 3)

	quiet := three()
	quiet.Machines[2].Kubelet = ""
	wantCheck(t, "a kubelet not known", KubernetesCheck("v1.14.7", quiet), server.UpgradeCheckUnknown, server.UpgradeCheckReasonKubernetesUnknown, 1)

	wantCheck(t, "a minor newer than the tables", KubernetesCheck("v1.99.0", c), server.UpgradeCheckUnknown, server.UpgradeCheckReasonTargetUnknown, -1)
	wantCheck(t, "no machine", KubernetesCheck("v1.14.7", Cluster{ViewCurrent: true}), server.UpgradeCheckUnknown, server.UpgradeCheckReasonNoMachines, -1)
}

func TestEtcdCheck(t *testing.T) {
	wantCheck(t, "three healthy", EtcdCheck(three()), server.UpgradeCheckPass, server.UpgradeCheckReasonHealthy, -1)

	sick := three()
	sick.Etcd[1].Healthy = ptr(false)
	wantCheck(t, "one unhealthy", EtcdCheck(sick), server.UpgradeCheckFail, server.UpgradeCheckReasonMemberUnhealthy, 1)

	learner := three()
	learner.Etcd[2].Learner = true
	wantCheck(t, "a learner", EtcdCheck(learner), server.UpgradeCheckFail, server.UpgradeCheckReasonLearner, 1)

	short := three()
	short.Etcd = short.Etcd[:2]
	wantCheck(t, "two members, three control planes", EtcdCheck(short), server.UpgradeCheckFail, server.UpgradeCheckReasonMembersNotControlPlanes, -1)

	unknown := three()
	unknown.Etcd[0].Healthy = nil
	wantCheck(t, "a member not read", EtcdCheck(unknown), server.UpgradeCheckUnknown, server.UpgradeCheckReasonMemberUnknown, 1)

	two := three()
	two.Machines, two.Etcd = two.Machines[1:], two.Etcd[1:]
	wantCheck(t, "two control planes", EtcdCheck(two), server.UpgradeCheckWarn, server.UpgradeCheckReasonTwoControlPlanes, -1)

	one := three()
	one.Machines, one.Etcd = one.Machines[2:], one.Etcd[2:]
	wantCheck(t, "one control plane", EtcdCheck(one), server.UpgradeCheckWarn, server.UpgradeCheckReasonOneControlPlane, -1)

	none := three()
	none.Etcd = nil
	wantCheck(t, "no member reported", EtcdCheck(none), server.UpgradeCheckUnknown, server.UpgradeCheckReasonNotReported, -1)
}

// A request that does not allow two control planes is refused when the view
// is current and both the machines and the etcd members are two.
func TestTwoControlPlanesRule(t *testing.T) {
	two := three()
	two.Machines, two.Etcd = two.Machines[1:], two.Etcd[1:]
	stale, unsure, none := two, two, two
	stale.ViewCurrent = false
	unsure.Etcd = three().Etcd
	none.Etcd = nil
	for _, c := range []struct {
		name string
		c    Cluster
		want server.UpgradeCreateRule
	}{
		{"two", two, server.UpgradeRuleTwoControlPlanes},
		{"three", three(), ""},
		{"an old view", stale, ""},
		{"three members: a role not told", unsure, ""},
		{"no member reported", none, ""},
	} {
		if got := TwoControlPlanesRule(c.c); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}

// A view of an earlier time is not judged: path, Kubernetes and etcd are
// unknown while the agent does not report.
func TestAViewNotCurrentIsNotJudged(t *testing.T) {
	c := three()
	c.ViewCurrent = false
	wantCheck(t, "path", PathCheck("v1.14.7", c), server.UpgradeCheckUnknown, server.UpgradeCheckReasonViewNotCurrent, -1)
	wantCheck(t, "kubernetes", KubernetesCheck("v1.14.7", c), server.UpgradeCheckUnknown, server.UpgradeCheckReasonViewNotCurrent, -1)
	wantCheck(t, "etcd", EtcdCheck(c), server.UpgradeCheckUnknown, server.UpgradeCheckReasonViewNotCurrent, -1)
	// The hub's own records are current whatever the view.
	wantCheck(t, "agent", AgentCheck(c), server.UpgradeCheckPass, server.UpgradeCheckReasonRunsUpgrades, -1)
}

func TestAgentCheck(t *testing.T) {
	wantCheck(t, "ready", AgentCheck(three()), server.UpgradeCheckPass, server.UpgradeCheckReasonRunsUpgrades, -1)
	c := three()
	c.RunsUpgrades = false
	wantCheck(t, "an agent that does not run upgrades", AgentCheck(c), server.UpgradeCheckFail, server.UpgradeCheckReasonAgentCannotUpgrade, -1)
	c.Manage = false
	wantCheck(t, "an observing agent", AgentCheck(c), server.UpgradeCheckFail, server.UpgradeCheckReasonAgentObserves, -1)
	c.ApplyOnRequest = false
	wantCheck(t, "apply report", AgentCheck(c), server.UpgradeCheckFail, server.UpgradeCheckReasonApplyOff, -1)
}

func TestOpenCheck(t *testing.T) {
	wantCheck(t, "nothing open", OpenCheck(three()), server.UpgradeCheckPass, server.UpgradeCheckReasonNothingOpen, -1)
	c := three()
	c.AgentUpdateOpen = true
	wantCheck(t, "an agent update", OpenCheck(c), server.UpgradeCheckFail, server.UpgradeCheckReasonAgentUpdateOpen, -1)
	c.ApplyOpen = true
	wantCheck(t, "an apply request", OpenCheck(c), server.UpgradeCheckFail, server.UpgradeCheckReasonApplyOpen, -1)
	c.UpgradeOpen = true
	wantCheck(t, "an upgrade request", OpenCheck(c), server.UpgradeCheckFail, server.UpgradeCheckReasonUpgradeOpen, -1)
}

func TestTargets(t *testing.T) {
	list := []string{"v1.99.0", "v1.15.1", "v1.14.7", "v1.14.6", "v1.13.13", "v1.13.12", "v1.13.11", "v1.12.12"}
	got := Targets(list, three())
	want := []struct {
		version  string
		relation server.UpgradeRelation
		newest   bool
	}{
		{"v1.99.0", server.UpgradeRelationOther, true},
		{"v1.15.1", server.UpgradeRelationOther, true},
		{"v1.14.7", server.UpgradeRelationNextMinor, true},
		{"v1.14.6", server.UpgradeRelationNextMinor, false},
		{"v1.13.13", server.UpgradeRelationPatch, true},
	}
	if len(got) != len(want) {
		t.Fatalf("%d targets, want %d (versions not newer than v1.13.12 left out): %+v", len(got), len(want), got)
	}
	for i, w := range want {
		g := got[i]
		if g.Version != w.version || g.Relation != w.relation || g.NewestPatch != w.newest {
			t.Errorf("target %d: %s %s newest %v, want %s %s newest %v", i, g.Version, g.Relation, g.NewestPatch, w.version, w.relation, w.newest)
		}
	}
	// The minor the tables do not know is listed, and cannot be asked for;
	// no version on the way helps, so none is named.
	if got[0].Checks.Path.Result != server.UpgradeCheckFail || got[0].Via != nil {
		t.Errorf("v1.99.0: path %s via %v, want fail and none", got[0].Checks.Path.Result, got[0].Via)
	}
	// The cluster's agent runs in a Deployment: 1.15 and later fail for
	// its form, before the tables are asked.
	for _, i := range []int{0, 1} {
		if p := got[i].Checks.Path; p.Result != server.UpgradeCheckFail || p.Reason != server.UpgradeCheckReasonAgentFormMove {
			t.Errorf("%s: path %s %s, want fail agentFormMove", got[i].Version, p.Result, p.Reason)
		}
	}
	// 1.15 is not a supported line: the machinery's tables know it, and
	// it cannot be asked for all the same, also of an agent of the form
	// Talos runs.
	container := three()
	container.ContainerForm = true
	ofContainer := Targets(list, container)
	if p, k := ofContainer[1].Checks.Path, ofContainer[1].Checks.Kubernetes; p.Result != server.UpgradeCheckFail || p.Reason != server.UpgradeCheckReasonTargetUnknown ||
		k.Reason != server.UpgradeCheckReasonTargetUnknown {
		t.Errorf("v1.15.1: path %s %s, Kubernetes %s %s, want fail targetUnknown and targetUnknown", p.Result, p.Reason, k.Result, k.Reason)
	}
	if got[2].Checks.Path.Result != server.UpgradeCheckPass || got[4].Checks.Path.Result != server.UpgradeCheckPass {
		t.Errorf("v1.14.7 and v1.13.13: paths %s and %s, want pass", got[2].Checks.Path.Result, got[4].Checks.Path.Result)
	}

	// The oldest version decides: one machine on 1.12 lists 1.12.12 as a
	// patch and 1.13 as the next minor.
	mixed := three()
	mixed.Machines[3].Talos = "v1.12.10"
	got = Targets(list, mixed)
	if len(got) != 8 || got[7].Version != "v1.12.12" || got[7].Relation != server.UpgradeRelationPatch || got[4].Relation != server.UpgradeRelationNextMinor {
		t.Errorf("with a machine on v1.12.10: %+v", got)
	}

	// No machine's version known: every version, related to nothing.
	got = Targets(list, Cluster{})
	if len(got) != len(list) || got[2].Relation != server.UpgradeRelationOther {
		t.Errorf("with no machine: %+v", got)
	}

	// At most MaxTargets.
	many := make([]string, 0, 300)
	for p := 300; p > 0; p-- {
		many = append(many, "v1.14."+strconv.Itoa(p))
	}
	if got := Targets(many, Cluster{}); len(got) != MaxTargets || got[0].Version != "v1.14.300" {
		t.Errorf("%d targets of 300, want %d from the newest", len(got), MaxTargets)
	}
	if a := Answer("cl-1", List{Versions: many}, Cluster{}); !a.Truncated || len(a.Versions) != MaxTargets {
		t.Errorf("300 versions: truncated %v, %d listed", a.Truncated, len(a.Versions))
	}
	if a := Answer("cl-1", List{Versions: many[:MaxTargets]}, Cluster{}); a.Truncated {
		t.Errorf("%d versions said truncated", MaxTargets)
	}
}

func TestAnswerSaysWhatIsNotChecked(t *testing.T) {
	a := Answer("cl-1", List{Versions: []string{"v1.14.7"}, Source: server.TalosVersionSourceFile}, three())
	if len(a.NotChecked) != 2 || a.NotChecked[0] != server.UpgradeNotCheckedInstaller || a.NotChecked[1] != server.UpgradeNotCheckedDisruptionBudgets {
		t.Errorf("notChecked %v", a.NotChecked)
	}
	if a.ClusterId != "cl-1" || len(a.Versions) != 1 || a.Source != server.TalosVersionSourceFile || a.ObservedAt != nil {
		t.Errorf("answer %+v", a)
	}
	c := three()
	c.ObservedAt = time.Date(2026, 12, 4, 9, 0, 0, 0, time.FixedZone("x", 3600))
	if a := Answer("cl-1", List{Versions: []string{"v1.14.7"}}, c); a.ObservedAt == nil || !a.ObservedAt.Equal(c.ObservedAt) || a.ObservedAt.Location() != time.UTC {
		t.Errorf("observedAt %v, want %v in UTC", a.ObservedAt, c.ObservedAt)
	}
}

// The budgets check: unknown until the agent reports the holds (or when its
// reading failed), unknown on a view that is not current, pass with none,
// warn naming the machines with some; the hub then no longer lists the
// budgets as not checked.
func TestVolumesCheck(t *testing.T) {
	pinned := []server.MachinePinnedPods{{Machine: "10.5.0.3", Pods: []server.PinnedPod{{Namespace: "a", Pod: "b", PodUid: "u", Claim: "c"}}}}
	for _, tc := range []struct {
		name   string
		c      Cluster
		result server.UpgradeCheckResult
		reason server.UpgradeCheckReason
	}{
		{"not reported", Cluster{ViewCurrent: true, Pinned: pinned}, server.UpgradeCheckUnknown, server.UpgradeCheckReasonPinnedUnread},
		{"unread", Cluster{ViewCurrent: true, PinnedReported: true, PinnedUnread: true}, server.UpgradeCheckUnknown, server.UpgradeCheckReasonPinnedUnread},
		{"old view", Cluster{PinnedReported: true, Pinned: pinned}, server.UpgradeCheckUnknown, server.UpgradeCheckReasonViewNotCurrent},
		{"none", Cluster{ViewCurrent: true, PinnedReported: true}, server.UpgradeCheckPass, server.UpgradeCheckReasonNoPinnedPods},
		{"pinned", Cluster{ViewCurrent: true, PinnedReported: true, Pinned: pinned}, server.UpgradeCheckWarn, server.UpgradeCheckReasonPodsPinned},
		{"partly read", Cluster{ViewCurrent: true, PinnedReported: true, PinnedUnread: true, Pinned: pinned}, server.UpgradeCheckWarn, server.UpgradeCheckReasonPodsPinnedNotAll},
		{"denied", Cluster{ViewCurrent: true, PinnedReported: true, PinnedUnread: true, PinnedDenied: true}, server.UpgradeCheckUnknown, server.UpgradeCheckReasonPinnedDenied},
	} {
		for kind, a := range map[string]server.UpgradeTargets{"talos": Answer("cl-1", List{}, tc.c), "kubernetes": KubernetesAnswer("cl-1", List{}, tc.c)} {
			if a.Volumes.Result != tc.result || a.Volumes.Reason != tc.reason {
				t.Errorf("%s, %s: %+v", tc.name, kind, a.Volumes)
			}
			if tc.reason == server.UpgradeCheckReasonPodsPinned || tc.reason == server.UpgradeCheckReasonPodsPinnedNotAll {
				if a.PinnedPods == nil || len(*a.PinnedPods) != 1 || a.Volumes.Machines == nil || *a.Volumes.Machines != 1 {
					t.Errorf("%s, %s: %+v %+v", tc.name, kind, a.PinnedPods, a.Volumes)
				}
			} else if a.PinnedPods != nil {
				t.Errorf("%s, %s: pods named: %+v", tc.name, kind, a.PinnedPods)
			}
		}
	}
}

func TestBudgetsCheck(t *testing.T) {
	held := []server.MachineDrainHolds{{Machine: "10.5.0.3", Holds: []server.DrainHold{{Namespace: "a", Pod: "b", PodUid: "u", Budgets: []string{"c"}}}}}
	for _, tc := range []struct {
		name   string
		c      Cluster
		result server.UpgradeCheckResult
		reason server.UpgradeCheckReason
		read   bool
	}{
		{"not reported", Cluster{ViewCurrent: true, Holds: held}, server.UpgradeCheckUnknown, server.UpgradeCheckReasonBudgetsUnread, false},
		{"unread", Cluster{ViewCurrent: true, HoldsReported: true, HoldsUnread: true}, server.UpgradeCheckUnknown, server.UpgradeCheckReasonBudgetsUnread, false},
		{"old view", Cluster{HoldsReported: true, Holds: held}, server.UpgradeCheckUnknown, server.UpgradeCheckReasonViewNotCurrent, true},
		{"none", Cluster{ViewCurrent: true, HoldsReported: true}, server.UpgradeCheckPass, server.UpgradeCheckReasonNoBudgetHolds, true},
		{"held", Cluster{ViewCurrent: true, HoldsReported: true, Holds: held}, server.UpgradeCheckWarn, server.UpgradeCheckReasonBudgetsHold, true},
		// What a reading that was not whole found: named, and the budgets stay the agent's.
		{"partly read", Cluster{ViewCurrent: true, HoldsReported: true, HoldsUnread: true, Holds: held}, server.UpgradeCheckWarn, server.UpgradeCheckReasonBudgetsHold, false},
	} {
		a := Answer("cl-1", List{}, tc.c)
		if a.Budgets.Result != tc.result || a.Budgets.Reason != tc.reason {
			t.Errorf("%s: %+v", tc.name, a.Budgets)
		}
		if listed := slices.Contains(a.NotChecked, server.UpgradeNotCheckedDisruptionBudgets); listed == tc.read {
			t.Errorf("%s: not checked %v", tc.name, a.NotChecked)
		}
		k := KubernetesAnswer("cl-1", List{}, tc.c)
		if k.Budgets.Result != a.Budgets.Result || k.Budgets.Reason != a.Budgets.Reason || slices.Contains(k.NotChecked, server.UpgradeNotCheckedDisruptionBudgets) == tc.read {
			t.Errorf("%s, kubernetes: %+v %v", tc.name, k.Budgets, k.NotChecked)
		}
		if tc.reason == server.UpgradeCheckReasonBudgetsHold {
			if a.BudgetHolds == nil || len(*a.BudgetHolds) != 1 || a.Budgets.Machines == nil || *a.Budgets.Machines != 1 {
				t.Errorf("held: %+v %+v", a.BudgetHolds, a.Budgets)
			}
		} else if a.BudgetHolds != nil {
			t.Errorf("%s: holds named: %+v", tc.name, a.BudgetHolds)
		}
	}
}
