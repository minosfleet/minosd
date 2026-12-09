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
	// A machine paused on a held drain carries its held pods across.
	hold := linkclient.DrainHold{Namespace: "istio-system", Name: "istiod-1", UID: "0000aaaa-0000-4000-8000-000000000001", Budgets: []string{"istiod"},
		CurrentHealthy: 1, DesiredHealthy: 1, Expected: 1, Always: true, ControllerKind: "Deployment", ControllerName: "istiod"}
	o.Last[0].Holds = []linkclient.DrainHold{hold}
	if h := RequestOf(o).Last[0].Holds; len(h) != 1 || h[0].UID != hold.UID || h[0].Budgets[0] != "istiod" || h[0].Expected != 1 || !h[0].Always || h[0].ControllerName != "istiod" {
		t.Errorf("the last step's holds: %+v", h)
	}
	o.Last[0].Holds = nil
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

// The pauses the hub says reach the engine in its words, a word the hub did
// not say as the request was made; a paused report names the step that
// waits, and only a paused one.
func TestThePausesAndTheNextStepCrossTheLink(t *testing.T) {
	for in, want := range map[linkclient.UpgradePauses]Pauses{
		linkclient.PausesUnsaid: PausesAsAsked, linkclient.PausesAsAsked: PausesAsAsked,
		linkclient.PausesEachStep: PausesEachStep, linkclient.PausesNone: PausesNone,
	} {
		if got := PausesOf(in); got != want {
			t.Errorf("%v: %v, want %v", in, got, want)
		}
		if r := RequestOf(linkclient.UpgradeOffer{ToVersion: target, Pauses: in}); r.Pauses != want || !r.valid() {
			t.Errorf("the request of an offer of %v: %+v", in, r)
		}
	}
	if (Request{ToVersion: target, Pauses: Pauses(7)}).valid() {
		t.Error("a request of an unknown pauses word is valid")
	}
	for _, part := range []Part{PartMachine, PartImages, PartKubelet, PartManifests} {
		rep := Report{Phase: PhasePaused, Next: &Step{Machine: "10.0.1.10", Part: part}}
		p := ProgressOf("up-000000000000000000000001", rep)
		if p.Next == nil || p.Next.Machine != "10.0.1.10" || string(p.Next.Part) != string(part) {
			t.Errorf("paused before %s: %+v", part, p.Next)
		}
		rep.Phase = PhaseRunning
		if p := ProgressOf("up-000000000000000000000001", rep); p.Next != nil {
			t.Errorf("a running report names a step: %+v", p.Next)
		}
	}
	// The engine's parts are the link's words.
	for e, l := range map[Part]linkclient.UpgradeStepPart{PartMachine: linkclient.StepMachine, PartImages: linkclient.StepImages, PartKubelet: linkclient.StepKubelet, PartManifests: linkclient.StepManifests} {
		if string(e) != string(l) {
			t.Errorf("part %q is %q on the link", e, l)
		}
	}
}

// The manifests step goes over the link as it stands, words and times; a
// Talos run carries none.
func TestProgressCarriesTheManifestsStep(t *testing.T) {
	at := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	rep := Report{Phase: PhaseEnded, End: EndManifests, Manifests: &ManifestsStep{State: Failed, Reason: ReasonManifestsNotReady,
		Machine: "10.0.0.10", Started: at, Ended: at.Add(time.Minute)}}
	p := ProgressOf("up-000000000000000000000001", rep)
	if p.Reason != "manifestsSyncFailed" || p.Refused != "" || p.Manifests == nil ||
		*p.Manifests != (linkclient.UpgradeManifestsStep{State: "failed", Reason: "manifestsNotReady", Machine: "10.0.0.10", Started: at, Ended: at.Add(time.Minute)}) {
		t.Errorf("%+v %+v", p, p.Manifests)
	}
	if p := ProgressOf("up-000000000000000000000001", Report{Phase: PhaseEnded}); p.Manifests != nil {
		t.Errorf("a run without manifests carries %+v", p.Manifests)
	}
}
