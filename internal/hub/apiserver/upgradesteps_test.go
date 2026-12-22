package apiserver

import (
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/link/linkv1alpha1"
	"github.com/minosfleet/minosd/internal/store"
)

// stepFixture drives one request in steps through the hub's side of the
// link, as the agent of one session would.
type stepFixture struct {
	*upFixture
	id  string
	rev uint64
}

const stepMachine = "10.5.0.2"

// newStepFixture makes the request, of every machine of the view: the
// fixture's one and the extra ones, each named by its address.
func newStepFixture(t *testing.T, extra ...string) *stepFixture {
	t.Helper()
	f := newUpFixture(t)
	f.write(func(q store.Queries) error {
		for _, a := range extra {
			id := MachineID("cl-1", a)
			if err := q.UpsertMachine(f.ctx, store.Machine{ID: id, ClusterID: "cl-1", Doc: `{"id":"` + id + `","addresses":["` + a + `"]}`}); err != nil {
				return err
			}
		}
		return nil
	})
	f.steps = true
	f.hello(true)
	resp, err := f.s.CreateUpgradeRequest(f.ctx, server.CreateUpgradeRequestRequestObject{ClusterId: "cl-1",
		Body: &server.UpgradeRequestCreate{Kind: server.UpgradeKindTalos, ToVersion: "v1.14.7", PauseAfterEachStep: ptr(true)}})
	if err != nil {
		t.Fatal(err)
	}
	made, ok := resp.(server.CreateUpgradeRequest201JSONResponse)
	if !ok {
		t.Fatalf("not created: %+v", resp)
	}
	if !made.Body.PauseAfterEachStep {
		t.Fatalf("made without steps: %+v", made.Body)
	}
	return &stepFixture{upFixture: f, id: made.Body.Id}
}

// poll is the agent's poll: the offer or the resume the hub gives it.
func (f *stepFixture) poll() (offer *linkv1alpha1.UpgradeOffer, resume *linkv1alpha1.UpgradeResume) {
	f.t.Helper()
	f.write(func(q store.Queries) (err error) {
		offer, resume, _, _, err = f.link.Offer(f.ctx, q, "cl-1", f.epoch, f.clock)
		return err
	})
	return offer, resume
}

// report sends the agent's report of the machine in phase, naming next
// with a pause; it returns what the hub answered, and the refusal.
func (f *stepFixture) report(phase linkv1alpha1.UpgradePhase, state string, next *linkv1alpha1.UpgradeStep) (known, stop bool, pauses linkv1alpha1.UpgradePauses, refused error) {
	f.t.Helper()
	f.rev++
	req := &linkv1alpha1.UpgradeProgressRequest{Epoch: uint64(f.epoch), Stream: "s1", Request: f.id, Phase: phase, Revision: f.rev, Next: next,
		Machines: []*linkv1alpha1.UpgradeMachineStep{{Machine: stepMachine, ControlPlane: true, State: state}}}
	err := f.db.Write(f.ctx, func(q store.Queries) (err error) {
		known, stop, pauses, _, err = f.link.Progress(f.ctx, q, "cl-1", req, f.clock)
		return err
	})
	return known, stop, pauses, err
}

func (f *stepFixture) row() store.UpgradeRequest {
	f.t.Helper()
	var r store.UpgradeRequest
	f.write(func(q store.Queries) (err error) {
		r, err = q.GetUpgradeRequest(f.ctx, f.id)
		return err
	})
	return r
}

