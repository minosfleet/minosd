package upgradetargets

import (
	"strings"
	"testing"

	"github.com/minosfleet/minosd/internal/api/server"
)

// From Talos 1.15 on the agent is a container Talos runs; an agent in a
// Kubernetes Deployment is never taken there. The line is the requirement's,
// counted by hand: 1.14 and before stay, 1.15 and after move, pre-releases
// by their line, and what is not a version moves too.
func TestFormMoves(t *testing.T) {
	for v, want := range map[string]bool{
		"v1.13.12":       false,
		"v1.14.7":        false,
		"v1.14.99":       false,
		"v0.99.0":        false,
		"v1.15.0":        true,
		"v1.15.0-beta.0": true,
		"v1.15.3":        true,
		"v1.16.0":        true,
		"v1.99.0":        true,
		"v2.0.0":         true,
		"v2.3.1":         true,
		"1.15.0":         true,
		"":               true,
		"v1.15":          true,
		"latest":         true,
	} {
		if got := FormMoves(v); got != want {
			t.Errorf("%q: moves %v, want %v", v, got, want)
		}
	}
}

// The rule is of kind talos on a cluster whose agent is not known to be a
// container Talos runs, and of no other.
func TestFormMoveRule(t *testing.T) {
	for _, c := range []struct {
		what      string
		kind      server.UpgradeKind
		to        string
		container bool
		want      server.UpgradeCreateRule
	}{
		{"talos 1.15 of a Deployment", server.UpgradeKindTalos, "v1.15.0", false, server.UpgradeRuleAgentFormMove},
		{"a pre-release of 1.15 of a Deployment", server.UpgradeKindTalos, "v1.15.0-alpha.1", false, server.UpgradeRuleAgentFormMove},
		{"talos 1.16 of a Deployment", server.UpgradeKindTalos, "v1.16.2", false, server.UpgradeRuleAgentFormMove},
		{"talos 1.14 of a Deployment", server.UpgradeKindTalos, "v1.14.7", false, ""},
		{"talos 1.15 of the container form", server.UpgradeKindTalos, "v1.15.0", true, ""},
		{"kubernetes of a Deployment", server.UpgradeKindKubernetes, "v1.36.0", false, ""},
	} {
		if got := FormMoveRule(c.kind, c.to, c.container); got != c.want {
			t.Errorf("%s: %q, want %q", c.what, got, c.want)
		}
	}
	// The detail names the way the owner has on this release, and promises
	// no attach this release does not have.
	for _, w := range []string{"minosctl detach", "talosctl", "this release does not"} {
		if !strings.Contains(FormMoveDetail, w) {
			t.Errorf("the detail does not say %q: %s", w, FormMoveDetail)
		}
	}
	// Of a cluster with no agent attached it says no form, and no detach.
	for _, w := range []string{"talosctl", "this release does not", "no agent"} {
		if !strings.Contains(FormMoveNoAgentDetail, w) {
			t.Errorf("the detail without an agent does not say %q: %s", w, FormMoveNoAgentDetail)
		}
	}
	for _, w := range []string{"Deployment", "detach"} {
		if strings.Contains(FormMoveNoAgentDetail, w) {
			t.Errorf("the detail without an agent says %q: %s", w, FormMoveNoAgentDetail)
		}
	}
}

// The path check says the form first, whatever the view: a view that is not
// current or names no machine does not hide it. A cluster whose agent is a
// container Talos runs gets the tables' answer instead.
func TestTheFormIsSaidFirst(t *testing.T) {
	for name, c := range map[string]Cluster{"three machines": three(), "an old view": {Machines: three().Machines}, "no machine": {}} {
		for _, to := range []string{"v1.15.0", "v1.15.1", "v1.16.0"} {
			wantCheck(t, name+" to "+to, PathCheck(to, c), server.UpgradeCheckFail, server.UpgradeCheckReasonAgentFormMove, -1)
		}
		if r := PathCheck("v1.14.7", c).Reason; r == server.UpgradeCheckReasonAgentFormMove {
			t.Errorf("%s: v1.14.7 said to move the form", name)
		}
	}
	container := three()
	container.ContainerForm = true
	wantCheck(t, "the container form to 1.15", PathCheck("v1.15.1", container), server.UpgradeCheckFail, server.UpgradeCheckReasonTargetUnknown, -1)
	// Each 1.15 target of the list fails for the form: none can be picked.
	for _, tg := range Targets([]string{"v1.16.0", "v1.15.1", "v1.15.0", "v1.14.7"}, three()) {
		moves := tg.Version != "v1.14.7"
		if got := tg.Checks.Path.Reason == server.UpgradeCheckReasonAgentFormMove && tg.Checks.Path.Result == server.UpgradeCheckFail; got != moves {
			t.Errorf("%s: path %s %s, want the form's fail %v", tg.Version, tg.Checks.Path.Result, tg.Checks.Path.Reason, moves)
		}
	}
}

// A cluster of a Deployment is said to run the container line when one
// machine does; a version that cannot be read says nothing, and the
// container form is never said to.
func TestRunsContainerLine(t *testing.T) {
	for _, c := range []struct {
		what      string
		versions  []string
		container bool
		want      bool
	}{
		{"one machine on 1.15", []string{"v1.14.7", "v1.15.0"}, false, true},
		{"a pre-release of 1.15", []string{"v1.15.0-beta.1"}, false, true},
		{"all on 1.16", []string{"v1.16.1"}, false, true},
		{"all on 1.14", []string{"v1.14.6", "v1.14.7"}, false, false},
		{"none read", nil, false, false},
		{"not versions", []string{"", "v1.15", "unknown"}, false, false},
		{"the container form on 1.15", []string{"v1.15.0"}, true, false},
	} {
		if got := RunsContainerLine(c.versions, c.container); got != c.want {
			t.Errorf("%s: %v, want %v", c.what, got, c.want)
		}
	}
}
