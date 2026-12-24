package apiserver

import (
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/api/server"
	intent "github.com/minosfleet/minosd/internal/intent/intentview"
	"github.com/minosfleet/minosd/internal/link/content"
	"github.com/minosfleet/minosd/internal/link/linkv1alpha1"
	"github.com/minosfleet/minosd/internal/store"
)

// The hub's own fences around what an agent is given: one upgrade and one
// apply are in one session's hands. The agent refuses most of it itself; the
// hub does not count on that.

// running is a request the fixture's session took and reports.
func (f *upFixture) running() string {
	f.t.Helper()
	id := f.created().Id
	if o := f.offered(); o.GetRequest() != id {
		f.t.Fatalf("the offer: %v", o)
	}
	if known, _, err := f.report(id, 1, upRun, "", "", "pending", ""); err != nil || !known {
		f.t.Fatalf("the report: %v %v", known, err)
	}
	return id
}

// A mark of another cluster's agent, or of a session that does not hold the
// request, is not kept: neither lets a second session begin at once, nor
// takes the mark of the session that does.
func TestOnlyTheHoldingSessionHandsAnUpgradeOver(t *testing.T) {
	f := newUpFixture(t)
	// The second session: the first is an earlier one of the cluster.
	f.hello(true)
	id := f.running()
	stranger := func() {
		f.write(func(q store.Queries) error { return f.link.HandedOver(f.ctx, q, "cl-2", id, f.epoch, f.clock) })
		f.handedOver(id, f.epoch-1)
		f.handedOver(id, f.epoch+1)
	}
	stranger()
	if r, _ := f.stored(id); r.HandedOverEpoch.Valid {
		t.Errorf("a stranger's mark was kept: %v", r.HandedOverEpoch)
	}
	f.handedOver(id, f.epoch)
	stranger()
	if r, _ := f.stored(id); r.HandedOverEpoch != (sql.NullInt64{Int64: f.epoch, Valid: true}) {
		t.Errorf("the holder's mark: %v", r.HandedOverEpoch)
	}
}

// A running upgrade that went quiet is given to a newer session that can run
// it, and to no other: not to an earlier one, and not to one that did not
// say it runs requests in steps.
func TestAnUpgradeIsTakenOverOnlyByANewerSessionThatCanRunIt(t *testing.T) {
	f := newUpFixture(t)
	f.steps = true
	f.hello(true)
	resp := f.createWith(func(b *server.UpgradeRequestCreate) { yes := true; b.PauseAfterEachStep = &yes })
	made, ok := resp.(server.CreateUpgradeRequest201JSONResponse)
	if !ok {
		t.Fatalf("not created: %#v", resp)
	}
	id := made.Body.Id
	if o := f.offered(); o.GetRequest() != id {
		t.Fatalf("the offer: %v", o)
	}
	if _, _, err := f.report(id, 1, upRun, "", "", "pending", ""); err != nil {
		t.Fatal(err)
	}
	held := f.epoch
	f.clock = f.clock.Add(UpgradeTakeoverQuiet + time.Second)

	// An earlier session, its words recorded as if it were the cluster's.
	f.epoch = held - 1
	f.write(func(q store.Queries) error {
		_, err := f.link.Hello(f.ctx, q, "cl-1", f.epoch, true, true, true, true, true, false, f.clock)
		return err
	})
	if o := f.offered(); o != nil {
		t.Errorf("an earlier session took it over: %v", o)
	}
	f.epoch, f.steps = held, false
	f.hello(true)
	if o := f.offered(); o != nil {
		t.Errorf("a session that does not run steps took it over: %v", o)
	}
	if r, _ := f.stored(id); r.State != string(server.UpgradeRunning) || r.SentEpoch.Int64 != held {
		t.Fatalf("after it: %s of session %d", r.State, r.SentEpoch.Int64)
	}
	f.steps = true
	f.hello(true)
	if o := f.offered(); o.GetRequest() != id || !o.GetTakeover() {
		t.Errorf("a newer session that can run it got %v", o)
	}
}

