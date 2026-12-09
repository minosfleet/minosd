package upgrade

import (
	"context"
	"slices"
	"testing"
)

// nothingInFlight fails when, at a pause, any machine is in a step or any
// node is cordoned.
func nothingInFlight(t *testing.T, c *cluster, at Report) {
	t.Helper()
	for _, m := range at.Machines {
		switch m.State {
		case Pending, Installed, PreparingKubelet:
		default:
			if !m.State.final() {
				t.Errorf("at the pause %s is %s", m.Machine, m.State)
			}
		}
	}
	for a, on := range c.cordoned {
		if on {
			t.Errorf("at the pause %s is cordoned", a)
		}
	}
}

// A batch: a mate goes on to its end while another waits on its holds;
// the pause comes once, after the batch, with nothing in flight; the held
// one is tried after the resume. (A mate whose holds go during the wait
// would race the held one's waits on the shared fake clock.)
func TestABatchPausesOnlyAfterItsMachinesEnded(t *testing.T) {
	c := newCluster(1, 3)
	c.m("10.0.1.11").holds = []Hold{held}
	r := heldReq()
	r.BatchCount = 2
	reps := &reports{}
	pauses := 0
	var at Report
	rep := engine(t, c, "10.0.0.10").Run(context.Background(), r, Control{Report: reps.add, Resume: func(context.Context) error {
		pauses++
		at = reps.last()
		nothingInFlight(t, c, at)
		c.m("10.0.1.11").holds = nil
		return nil
	}})
	if rep.End != "" || pauses != 1 {
		t.Fatalf("ended %q, %v; %d pauses", rep.End, states(rep), pauses)
	}
	if s := stepOf(at, "10.0.1.12"); s.State != Done {
		t.Errorf("the mate at the pause: %+v", s)
	}
	if s := stepOf(at, "10.0.1.11"); s.State != Pending || s.Reason != ReasonDrainHeld || at.Next == nil || at.Next.Machine != "10.0.1.11" {
		t.Errorf("the held one at the pause: %+v next %+v", s, at.Next)
	}
}

// Both machines of a batch held: one pause names the first, nothing of
// either changed, and the resume tries both.
func TestABatchHeldTwicePausesOnce(t *testing.T) {
	c := newCluster(1, 3)
	c.m("10.0.1.11").holds = []Hold{held}
	c.m("10.0.1.12").holds = []Hold{held}
	r := heldReq()
	r.BatchCount = 2
	reps := &reports{}
	pauses := 0
	rep := engine(t, c, "10.0.0.10").Run(context.Background(), r, Control{Report: reps.add, Resume: func(context.Context) error {
		pauses++
		at := reps.last()
		nothingInFlight(t, c, at)
		for _, a := range []string{"10.0.1.11", "10.0.1.12"} {
			if s := stepOf(at, a); s.Reason != ReasonDrainHeld || len(c.kindsOf(a)) != 0 {
				t.Errorf("%s at the pause: %+v, writes %v", a, s, c.kindsOf(a))
			}
		}
		c.m("10.0.1.11").holds, c.m("10.0.1.12").holds = nil, nil
		return nil
	}})
	if rep.End != "" || pauses != 1 {
		t.Fatalf("ended %q, %v; %d pauses", rep.End, states(rep), pauses)
	}
}

// A mate that fails after its cordon while the other is held: the run
// ends, the held one is not tried and nothing pauses; no node stays
// cordoned.
func TestABatchWithAFailedMateEndsWithoutAPause(t *testing.T) {
	c := newCluster(1, 3)
	c.m("10.0.1.11").holds = []Hold{held}
	c.m("10.0.1.12").drainFails = true
	r := heldReq()
	r.BatchCount = 2
	pauses := 0
	rep := engine(t, c, "10.0.0.10").Run(context.Background(), r, Control{Resume: func(context.Context) error {
		pauses++
		return nil
	}})
	if rep.End == "" || pauses != 0 {
		t.Fatalf("ended %q, %v; %d pauses", rep.End, states(rep), pauses)
	}
	if s := stepOf(rep, "10.0.1.11"); s.State != Skipped || s.Reason != ReasonDrainBlocked {
		t.Errorf("the held one: %+v", s)
	}
	for a, on := range c.cordoned {
		if on {
			t.Errorf("%s stays cordoned", a)
		}
	}
}

// A cordon an earlier machine keeps (cordonKept) holds every pause: a held
// machine then ends drainBlocked, the run does not wait for ever.
func TestAKeptCordonEndsAHeldMachine(t *testing.T) {
	c := newCluster(1, 2)
	c.m("10.0.1.10").version = target
	c.cordoned["10.0.1.10"] = true
	c.m("10.0.1.11").holds = []Hold{held}
	r := heldReq()
	r.Last = []MachineStep{
		{Machine: "10.0.0.10", ControlPlane: true, State: Pending},
		{Machine: "10.0.1.10", State: Done, Reason: ReasonCordonKept, FromVersion: from},
		{Machine: "10.0.1.11", State: Pending},
	}
	pauses := 0
	rep := engine(t, c, "10.0.0.10").Run(context.Background(), r, Control{Resume: func(context.Context) error {
		pauses++
		return nil
	}})
	if pauses != 0 {
		t.Fatalf("paused %d times", pauses)
	}
	if s := stepOf(rep, "10.0.1.11"); s.State != Skipped || s.Reason != ReasonDrainBlocked {
		t.Errorf("the held one: %+v (%q, %v)", s, rep.End, states(rep))
	}
}

