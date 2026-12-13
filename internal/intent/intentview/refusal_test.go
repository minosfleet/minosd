package intentview

import (
	"testing"

	"github.com/minosfleet/minosd/internal/agent/livelist"
	"github.com/minosfleet/minosd/internal/api/server"
	core "github.com/minosfleet/minosd/internal/intent"
)

// The rules a refusal names are the contract's ApplyRefusal values: a rule
// renamed on one side turns this red.
func TestEveryRefusalRuleIsAContractValue(t *testing.T) {
	for _, r := range []livelist.Refusal{livelist.RefusedKeys, livelist.RefusedByTalos, livelist.RefusedReboot, livelist.RefusedArgument} {
		if !server.ApplyRefusal(r).Valid() {
			t.Errorf("the rule %q is not a value of the contract's ApplyRefusal", r)
		}
	}
}

// The hub names the rule with each path an apply would leave out: a file on
// a 1.13 machine waits for a reboot, the machine type is the cluster's shape.
func TestApplyWarningsNameTheRule(t *testing.T) {
	leaves, err := core.Leaves("machine:\n  type: worker\n  env:\n    A: b\n")
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]server.ApplyRefusal{}
	for _, p := range ApplyWarnings(leaves, "1.13").Paths {
		if p.NotApplied {
			if p.NotAppliedFor == nil || p.Path == nil {
				t.Fatalf("a refused path without its rule or path: %+v", p)
			}
			got[*p.Path] = *p.NotAppliedFor
		}
	}
	want := map[string]server.ApplyRefusal{"machine.type": server.ApplyRefusal(livelist.RefusedKeys), "machine.env.A": server.ApplyRefusal(livelist.RefusedReboot)}
	if len(got) != len(want) {
		t.Fatalf("refused %v, want %v", got, want)
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s: %q, want %q (all %v)", k, got[k], v, got)
		}
	}
}
