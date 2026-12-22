package upgrade

import (
	"context"
	"slices"
	"testing"
)

// web is a second pod a budget holds.
var web = Hold{Namespace: "default", Name: "web-6f7-12345", UID: "6f0c1a52-6d3b-4a7e-9a55-0d1f9b2c3e50",
	Budgets: []string{"web"}, CurrentHealthy: 1, DesiredHealthy: 1, Expected: 1, ControllerKind: "Deployment", ControllerName: "web"}

func pickOf(h Hold) PodPick { return PodPick{Namespace: h.Namespace, Name: h.Name, UID: h.UID} }

// onceHeld gives the picks of a machine only once a report said that the run
// waits for its holds, as a person picks them there.
func onceHeld(reps *reports, addr string, picks ...PodPick) func(string) []PodPick {
	return func(machine string) []PodPick {
		if machine != addr {
			return nil
		}
		if waits, _ := heldDuring(reps, addr); len(waits) == 0 {
			return nil
		}
		return picks
	}
}

// A pod picked while the run waits for it, before the machine changed,
// ends the wait: the machine is upgraded without a pause, the pod deleted by
// its drain and not before the node is cordoned, and the step says so.
func TestAPickDuringTheWaitDeletesWithoutAPause(t *testing.T) {
	c := newCluster(1, 1)
	c.m("10.0.1.10").holds = []Hold{held}
	reps := &reports{}
	rep := engine(t, c, "10.0.0.10").Run(context.Background(), heldReq(), Control{Report: reps.add,
		WaitPicks: onceHeld(reps, "10.0.1.10", pickOf(held)),
		Resume:    func(context.Context) error { t.Error("the run paused"); return nil }})
	if rep.End != "" {
		t.Fatalf("ended %q, %v", rep.End, states(rep))
	}
	if s := stepOf(rep, "10.0.1.10"); s.State != Done || !slices.Equal(s.Deleted, []string{held.UID}) {
		t.Errorf("the worker: %+v", s)
	}
	cordon, del := slices.Index(c.writes, "cordon 10.0.1.10"), slices.Index(c.writes, "delete "+held.Namespace+"/"+held.Name)
	if del < 0 || cordon < 0 || del < cordon {
		t.Errorf("deleted at %d, cordoned at %d of %v", del, cordon, c.writes)
	}
	if l := ProgressOf("ur-1", rep); !slices.Equal(stepOfLink(l, "10.0.1.10").Deleted, []string{held.UID}) {
		t.Errorf("the link's report: %+v", l.Machines)
	}
	waits, _ := heldDuring(reps, "10.0.1.10")
	if l := ProgressOf("ur-1", Report{Phase: PhaseRunning, Machines: waits[:1]}); !l.Machines[0].TakesPicks {
		t.Error("the wait does not say that it takes picks")
	}
}

// One of two held pods picked: the drain goes on, deletes that one and
// waits for the other, which nobody picked; at its bound the run pauses with
// the other alone.
func TestAPickDuringTheWaitLeavesTheOthersHeld(t *testing.T) {
	c := newCluster(1, 1)
	c.m("10.0.1.10").holds = []Hold{held, web}
	reps := &reports{}
	var atPause Report
	p := &pick{}
	rep := engine(t, c, "10.0.0.10").Run(context.Background(), heldReq(), Control{Report: reps.add, Picks: p.read,
		WaitPicks: onceHeld(reps, "10.0.1.10", pickOf(held)),
		Resume: func(context.Context) error {
			atPause = reps.last()
			if got := c.written("delete"); len(got) != 1 || got[0] != held.Namespace+"/"+held.Name {
				t.Errorf("deleted before the pause: %v", got)
			}
			p.uids = []PodPick{pickOf(web)}
			return nil
		}})
	if rep.End != "" {
		t.Fatalf("ended %q, %v", rep.End, states(rep))
	}
	if s := stepOf(atPause, "10.0.1.10"); len(s.Holds) != 1 || s.Holds[0].UID != web.UID || !slices.Equal(s.Deleted, []string{held.UID}) {
		t.Errorf("at the pause: %+v", s)
	}
}

// A pick of a pod that no longer holds the node, or of another machine's
// wait, changes nothing: the run waits to its bound and pauses. So it does
// without DrainHolds, where no pick is read.
func TestAPickOfAnotherPodDoesNotEndTheWait(t *testing.T) {
	for name, picks := range map[string]func(string) []PodPick{
		"a replaced pod": func(string) []PodPick {
			return []PodPick{{Namespace: held.Namespace, Name: held.Name, UID: web.UID}}
		},
		"another machine": func(m string) []PodPick {
			if m == "10.0.0.10" {
				return []PodPick{pickOf(held)}
			}
			return nil
		},
	} {
		c := newCluster(1, 1)
		c.m("10.0.1.10").holds = []Hold{held}
		paused := false
		rep := engine(t, c, "10.0.0.10").Run(context.Background(), heldReq(), Control{WaitPicks: picks,
			Resume: func(context.Context) error { paused = true; return context.Canceled }})
		if !paused || len(c.written("delete")) != 0 || slices.Contains(c.written("cordon"), "10.0.1.10") {
			t.Errorf("%s: paused %v, writes %v, end %q", name, paused, c.writes, rep.End)
		}
	}
	c := newCluster(1, 1)
	c.m("10.0.1.10").holds = []Hold{held}
	engine(t, c, "10.0.0.10").Run(context.Background(), req(), Control{WaitPicks: func(string) []PodPick { return []PodPick{pickOf(held)} }})
	if got := c.written("delete"); len(got) != 0 {
		t.Errorf("a run without DrainHolds deleted %v", got)
	}
}
