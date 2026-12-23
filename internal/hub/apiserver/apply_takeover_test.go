package apiserver

import (
	"context"
	"log/slog"
	"path/filepath"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/hub/events"
	"github.com/minosfleet/minosd/internal/intent"
	"github.com/minosfleet/minosd/internal/link/linkv1alpha1"
	"github.com/minosfleet/minosd/internal/store"
	"github.com/minosfleet/minosd/internal/store/sqlite"
)

// takeoverFixture is a manage cluster with a request given in session 1
// and reported running there.
type takeoverFixture struct {
	t     *testing.T
	s     *Server
	db    store.Store
	link  *ApplyLink
	clock time.Time
	id    string
}

func newTakeoverFixture(t *testing.T) *takeoverFixture {
	t.Helper()
	ctx := context.Background()
	db, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "minosd.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	f := &takeoverFixture{t: t, db: db, link: &ApplyLink{}, clock: time.Date(2026, 12, 12, 20, 0, 0, 0, time.UTC)}
	text := "machine:\n  nodeLabels:\n    example.com/apply: \"1\"\n"
	f.write(func(q store.Queries) error {
		if err := q.InsertCluster(ctx, store.Cluster{ID: "cl-1", Name: "one", Etag: "e", CreatedAt: store.Micros(f.clock), AttachmentState: "connected"}); err != nil {
			return err
		}
		if _, err := q.SetClusterApply(ctx, "cl-1", store.ApplyOnRequest); err != nil {
			return err
		}
		if _, err := q.SetClusterAgentMode(ctx, "cl-1", store.AgentManage, true, 0, 0, 0); err != nil {
			return err
		}
		return q.PutClusterIntent(ctx, store.ClusterIntent{ClusterID: "cl-1", ID: "in-1", Patches: text, Version: 1, Digest: intent.Digest(text), SavedByKind: "anonymous", Etag: "e"})
	})
	f.s, err = New(Options{PatchesStart: true, Store: db, Events: events.NewLog(100), Auth: noRevalidate{}, Log: slog.New(slog.DiscardHandler), AgentStale: time.Minute, AgentSilence: 2 * time.Minute, GroupsMaxAge: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	f.s.now = func() time.Time { return f.clock }
	created, err := f.s.CreateApplyRequest(ctx, server.CreateApplyRequestRequestObject{ClusterId: "cl-1", Body: &server.ApplyRequestCreate{IntentVersion: 1}})
	if err != nil {
		t.Fatal(err)
	}
	r, ok := created.(server.CreateApplyRequest201JSONResponse)
	if !ok {
		t.Fatalf("create: %T", created)
	}
	f.id = r.Body.Id
	if o := f.offer(1); o == nil {
		t.Fatal("the request was not offered in session 1")
	}
	f.report(1, "applying")
	return f
}

func (f *takeoverFixture) write(fn func(q store.Queries) error) {
	f.t.Helper()
	if err := f.db.Write(context.Background(), fn); err != nil {
		f.t.Fatal(err)
	}
}

func (f *takeoverFixture) offer(epoch int64) (o *linkv1alpha1.ApplyOffer) {
	f.t.Helper()
	f.write(func(q store.Queries) (err error) {
		o, _, err = f.link.Offer(context.Background(), q, "cl-1", epoch, f.clock)
		return err
	})
	return o
}

func (f *takeoverFixture) takeover(epoch int64) (o *linkv1alpha1.ApplyOffer) {
	f.t.Helper()
	f.write(func(q store.Queries) (err error) {
		o, _, err = f.link.Takeover(context.Background(), q, "cl-1", epoch, f.clock)
		return err
	})
	return o
}

func (f *takeoverFixture) report(epoch uint64, state string) {
	f.t.Helper()
	f.clock = f.clock.Add(time.Second)
	at := store.Micros(f.clock)
	p := &linkv1alpha1.ApplyProgressRequest{Epoch: epoch, Stream: "s", Request: f.id, Phase: linkv1alpha1.ApplyPhase_APPLY_PHASE_RUNNING,
		Machines: []*linkv1alpha1.MachineStep{{Machine: "10.5.0.2", ControlPlane: true, State: state, StartedMicros: at,
			Steps: []*linkv1alpha1.ApplyLogStep{{Step: "sentTry", Outcome: "done", AtMicros: at, Seconds: 600}}}}}
	f.write(func(q store.Queries) error {
		_, _, _, err := f.link.Progress(context.Background(), q, "cl-1", p, f.clock)
		return err
	})
}

func (f *takeoverFixture) state() (server.ApplyRequestState, string) {
	f.t.Helper()
	got, err := f.s.GetApplyRequest(context.Background(), server.GetApplyRequestRequestObject{ClusterId: "cl-1", Id: f.id})
	if err != nil {
		f.t.Fatal(err)
	}
	v := got.(server.GetApplyRequest200JSONResponse)
	reason := ""
	if v.Reason != nil {
		reason = string(*v.Reason)
	}
	return v.State, reason
}

// The next session is given the running request once, with the last
// report; given again only while nothing of it was heard; never to the
// session that runs it, and never through Offer.
func TestARunningRequestIsGivenToTheNextSession(t *testing.T) {
	f := newTakeoverFixture(t)
	if o := f.takeover(1); o != nil {
		t.Fatalf("the session that runs the request was given it over: %+v", o)
	}
	if o := f.offer(2); o != nil {
		t.Fatalf("a running request was offered as a fresh one: %+v", o)
	}
	f.clock = f.clock.Add(30 * time.Second)
	o := f.takeover(2)
	if o == nil || !o.GetTakeover() || o.GetRequest() != f.id || len(o.GetLast()) != 1 {
		t.Fatalf("the takeover: %+v", o)
	}
	m := o.GetLast()[0]
	if m.GetMachine() != "10.5.0.2" || m.GetState() != "applying" || !m.GetControlPlane() || len(m.GetSteps()) != 1 ||
		m.GetSteps()[0].GetStep() != "sentTry" || m.GetSteps()[0].GetSeconds() != 600 || m.GetSteps()[0].GetAtMicros() == 0 {
		t.Errorf("the last report: %+v", m)
	}
	// Its answer may have been lost: asked again before anything was
	// heard, it is given again.
	if o := f.takeover(2); o == nil || !o.GetTakeover() {
		t.Errorf("not given again before it was heard: %+v", o)
	}
	f.report(2, "confirmed")
	if o := f.takeover(2); o != nil {
		t.Errorf("given again after it was heard: %+v", o)
	}
	if st, _ := f.state(); st != server.ApplyRunning {
		t.Errorf("the request is %s", st)
	}
}

// A request canceled while its session was gone ends canceled at the
// takeover; nothing is given.
func TestACanceledRequestEndsAtTheTakeover(t *testing.T) {
	f := newTakeoverFixture(t)
	if _, err := f.s.CancelApplyRequest(context.Background(), server.CancelApplyRequestRequestObject{ClusterId: "cl-1", Id: f.id}); err != nil {
		t.Fatal(err)
	}
	if o := f.takeover(2); o != nil {
		t.Fatalf("a canceled request was given over: %+v", o)
	}
	if st, why := f.state(); st != server.ApplyCanceled || why != string(server.ApplyReasonCanceled) {
		t.Errorf("the request is %s %s", st, why)
	}
}

// A request whose intent is no longer the cluster's fails at the takeover:
// nothing is given.
func TestARequestOfAnIntentReplacedFailsAtTheTakeover(t *testing.T) {
	f := newTakeoverFixture(t)
	text := "machine:\n  nodeLabels:\n    example.com/apply: \"2\"\n"
	f.write(func(q store.Queries) error {
		return q.PutClusterIntent(context.Background(), store.ClusterIntent{ClusterID: "cl-1", ID: "in-1", Patches: text, Version: 2, Digest: intent.Digest(text), SavedByKind: "anonymous", Etag: "e2"})
	})
	if o := f.takeover(2); o != nil {
		t.Fatalf("a request of a replaced intent was given over: %+v", o)
	}
	if st, _ := f.state(); st != server.ApplyFailed {
		t.Errorf("the request is %s", st)
	}
}

// An observe agent is given nothing to take over.
func TestAnObserveAgentIsGivenNoTakeover(t *testing.T) {
	f := newTakeoverFixture(t)
	f.write(func(q store.Queries) error {
		_, err := q.SetClusterAgentMode(context.Background(), "cl-1", store.AgentObserve, true, 0, 0, 0)
		return err
	})
	if o := f.takeover(2); o != nil {
		t.Fatalf("an observe agent was given a takeover: %+v", o)
	}
}

// The bound of a quiet agent counts again from a move only for a session
// that reported: a session that keeps asking and never reports, or a run
// of sessions that never report, keep the request open no longer than
// the bound from the last report.
func TestATakeoverNeverReportedGivesNoMoreTime(t *testing.T) {
	f := newTakeoverFixture(t)
	f.clock = f.clock.Add(time.Minute)
	if o := f.takeover(2); o == nil {
		t.Fatal("no takeover")
	}
	moved := f.clock
	for i := range 8 {
		f.clock = f.clock.Add(time.Minute)
		if o := f.takeover(int64(2 + i%3)); o == nil {
			t.Fatalf("not given at minute %d", i+1)
		}
	}
	f.clock = moved.Add(ApplyLost - time.Second)
	if st, _ := f.state(); st != server.ApplyRunning {
		t.Fatalf("ended before its bound: %s", st)
	}
	f.clock = moved.Add(ApplyLost)
	if st, why := f.state(); st != server.ApplyFailed || why != string(server.ApplyReasonAgentLost) {
		t.Errorf("a request no session reported is %s %s past the bound from its move", st, why)
	}
}

// A session that takes a request over and reaches no machine reports none:
// its first report, and its end when it is refused. What the earlier
// session said of the machines stays, so that the apply can be reverted,
// and a later one is reverted to the version this one left, not to an
// older one.
func TestAReportThatNamesNoMachineKeepsWhatIsKnown(t *testing.T) {
	// Versions 1 and 2, both applied, the second a minute after.
	h, _ := revertHubOf(t, 0, func(h *chosenHub, _ map[string]string) { h.clock = h.clock.Add(time.Minute) }, confirmedSteps())
	save := func(v int64, text string) string {
		t.Helper()
		h.clock = h.clock.Add(time.Minute)
		resp, err := h.s.ReplaceClusterIntent(h.ctx, server.ReplaceClusterIntentRequestObject{ClusterId: "cl-1",
			Params: server.ReplaceClusterIntentParams{IfMatch: h.etag()}, Body: &server.ReplaceClusterIntentJSONRequestBody{Patches: ptr(text)}})
		if err != nil {
			t.Fatal(err)
		}
		if _, ok := resp.(server.ReplaceClusterIntent200JSONResponse); !ok {
			t.Fatalf("version %d was not saved: %#v", v, resp)
		}
		return h.made(h.createVersion(v)).Id
	}
	report := func(id string, phase linkv1alpha1.ApplyPhase, refused string, ms []*linkv1alpha1.MachineStep) {
		t.Helper()
		h.clock = h.clock.Add(time.Second)
		if err := h.progress(&linkv1alpha1.ApplyProgressRequest{Epoch: 1, Stream: "s", Request: id, Phase: phase, Refused: refused, Machines: ms}); err != nil {
			t.Fatal(err)
		}
	}
	earlier := func(id string) int64 {
		t.Helper()
		resp := h.revert(id, true)
		dry, ok := resp.(server.RevertClusterIntent200JSONResponse)
		if !ok {
			t.Fatalf("the revert's dry run: %#v", resp)
		}
		return dry.Body.EarlierVersion
	}

	third := save(3, "machine:\n  nodeLabels:\n    example.com/apply: \"3\"\n")
	h.offer()
	report(third, linkv1alpha1.ApplyPhase_APPLY_PHASE_RUNNING, "", confirmedSteps())
	report(third, linkv1alpha1.ApplyPhase_APPLY_PHASE_RUNNING, "", nil)
	report(third, linkv1alpha1.ApplyPhase_APPLY_PHASE_ENDED, "unreachable", nil)
	got := h.read(third)
	if got.State != server.ApplyFailed || got.Reason == nil || *got.Reason != server.ApplyReasonUnreachable {
		t.Errorf("the request ended %s", got.State)
	}
	if len(got.Machines) != 2 || got.Machines[0].State != server.MachineApplyConfirmed {
		t.Errorf("the machines confirmed before are no longer in the record: %+v", got.Machines)
	}
	if v := earlier(third); v != 2 {
		t.Errorf("the apply of version 3 is reverted to %d, want 2", v)
	}
	fourth := save(4, "machine:\n  nodeLabels:\n    example.com/apply: \"4\"\n")
	h.endConfirmed(fourth)
	if v := earlier(fourth); v != 3 {
		t.Errorf("the apply of version 4 is reverted to %d, but the machines held 3", v)
	}
}

// A run the hub stopped because a new version was saved says so: the
// machine called off is not a machine that did not take the change. A
// machine that failed by itself, a cancel and an intent still the cluster's
// each keep their own reason.
func TestARunStoppedByASaveSaysTheIntentChanged(t *testing.T) {
	step := func(machine, state, reason string) *linkv1alpha1.MachineStep {
		return &linkv1alpha1.MachineStep{Machine: machine, ControlPlane: true, State: state, Reason: reason}
	}
	kept, off := step("10.5.0.2", "confirmed", ""), step("10.5.0.3", "rolledBack", "canceled")
	for _, tc := range []struct {
		name          string
		saved, cancel bool
		steps         []*linkv1alpha1.MachineStep
		state         server.ApplyRequestState
		reason        server.ApplyRequestReason
	}{
		{"called off by the save", true, false, []*linkv1alpha1.MachineStep{kept, off, step("10.5.0.4", "skipped", "canceled")}, server.ApplyFailed, server.ApplyReasonIntentChanged},
		{"nothing saved", false, false, []*linkv1alpha1.MachineStep{kept, off}, server.ApplyFailed, server.ApplyReasonMachineNotConfirmed},
		{"a machine lost its answer too", true, false, []*linkv1alpha1.MachineStep{step("10.5.0.2", "rolledBack", "answerLost"), off}, server.ApplyFailed, server.ApplyReasonMachineNotConfirmed},
		{"a machine's configuration unknown", true, false, []*linkv1alpha1.MachineStep{kept, step("10.5.0.3", "failed", "canceled")}, server.ApplyFailed, server.ApplyReasonMachineNotConfirmed},
		{"halted by a machine, not by the save", true, false, []*linkv1alpha1.MachineStep{step("10.5.0.2", "rolledBack", "gatesFailed"), step("10.5.0.3", "skipped", "halted")}, server.ApplyFailed, server.ApplyReasonMachineNotConfirmed},
		{"canceled by a person as well", true, true, []*linkv1alpha1.MachineStep{kept, off}, server.ApplyCanceled, server.ApplyReasonCanceled},
		{"done before it heard", true, false, []*linkv1alpha1.MachineStep{kept}, server.ApplyDone, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newTakeoverFixture(t)
			if tc.saved {
				text := "machine:\n  nodeLabels:\n    example.com/apply: \"2\"\n"
				f.write(func(q store.Queries) error {
					return q.PutClusterIntent(context.Background(), store.ClusterIntent{ClusterID: "cl-1", ID: "in-1", Patches: text, Version: 2, Digest: intent.Digest(text), SavedByKind: "anonymous", Etag: "e2"})
				})
			}
			if tc.cancel {
				if _, err := f.s.CancelApplyRequest(context.Background(), server.CancelApplyRequestRequestObject{ClusterId: "cl-1", Id: f.id}); err != nil {
					t.Fatal(err)
				}
			}
			f.clock = f.clock.Add(time.Second)
			f.write(func(q store.Queries) error {
				_, _, _, err := f.link.Progress(context.Background(), q, "cl-1", &linkv1alpha1.ApplyProgressRequest{Epoch: 1, Stream: "s", Request: f.id,
					Phase: linkv1alpha1.ApplyPhase_APPLY_PHASE_ENDED, Machines: tc.steps}, f.clock)
				return err
			})
			if st, why := f.state(); st != tc.state || why != string(tc.reason) {
				t.Errorf("the request ended %s %q, want %s %q", st, why, tc.state, tc.reason)
			}
		})
	}
}