func (f *stepFixture) view() server.UpgradeRequest {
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

func (f *stepFixture) sweep() {
	f.t.Helper()
	if err := SweepUpgradeRequests(f.ctx, f.db, nil, nil, 0, 0, f.clock); err != nil {
		f.t.Fatal(err)
	}
}

var stepNext = &linkv1alpha1.UpgradeStep{Machine: stepMachine, Part: linkv1alpha1.UpgradeStepPart_UPGRADE_STEP_PART_MACHINE}

// paused takes the request to a pause before the machine.
func (f *stepFixture) paused() {
	f.t.Helper()
	if o, _ := f.poll(); o.GetRequest() != f.id || o.GetPauses() != linkv1alpha1.UpgradePauses_UPGRADE_PAUSES_EACH_STEP {
		f.t.Fatalf("the offer: %v", o)
	}
	if known, stop, pauses, err := f.report(linkv1alpha1.UpgradePhase_UPGRADE_PHASE_RUNNING, "pending", nil); err != nil || !known || stop ||
		pauses != linkv1alpha1.UpgradePauses_UPGRADE_PAUSES_EACH_STEP {
		f.t.Fatalf("the running report: %v %v %v %v", known, stop, pauses, err)
	}
	if known, stop, _, err := f.report(linkv1alpha1.UpgradePhase_UPGRADE_PHASE_PAUSED, "pending", stepNext); err != nil || !known || stop {
		f.t.Fatalf("the paused report: %v %v %v", known, stop, err)
	}
	if v := f.view(); v.State != server.UpgradePaused || v.NextStep == nil || v.NextStep.Machine != stepMachine || v.NextStep.Part != server.UpgradeStepMachine {
		f.t.Fatalf("paused: %+v", v)
	}
}

// A request in steps is taken, and given, only where the agent said in its
// session that it runs them: an agent that does not know the word would
// run every step without a pause.
func TestARequestInStepsNeedsTheAgentsWord(t *testing.T) {
	f := newUpFixture(t)
	resp, err := f.s.CreateUpgradeRequest(f.ctx, server.CreateUpgradeRequestRequestObject{ClusterId: "cl-1",
		Body: &server.UpgradeRequestCreate{Kind: server.UpgradeKindTalos, ToVersion: "v1.14.7", PauseAfterEachStep: ptr(true)}})
	if err != nil {
		t.Fatal(err)
	}
	if c, ok := resp.(server.CreateUpgradeRequest409ApplicationProblemPlusJSONResponse); !ok || c.Conflict != server.UpgradeConflictAgentCannotStep {
		t.Fatalf("a create for an agent without the word: %+v", resp)
	}
	sf := newStepFixture(t)
	// A later session without the word: the request is not given there.
	sf.steps = false
	sf.hello(true)
	if o, _ := sf.poll(); o != nil {
		t.Fatalf("offered to a session without the word: %v", o)
	}
	sf.steps = true
	sf.hello(true)
	if o, _ := sf.poll(); o.GetRequest() != sf.id || o.GetPauses() != linkv1alpha1.UpgradePauses_UPGRADE_PAUSES_EACH_STEP {
		t.Fatalf("the offer to a session with the word: %v", o)
	}
}

// Nothing ends a pause but a caller: no bound of a quiet agent, while the
// sweep and the polls run for a month. A cancel of the paused request ends
// it at the bound of a canceled request, as before; a running request still
// ends at the bound of a quiet agent.
func TestAPauseNeverEndsByTime(t *testing.T) {
	f := newStepFixture(t)
	f.paused()
	for range 30 {
		f.clock = f.clock.Add(24 * time.Hour)
		f.sweep()
		f.poll()
	}
	if v := f.view(); v.State != server.UpgradePaused || v.EndedAt != nil {
		t.Fatalf("after a month paused: %+v", v)
	}
	if _, err := f.s.CancelUpgradeRequest(f.ctx, server.CancelUpgradeRequestRequestObject{ClusterId: "cl-1", Id: f.id}); err != nil {
		t.Fatal(err)
	}
	f.clock = f.clock.Add(time.Duration(f.row().DrainTimeoutSeconds)*time.Second + ApplyLost + time.Second)
	f.sweep()
	if r := f.row(); r.State != string(server.UpgradeFailed) || r.Reason.String != string(server.UpgradeReasonAgentLost) {
		t.Fatalf("a canceled pause past its bound: %s %s", r.State, r.Reason.String)
	}

	g := newStepFixture(t)
	g.poll()
	if _, _, _, err := g.report(linkv1alpha1.UpgradePhase_UPGRADE_PHASE_RUNNING, "pending", nil); err != nil {
		t.Fatal(err)
	}
	g.clock = g.clock.Add(ApplyLost + time.Second)
	g.sweep()
	if r := g.row(); r.State != string(server.UpgradeFailed) || r.Reason.String != string(server.UpgradeReasonAgentLost) {
		t.Fatalf("a quiet running request: %s %s", r.State, r.Reason.String)
	}
}

// A pause as long as its agent was away is not the agent's silence: the
// answer to a cancel of it does not say that the request ended before the
// cancel, and the agent of a session within the bound still gets the request
// and says its end. An agent that stays away ends it, its bound after the
// cancel.
func TestACancelOfALongPauseIsWaitedForFromTheCancel(t *testing.T) {
	canceled := func() (*stepFixture, time.Time) {
		t.Helper()
		f := newStepFixture(t)
		f.paused()
		f.clock = f.clock.Add(time.Hour)
		f.sweep()
		resp, err := f.s.CancelUpgradeRequest(f.ctx, server.CancelUpgradeRequestRequestObject{ClusterId: "cl-1", Id: f.id})
		if err != nil {
			t.Fatal(err)
		}
		v, ok := resp.(server.CancelUpgradeRequest200JSONResponse)
		if !ok || v.State != server.UpgradePaused || v.EndedAt != nil {
			t.Fatalf("the cancel: %+v", resp)
		}
		return f, f.clock
	}

	f, _ := canceled()
	f.clock = f.clock.Add(ApplyLost - time.Minute)
	f.sweep()
	f.hello(true)
	if o, _ := f.poll(); o.GetRequest() != f.id {
		t.Fatalf("the returned agent was offered %v, the request is %s %s", o, f.row().State, f.row().Reason.String)
	}
	f.write(func(q store.Queries) error {
		known, _, _, _, err := f.link.Progress(f.ctx, q, "cl-1", &linkv1alpha1.UpgradeProgressRequest{Epoch: uint64(f.epoch), Stream: "s1", Request: f.id,
			Phase: linkv1alpha1.UpgradePhase_UPGRADE_PHASE_ENDED, Reason: "canceled", Revision: f.rev + 1,
			Machines: []*linkv1alpha1.UpgradeMachineStep{{Machine: stepMachine, ControlPlane: true, State: "skipped"}}}, f.clock)
		if err == nil && !known {
			t.Error("the end the returned agent said was not taken")
		}
		return err
	})
	if r := f.row(); r.State != string(server.UpgradeCanceled) {
		t.Errorf("the agent said canceled: %s %s", r.State, r.Reason.String)
	}

	g, at := canceled()
	g.clock = at.Add(ApplyLost)
	g.sweep()
	if r := g.row(); r.State != string(server.UpgradeFailed) || r.Reason.String != string(server.UpgradeReasonAgentLost) || !store.Time(r.EndedAt.Int64).Equal(at.Add(ApplyLost)) {
		t.Errorf("an agent that stayed away: %s %s at %s, want agentLost at %s", r.State, r.Reason.String, store.Time(r.EndedAt.Int64), at.Add(ApplyLost))
	}
}

// The resume names the step the agent said it waits before, until the agent
// says that it went on; a pause before another step is a new pause, which a
// resume given before does not let go on.
func TestTheResumeNamesThePausesStep(t *testing.T) {
	f := newStepFixture(t)
	f.paused()
	if _, r := f.poll(); r != nil {
		t.Fatalf("a resume nobody asked for: %v", r)
	}
	if _, err := f.s.ResumeUpgradeRequest(f.ctx, server.ResumeUpgradeRequestRequestObject{ClusterId: "cl-1", Id: f.id}); err != nil {
		t.Fatal(err)
	}
	_, r := f.poll()
	if r.GetRequest() != f.id || r.GetNext().GetMachine() != stepMachine || r.GetNext().GetPart() != linkv1alpha1.UpgradeStepPart_UPGRADE_STEP_PART_MACHINE {
		t.Fatalf("the resume: %v", r)
	}
	// The same pause said again before the agent took the resume: still
	// resumed.
	if _, _, _, err := f.report(linkv1alpha1.UpgradePhase_UPGRADE_PHASE_PAUSED, "pending", stepNext); err != nil {
		t.Fatal(err)
	}
	if _, r := f.poll(); r.GetNext().GetMachine() != stepMachine {
		t.Fatalf("the resume after the same pause again: %v", r)
	}
	if _, _, _, err := f.report(linkv1alpha1.UpgradePhase_UPGRADE_PHASE_RUNNING, "installing", nil); err != nil {
		t.Fatal(err)
	}
	if _, r := f.poll(); r != nil {
		t.Fatalf("a resume after the agent went on: %v", r)
	}
	if r := f.row(); r.NextMachine.Valid || r.NextPart.Valid || r.ResumeAsked {
		t.Fatalf("the step is kept after the agent went on: %+v", r)
	}
	if v := f.view(); v.NextStep != nil {
		t.Fatalf("a running request shows a step: %+v", v.NextStep)
	}
}

// A resume given for one pause does not carry to a pause before another
// step: the hub takes the new pause, and the resume is asked again.
func TestAResumeOfOnePauseIsNotAnothers(t *testing.T) {
	f := newStepFixture(t, "10.5.0.9")
	f.paused()
	if _, err := f.s.ResumeUpgradeRequest(f.ctx, server.ResumeUpgradeRequestRequestObject{ClusterId: "cl-1", Id: f.id}); err != nil {
		t.Fatal(err)
	}
	other := &linkv1alpha1.UpgradeStep{Machine: "10.5.0.9", Part: linkv1alpha1.UpgradeStepPart_UPGRADE_STEP_PART_MACHINE}
	f.rev++
	req := &linkv1alpha1.UpgradeProgressRequest{Epoch: uint64(f.epoch), Stream: "s1", Request: f.id, Phase: linkv1alpha1.UpgradePhase_UPGRADE_PHASE_PAUSED,
		Revision: f.rev, Next: other, Machines: []*linkv1alpha1.UpgradeMachineStep{
			{Machine: stepMachine, ControlPlane: true, State: "pending"}, {Machine: "10.5.0.9", ControlPlane: true, State: "pending"}}}
	f.write(func(q store.Queries) error {
		_, _, _, _, err := f.link.Progress(f.ctx, q, "cl-1", req, f.clock)
		return err
	})
	if r := f.row(); r.State != string(server.UpgradePaused) || r.ResumeAsked || r.NextMachine.String != "10.5.0.9" {
		t.Fatalf("a pause before another step: %s resume %v next %s", r.State, r.ResumeAsked, r.NextMachine.String)
	}
	if _, r := f.poll(); r != nil {
		t.Fatalf("the earlier resume was given for the new pause: %v", r)
	}
}

// A step a pause names is held to the request: one of the report's
// machines, a part of the request's kind for that machine's role, and only
// with a pause.
func TestAPausesStepIsHeldToTheRequest(t *testing.T) {
	f := newStepFixture(t)
	f.poll()
	for name, next := range map[string]*linkv1alpha1.UpgradeStep{
		"a machine of no report": {Machine: "10.5.0.99", Part: linkv1alpha1.UpgradeStepPart_UPGRADE_STEP_PART_MACHINE},
		"a kubelet of Talos":     {Machine: stepMachine, Part: linkv1alpha1.UpgradeStepPart_UPGRADE_STEP_PART_KUBELET},
		"images of Talos":        {Machine: stepMachine, Part: linkv1alpha1.UpgradeStepPart_UPGRADE_STEP_PART_CONTROL_PLANE_IMAGES},
		"no part":                {Machine: stepMachine},
	} {
		if _, _, _, err := f.report(linkv1alpha1.UpgradePhase_UPGRADE_PHASE_PAUSED, "pending", next); err == nil {
			t.Errorf("a pause before %s was taken", name)
		}
	}
	if r := f.row(); r.State != string(server.UpgradeSent) {
		t.Fatalf("a refused report changed the request: %s", r.State)
	}
}

// A pause asked while the request runs, and a run of the rest without
// pauses, reach the agent in the reply to its next report.
func TestTheReportsAnswerCarriesThePauses(t *testing.T) {
	f := newUpFixture(t)
	f.steps = true
	f.hello(true)
	r := f.created()
	sf := &stepFixture{upFixture: f, id: r.Id}
	if o, _ := sf.poll(); o.GetPauses() != linkv1alpha1.UpgradePauses_UPGRADE_PAUSES_AS_ASKED {
		t.Fatalf("the offer of a request without steps: %v", o)
	}
	want := func(what string, p linkv1alpha1.UpgradePauses) {
		t.Helper()
		_, _, got, err := sf.report(linkv1alpha1.UpgradePhase_UPGRADE_PHASE_RUNNING, "pending", nil)
		if err != nil || got != p {
			t.Fatalf("%s: %v %v, want %v", what, got, err, p)
		}
	}
	want("as made", linkv1alpha1.UpgradePauses_UPGRADE_PAUSES_AS_ASKED)
	if resp, err := f.s.PauseUpgradeRequest(f.ctx, server.PauseUpgradeRequestRequestObject{ClusterId: "cl-1", Id: r.Id}); err != nil {
		t.Fatal(err)
	} else if v, ok := resp.(server.PauseUpgradeRequest200JSONResponse); !ok || !v.PauseAfterEachStep {
		t.Fatalf("the pause: %+v", resp)
	}
	want("paused after this step", linkv1alpha1.UpgradePauses_UPGRADE_PAUSES_EACH_STEP)
	if resp, err := f.s.RunUpgradeRequestWithoutPauses(f.ctx, server.RunUpgradeRequestWithoutPausesRequestObject{ClusterId: "cl-1", Id: r.Id}); err != nil {
		t.Fatal(err)
	} else if v, ok := resp.(server.RunUpgradeRequestWithoutPauses200JSONResponse); !ok || !v.RunsWithoutPauses || v.PauseAfterEachStep {
		t.Fatalf("the run without pauses: %+v", resp)
	}
	want("without pauses", linkv1alpha1.UpgradePauses_UPGRADE_PAUSES_NONE)
	// A pause the agent made before it heard: resumed at once.
	if _, _, _, err := sf.report(linkv1alpha1.UpgradePhase_UPGRADE_PHASE_PAUSED, "done", stepNext); err != nil {
		t.Fatal(err)
	}
	if _, res := sf.poll(); res.GetNext().GetMachine() != stepMachine {
		t.Fatalf("the resume of a pause after a run without pauses: %v", res)
	}
}

// A request taken over while paused stays paused, nothing timing it out,
// by a session that said it runs steps; the new session's pause before the
// same step is taken, and a resume lets it go on.
func TestATakeoverKeepsThePause(t *testing.T) {
	f := newStepFixture(t)
	f.paused()
	f.clock = f.clock.Add(UpgradeTakeoverQuiet + 40*24*time.Hour)
	// A new pod, an agent of an earlier release: no takeover.
	f.steps = false
	f.hello(true)
	if o, _ := f.poll(); o != nil {
		t.Fatalf("taken over by a session without the word: %v", o)
	}
	f.steps = true
	f.hello(true)
	f.rev = 0
	o, _ := f.poll()
	if o.GetRequest() != f.id || !o.GetTakeover() || o.GetPauses() != linkv1alpha1.UpgradePauses_UPGRADE_PAUSES_EACH_STEP {
		t.Fatalf("the takeover: %v", o)
	}
	if r := f.row(); r.State != string(server.UpgradePaused) || !r.PauseHeld {
		t.Fatalf("after the takeover: %s held %v", r.State, r.PauseHeld)
	}
	if _, _, _, err := f.report(linkv1alpha1.UpgradePhase_UPGRADE_PHASE_RUNNING, "pending", nil); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := f.report(linkv1alpha1.UpgradePhase_UPGRADE_PHASE_PAUSED, "pending", stepNext); err != nil {
		t.Fatal(err)
	}
	if v := f.view(); v.State != server.UpgradePaused || v.NextStep == nil {
		t.Fatalf("paused by the new session: %+v", v)
	}
	if _, err := f.s.ResumeUpgradeRequest(f.ctx, server.ResumeUpgradeRequestRequestObject{ClusterId: "cl-1", Id: f.id}); err != nil {
		t.Fatal(err)
	}
	if _, r := f.poll(); r.GetNext().GetMachine() != stepMachine {
		t.Fatalf("the resume after the takeover: %v", r)
	}
}

// A pause and a run without pauses of a running request need the agent's
// word in its session: an earlier agent would not hear them.
func TestAPauseAndARunWithoutPausesNeedTheAgentsWord(t *testing.T) {
	f := newUpFixture(t)
	f.hello(true)
	resp, err := f.s.CreateUpgradeRequest(f.ctx, server.CreateUpgradeRequestRequestObject{ClusterId: "cl-1",
		Body: &server.UpgradeRequestCreate{Kind: server.UpgradeKindTalos, ToVersion: "v1.14.7"}})
	if err != nil {
		t.Fatal(err)
	}
	made, ok := resp.(server.CreateUpgradeRequest201JSONResponse)
	if !ok {
		t.Fatalf("not created: %+v", resp)
	}
	id := made.Body.Id
	p, err := f.s.PauseUpgradeRequest(f.ctx, server.PauseUpgradeRequestRequestObject{ClusterId: "cl-1", Id: id})
	if err != nil {
		t.Fatal(err)
	}
	if c, ok := p.(server.PauseUpgradeRequest409ApplicationProblemPlusJSONResponse); !ok || c.Conflict != server.UpgradeConflictAgentCannotStep {
		t.Errorf("a pause for an agent without the word: %+v", p)
	}
	w, err := f.s.RunUpgradeRequestWithoutPauses(f.ctx, server.RunUpgradeRequestWithoutPausesRequestObject{ClusterId: "cl-1", Id: id})
	if err != nil {
		t.Fatal(err)
	}
	if c, ok := w.(server.RunUpgradeRequestWithoutPauses409ApplicationProblemPlusJSONResponse); !ok || c.Conflict != server.UpgradeConflictAgentCannotStep {
		t.Errorf("a run without pauses for an agent without the word: %+v", w)
	}
	f.steps = true
	f.hello(true)
	p, err = f.s.PauseUpgradeRequest(f.ctx, server.PauseUpgradeRequestRequestObject{ClusterId: "cl-1", Id: id})
	if err != nil {
		t.Fatal(err)
	}
	if got, ok := p.(server.PauseUpgradeRequest200JSONResponse); !ok || !got.PauseAfterEachStep {
		t.Errorf("a pause for an agent with the word: %+v", p)
	}
	w, err = f.s.RunUpgradeRequestWithoutPauses(f.ctx, server.RunUpgradeRequestWithoutPausesRequestObject{ClusterId: "cl-1", Id: id})
	if err != nil {
		t.Fatal(err)
	}
	if got, ok := w.(server.RunUpgradeRequestWithoutPauses200JSONResponse); !ok || got.PauseAfterEachStep || !got.RunsWithoutPauses {
		t.Errorf("a run without pauses for an agent with the word: %+v", w)
	}
}

// A request paused for longer than the bound of a quiet agent, its agent
// away, then resumed or run without pauses: the bound counts from the
// caller's action, so a new session of the agent a minute later is given
// the request, and an agent that never comes back ends it agentLost one
// bound after the action, not at once.
func TestAResumeWithTheAgentAwayCountsFromTheResume(t *testing.T) {
	for _, how := range []string{"resume", "runWithoutPauses"} {
		act := func(t *testing.T, f *stepFixture) {
			switch how {
			case "resume":
				resp, err := f.s.ResumeUpgradeRequest(f.ctx, server.ResumeUpgradeRequestRequestObject{ClusterId: "cl-1", Id: f.id})
				if err != nil {
					t.Fatal(err)
				}
				if v, ok := resp.(server.ResumeUpgradeRequest200JSONResponse); !ok || v.State != server.UpgradeRunning {
					t.Fatalf("the resume: %+v", resp)
				}
			default:
				resp, err := f.s.RunUpgradeRequestWithoutPauses(f.ctx, server.RunUpgradeRequestWithoutPausesRequestObject{ClusterId: "cl-1", Id: f.id})
				if err != nil {
					t.Fatal(err)
				}
				if v, ok := resp.(server.RunUpgradeRequestWithoutPauses200JSONResponse); !ok || v.State != server.UpgradeRunning {
					t.Fatalf("the run without pauses: %+v", resp)
				}
			}
		}
		t.Run(how+", the agent comes back", func(t *testing.T) {
			f := newStepFixture(t)
			f.paused()
			f.clock = f.clock.Add(time.Hour)
			f.sweep()
			if v := f.view(); v.State != server.UpgradePaused {
				t.Fatalf("after an hour paused: %+v", v)
			}
			act(t, f)
			f.clock = f.clock.Add(time.Minute)
			f.hello(true)
			offer, _ := f.poll()
			if r := f.row(); r.State == string(server.UpgradeFailed) {
				t.Fatalf("the request failed %s a minute after the action", r.Reason.String)
			}
			if offer == nil {
				t.Errorf("the new session was not given the request")
			}
		})
		t.Run(how+", the agent stays away", func(t *testing.T) {
			f := newStepFixture(t)
			f.paused()
			f.clock = f.clock.Add(time.Hour)
			at := f.clock
			act(t, f)
			f.clock = f.clock.Add(ApplyLost - time.Second)
			f.sweep()
			if r := f.row(); r.State == string(server.UpgradeFailed) {
				t.Fatalf("the request failed %s before the bound after the action", r.Reason.String)
			}
			f.clock = f.clock.Add(2 * time.Second)
			f.sweep()
			r := f.row()
			if r.State != string(server.UpgradeFailed) || r.Reason.String != string(server.UpgradeReasonAgentLost) {
				t.Fatalf("one bound after the action: %s %s", r.State, r.Reason.String)
			}
			if end := store.Time(r.EndedAt.Int64); !end.Equal(at.Add(ApplyLost)) {
				t.Errorf("ended at %s, want %s", end, at.Add(ApplyLost))
			}
		})
	}
}

// A paused request is given to a session that never reports; an hour
// later a caller resumes it, and a minute later another session comes: it
// is given the request, and its first report does not find it ended
// agentLost.
func TestAResumeAfterATakeoverNeverReportedIsNotLost(t *testing.T) {
	f := newStepFixture(t)
	f.paused()
	f.clock = f.clock.Add(3 * time.Minute)
	f.hello(true)
	if o, _ := f.poll(); o == nil || !o.GetTakeover() {
		t.Fatalf("the second session was not given the takeover: %v", o)
	}
	f.clock = f.clock.Add(time.Hour)
	f.sweep()
	if v := f.view(); v.State != server.UpgradePaused {
		t.Fatalf("after an hour paused: %+v", v)
	}
	resp, err := f.s.ResumeUpgradeRequest(f.ctx, server.ResumeUpgradeRequestRequestObject{ClusterId: "cl-1", Id: f.id})
	if err != nil {
		t.Fatal(err)
	}
	if v, ok := resp.(server.ResumeUpgradeRequest200JSONResponse); !ok || v.State != server.UpgradeRunning {
		t.Fatalf("the resume: %+v", resp)
	}
	f.clock = f.clock.Add(time.Minute)
	f.hello(true)
	if o, _ := f.poll(); o == nil {
		t.Fatalf("the third session was not given the request; row: %+v", f.row())
	}
	f.rev = 0
	if _, _, _, err := f.report(linkv1alpha1.UpgradePhase_UPGRADE_PHASE_RUNNING, "pending", nil); err != nil {
		t.Fatal(err)
	}
	if r := f.row(); r.State == string(server.UpgradeFailed) {
		t.Errorf("the request failed %s a minute after the resume", r.Reason.String)
	}
}

// A paused request taken over by a session that never reported, then
// taken over again an hour later: the quiet bound of a cancel asked then
// counts from the second takeover, not from the first, so the request is
// not ended agentLost while the session that holds it now has had no time
// to report.
func TestACancelAfterTwoTakeoversOfAPauseIsNotLost(t *testing.T) {
	f := newStepFixture(t)
	f.paused()
	f.clock = f.clock.Add(3 * time.Minute)
	f.hello(true)
	if o, _ := f.poll(); o == nil || !o.GetTakeover() {
		t.Fatalf("the second session was not given the takeover: %v", o)
	}
	f.clock = f.clock.Add(time.Hour)
	f.hello(true)
	if o, _ := f.poll(); o == nil || !o.GetTakeover() {
		t.Fatalf("the third session was not given the takeover: %v", o)
	}
	if _, err := f.s.CancelUpgradeRequest(f.ctx, server.CancelUpgradeRequestRequestObject{ClusterId: "cl-1", Id: f.id}); err != nil {
		t.Fatal(err)
	}
	f.clock = f.clock.Add(time.Minute)
	f.sweep()
	if r := f.row(); r.State == string(server.UpgradeFailed) {
		t.Errorf("the request failed %s a minute after the third session took it over", r.Reason.String)
	}
}
