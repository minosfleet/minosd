package apiserver

import (
	"errors"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/link/linkv1alpha1"
	"github.com/minosfleet/minosd/internal/store"
)

// mfFixture runs one request of kind kubernetes, in steps, through the
// hub's side of the link.
type mfFixture struct {
	*upFixture
	id  string
	rev uint64
}

func newMfFixture(t *testing.T) *mfFixture {
	t.Helper()
	f := newUpFixture(t)
	f.kubeView("v1.36.7")
	f.kubernetes, f.steps = true, true
	f.hello(true)
	made, ok := f.createWith(func(b *server.UpgradeRequestCreate) {
		b.Kind, b.ToVersion, b.PauseAfterEachStep = server.UpgradeKindKubernetes, "v1.37.3", ptr(true)
	}).(server.CreateUpgradeRequest201JSONResponse)
	if !ok {
		t.Fatal("not created")
	}
	if o := f.offered(); o.GetRequest() != made.Body.Id {
		t.Fatalf("not offered: %v", o)
	}
	return &mfFixture{upFixture: f, id: made.Body.Id}
}

// send reports the machine in state and the manifests step m (nil: none).
func (f *mfFixture) send(phase linkv1alpha1.UpgradePhase, reason, state string, m *linkv1alpha1.UpgradeManifestsStep, next *linkv1alpha1.UpgradeStep) error {
	f.t.Helper()
	f.rev++
	req := &linkv1alpha1.UpgradeProgressRequest{Epoch: uint64(f.epoch), Stream: "s1", Request: f.id, Phase: phase, Reason: reason, Revision: f.rev,
		Machines: []*linkv1alpha1.UpgradeMachineStep{{Machine: upMachine, ControlPlane: true, State: state}}, Manifests: m, Next: next}
	return f.db.Write(f.ctx, func(q store.Queries) error {
		_, _, _, _, err := f.link.Progress(f.ctx, q, "cl-1", req, f.clock)
		return err
	})
}

func (f *mfFixture) view() server.UpgradeRequest {
	f.t.Helper()
	resp, err := f.s.GetUpgradeRequest(f.ctx, server.GetUpgradeRequestRequestObject{ClusterId: "cl-1", Id: f.id})
	if err != nil {
		f.t.Fatal(err)
	}
	ok, isOK := resp.(server.GetUpgradeRequest200JSONResponse)
	if !isOK {
		f.t.Fatalf("not read: %+v", resp)
	}
	return server.UpgradeRequest(ok)
}

var mfNext = &linkv1alpha1.UpgradeStep{Machine: upMachine, Part: linkv1alpha1.UpgradeStepPart_UPGRADE_STEP_PART_MANIFESTS}