// A takeover of a pause on a machine installed and held after its cordon
// changes nothing on it before the resume.
func TestATakeoverOfAnInstalledHeldMachineWaitsForTheResume(t *testing.T) {
	c := newCluster(1, 2)
	c.m("10.0.0.10").version = target
	r := heldReq()
	r.Last = []MachineStep{
		{Machine: "10.0.0.10", ControlPlane: true, State: Done, FromVersion: from},
		{Machine: "10.0.1.10", State: Installed, Reason: ReasonDrainHeld, FromVersion: from, InstalledDigest: digest, Holds: []Hold{held}},
		{Machine: "10.0.1.11", State: Pending},
	}
	reps := &reports{}
	var writes []string
	var at Report
	rep := engine(t, c, "10.0.1.11").Run(context.Background(), r, Control{Report: reps.add, Resume: func(context.Context) error {
		writes, at = c.kindsOf("10.0.1.10"), reps.last()
		return nil
	}})
	if rep.End != "" || len(writes) != 0 {
		t.Fatalf("ended %q, %v; writes before the resume %v", rep.End, states(rep), writes)
	}
	if s := stepOf(at, "10.0.1.10"); s.State != Installed || len(s.Holds) != 1 || at.PausedFor != PausedForDrainHeld {
		t.Errorf("at the pause: %+v for %v", s, at.PausedFor)
	}
}

// A takeover by a run that does not pause on held drains (its session did
// not say it, or its rights went) ends the held machine drainBlocked,
// untouched: it is neither installed again nor drained.
func TestATakeoverWithoutHoldsEndsAHeldMachineUntouched(t *testing.T) {
	c := newCluster(1, 2)
	c.m("10.0.0.10").version = target
	r := req()
	r.Last = []MachineStep{
		{Machine: "10.0.0.10", ControlPlane: true, State: Done, FromVersion: from},
		{Machine: "10.0.1.10", State: Installed, Reason: ReasonDrainHeld, FromVersion: from, InstalledDigest: digest, Holds: []Hold{held}},
		{Machine: "10.0.1.11", State: Pending},
	}
	rep := engine(t, c, "10.0.1.11").Run(context.Background(), r, Control{Resume: func(context.Context) error {
		t.Error("paused")
		return nil
	}})
	if s := stepOf(rep, "10.0.1.10"); s.State != InstalledNotRebooted || s.Reason != ReasonDrainBlocked {
		t.Errorf("the held one: %+v (%q, %v)", s, rep.End, states(rep))
	}
	if w := c.kindsOf("10.0.1.10"); len(w) != 0 {
		t.Errorf("writes on the held one: %v", w)
	}
	if w := c.kindsOf("10.0.1.11"); len(w) != 0 {
		t.Errorf("writes on the next one: %v", w)
	}
}

// A Kubernetes takeover of a worker held pauses before any pull.
func TestAKubernetesTakeoverOfAHeldWorkerWaitsForTheResume(t *testing.T) {
	c := newKubeCluster(1, 1, k8sFrom)
	r := kreq(k8sTo)
	r.Drain, r.DrainTimeout, r.DrainHolds = true, req().DrainTimeout, true
	first := Run0(t, c, r)
	r.Last = first
	var writes []string
	paused := 0
	rep := kubeEngine(t, c, "10.0.0.10").Run(context.Background(), r, Control{Resume: func(context.Context) error {
		paused++
		writes = c.kindsOf("10.0.1.10")
		c.m("10.0.1.10").holds = nil
		return nil
	}})
	if rep.End != "" || paused != 1 || len(writes) != 0 {
		t.Fatalf("ended %q, %v; paused %d, writes before the resume %v", rep.End, states(rep), paused, writes)
	}
}

// Run0 runs r on c until its first pause on a held drain, and returns the
// machines as that pause reported them, the cluster's writes forgotten.
func Run0(t *testing.T, c *cluster, r Request) []MachineStep {
	t.Helper()
	c.m("10.0.1.10").holds = []Hold{held}
	reps := &reports{}
	var at Report
	ctx, cancel := context.WithCancel(context.Background())
	kubeEngine(t, c, "10.0.0.10").Run(ctx, r, Control{Report: reps.add, Resume: func(context.Context) error {
		at = reps.last()
		cancel()
		return ctx.Err()
	}})
	if at.PausedFor != PausedForDrainHeld {
		t.Fatalf("no held pause: %+v", at)
	}
	c.mu.Lock()
	c.writes = nil
	c.mu.Unlock()
	return at.Machines
}

// A run that does not pause on held drains deletes nothing, whatever
// picks it was given.
func TestPicksAreDeletedOnlyWithDrainHolds(t *testing.T) {
	c := newCluster(1, 1)
	c.m("10.0.1.10").holds, c.m("10.0.1.10").holdsHidden = []Hold{held}, true
	p := &pick{uids: []PodPick{{Namespace: held.Namespace, Name: held.Name, UID: held.UID}}}
	rep := engine(t, c, "10.0.0.10").Run(context.Background(), req(), Control{Picks: p.read})
	if got := c.writtenAll("delete"); len(got) != 0 {
		t.Errorf("deleted %v", got)
	}
	if s := stepOf(rep, "10.0.1.10"); s.Reason != ReasonDrainBlocked || !slices.Contains([]State{InstalledNotRebooted}, s.State) {
		t.Errorf("the worker: %+v", s)
	}
}
