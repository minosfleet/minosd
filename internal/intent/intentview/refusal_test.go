package intentview

import (
	"testing"

	"github.com/minosfleet/minosd/internal/agent/livelist"
	"github.com/minosfleet/minosd/internal/api/server"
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
