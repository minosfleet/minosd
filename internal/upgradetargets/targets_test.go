package upgradetargets

import (
	"strconv"
	"testing"

	"github.com/minosfleet/minosd/internal/api/server"
)

func ptr[T any](v T) *T { return &v }

// three is a cluster of three control planes and one worker on Talos 1.13,
// Kubernetes 1.35, etcd healthy, its agent ready and nothing open: every
// check passes for v1.14.7.
func three() Cluster {
	cp := Machine{ControlPlane: true, Talos: "v1.13.12", Kubelet: "v1.35.2"}
	return Cluster{
		Machines: []Machine{cp, cp, cp, {Talos: "v1.13.12", Kubelet: "v1.35.2"}},
		Etcd: []server.EtcdMember{
			{MemberId: "a", Healthy: ptr(true)}, {MemberId: "b", Healthy: ptr(true)}, {MemberId: "c", Healthy: ptr(true)},
		},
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
	wantCheck(t, "1.13 to 1.14", PathCheck("v1.14.7", c.Machines), server.UpgradeCheckPass, server.UpgradeCheckReasonSupported, -1)

	// Talos 1.14 takes a host from 1.12.0 on: two machines on 1.11 are refused.
	old := three()
	old.Machines[0].Talos, old.Machines[3].Talos = "v1.11.6", "v1.11.6"
	wantCheck(t, "1.11 to 1.14", PathCheck("v1.14.7", old.Machines), server.UpgradeCheckFail, server.UpgradeCheckReasonNotSupported, 2)

	// A machine whose version is not known makes the path unknown, not passed.
	quiet := three()
	quiet.Machines[1].Talos = ""
	wantCheck(t, "a version not known", PathCheck("v1.14.7", quiet.Machines), server.UpgradeCheckUnknown, server.UpgradeCheckReasonMachineVersionUnknown, 1)

	// A refused machine wins over an unknown one.
	both := three()
	both.Machines[0].Talos, both.Machines[1].Talos = "v1.10.0", "not a version"
	wantCheck(t, "refused and unknown", PathCheck("v1.14.7", both.Machines), server.UpgradeCheckFail, server.UpgradeCheckReasonNotSupported, 1)

	// A minor the machinery's tables do not know is unknown, never passed.
	wantCheck(t, "a minor newer than the tables", PathCheck("v1.99.0", c.Machines), server.UpgradeCheckUnknown, server.UpgradeCheckReasonTargetUnknown, -1)

	wantCheck(t, "no machine", PathCheck("v1.14.7", nil), server.UpgradeCheckUnknown, server.UpgradeCheckReasonNoMachines, -1)
}

func TestKubernetesCheck(t *testing.T) {
	c := three()
	wantCheck(t, "1.35 on Talos 1.14", KubernetesCheck("v1.14.7", c.Machines), server.UpgradeCheckPass, server.UpgradeCheckReasonSupported, -1)

	// Talos 1.14 supports Kubernetes from 1.32.0: a kubelet of 1.31 is refused.
	old := three()
	old.Machines[3].Kubelet = "v1.31.4"
	wantCheck(t, "1.31 on Talos 1.14", KubernetesCheck("v1.14.7", old.Machines), server.UpgradeCheckFail, server.UpgradeCheckReasonNotSupported, 1)

	// Talos 1.13 supports Kubernetes below 1.37.
	newer := three()
	for i := range newer.Machines {
		newer.Machines[i].Kubelet = "v1.37.1"
	}
	wantCheck(t, "1.37 on Talos 1.13", KubernetesCheck("v1.13.13", newer.Machines), server.UpgradeCheckFail, server.UpgradeCheckReasonNotSupported, 4)

	quiet := three()
	quiet.Machines[2].Kubelet = ""
	wantCheck(t, "a kubelet not known", KubernetesCheck("v1.14.7", quiet.Machines), server.UpgradeCheckUnknown, server.UpgradeCheckReasonKubernetesUnknown, 1)

	wantCheck(t, "a minor newer than the tables", KubernetesCheck("v1.99.0", c.Machines), server.UpgradeCheckUnknown, server.UpgradeCheckReasonTargetUnknown, -1)
	wantCheck(t, "no machine", KubernetesCheck("v1.14.7", nil), server.UpgradeCheckUnknown, server.UpgradeCheckReasonNoMachines, -1)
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
	// The minor the tables do not know is listed, its path unknown.
	if got[0].Checks.Path.Result != server.UpgradeCheckUnknown {
		t.Errorf("v1.99.0: path %s, want unknown", got[0].Checks.Path.Result)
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
}

func TestAnswerSaysWhatIsNotChecked(t *testing.T) {
	a := Answer("cl-1", List{Versions: []string{"v1.14.7"}, Source: server.TalosVersionSourceFile}, three())
	if len(a.NotChecked) != 2 || a.NotChecked[0] != server.UpgradeNotCheckedInstaller || a.NotChecked[1] != server.UpgradeNotCheckedDisruptionBudgets {
		t.Errorf("notChecked %v", a.NotChecked)
	}
	if a.ClusterId != "cl-1" || len(a.Versions) != 1 || a.Source != server.TalosVersionSourceFile {
		t.Errorf("answer %+v", a)
	}
}
