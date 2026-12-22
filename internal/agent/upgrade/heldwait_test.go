package upgrade

import (
	"context"
	"testing"
	"time"
)

// What the wait for a hold says (the console shows it under the machine):
// the pods and when the run stops waiting, while it waits, before the
// cordon and in the drain; nothing of the bound at the pause or after.

// heldDuring is, of every report, the steps of addr that said holds with
// a bound, and whether any step said a bound outside a wait.
func heldDuring(reps *reports, addr string) (waits []MachineStep, stray []MachineStep) {
	reps.mu.Lock()
	defer reps.mu.Unlock()
	for _, rep := range reps.all {
		s := stepOf(rep, addr)
		switch {
		case s.HeldUntil.IsZero():
		case rep.Phase == PhaseRunning && len(s.Holds) > 0 && (s.State == Draining || s.Reason == ReasonDrainHeld):
			waits = append(waits, s)
		default:
			stray = append(stray, s)
		}
	}
	return waits, stray
}

// A drain the budgets hold after the cordon says the pods on the draining
// step with the drain's bound, takes both off when it ends, and the pause
// says no bound.
func TestAHeldDrainSaysItsPodsAndItsBoundWhileItWaits(t *testing.T) {
	c := newCluster(1, 1)
	c.m("10.0.1.10").holds, c.m("10.0.1.10").holdsHidden = []Hold{held}, true
	reps, p := &reports{}, &pick{}
	var atPause Report
	rep := engine(t, c, "10.0.0.10").Run(context.Background(), heldReq(), Control{Report: reps.add, Picks: p.read,
		Resume: func(context.Context) error {
			atPause = reps.last()
			p.uids = []PodPick{{Namespace: held.Namespace, Name: held.Name, UID: held.UID}}
			return nil
		}})
	if rep.End != "" {
		t.Fatalf("ended %q, %v", rep.End, states(rep))
	}
	waits, stray := heldDuring(reps, "10.0.1.10")
	if len(waits) == 0 {
		t.Fatal("the drain's wait said no pods with a bound")
	}
	w := waits[0]
	if w.State != Draining || len(w.Holds) != 1 || w.Holds[0].UID != held.UID {
		t.Errorf("the step while the drain waits: %+v", w)
	}
	// The bound is the drain's: its start by the engine's clock and the
	// request's drain timeout (the fake drain takes no time).
	if d := w.HeldUntil.Sub(c.now()); d > heldReq().DrainTimeout || w.HeldUntil.Before(w.Started.Add(heldReq().DrainTimeout)) {
		t.Errorf("the bound %v, started %v, now %v", w.HeldUntil, w.Started, c.now())
	}
	if len(stray) != 0 {
		t.Errorf("a bound said outside a wait: %+v", stray)
	}
	if s := stepOf(atPause, "10.0.1.10"); !s.HeldUntil.IsZero() || s.Reason != ReasonDrainHeld {
		t.Errorf("at the pause: %+v", s)
	}
	if lw := ProgressOf("ur-1", Report{Phase: PhaseRunning, Machines: []MachineStep{w}}); !stepOfLink(lw, "10.0.1.10").HeldUntil.Equal(w.HeldUntil) {
		t.Errorf("the link's report does not carry the bound: %+v", lw.Machines)
	}
	// Only a wait with a bound reads picks: holds said after it take none.
	past := w
	past.HeldUntil = time.Time{}
	for _, s := range []MachineStep{w, past} {
		if got := stepOfLink(ProgressOf("ur-1", Report{Phase: PhaseRunning, Machines: []MachineStep{s}}), "10.0.1.10").TakesPicks; got == s.HeldUntil.IsZero() {
			t.Errorf("a wait until %v takes picks: %v", s.HeldUntil, got)
		}
	}
	if s := stepOf(rep, "10.0.1.10"); !s.HeldUntil.IsZero() || len(s.Holds) != 0 {
		t.Errorf("at the end: %+v", s)
	}
}