// A cluster whose agent the store says observes is offered no upgrade, also
// in the session that said it runs them.
func TestAnObservingAgentIsOfferedNoUpgrade(t *testing.T) {
	f := newUpFixture(t)
	id := f.created().Id
	mode := func(m string) {
		f.write(func(q store.Queries) error {
			_, err := q.SetClusterAgentMode(f.ctx, "cl-1", m, m == store.AgentManage, 0, 0, 0)
			return err
		})
	}
	mode(store.AgentObserve)
	if o := f.offered(); o != nil {
		t.Errorf("offered: %v", o)
	}
	mode(store.AgentManage)
	if o := f.offered(); o.GetRequest() != id {
		t.Errorf("not offered in the manage mode: %v", o)
	}
}

// A cancel asked after a resume takes the resume with it.
func TestACanceledUpgradeIsNotResumed(t *testing.T) {
	f := newHeldFixture(t, true)
	if err := f.pause(linkv1alpha1.UpgradePausedFor_UPGRADE_PAUSED_FOR_DRAIN_HELD, heldPod()); err != nil {
		t.Fatal(err)
	}
	if _, ok := f.resume().(server.ResumeUpgradeRequest200JSONResponse); !ok {
		t.Fatal("the resume was refused")
	}
	if _, r := f.poll(); r == nil {
		t.Fatal("no resume before the cancel")
	}
	if _, err := f.s.CancelUpgradeRequest(f.ctx, server.CancelUpgradeRequestRequestObject{ClusterId: "cl-1", Id: f.id}); err != nil {
		t.Fatal(err)
	}
	if o, r := f.poll(); r != nil || o != nil {
		t.Errorf("after the cancel: %v, %v", o, r)
	}
}

const fenceApply = "ar-000000000000000000000001"

