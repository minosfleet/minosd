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
	// request's drain timeout.
	if d := w.HeldUntil.Sub(c.now()); d > heldReq().DrainTimeout || w.HeldUntil.Before(w.Started) {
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