// The wait before the cordon says its bound: when it began and the drain
// timeout; the pause says none.
func TestAHoldBeforeTheCordonSaysItsBound(t *testing.T) {
	c := newCluster(1, 1)
	c.m("10.0.1.10").holds = []Hold{held}
	reps, p := &reports{}, &pick{}
	var atPause Report
	start := c.now()
	rep := engine(t, c, "10.0.0.10").Run(context.Background(), heldReq(), Control{Report: reps.add, Picks: p.read,
		Resume: func(context.Context) error {
			atPause = reps.last()
			p.uids = []PodPick{{Namespace: held.Namespace, Name: held.Name, UID: held.UID}}
			return nil
		}})
	if rep.End != "" {
		t.Fatalf("ended %q, %v", rep.End, states(rep))
	}
	waits, stray := heldDuring(reps, "10.0.1.10")
	if len(waits) == 0 {
		t.Fatal("the wait before the cordon said no bound")
	}
	first := waits[0].HeldUntil
	for _, w := range waits {
		if !w.HeldUntil.Equal(first) {
			t.Errorf("the bound moved while it waited: %v, then %v", first, w.HeldUntil)
		}
	}
	if first.Before(start.Add(heldReq().DrainTimeout)) || first.After(start.Add(heldReq().DrainTimeout+time.Hour)) {
		t.Errorf("the bound %v from a start of %v", first, start)
	}
	if len(stray) != 0 {
		t.Errorf("a bound said outside a wait: %+v", stray)
	}
	if s := stepOf(atPause, "10.0.1.10"); !s.HeldUntil.IsZero() {
		t.Errorf("at the pause: %+v", s)
	}
	// After the resume no report says the old bound again.
	reps.mu.Lock()
	defer reps.mu.Unlock()
	after := false
	for _, rep := range reps.all {
		if rep.Phase == PhasePaused {
			after = true
			continue
		}
		if s := stepOf(rep, "10.0.1.10"); after && s.HeldUntil.Equal(first) {
			t.Fatalf("a report after the resume says the old bound: %+v", s)
		}
	}
}

// A run that does not pause on held drains says no pods in the drain.
func TestWithoutDrainHoldsTheDrainSaysNoPods(t *testing.T) {
	c := newCluster(1, 1)
	c.m("10.0.1.10").holds = []Hold{held}
	reps := &reports{}
	engine(t, c, "10.0.0.10").Run(context.Background(), req(), Control{Report: reps.add})
	reps.mu.Lock()
	defer reps.mu.Unlock()
	for _, rep := range reps.all {
		if s := stepOf(rep, "10.0.1.10"); len(s.Holds) != 0 || !s.HeldUntil.IsZero() {
			t.Fatalf("a step said %+v", s)
		}
	}
}

// A drain that waited for holds and then failed leaves neither holds nor
// a bound on the machine's step.
func TestADrainThatWaitedAndFailedSaysNoHolds(t *testing.T) {
	c := newCluster(1, 1)
	c.m("10.0.1.10").heldMidDrain, c.m("10.0.1.10").drainFails = []Hold{held}, true
	reps := &reports{}
	rep := engine(t, c, "10.0.0.10").Run(context.Background(), heldReq(), Control{Report: reps.add})
	if rep.End == "" {
		t.Fatalf("a failed drain ended the run %q", rep.End)
	}
	if waits, _ := heldDuring(reps, "10.0.1.10"); len(waits) == 0 {
		t.Fatal("the drain's wait was not said")
	}
	if s := stepOf(rep, "10.0.1.10"); len(s.Holds) != 0 || !s.HeldUntil.IsZero() {
		t.Errorf("the failed machine says %+v", s)
	}
}

// A drain whose holds the budget lets go says nil: the holds and the
// bound go before the drain ends.
func TestADrainWhoseBudgetLetGoTakesItsHoldsOff(t *testing.T) {
	c := newCluster(1, 1)
	c.m("10.0.1.10").heldMidDrain = []Hold{held}
	reps := &reports{}
	rep := engine(t, c, "10.0.0.10").Run(context.Background(), heldReq(), Control{Report: reps.add})
	if rep.End != "" {
		t.Fatalf("ended %q, %v", rep.End, states(rep))
	}
	if waits, stray := heldDuring(reps, "10.0.1.10"); len(waits) == 0 || len(stray) != 0 {
		t.Fatalf("waits %d, stray %+v", len(waits), stray)
	}
}