// An apply request is given to one session of an agent that manages, on the
// intent that was confirmed and with nothing the agent would leave out: each
// row takes one of these away.
func TestAnApplyIsGivenOnlyThroughItsFences(t *testing.T) {
	const untouched = ""
	for name, tc := range map[string]struct {
		request func(r *store.ApplyRequest)
		around  func(f *updFixture, q store.Queries) error
		epoch   int64
		// state and reason of the request afterwards; the state is the one
		// before for untouched.
		state  server.ApplyRequestState
		reason server.ApplyRequestReason
	}{
		"nothing": {epoch: 1, state: server.ApplySent},
		"the agent observes": {epoch: 1, state: untouched, around: func(f *updFixture, q store.Queries) error {
			_, err := q.SetClusterAgentMode(f.ctx, "cl-1", store.AgentObserve, false, 0, 0, 0)
			return err
		}},
		"the owner chose report": {epoch: 1, state: untouched, around: func(f *updFixture, q store.Queries) error {
			_, err := q.SetClusterApply(f.ctx, "cl-1", store.ApplyReport)
			return err
		}},
		"an upgrade is open": {epoch: 1, state: untouched, around: func(f *updFixture, q store.Queries) error {
			return q.InsertUpgradeRequest(f.ctx, store.UpgradeRequest{ID: "up-000000000000000000000001", ClusterID: "cl-1", Kind: string(server.UpgradeKindTalos), ToVersion: "v1.14.7",
				State: string(server.UpgradePending), RequestedByKind: "anonymous", CreatedAt: store.Micros(f.clock), UpdatedAt: store.Micros(f.clock), Machines: "[]", DrainTimeoutSeconds: 600})
		}},
		"sent in another session": {epoch: 2, state: server.ApplyFailed, reason: server.ApplyReasonAgentLost, request: func(r *store.ApplyRequest) {
			r.State, r.SentAt, r.SentEpoch = string(server.ApplySent), sql.NullInt64{Int64: r.CreatedAt, Valid: true}, sql.NullInt64{Int64: 1, Valid: true}
		}},
		"sent, the store names no session": {epoch: 1, state: server.ApplyFailed, reason: server.ApplyReasonAgentLost, request: func(r *store.ApplyRequest) {
			r.State, r.SentAt = string(server.ApplySent), sql.NullInt64{Int64: r.CreatedAt, Valid: true}
		}},
		"canceled after it was sent": {epoch: 1, state: server.ApplyCanceled, reason: server.ApplyReasonCanceled, request: func(r *store.ApplyRequest) {
			r.State, r.SentAt, r.SentEpoch = string(server.ApplySent), sql.NullInt64{Int64: r.CreatedAt, Valid: true}, sql.NullInt64{Int64: 1, Valid: true}
			r.CancelRequested = true
		}},
		"another version": {epoch: 1, state: server.ApplyFailed, reason: server.ApplyReasonIntentChanged, request: func(r *store.ApplyRequest) { r.IntentVersion = 2 }},
		"another text":    {epoch: 1, state: server.ApplyFailed, reason: server.ApplyReasonIntentChanged, request: func(r *store.ApplyRequest) { r.IntentDigest = intent.Digest(updText + "# other\n") }},
		"a text the hub refuses": {epoch: 1, state: server.ApplyFailed, reason: server.ApplyReasonIntentRefused,
			request: func(r *store.ApplyRequest) { r.IntentDigest = intent.Digest(refusedText) },
			around: func(f *updFixture, q store.Queries) error {
				return q.PutClusterIntent(f.ctx, store.ClusterIntent{ClusterID: "cl-1", ID: "in-1", Patches: refusedText, Version: 1, Digest: intent.Digest(refusedText), SavedByKind: "anonymous", Etag: "e"})
			}},
		"chosen machines, an agent that runs every machine": {epoch: 1, state: server.ApplyFailed, reason: server.ApplyReasonAgentCannotChoose,
			request: func(r *store.ApplyRequest) { r.ChosenMachines = store.NullString(ptr(`["10.5.0.2"]`)) },
			around: func(f *updFixture, q store.Queries) error {
				_, err := q.SetClusterAgentMode(f.ctx, "cl-1", store.AgentManage, false, 0, 0, 0)
				return err
			}},
		"a batch, an agent that takes none": {epoch: 1, state: server.ApplyFailed, reason: server.ApplyReasonAgentCannotBatch,
			request: func(r *store.ApplyRequest) { r.WorkersAtOnce = store.NullString(ptr("2")) }},
	} {
		t.Run(name, func(t *testing.T) {
			f := newUpdFixture(t)
			row := store.ApplyRequest{ID: fenceApply, ClusterID: "cl-1", IntentVersion: 1, IntentDigest: intent.Digest(updText),
				State: string(server.ApplyPending), RequestedByKind: "anonymous", CreatedAt: store.Micros(f.clock), UpdatedAt: store.Micros(f.clock), Machines: "[]"}
			if tc.request != nil {
				tc.request(&row)
			}
			var given bool
			var after store.ApplyRequest
			f.write(func(q store.Queries) error {
				if tc.around != nil {
					if err := tc.around(f, q); err != nil {
						return err
					}
				}
				if err := q.InsertApplyRequest(f.ctx, row); err != nil {
					return err
				}
				o, _, err := (&ApplyLink{}).Offer(f.ctx, q, "cl-1", tc.epoch, f.clock)
				if err != nil {
					return err
				}
				given = o != nil
				after, err = q.GetApplyRequest(f.ctx, fenceApply)
				return err
			})
			want := tc.state
			if want == untouched {
				want = server.ApplyRequestState(row.State)
			}
			if given != (tc.state == server.ApplySent) {
				t.Errorf("given: %v", given)
			}
			if after.State != string(want) || after.Reason.String != string(tc.reason) {
				t.Errorf("the request is %s %q, want %s %q", after.State, after.Reason.String, want, tc.reason)
			}
		})
	}
}