// The hub keeps the sync step of a Kubernetes request as the agent reports
// it and shows it with the machine's id; a pause names the manifests only
// once every machine is done; the run ends failed with the sync's word
// when the sync failed, and the machines stay done.
func TestTheHubKeepsTheManifestsStep(t *testing.T) {
	f := newMfFixture(t)
	run, paused, ended := linkv1alpha1.UpgradePhase_UPGRADE_PHASE_RUNNING, linkv1alpha1.UpgradePhase_UPGRADE_PHASE_PAUSED, linkv1alpha1.UpgradePhase_UPGRADE_PHASE_ENDED
	pending := &linkv1alpha1.UpgradeManifestsStep{State: "pending"}
	if err := f.send(run, "", "pending", pending, nil); err != nil {
		t.Fatal(err)
	}
	if v := f.view(); v.Manifests == nil || v.Manifests.State != server.ManifestsSyncPending || v.Manifests.Machine != nil {
		t.Fatalf("the pending step: %+v", v.Manifests)
	}
	if err := f.send(paused, "", "pending", pending, mfNext); !errors.Is(err, ErrUpgradeReportRefused) {
		t.Errorf("a pause before the manifests while the machine is pending: %v", err)
	}
	if err := f.send(paused, "", "done", pending, mfNext); err != nil {
		t.Fatalf("a pause before the manifests once the machine is done: %v", err)
	}
	v := f.view()
	if v.State != server.UpgradePaused || v.NextStep == nil || v.NextStep.Part != server.UpgradeStepManifests || v.NextStep.Machine != upMachine {
		t.Fatalf("paused before the manifests: %+v", v)
	}
	f.resume(t)
	at := f.clock.Add(-time.Second)
	syncing := &linkv1alpha1.UpgradeManifestsStep{State: "syncingManifests", Machine: upMachine, StartedMicros: store.Micros(at)}
	if err := f.send(run, "", "done", syncing, nil); err != nil {
		t.Fatal(err)
	}
	v = f.view()
	if m := v.Manifests; m == nil || m.State != server.ManifestsSyncSyncing || m.Machine == nil || *m.Machine != upMachine ||
		m.MachineId == nil || *m.MachineId != MachineID("cl-1", upMachine) || m.StartedAt == nil || !m.StartedAt.Equal(at) {
		t.Fatalf("the sync running: %+v", v.Manifests)
	}
	// A report without the step keeps it.
	if err := f.send(run, "", "done", nil, nil); err != nil {
		t.Fatal(err)
	}
	if m := f.view().Manifests; m == nil || m.State != server.ManifestsSyncSyncing {
		t.Fatalf("a report without the step: %+v", m)
	}
	failed := &linkv1alpha1.UpgradeManifestsStep{State: "failed", Reason: "manifestsNotReady", Machine: upMachine}
	if err := f.send(ended, "", "done", failed, nil); !errors.Is(err, ErrUpgradeReportRefused) {
		t.Errorf("an end done with the sync failed: %v", err)
	}
	if err := f.send(ended, string(server.UpgradeReasonManifestsSyncFailed), "done", syncing, nil); !errors.Is(err, ErrUpgradeReportRefused) {
		t.Errorf("an end with the sync failed, whose sync is running: %v", err)
	}
	if err := f.send(ended, string(server.UpgradeReasonManifestsSyncFailed), "upgradingKubelet", failed, nil); !errors.Is(err, ErrUpgradeReportRefused) {
		t.Errorf("an end with the sync failed and a machine not done: %v", err)
	}
	if err := f.send(ended, string(server.UpgradeReasonManifestsSyncFailed), "done", failed, nil); err != nil {
		t.Fatal(err)
	}
	v = f.view()
	if v.State != server.UpgradeFailed || v.Reason == nil || *v.Reason != server.UpgradeReasonManifestsSyncFailed ||
		v.Manifests == nil || v.Manifests.State != server.ManifestsSyncFailed || v.Manifests.Reason == nil || *v.Manifests.Reason != "manifestsNotReady" ||
		len(v.Machines) != 1 || v.Machines[0].State != server.MachineUpgradeDone {
		t.Errorf("ended with the sync failed: %+v", v)
	}
}