// A drain of a cordon the run keeps (not its own) ends the machine
// drainBlocked at its bound, with no pause: it says no bound.
func TestAKeptCordonsDrainSaysNoBound(t *testing.T) {
	c := newCluster(1, 1)
	c.cordoned["10.0.1.10"] = true
	c.m("10.0.1.10").heldMidDrain = []Hold{held}
	r := heldReq()
	r.Last = []MachineStep{
		{Machine: "10.0.0.10", ControlPlane: true, State: Done, FromVersion: from},
		{Machine: "10.0.1.10", State: Cordoned, Reason: ReasonCordoning, FromVersion: from},
	}
	reps := &reports{}
	engine(t, c, "10.0.0.10").Run(context.Background(), r, Control{Report: reps.add})
	reps.mu.Lock()
	defer reps.mu.Unlock()
	drained := false
	for _, rep := range reps.all {
		s := stepOf(rep, "10.0.1.10")
		drained = drained || s.State == Draining
		if !s.HeldUntil.IsZero() {
			t.Fatalf("a kept cordon's drain said a bound: %+v", s)
		}
	}
	if !drained {
		t.Fatal("the machine was not drained: the test proves nothing")
	}
}

// A run that does not pause on held drains reads no budget in the drain.
func TestWithoutDrainHoldsTheDrainIsGivenNoCallback(t *testing.T) {
	c := newCluster(1, 1)
	c.m("10.0.1.10").heldMidDrain = []Hold{held}
	reps := &reports{}
	engine(t, c, "10.0.0.10").Run(context.Background(), req(), Control{Report: reps.add})
	reps.mu.Lock()
	defer reps.mu.Unlock()
	for _, rep := range reps.all {
		if s := stepOf(rep, "10.0.1.10"); len(s.Holds) != 0 {
			t.Fatalf("a step said %+v", s)
		}
	}
}

// Another machine of the run keeps a cordon not the run's (taken over
// cordoning): the run cannot pause, so a wait for holds says no bound.
func TestAKeptCordonElsewhereMeansNoBound(t *testing.T) {
	c := newCluster(1, 2)
	c.cordoned["10.0.1.10"] = true
	c.m("10.0.1.11").holds = []Hold{held}
	r := heldReq()
	r.Last = []MachineStep{
		{Machine: "10.0.0.10", ControlPlane: true, State: Done, FromVersion: from},
		{Machine: "10.0.1.10", State: Cordoned, Reason: ReasonCordoning, FromVersion: from},
		{Machine: "10.0.1.11", State: Pending},
	}
	reps := &reports{}
	engine(t, c, "10.0.0.10").Run(context.Background(), r, Control{Report: reps.add, Resume: func(context.Context) error {
		t.Error("paused")
		return nil
	}})
	reps.mu.Lock()
	defer reps.mu.Unlock()
	waited := false
	for _, rep := range reps.all {
		s := stepOf(rep, "10.0.1.11")
		waited = waited || s.Reason == ReasonDrainHeld && len(s.Holds) > 0
		if !s.HeldUntil.IsZero() {
			t.Fatalf("a bound said where the run cannot pause: %+v", s)
		}
	}
	if !waited {
		t.Fatal("the held worker did not wait: the test proves nothing")
	}
}

// A takeover of a draining machine does not adopt the holds its drain's
// wait said: they were the session's that waited.
func TestATakeoverDropsTheHoldsOfADrainsWait(t *testing.T) {
	c := newCluster(1, 1)
	c.cordoned["10.0.1.10"] = true
	r := heldReq()
	r.Last = []MachineStep{
		{Machine: "10.0.0.10", ControlPlane: true, State: Done, FromVersion: from},
		{Machine: "10.0.1.10", State: Draining, Reason: ReasonCordonedByRun, FromVersion: from, NodeUID: c.m("10.0.1.10").uid(), Holds: []Hold{held}},
	}
	reps := &reports{}
	engine(t, c, "10.0.0.10").Run(context.Background(), r, Control{Report: reps.add})
	reps.mu.Lock()
	defer reps.mu.Unlock()
	if len(reps.all) == 0 {
		t.Fatal("no report")
	}
	if s := stepOf(reps.all[0], "10.0.1.10"); len(s.Holds) != 0 {
		t.Fatalf("the takeover's first report says the old drain's holds: %+v", s)
	}
}
