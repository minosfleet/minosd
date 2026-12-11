package upgrade

import (
	"context"
	"testing"
)

// The stand's shape: three control planes and two workers, a hold on each
// worker, picked at each pause: every report after a machine moved on
// says no drainHeld and no holds for it, and each ends done with no reason.
func TestHeldWorkersOfAStandEndClean(t *testing.T) {
	c := newCluster(3, 2)
	h2 := held
	h2.UID, h2.Name = "6f0c1a52-6d3b-4a7e-9a55-0d1f9b2c3e50", "istiod-79d674fb96-zzzzz"
	c.m("10.0.1.10").holds = []Hold{held}
	c.m("10.0.1.11").holds = []Hold{h2}
	reps, p := &reports{}, &pick{}
	rep := engine(t, c, "10.0.0.10").Run(context.Background(), heldReq(), Control{Report: reps.add, Picks: p.read,
		Resume: func(context.Context) error {
			for _, s := range reps.last().Machines {
				for _, h := range s.Holds {
					p.uids = append(p.uids, PodPick{Namespace: h.Namespace, Name: h.Name, UID: h.UID})
				}
			}
			return nil
		}})
	if rep.End != "" {
		t.Fatalf("ended %q, %v", rep.End, states(rep))
	}
	for _, r := range reps.all {
		for _, s := range r.Machines {
			if s.State != Pending && (s.Reason == ReasonDrainHeld || len(s.Holds) > 0) {
				t.Errorf("a report says %s %s %s with %d holds", s.Machine, s.State, s.Reason, len(s.Holds))
			}
		}
	}
	for _, s := range rep.Machines {
		if s.State != Done || s.Reason != "" || len(s.Holds) != 0 {
			t.Errorf("at the end: %+v", s)
		}
	}
}
