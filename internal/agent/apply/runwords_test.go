package apply_test

import (
	"testing"

	"github.com/minosfleet/minosd/internal/agent/apply"
	"github.com/minosfleet/minosd/internal/agent/run"
)

// The agent's loop leaves a machine under a try out of the comparison by
// the engine's words, which it names itself (it does not link the engine):
// they must stay the engine's.
func TestTheLoopNamesTheEnginesStates(t *testing.T) {
	if run.MachinePending != string(apply.Pending) || run.MachineApplying != string(apply.Applying) {
		t.Errorf("the loop's words %q, %q are not the engine's %q, %q", run.MachinePending, run.MachineApplying, apply.Pending, apply.Applying)
	}
}
