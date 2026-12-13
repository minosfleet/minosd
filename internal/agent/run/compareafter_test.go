package run

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/link/linkclient"
)

// A comparison read under a try may show what Talos then takes back (seen
// in a hand test: "matches" stayed after a rollback). So a machine the
// apply run is changing is not compared, and the end of each machine,
// once the hub took it, makes a snapshot and a comparison owed at once.
func TestAMachineUnderATryIsNotComparedAndItsEndIsComparedAtOnce(t *testing.T) {
	link := &scripted{has: true, intentNow: &linkclient.Intent{Patches: "x", Version: 4, Digest: "d"}}
	f := newFixture(t, link)
	a := f.agent
	var compared [][]string
	a.cfg.Compare = func(_ context.Context, in linkclient.Intent, machines []string) []linkclient.IntentReport {
		compared = append(compared, slices.Clone(machines))
		return nil
	}
	a.session, a.epoch, a.stream = true, 1, "s"
	step := func(m, state string, ended bool) linkclient.MachineStep {
		s := linkclient.MachineStep{Machine: m, State: state}
		if ended {
			s.Ended = time.Unix(1797100000, 0)
		}
		return s
	}
	a.run = &applyRun{request: "ar-1", changed: true, machines: []linkclient.MachineStep{
		step("10.0.0.1", "confirmed", true), step("10.0.0.2", "applying", false), step("10.0.0.3", "pending", false)}}

	// Under the try: 10.0.0.2 is left out of the comparison.
	a.compareIntent(context.Background(), []string{"10.0.0.1", "10.0.0.2", "10.0.0.3"})
	if want := []string{"10.0.0.1", "10.0.0.3"}; len(compared) != 1 || !slices.Equal(compared[0], want) {
		t.Fatalf("compared %v under the try of 10.0.0.2, want %v", compared, want)
	}

	// The hub takes the report with 10.0.0.1 ended: a snapshot is owed.
	a.owed = false
	a.reportRun(context.Background(), true)
	if !a.owed {
		t.Errorf("the hub took the end of 10.0.0.1 and no snapshot is owed")
	}
	// The same end again owes nothing more.
	a.owed = false
	a.reportRun(context.Background(), true)
	if a.owed {
		t.Errorf("the end of 10.0.0.1 owed a snapshot a second time")
	}
	// Talos took the try of 10.0.0.2 back: its end owes one, and it is
	// compared again.
	a.run.progress([]linkclient.MachineStep{step("10.0.0.1", "confirmed", true), step("10.0.0.2", "rolledBack", true), step("10.0.0.3", "pending", false)})
	a.reportRun(context.Background(), true)
	if !a.owed {
		t.Errorf("the hub took the end of 10.0.0.2 (rolled back) and no snapshot is owed")
	}
	compared = nil
	a.compareIntent(context.Background(), []string{"10.0.0.1", "10.0.0.2", "10.0.0.3"})
	if want := []string{"10.0.0.1", "10.0.0.2", "10.0.0.3"}; len(compared) != 1 || !slices.Equal(compared[0], want) {
		t.Errorf("after its end compared %v, want %v", compared, want)
	}
	// A report the hub did not take owes nothing.
	a.run.progress([]linkclient.MachineStep{step("10.0.0.1", "confirmed", true), step("10.0.0.2", "rolledBack", true), step("10.0.0.3", "confirmed", true)})
	a.owed, link.reportErr = false, linkclient.ErrUnimplemented
	a.reportRun(context.Background(), true)
	if a.owed {
		t.Errorf("a report the hub did not take owed a snapshot")
	}
	// Another request starts afresh: its machines' ends owe again.
	link.reportErr = nil
	a.run = &applyRun{request: "ar-2", changed: true, machines: []linkclient.MachineStep{step("10.0.0.1", "rolledBack", true)}}
	a.owed = false
	a.reportRun(context.Background(), true)
	if !a.owed {
		t.Errorf("the end of 10.0.0.1 in another request owed no snapshot")
	}
}

// A first progress whose request has no name owes its comparison like any
// other and does not write into a map never made.
func TestTheFirstEndOwesACompareWhateverTheRequestIsNamed(t *testing.T) {
	var a Agent
	a.compareAfterEnds(linkclient.ApplyProgress{Machines: []linkclient.MachineStep{{Machine: "10.0.0.1", State: "confirmed", Ended: time.Unix(1797100000, 0)}}})
	if !a.owed {
		t.Errorf("the end owed no snapshot")
	}
}
