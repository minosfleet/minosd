package upgrade

import (
	"context"
	"testing"
)

// A machine taken over whose last report said draining (its "rebooting"
// was not taken) and that runs the target now has booted: when its gates
// fail, its node stays cordoned, as for any machine after its reboot.
func TestAMachineFoundOnTheTargetIsNotGivenBack(t *testing.T) {
	c := newCluster(1, 1)
	c.m("10.0.0.10").version = target
	c.m("10.0.1.10").version = target
	c.m("10.0.1.10").sick = true
	c.cordoned["10.0.1.10"] = true
	r := req()
	r.Last = []MachineStep{
		{Machine: "10.0.0.10", ControlPlane: true, State: Done, FromVersion: from},
		{Machine: "10.0.1.10", State: Draining, Reason: ReasonCordonedByRun, FromVersion: from, InstalledDigest: digest, NodeUID: c.m("10.0.1.10").uid()},
	}
	rep := engine(t, c, "10.0.0.10").Run(context.Background(), r, Control{})
	if got := states(rep)["10.0.1.10"]; got == "" {
		t.Fatalf("the worker is not in the report: %v", states(rep))
	}
	if !c.cordoned["10.0.1.10"] {
		t.Errorf("a machine that booted the target and failed its gates had its node uncordoned (%s, uncordons %v)", states(rep)["10.0.1.10"], c.written("uncordon"))
	}
}