// A done end with the sync done; and the forms the hub refuses.
func TestTheManifestsStepIsHeldToItsLists(t *testing.T) {
	run, ended := linkv1alpha1.UpgradePhase_UPGRADE_PHASE_RUNNING, linkv1alpha1.UpgradePhase_UPGRADE_PHASE_ENDED
	f := newMfFixture(t)
	for name, m := range map[string]*linkv1alpha1.UpgradeManifestsStep{
		"another state":                    {State: "melted"},
		"another reason":                   {State: "failed", Reason: "melted"},
		"a reason in a text":               {State: "failed", Reason: "the apiserver said no"},
		"a machine that is not an address": {State: "syncingManifests", Machine: "cp-1"},
		"an address with a zone":           {State: "syncingManifests", Machine: "fe80::1%eth0"},
	} {
		if err := f.send(run, "", "pending", m, nil); !errors.Is(err, ErrUpgradeReportRefused) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if err := f.send(ended, "", "done", &linkv1alpha1.UpgradeManifestsStep{State: "done", Machine: upMachine}, nil); err != nil {
		t.Fatal(err)
	}
	if v := f.view(); v.State != server.UpgradeDone || v.Manifests == nil || v.Manifests.State != server.ManifestsSyncDone {
		t.Errorf("done: %+v", v)
	}

	// A Talos request has no sync step.
	g := newUpFixture(t)
	g.hello(true)
	made := g.created()
	if o := g.offered(); o.GetRequest() != made.Id {
		t.Fatalf("not offered: %v", o)
	}
	err := g.db.Write(g.ctx, func(q store.Queries) error {
		_, _, _, _, err := g.link.Progress(g.ctx, q, "cl-1", &linkv1alpha1.UpgradeProgressRequest{Epoch: uint64(g.epoch), Stream: "s1", Request: made.Id,
			Phase: run, Revision: 1, Manifests: &linkv1alpha1.UpgradeManifestsStep{State: "pending"}}, g.clock)
		return err
	})
	if !errors.Is(err, ErrUpgradeReportRefused) {
		t.Errorf("a manifests step of a Talos request: %v", err)
	}
	resp, err := g.s.GetUpgradeRequest(g.ctx, server.GetUpgradeRequestRequestObject{ClusterId: "cl-1", Id: made.Id})
	if got, ok := resp.(server.GetUpgradeRequest200JSONResponse); err != nil || !ok || got.Manifests != nil {
		t.Errorf("a Talos request shows a manifests step: %+v %v", resp, err)
	}
}

// An end is held to the sync step the hub kept when the report names
// none: a request of kind kubernetes ends done only with its sync done, an
// end with the sync failed names one that failed or was skipped, and an
// end on a machine names no sync done or running.
func TestAnEndIsHeldToTheKeptManifestsStep(t *testing.T) {
	run, ended := linkv1alpha1.UpgradePhase_UPGRADE_PHASE_RUNNING, linkv1alpha1.UpgradePhase_UPGRADE_PHASE_ENDED
	for _, c := range []struct {
		name   string
		stored *linkv1alpha1.UpgradeManifestsStep
		reason string
		ok     bool
	}{
		{"done, the sync running", &linkv1alpha1.UpgradeManifestsStep{State: "syncingManifests", Machine: upMachine}, "", false},
		{"done, the sync failed", &linkv1alpha1.UpgradeManifestsStep{State: "failed", Reason: "manifestsNotApplied", Machine: upMachine}, "", false},
		{"done, the sync pending", &linkv1alpha1.UpgradeManifestsStep{State: "pending"}, "", false},
		{"done, no step said", nil, "", false},
		{"done, the sync done", &linkv1alpha1.UpgradeManifestsStep{State: "done", Machine: upMachine}, "", true},
		{"the sync failed, the sync done", &linkv1alpha1.UpgradeManifestsStep{State: "done", Machine: upMachine}, string(server.UpgradeReasonManifestsSyncFailed), false},
		{"the sync failed, the sync skipped", &linkv1alpha1.UpgradeManifestsStep{State: "skipped", Reason: "halted"}, string(server.UpgradeReasonManifestsSyncFailed), true},
	} {
		f := newMfFixture(t)
		if c.stored != nil {
			if err := f.send(run, "", "done", c.stored, nil); err != nil {
				t.Fatalf("%s: %v", c.name, err)
			}
		}
		err := f.send(ended, c.reason, "done", nil, nil)
		if c.ok != (err == nil) || (!c.ok && !errors.Is(err, ErrUpgradeReportRefused)) {
			t.Errorf("%s: an end without the step: %v", c.name, err)
		}
		if v := f.view(); !c.ok && upgradeFinal(string(v.State)) {
			t.Errorf("%s: the request ended %s", c.name, v.State)
		}
	}
	// A run that stopped on a machine names no sync running; a pending
	// one is what such a run keeps.
	for _, c := range []struct {
		state string
		ok    bool
	}{{"syncingManifests", false}, {"pending", true}} {
		f := newMfFixture(t)
		if err := f.send(run, "", "pending", &linkv1alpha1.UpgradeManifestsStep{State: c.state}, nil); err != nil {
			t.Fatalf("%s: %v", c.state, err)
		}
		f.rev++
		req := &linkv1alpha1.UpgradeProgressRequest{Epoch: uint64(f.epoch), Stream: "s1", Request: f.id, Phase: ended,
			Reason: string(server.UpgradeReasonGateFailed), Revision: f.rev,
			Machines: []*linkv1alpha1.UpgradeMachineStep{{Machine: upMachine, ControlPlane: true, State: "failed", Reason: "tryRolledBack"}}}
		err := f.db.Write(f.ctx, func(q store.Queries) error {
			_, _, _, _, err := f.link.Progress(f.ctx, q, "cl-1", req, f.clock)
			return err
		})
		if c.ok != (err == nil) || (!c.ok && !errors.Is(err, ErrUpgradeReportRefused)) {
			t.Errorf("a gate that failed, the sync %s: %v", c.state, err)
		}
	}
}

// resume asks the hub to resume the paused request and gives the resume to
// the agent.
func (f *mfFixture) resume(t *testing.T) {
	t.Helper()
	resp, err := f.s.ResumeUpgradeRequest(f.ctx, server.ResumeUpgradeRequestRequestObject{ClusterId: "cl-1", Id: f.id})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := resp.(server.ResumeUpgradeRequest200JSONResponse); !ok {
		t.Fatalf("not resumed: %+v", resp)
	}
	var resume *linkv1alpha1.UpgradeResume
	f.write(func(q store.Queries) (err error) {
		_, resume, _, _, err = f.link.Offer(f.ctx, q, "cl-1", f.epoch, f.clock)
		return err
	})
	if resume.GetNext().GetPart() != linkv1alpha1.UpgradeStepPart_UPGRADE_STEP_PART_MANIFESTS {
		t.Fatalf("the resume: %v", resume)
	}
}
