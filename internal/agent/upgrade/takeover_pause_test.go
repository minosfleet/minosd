package upgrade

import (
	"context"
	"testing"
)

// A takeover of a run paused, not resumed, whose earlier agent ran on a control
// plane (left for last, pending); the new agent runs on a worker.
func TestAPausedTakeoverChangesNoControlPlaneBeforeTheResume(t *testing.T) {
	c := newCluster(3, 3)
	for _, a := range []string{"10.0.0.10", "10.0.0.11", "10.0.1.10"} {
		c.m(a).version = target
	}
	r := req()
	r.PauseAfterFirstWorker = true
	r.Last = []MachineStep{
		{Machine: "10.0.0.10", ControlPlane: true, State: Done, FromVersion: from},
		{Machine: "10.0.0.11", ControlPlane: true, State: Done, FromVersion: from},
		{Machine: "10.0.1.10", State: Done, FromVersion: from},
		{Machine: "10.0.1.11", State: Pending},
		{Machine: "10.0.1.12", State: Pending},
		{Machine: "10.0.0.12", ControlPlane: true, State: Pending},
	}
	var atPause []string
	asked := false
	rep := engine(t, c, "10.0.1.12").Run(context.Background(), r, Control{Resume: func(context.Context) error {
		asked = true
		atPause = append(c.written("install"), c.written("reboot")...)
		return nil
	}})
	t.Logf("ended %q; resume asked %v; installs+reboots before the pause: %v; states %v", rep.End, asked, atPause, states(rep))
	if len(atPause) > 0 {
		t.Errorf("machines changed before the pause that nobody resumed: %v", atPause)
	}
}

// A takeover of a run paused, not resumed, whose new agent runs on the first worker, which
// is done.
func TestAPausedTakeoverOnTheFirstWorkerPauses(t *testing.T) {
	c := newCluster(1, 3)
	for _, a := range []string{"10.0.0.10", "10.0.1.10"} {
		c.m(a).version = target
	}
	r := req()
	r.PauseAfterFirstWorker = true
	r.Last = []MachineStep{
		{Machine: "10.0.0.10", ControlPlane: true, State: Done, FromVersion: from},
		{Machine: "10.0.1.10", State: Done, FromVersion: from},
		{Machine: "10.0.1.11", State: Pending},
		{Machine: "10.0.1.12", State: Pending},
	}
	var atPause []string
	asked := false
	rep := engine(t, c, "10.0.1.10").Run(context.Background(), r, Control{Resume: func(context.Context) error {
		asked = true
		atPause = c.written("install")
		return nil
	}})
	t.Logf("ended %q; resume asked %v; installs before the pause: %v; states %v", rep.End, asked, atPause, states(rep))
	if len(atPause) > 0 || !asked {
		t.Errorf("a second worker was installed before the pause that nobody resumed: %v (resume asked: %v)", atPause, asked)
	}
}