// A report of an apply is taken for a request of the agent's own cluster that
// was given to an agent, and it stops the run once the intent it applies is no
// longer the cluster's.
func TestAReportOfAnApplyIsOfARequestThatStands(t *testing.T) {
	f := newUpdFixture(t)
	f.write(func(q store.Queries) error {
		if err := q.InsertCluster(f.ctx, store.Cluster{ID: "cl-2", Name: "two", Etag: "e", CreatedAt: 1, AttachmentState: "connected"}); err != nil {
			return err
		}
		return q.InsertApplyRequest(f.ctx, store.ApplyRequest{ID: fenceApply, ClusterID: "cl-1", IntentVersion: 1, IntentDigest: intent.Digest(updText),
			State: string(server.ApplyPending), RequestedByKind: "anonymous", CreatedAt: store.Micros(f.clock), UpdatedAt: store.Micros(f.clock), Machines: "[]"})
	})
	report := func(clusterID string) (known, stop bool, state string, err error) {
		err = f.db.Write(f.ctx, func(q store.Queries) error {
			known, stop, _, err = (&ApplyLink{}).Progress(f.ctx, q, clusterID, &linkv1alpha1.ApplyProgressRequest{Epoch: 1, Stream: "s", Request: fenceApply,
				Phase:    linkv1alpha1.ApplyPhase_APPLY_PHASE_RUNNING,
				Machines: []*linkv1alpha1.MachineStep{{Machine: "10.5.0.2", ControlPlane: true, State: "applying", StartedMicros: store.Micros(f.clock)}}}, f.clock)
			return err
		})
		f.write(func(q store.Queries) error {
			r, err := q.GetApplyRequest(f.ctx, fenceApply)
			state = r.State
			return err
		})
		return known, stop, state, err
	}
	if _, _, state, err := report("cl-1"); !errors.Is(err, content.ErrRefused) || state != string(server.ApplyPending) {
		t.Errorf("a report of a request never given: %v, the request %s; want a refusal and pending", err, state)
	}
	f.write(func(q store.Queries) error {
		o, _, err := (&ApplyLink{}).Offer(f.ctx, q, "cl-1", 1, f.clock)
		if o == nil {
			t.Error("not given")
		}
		return err
	})
	if known, _, state, err := report("cl-2"); err != nil || known || state != string(server.ApplySent) {
		t.Errorf("a report by another cluster's agent: known %v, %v, the request %s; want it unknown and sent", known, err, state)
	}
	if known, stop, state, err := report("cl-1"); err != nil || !known || stop || state != string(server.ApplyRunning) {
		t.Fatalf("the report: known %v, stop %v, %v, the request %s", known, stop, err, state)
	}
	f.write(func(q store.Queries) error {
		text := updText + "# saved again\n"
		return q.PutClusterIntent(f.ctx, store.ClusterIntent{ClusterID: "cl-1", ID: "in-1", Patches: text, Version: 2, Digest: intent.Digest(text), SavedByKind: "anonymous", Etag: "f"})
	})
	if known, stop, _, err := report("cl-1"); err != nil || !known || !stop {
		t.Errorf("the report after another save: known %v, stop %v, %v; want it stopped", known, stop, err)
	}
}

// refusedText holds a field Talos marks as a secret: a hub of an earlier
// release may have kept it, and this one gives it to nobody.
const refusedText = "machine:\n  token: aaaaaa.bbbbbbbbbbbbbbbb\n"

// A report of an update is taken only in the session the update was given
// in, and a Hello of that same session does not end it: the process that
// took it is not the new one.
func TestAnUpdateIsHeldToTheSessionItWasGivenIn(t *testing.T) {
	f := newUpdFixture(t)
	u := f.create()
	if f.offer(1) != u.Id {
		t.Fatal("not offered")
	}
	f.write(func(q store.Queries) error {
		known, _, err := f.link.Report(f.ctx, q, "cl-1", 2, u.Id, "noRight", f.clock)
		if known {
			t.Error("a report of another session was taken")
		}
		return err
	})
	f.hello(true, updTarget, 1)
	if got := f.read(u.Id); got.State != server.AgentUpdateSent || got.Reason != nil {
		t.Fatalf("after another session's report and the same session's Hello: %+v", got)
	}
	f.hello(true, updTarget, 2)
	if got := f.read(u.Id); got.State != server.AgentUpdateDone {
		t.Errorf("after the new session's Hello: %+v", got)
	}
}
