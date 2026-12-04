package upgrade

import (
	"context"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/link/linkclient"
)

// The request is the offer's, the takeover's last steps and resume
// included; a takeover's steps are taken only from an offer that says it is
// one.
func TestTheRequestIsTheOffers(t *testing.T) {
	at := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
	o := linkclient.UpgradeOffer{Request: "up-000000000000000000000001", ToVersion: target, Machines: []string{"10.0.0.10"}, BatchPercent: 20,
		Drain: true, DrainTimeout: 5 * time.Minute, PauseAfterFirstWorker: true, AllowTwoControlPlanes: true, Resumed: true, Takeover: true,
		Last: []linkclient.UpgradeMachineStep{{Machine: "10.0.0.10", ControlPlane: true, State: "rebooting", Reason: "cordonedByRun", FromVersion: from, Started: at, InstalledDigest: digest}}}
	r := RequestOf(o)
	if r.ToVersion != target || len(r.Machines) != 1 || r.BatchPercent != 20 || !r.Drain || r.DrainTimeout != 5*time.Minute ||
		!r.PauseAfterFirstWorker || !r.AllowTwoControlPlanes || !r.Resumed || len(r.Last) != 1 {
		t.Fatalf("the request: %+v", r)
	}
	if s := r.Last[0]; s.State != Rebooting || s.Reason != ReasonCordonedByRun || s.FromVersion != from || !s.Started.Equal(at) || s.InstalledDigest != digest || !s.ControlPlane {
		t.Errorf("the last step: %+v", s)
	}
	if !r.valid() {
		t.Error("the request of a valid offer is not valid")
	}
	o.Schematic, o.SchematicOverride = other, true
	if r := RequestOf(o); r.Schematic != other || !r.SchematicOverride || !r.valid() {
		t.Errorf("the named schematic: %+v", r)
	}
	o.Schematic, o.SchematicOverride = "", false
	o.Takeover = false
	if r := RequestOf(o); r.Resumed || len(r.Last) != 0 {
		t.Errorf("a new request with a takeover's steps: %+v", r)
	}
	// A word not of the engine's lists refuses the request before this
	// run changes anything; the session taken over may have changed a
	// machine, so the end is machineFailed, never a refusal.
	o.Takeover = true
	o.Last[0].State = "flying"
	c := newCluster(1, 1)
	rep := engine(t, c, "10.0.1.10").Run(context.Background(), RequestOf(o), Control{})
	if rep.End != EndMachineFailed || rep.Refused != ReasonBadRequest || len(c.writes) != 0 {
		t.Errorf("a step of another word: %+v, writes %v", rep, c.writes)
	}
}

// A report is the run in the link's words: its phase, its machines, and
// once ended its end.
func TestTheProgressIsTheReport(t *testing.T) {
	rep := Report{Phase: PhasePaused, Machines: []MachineStep{{Machine: "10.0.0.10", State: Done, FromVersion: from, InstalledDigest: digest}}}
	p := ProgressOf("up-000000000000000000000001", rep)
	if p.Phase != linkclient.UpgradePaused || p.Reason != "" || len(p.Machines) != 1 || p.Machines[0].State != "done" || p.Machines[0].InstalledDigest != digest {
		t.Errorf("paused: %+v", p)
	}
	rep.Phase, rep.End = PhaseEnded, EndDrainBlocked
	if p := ProgressOf("up-000000000000000000000001", rep); p.Phase != linkclient.UpgradeEnded || p.Reason != "drainBlocked" {
		t.Errorf("ended: %+v", p)
	}
	rep.Phase, rep.End = PhaseRunning, EndCanceled
	if p := ProgressOf("up-000000000000000000000001", rep); p.Reason != "" {
		t.Errorf("a running report with a reason: %+v", p)
	}
}
