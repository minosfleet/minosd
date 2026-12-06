package upgrade

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/link/linkclient"
)

// replacedUID is the UID of a Node that replaced the one the run cordoned.
const replacedUID = "0000cccc-0000-4000-8000-000000000001"

// The run uncordons only the Node it cordoned, by its UID: when the Node
// at the machine's address was replaced during the run (another UID, and
// someone cordoned it), the machine ends done with the word nodeReplaced,
// the new Node keeps its cordon, and no uncordon is written. The step said
// the UID of the Node the run cordoned.
func TestAReplacedNodeKeepsItsCordon(t *testing.T) {
	c := newCluster(1, 1)
	const w = "10.0.1.10"
	var said string
	rep := engine(t, c, "10.0.0.10").Run(context.Background(), req(), Control{Report: func(rep Report) {
		c.mu.Lock()
		defer c.mu.Unlock()
		for _, m := range rep.Machines {
			if m.Machine == w && m.State == Draining && m.Reason == ReasonCordonedByRun && said == "" {
				said = m.NodeUID
				// The Node is replaced at the same address, and cordoned.
				c.m(w).nodeUID = replacedUID
				c.cordoned[w] = true
			}
		}
	}})
	if said == "" || said == replacedUID {
		t.Fatalf("the step did not say the UID of the Node the run cordoned: %q", said)
	}
	if rep.End != "" || states(rep)[w] != "done/nodeReplaced" {
		t.Errorf("ended %q: %v", rep.End, states(rep))
	}
	if !c.cordoned[w] || slices.Contains(c.written("uncordon"), w) {
		t.Errorf("the replaced Node was uncordoned: cordoned %v, uncordons %v", c.cordoned[w], c.written("uncordon"))
	}
}

// A takeover whose last report says cordonedByRun without the Node's UID
// (an agent of an earlier release) keeps the cordon: the machine ends done
// with cordonKept. One whose UID is not the Node's now (the Node was
// replaced between the sessions) keeps it too, with nodeReplaced; the same
// UID is uncordoned.
func TestATakenOverCordonIsGivenBackOnlyToItsNode(t *testing.T) {
	for _, tc := range []struct {
		name  string
		last  State
		uid   func(c *cluster) string
		word  string
		stays bool
	}{
		{"rebooting, no UID", Rebooting, func(*cluster) string { return "" }, "done/cordonKept", true},
		{"draining, no UID", Draining, func(*cluster) string { return "" }, "done/cordonKept", true},
		{"rebooting, another Node's UID", Rebooting, func(*cluster) string { return replacedUID }, "done/nodeReplaced", true},
		{"draining, another Node's UID", Draining, func(*cluster) string { return replacedUID }, "done/nodeReplaced", true},
		{"rebooting, its UID", Rebooting, func(c *cluster) string { return c.m("10.0.1.10").uid() }, "done/", false},
		{"draining, its UID", Draining, func(c *cluster) string { return c.m("10.0.1.10").uid() }, "done/", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newCluster(1, 1)
			const w = "10.0.1.10"
			c.m("10.0.0.10").version = target
			if tc.last == Rebooting {
				c.m(w).version = target
				c.m(w).bootAt = c.clock
			}
			c.cordoned[w] = true
			r := req()
			r.Last = []MachineStep{
				{Machine: "10.0.0.10", ControlPlane: true, State: Done, FromVersion: from},
				{Machine: w, State: tc.last, Reason: ReasonCordonedByRun, FromVersion: from, InstalledDigest: digest, Started: c.clock.Add(-time.Hour), NodeUID: tc.uid(c)},
			}
			rep := engine(t, c, "10.0.0.10").Run(context.Background(), r, Control{})
			if rep.End != "" || states(rep)[w] != tc.word {
				t.Errorf("ended %q: %v, want %s", rep.End, states(rep), tc.word)
			}
			if c.cordoned[w] != tc.stays || slices.Contains(c.written("uncordon"), w) == tc.stays {
				t.Errorf("cordoned %v, uncordons %v; want it to stay %v", c.cordoned[w], c.written("uncordon"), tc.stays)
			}
		})
	}
}

// A run refused before any machine changed says the word that refused it
// in the link's report, also when it was decided on no machine; an end
// that is not a refusal says none.
func TestTheRefusalWordIsReported(t *testing.T) {
	c := newCluster(1, 1)
	r := req()
	r.Machines = []string{"10.9.9.9"}
	rep := engine(t, c, "10.0.0.10").Run(context.Background(), r, Control{})
	p := ProgressOf("up-000000000000000000000001", rep)
	if p.Reason != "refused" || p.Refused != string(ReasonChosenGone) {
		t.Errorf("a refusal on no machine: reason %q, refused %q", p.Reason, p.Refused)
	}
	for _, tc := range []struct {
		rep  Report
		want string
	}{
		{Report{Phase: PhaseEnded, End: EndRefused, Refused: ReasonBusy}, "busy"},
		{Report{Phase: PhaseEnded, End: EndPathRefused, Refused: ReasonTalosTooOld}, "talosTooOld"},
		{Report{Phase: PhaseEnded, End: EndSignatureRefused, Refused: ReasonSigInvalid}, "signatureInvalid"},
		// A refusal after a takeover that changed a machine ends
		// machineFailed: no refusal word.
		{Report{Phase: PhaseEnded, End: EndMachineFailed, Refused: ReasonBadRequest}, ""},
		// A word of another end is not said.
		{Report{Phase: PhaseEnded, End: EndPathRefused, Refused: ReasonBusy}, ""},
		{Report{Phase: PhaseRunning, Refused: ReasonBusy}, ""},
	} {
		if got := ProgressOf("up-000000000000000000000001", tc.rep); got.Refused != tc.want {
			t.Errorf("%+v: refused %q, want %q", tc.rep, got.Refused, tc.want)
		}
	}
	// The link's step carries the Node UID both ways.
	at := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
	o := linkclient.UpgradeOffer{Request: "up-000000000000000000000001", ToVersion: target, Takeover: true, DrainTimeout: time.Minute,
		Last: []linkclient.UpgradeMachineStep{{Machine: "10.0.1.10", State: "draining", Reason: "cordonedByRun", Started: at, NodeUID: replacedUID}}}
	if got := RequestOf(o).Last[0].NodeUID; got != replacedUID {
		t.Errorf("the offer's Node UID: %q", got)
	}
	if got := ProgressOf("up-000000000000000000000001", Report{Phase: PhaseRunning, Machines: []MachineStep{{Machine: "10.0.1.10", NodeUID: replacedUID}}}); got.Machines[0].NodeUID != replacedUID {
		t.Errorf("the report's Node UID: %+v", got.Machines[0])
	}
}
