package apiserver

import (
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/audit"
	"github.com/minosfleet/minosd/internal/auth"
	"github.com/minosfleet/minosd/internal/hub/events"
	"github.com/minosfleet/minosd/internal/link/content"
	"github.com/minosfleet/minosd/internal/link/linkv1alpha1"
	"github.com/minosfleet/minosd/internal/store"
	"github.com/minosfleet/minosd/internal/upgradetargets"
)

const (
	heldUID  = "0b4f3c1e-8a2d-4e55-9c1a-2f6d7e8a9b01"
	otherUID = "0b4f3c1e-8a2d-4e55-9c1a-2f6d7e8a9b02"
)

// heldFixture is a request that asked for no pause, run by an agent whose
// Hello said that it pauses on a held drain.
type heldFixture struct{ *stepFixture }

func newHeldFixture(t *testing.T, holds bool, extra ...string) *heldFixture {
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
	f.steps, f.noHolds = true, !holds
	f.hello(true)
	f.s.audit = audit.NewRecorder(f.db, events.NewLog(100), slog.New(slog.DiscardHandler))
	r := f.created()
	sf := &stepFixture{upFixture: f, id: r.Id}
	if o, _ := sf.poll(); o.GetRequest() != r.Id {
		t.Fatalf("the offer: %v", o)
	}
	return &heldFixture{sf}
}

func heldPod() *linkv1alpha1.DrainHold {
	return &linkv1alpha1.DrainHold{Namespace: "istio-system", Name: "istiod-7d9f8-x2x", Uid: heldUID, Budgets: []string{"istiod"},
		DisruptionsAllowed: 0, CurrentHealthy: 1, DesiredHealthy: 1, ExpectedPods: 1, ControllerKind: "Deployment", ControllerName: "istiod"}
}

// pause reports a pause for a held drain before the machine.
func (f *heldFixture) pause(why linkv1alpha1.UpgradePausedFor, holds ...*linkv1alpha1.DrainHold) error {
	f.t.Helper()
	f.rev++
	req := &linkv1alpha1.UpgradeProgressRequest{Epoch: uint64(f.epoch), Stream: "s1", Request: f.id, Phase: linkv1alpha1.UpgradePhase_UPGRADE_PHASE_PAUSED,
		Revision: f.rev, Next: stepNext, PausedFor: why, Machines: []*linkv1alpha1.UpgradeMachineStep{
			{Machine: stepMachine, ControlPlane: true, State: "pending", Reason: "drainHeld", Holds: holds}}}
	return f.db.Write(f.ctx, func(q store.Queries) error {
		_, _, _, _, err := f.link.Progress(f.ctx, q, "cl-1", req, f.clock)
		return err
	})
}

// heldSource is the client address of the fixture's resumes.
const heldSource = "192.0.2.7"

func (f *heldFixture) resume(picks ...server.PodPick) server.ResumeUpgradeRequestResponseObject {
	f.t.Helper()
	req := server.ResumeUpgradeRequestRequestObject{ClusterId: "cl-1", Id: f.id}
	if picks != nil {
		req.Body = &server.ResumeUpgradeRequestJSONRequestBody{DeletePods: &picks}
	}
	op := auth.WithPrincipal(f.ctx, &auth.Principal{Kind: auth.KindUser, UserID: "us-op", Grants: []auth.Grant{{Role: auth.Operator, Clusters: []string{"cl-1"}}}})
	// The client of the call, as the hub puts it into every request.
	hr := httptest.NewRequest(http.MethodPost, "/", nil)
	hr.RemoteAddr, hr.Header["User-Agent"] = heldSource+":40000", []string{"held-test"}
	op = auth.WithRequestClient(op, hr, nil)
	resp, err := f.s.ResumeUpgradeRequest(op, req)
	if err != nil {
		f.t.Fatal(err)
	}
	return resp
}

func conflictOf(resp server.ResumeUpgradeRequestResponseObject) server.UpgradeConflict {
	if p, ok := resp.(server.ResumeUpgradeRequest409ApplicationProblemPlusJSONResponse); ok {
		return p.Conflict
	}
	return ""
}

// A request that asked for no pause pauses on a held drain: the view says
// why and names the held pods; a resume that picks one of them gives the
// agent the pick, keeps it among the deletions with who and when, and
// audits it.
func TestAHeldDrainPausesAndAPickReachesTheAgent(t *testing.T) {
	f := newHeldFixture(t, true)
	if err := f.pause(linkv1alpha1.UpgradePausedFor_UPGRADE_PAUSED_FOR_DRAIN_HELD, heldPod()); err != nil {
		t.Fatal(err)
	}
	v := f.view()
	if v.State != server.UpgradePaused || v.PausedFor == nil || *v.PausedFor != server.UpgradePausedForDrainHeld {
		t.Fatalf("not paused for a held drain: %+v", v)
	}
	if len(v.Machines) != 1 || v.Machines[0].Holds == nil || len(*v.Machines[0].Holds) != 1 {
		t.Fatalf("the holds: %+v", v.Machines)
	}
	h := (*v.Machines[0].Holds)[0]
	if h.Pod != "istiod-7d9f8-x2x" || h.PodUid != heldUID || h.DisruptionsAllowed == nil || *h.DisruptionsAllowed != 0 ||
		h.ControllerName == nil || *h.ControllerName != "istiod" {
		t.Fatalf("the hold: %+v", h)
	}
	if c := conflictOf(f.resume(server.PodPick{Namespace: "istio-system", Pod: "istiod-7d9f8-x2x", PodUid: otherUID})); c != server.UpgradeConflictPodNotHeld {
		t.Fatalf("a pod not held: %q", c)
	}
	pick := server.PodPick{Namespace: "istio-system", Pod: "istiod-7d9f8-x2x", PodUid: heldUID}
	if c := conflictOf(f.resume(pick, pick)); c != server.UpgradeConflictPodNotHeld {
		t.Fatalf("a pod picked twice: %q", c)
	}
	if _, ok := f.resume(pick).(server.ResumeUpgradeRequest200JSONResponse); !ok {
		t.Fatal("the resume with a held pod was refused")
	}
	_, r := f.poll()
	if r.GetNext().GetMachine() != stepMachine || len(r.GetDeletePods()) != 1 || r.GetDeletePods()[0].GetUid() != heldUID {
		t.Fatalf("the resume given: %v", r)
	}
	v = f.view()
	if v.PodDeletions == nil || len(*v.PodDeletions) != 1 || (*v.PodDeletions)[0].PodUid != heldUID || (*v.PodDeletions)[0].Machine != stepMachine ||
		(*v.PodDeletions)[0].By.Id == nil || *(*v.PodDeletions)[0].By.Id != "us-op" {
		t.Fatalf("the deletions: %+v", v.PodDeletions)
	}
	// Who picked it is read by name, as who asked for the upgrade is.
	f.write(func(q store.Queries) error {
		return q.InsertUser(f.ctx, store.User{ID: "us-op", Issuer: "https://idp.example", Subject: "op", Etag: "e", CreatedAt: store.Micros(f.clock), Email: store.NullString(ptr("op@example.com"))})
	})
	list, err := f.s.ListUpgradeRequests(f.ctx, server.ListUpgradeRequestsRequestObject{ClusterId: "cl-1"})
	if err != nil {
		t.Fatal(err)
	}
	for what, r := range map[string]server.UpgradeRequest{"one request": f.view(), "the list": list.(server.ListUpgradeRequests200JSONResponse).Items[0]} {
		if n := (*r.PodDeletions)[0].By.Name; n == nil || *n != "op@example.com" {
			t.Errorf("%s names who picked the pod %v", what, n)
		}
	}
	var entries []store.AuditEvent
	f.write(func(q store.Queries) (err error) {
		entries, err = q.ListAuditEvents(f.ctx, store.AuditFromStart(false, 10))
		return err
	})
	n := 0
	for _, e := range entries {
		// The entry names the pod and the machine, and who sent the pick from where.
		if e.Action == auditPodDelete && e.ResourceID.String == f.id && strings.Contains(e.Reason.String, "pod istio-system/istiod-7d9f8-x2x on "+stepMachine+", picked to be deleted past its disruption budget") &&
			e.SourceAddress.String == heldSource && e.UserAgent.String == "held-test" {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("audited %d times: %+v", n, entries)
	}
	// The agent went on: the picks are not given again.
	if _, _, _, err := f.report(linkv1alpha1.UpgradePhase_UPGRADE_PHASE_RUNNING, "installing", nil); err != nil {
		t.Fatal(err)
	}
	if r := f.row(); r.ResumePicks.Valid || r.PausedFor.Valid {
		t.Fatalf("kept after the agent went on: %+v %+v", r.ResumePicks, r.PausedFor)
	}
	if v := f.view(); v.PausedFor != nil || v.PodDeletions == nil {
		t.Fatalf("the view after the agent went on: %+v", v)
	}
}

// A plain resume of a held pause carries no picks: the agent waits for
// the budgets again.
func TestAPlainResumeOfAHeldPausePicksNothing(t *testing.T) {
	f := newHeldFixture(t, true)
	if err := f.pause(linkv1alpha1.UpgradePausedFor_UPGRADE_PAUSED_FOR_DRAIN_HELD, heldPod()); err != nil {
		t.Fatal(err)
	}
	if _, ok := f.resume().(server.ResumeUpgradeRequest200JSONResponse); !ok {
		t.Fatal("refused")
	}
	if _, r := f.poll(); r.GetNext().GetMachine() != stepMachine || len(r.GetDeletePods()) != 0 {
		t.Fatalf("the resume: %v", r)
	}
}

// Picks are taken only at a pause for a held drain.
func TestPicksAreRefusedAtAnotherPause(t *testing.T) {
	f := newStepFixture(t)
	f.paused()
	resp, err := f.s.ResumeUpgradeRequest(f.ctx, server.ResumeUpgradeRequestRequestObject{ClusterId: "cl-1", Id: f.id,
		Body: &server.ResumeUpgradeRequestJSONRequestBody{DeletePods: &[]server.PodPick{{Namespace: "a", Pod: "b", PodUid: heldUID}}}})
	if err != nil {
		t.Fatal(err)
	}
	if c := conflictOf(resp); c != server.UpgradeConflictPodNotHeld {
		t.Fatalf("picks at a step's pause: %q", c)
	}
}

// A pause for a held drain from a session that did not say it pauses for
// one is refused, and so is one before a machine the report does not say
// held.
func TestAHeldPauseNeedsTheAgentsWord(t *testing.T) {
	f := newHeldFixture(t, false)
	if err := f.pause(linkv1alpha1.UpgradePausedFor_UPGRADE_PAUSED_FOR_DRAIN_HELD, heldPod()); err == nil {
		t.Fatal("a held pause from an agent that did not say it")
	}
	g := newHeldFixture(t, true)
	g.rev++
	req := &linkv1alpha1.UpgradeProgressRequest{Epoch: uint64(g.epoch), Stream: "s1", Request: g.id, Phase: linkv1alpha1.UpgradePhase_UPGRADE_PHASE_PAUSED,
		Revision: g.rev, Next: stepNext, PausedFor: linkv1alpha1.UpgradePausedFor_UPGRADE_PAUSED_FOR_DRAIN_HELD,
		Machines: []*linkv1alpha1.UpgradeMachineStep{{Machine: stepMachine, ControlPlane: true, State: "pending"}}}
	if err := g.db.Write(g.ctx, func(q store.Queries) error {
		_, _, _, _, err := g.link.Progress(g.ctx, q, "cl-1", req, g.clock)
		return err
	}); err == nil {
		t.Fatal("a held pause before a machine not said held")
	}
}

// A held pause is not ended by "run without pauses": a person decides.
func TestRunWithoutPausesLeavesAHeldPause(t *testing.T) {
	f := newHeldFixture(t, true)
	f.write(func(q store.Queries) error {
		r, err := q.GetUpgradeRequest(f.ctx, f.id)
		if err != nil {
			return err
		}
		r.WithoutPauses = true
		_, err = q.UpdateUpgradeRequest(f.ctx, r)
		return err
	})
	if err := f.pause(linkv1alpha1.UpgradePausedFor_UPGRADE_PAUSED_FOR_DRAIN_HELD, heldPod()); err != nil {
		t.Fatal(err)
	}
	if v := f.view(); v.State != server.UpgradePaused {
		t.Fatalf("a held pause resumed by itself: %s", v.State)
	}
}

// A session that takes the request over is given the picks of machines
// A takeover is given no picks: they were the earlier session's to delete
// at its retry, and the new session pauses again on the held machine. It
// is given the held pods in the machine's last step, and a resume of that
// pause is not a resume past the first worker's pause.
func TestATakeoverIsGivenNoPicksAndTheHolds(t *testing.T) {
	f := newHeldFixture(t, true)
	if err := f.pause(linkv1alpha1.UpgradePausedFor_UPGRADE_PAUSED_FOR_DRAIN_HELD, heldPod()); err != nil {
		t.Fatal(err)
	}
	if _, ok := f.resume(server.PodPick{Namespace: "istio-system", Pod: "istiod-7d9f8-x2x", PodUid: heldUID}).(server.ResumeUpgradeRequest200JSONResponse); !ok {
		t.Fatal("refused")
	}
	if r := f.row(); r.Resumed {
		t.Fatal("a resume of a held pause was taken as the resume after the first worker")
	}
	f.clock = f.clock.Add(UpgradeTakeoverQuiet + time.Minute)
	f.hello(true)
	o, r := f.poll()
	if o.GetRequest() != f.id || !o.GetTakeover() || o.GetResumed() {
		t.Fatalf("the takeover's offer: %v", o)
	}
	if len(r.GetDeletePods()) != 0 {
		t.Fatalf("the takeover was given picks: %v", r)
	}
	if row := f.row(); row.ResumePicks.Valid {
		t.Fatalf("the picks kept after the takeover: %v", row.ResumePicks)
	}
	if len(o.GetLast()) != 1 || len(o.GetLast()[0].GetHolds()) != 1 || o.GetLast()[0].GetHolds()[0].GetUid() != heldUID {
		t.Fatalf("the takeover's last steps: %v", o.GetLast())
	}
}

// Picks are refused once the session that paused is gone and the new
// one did not say it deletes them: no session may be given a pick it
// would not act on. (A request sent to a session that did not say it
// never pauses for a held drain: TestAHeldPauseNeedsTheAgentsWord.)
func TestPicksNeedTheSessionThatPaused(t *testing.T) {
	f := newHeldFixture(t, true)
	if err := f.pause(linkv1alpha1.UpgradePausedFor_UPGRADE_PAUSED_FOR_DRAIN_HELD, heldPod()); err != nil {
		t.Fatal(err)
	}
	f.noHolds = true
	f.hello(true)
	pick := server.PodPick{Namespace: "istio-system", Pod: "istiod-7d9f8-x2x", PodUid: heldUID}
	if c := conflictOf(f.resume(pick)); c != server.UpgradeConflictAgentCannotDeletePods {
		t.Fatalf("picks to an agent that does not delete: %q", c)
	}
}

// A pause on a held drain keeps the resume of the first worker's pause: a
// later takeover is told the run was resumed, and does not pause after
// the first worker again.
func TestAHeldPauseKeepsTheFirstWorkersResume(t *testing.T) {
	f := newHeldFixture(t, true)
	r := f.row()
	r.Resumed = true
	f.write(func(q store.Queries) error {
		_, err := q.UpdateUpgradeRequest(f.ctx, r)
		return err
	})
	if err := f.pause(linkv1alpha1.UpgradePausedFor_UPGRADE_PAUSED_FOR_DRAIN_HELD, heldPod()); err != nil {
		t.Fatal(err)
	}
	if !f.row().Resumed {
		t.Fatal("the held pause forgot the first worker's resume")
	}
	if _, ok := f.resume().(server.ResumeUpgradeRequest200JSONResponse); !ok {
		t.Fatal("refused")
	}
	f.clock = f.clock.Add(UpgradeTakeoverQuiet + time.Minute)
	f.hello(true)
	if o, _ := f.poll(); !o.GetTakeover() || !o.GetResumed() {
		t.Fatalf("the takeover's offer: %v", o)
	}
}

// A paused request taken over by a session that does not pause on held
// drains: its end, the installed held machine ended drainBlocked where it
// stood, is taken, and the request ends; any other move is still refused.
func TestATakeoverWithoutHoldsMayEndTheHeldMachine(t *testing.T) {
	f := newHeldFixture(t, true)
	f.rev++
	req := &linkv1alpha1.UpgradeProgressRequest{Epoch: uint64(f.epoch), Stream: "s1", Request: f.id, Phase: linkv1alpha1.UpgradePhase_UPGRADE_PHASE_PAUSED,
		Revision: f.rev, Next: stepNext, PausedFor: linkv1alpha1.UpgradePausedFor_UPGRADE_PAUSED_FOR_DRAIN_HELD, Machines: []*linkv1alpha1.UpgradeMachineStep{
			{Machine: stepMachine, ControlPlane: true, State: "installed", Reason: "drainHeld", FromVersion: "v1.14.6", Holds: []*linkv1alpha1.DrainHold{heldPod()}}}}
	f.write(func(q store.Queries) error {
		_, _, _, _, err := f.link.Progress(f.ctx, q, "cl-1", req, f.clock)
		return err
	})
	f.clock = f.clock.Add(UpgradeTakeoverQuiet + time.Minute)
	f.noHolds = true
	f.hello(true)
	if o, _ := f.poll(); !o.GetTakeover() {
		t.Fatalf("no takeover: %v", o)
	}
	end := func(state, reason string) error {
		f.rev++
		req := &linkv1alpha1.UpgradeProgressRequest{Epoch: uint64(f.epoch), Stream: "s1", Request: f.id, Phase: linkv1alpha1.UpgradePhase_UPGRADE_PHASE_ENDED,
			Reason: "drainBlocked", Revision: f.rev, Machines: []*linkv1alpha1.UpgradeMachineStep{
				{Machine: stepMachine, ControlPlane: true, State: state, Reason: reason, FromVersion: "v1.14.6"}}}
		return f.db.Write(f.ctx, func(q store.Queries) error {
			_, _, _, _, err := f.link.Progress(f.ctx, q, "cl-1", req, f.clock)
			return err
		})
	}
	if err := end("rebooting", "cordonedByRun"); err == nil {
		t.Fatal("a move other than drainBlocked was taken while paused")
	}
	if err := end("installedNotRebooted", "drainBlocked"); err != nil {
		t.Fatalf("the held machine's end was refused: %v", err)
	}
	if v := f.view(); v.State != server.UpgradeFailed {
		t.Fatalf("the request: %s", v.State)
	}
}

// A pause on a batch whose two machines are held takes picks of either
// machine's holds in one resume, and keeps each deletion with its own
// machine; a pod of a machine the pause does not hold is refused.
func TestOneResumePicksPodsOfEveryHeldMachine(t *testing.T) {
	const second, third = "10.5.0.3", "10.5.0.4"
	f := newHeldFixture(t, true, second, third)
	other := &linkv1alpha1.DrainHold{Namespace: "rook-ceph", Name: "rook-ceph-osd-2-5c9", Uid: otherUID, Budgets: []string{"rook-ceph-osd"},
		DisruptionsAllowed: 0, CurrentHealthy: 3, DesiredHealthy: 3, ExpectedPods: 3}
	stray := &linkv1alpha1.DrainHold{Namespace: "web", Name: "front-1", Uid: "0b4f3c1e-8a2d-4e55-9c1a-2f6d7e8a9b03", Budgets: []string{"front"}}
	f.rev++
	req := &linkv1alpha1.UpgradeProgressRequest{Epoch: uint64(f.epoch), Stream: "s1", Request: f.id, Phase: linkv1alpha1.UpgradePhase_UPGRADE_PHASE_PAUSED,
		Revision: f.rev, Next: stepNext, PausedFor: linkv1alpha1.UpgradePausedFor_UPGRADE_PAUSED_FOR_DRAIN_HELD, Machines: []*linkv1alpha1.UpgradeMachineStep{
			{Machine: stepMachine, State: "pending", Reason: "drainHeld", Holds: []*linkv1alpha1.DrainHold{heldPod()}},
			{Machine: second, State: "pending", Reason: "drainHeld", Holds: []*linkv1alpha1.DrainHold{other}},
			// Not held: its holds, which the agent still says, are not picked.
			{Machine: third, State: "done", Holds: []*linkv1alpha1.DrainHold{stray}},
		}}
	f.write(func(q store.Queries) error {
		_, _, _, _, err := f.link.Progress(f.ctx, q, "cl-1", req, f.clock)
		return err
	})
	if c := conflictOf(f.resume(server.PodPick{Namespace: "web", Pod: "front-1", PodUid: stray.Uid})); c != server.UpgradeConflictPodNotHeld {
		t.Fatalf("a pod no held machine holds: %q", c)
	}
	picks := []server.PodPick{
		{Namespace: "istio-system", Pod: "istiod-7d9f8-x2x", PodUid: heldUID},
		{Namespace: "rook-ceph", Pod: "rook-ceph-osd-2-5c9", PodUid: otherUID},
	}
	if _, ok := f.resume(picks...).(server.ResumeUpgradeRequest200JSONResponse); !ok {
		t.Fatal("the resume with pods of both held machines was refused")
	}
	if _, r := f.poll(); len(r.GetDeletePods()) != 2 {
		t.Fatalf("the resume given: %v", r)
	}
	v := f.view()
	if v.PodDeletions == nil || len(*v.PodDeletions) != 2 {
		t.Fatalf("the deletions: %+v", v.PodDeletions)
	}
	on := map[string]string{}
	for _, d := range *v.PodDeletions {
		on[d.PodUid] = d.Machine
	}
	if on[heldUID] != stepMachine || on[otherUID] != second {
		t.Fatalf("each deletion's machine: %v", on)
	}
}

// The holds a manage agent's snapshot names reach the upgrade targets'
// budgets check, of the machines the view has only; an agent session
// whose Hello did not say that a held drain pauses leaves it unknown.
func TestTheSnapshotsHoldsReachTheBudgetsCheck(t *testing.T) {
	for _, holds := range []bool{true, false} {
		f := newHeldFixture(t, holds)
		clear := func(s string) *linkv1alpha1.ObservedValue {
			return &linkv1alpha1.ObservedValue{Form: &linkv1alpha1.ObservedValue_Clear{Clear: s}}
		}
		hold := func(machine, uid string) *linkv1alpha1.ObservedObject {
			return &linkv1alpha1.ObservedObject{Machine: machine, Kind: content.KindDrainHold, Name: clear(uid), Fields: []*linkv1alpha1.ObservedField{
				{Path: "always", Value: clear("true")}, {Path: "budgets[0]", Value: clear("istiod")},
				{Path: "disruptionsAllowed", Value: clear("0")}, {Path: "namespace", Value: clear("istio-system")}, {Path: "pod", Value: clear("istiod-1")},
			}}
		}
		v := View{Objects: []*linkv1alpha1.ObservedObject{
			{Machine: stepMachine, Kind: content.KindVersion, Fields: []*linkv1alpha1.ObservedField{{Path: "tag", Value: clear("v1.14.5")}}},
			hold(stepMachine, heldUID),
			// Of no machine of the view: no machine is made of it.
			hold("10.9.9.9", otherUID),
		}}
		// Without the mark that the pass read the budgets (an agent of an
		// earlier build that says a held drain pauses), nothing is said.
		if h := HoldsOf("cl-1", v, []string{stepMachine}); h.Read {
			t.Fatal("read without the mark")
		}
		v.Objects = append(v.Objects, &linkv1alpha1.ObservedObject{Kind: content.KindDrainHoldsRead})
		// The budgets could not be read on one machine: that is no
		// problem of the cluster's health.
		v.Problems = []*linkv1alpha1.Problem{{Machine: stepMachine, What: content.KindDrainHold, Code: "too-many"}}
		o, _, err := ObservationOf(f.ctx, "cl-1", v, f.clock)
		if err != nil {
			t.Fatal(err)
		}
		if len(o.Machines) != 1 {
			t.Fatalf("machines %+v", o.Machines)
		}
		for _, c := range o.Health.Conditions {
			if c.Type == "observed" {
				t.Fatalf("a holds problem is a condition of the cluster's health: %+v", c)
			}
		}
		// The hold of no machine of the view is not left out unsaid.
		if o.Holds == nil || !o.Holds.Unread {
			t.Fatalf("holds %+v", o.Holds)
		}
		o.Holds.Unread = false
		// A view of an earlier session, whose Hello may not have said the
		// holds, says nothing of them; the snapshot of this session does.
		o.Holds.Epoch = f.epoch - 1
		f.write(func(q store.Queries) error {
			_, err := WriteObservation(f.ctx, q, "cl-1", o, f.clock)
			return err
		})
		f.s.versions = upgradetargets.Fixed{List: upgradetargets.List{Versions: []string{"v1.14.7"}, Source: server.TalosVersionSourceFile, ListedAt: f.clock}}
		if resp, err := f.s.GetUpgradeTargets(f.ctx, server.GetUpgradeTargetsRequestObject{ClusterId: "cl-1"}); err != nil {
			t.Fatal(err)
		} else if got := resp.(server.GetUpgradeTargets200JSONResponse); got.Budgets.Reason != server.UpgradeCheckReasonBudgetsUnread {
			t.Fatalf("holds of an earlier session: %+v", got.Budgets)
		}
		o.Holds.Epoch = f.epoch
		f.write(func(q store.Queries) error {
			_, err := WriteObservation(f.ctx, q, "cl-1", o, f.clock)
			return err
		})
		f.s.versions = upgradetargets.Fixed{List: upgradetargets.List{Versions: []string{"v1.14.7"}, Source: server.TalosVersionSourceFile, ListedAt: f.clock}}
		resp, err := f.s.GetUpgradeTargets(f.ctx, server.GetUpgradeTargetsRequestObject{ClusterId: "cl-1"})
		if err != nil {
			t.Fatal(err)
		}
		got := resp.(server.GetUpgradeTargets200JSONResponse)
		if !holds {
			if got.Budgets.Reason != server.UpgradeCheckReasonBudgetsUnread || got.BudgetHolds != nil {
				t.Errorf("without the agent's word: %+v %+v", got.Budgets, got.BudgetHolds)
			}
			continue
		}
		if got.Budgets.Result != server.UpgradeCheckWarn || got.Budgets.Reason != server.UpgradeCheckReasonBudgetsHold || got.BudgetHolds == nil || len(*got.BudgetHolds) != 1 {
			t.Fatalf("the budgets check: %+v %+v", got.Budgets, got.BudgetHolds)
		}
		m := (*got.BudgetHolds)[0]
		if m.Machine != stepMachine || len(m.Holds) != 1 || m.Holds[0].PodUid != heldUID || m.Holds[0].DisruptionsAllowed == nil || *m.Holds[0].DisruptionsAllowed != 0 {
			t.Errorf("the holds: %+v", m)
		}
	}
}

// A pause on a held drain says since when, and the bell says it once per
// pause: a report of the same pause again neither moves the time nor rings
// again; a resume clears the time; the next held pause rings again. A
// pause in step mode does not ring.
func TestAHeldPauseSaysSinceWhenAndRingsOnce(t *testing.T) {
	f := newHeldFixture(t, true)
	held := func() int {
		n := 0
		f.write(func(q store.Queries) error {
			rows, err := q.ListNotifications(f.ctx)
			for _, r := range rows {
				if r.Kind == store.NotificationUpgradeHeld && r.UpgradeRequestID.String == f.id {
					n++
				}
			}
			return err
		})
		return n
	}
	if err := f.pause(linkv1alpha1.UpgradePausedFor_UPGRADE_PAUSED_FOR_DRAIN_HELD, heldPod()); err != nil {
		t.Fatal(err)
	}
	since := f.clock
	v := f.view()
	if v.PausedAt == nil || !v.PausedAt.Equal(since) || held() != 1 {
		t.Fatalf("paused at %v, rang %d", v.PausedAt, held())
	}
	f.clock = f.clock.Add(time.Minute)
	if err := f.pause(linkv1alpha1.UpgradePausedFor_UPGRADE_PAUSED_FOR_DRAIN_HELD, heldPod()); err != nil {
		t.Fatal(err)
	}
	if v := f.view(); v.PausedAt == nil || !v.PausedAt.Equal(since) || held() != 1 {
		t.Fatalf("the same pause again: paused at %v, rang %d", v.PausedAt, held())
	}
	if _, ok := f.resume().(server.ResumeUpgradeRequest200JSONResponse); !ok {
		t.Fatal("not resumed")
	}
	if v := f.view(); v.PausedAt != nil {
		t.Fatalf("resumed, still paused at %v", v.PausedAt)
	}
	if _, _, _, err := f.report(linkv1alpha1.UpgradePhase_UPGRADE_PHASE_RUNNING, "pending", nil); err != nil {
		t.Fatal(err)
	}
	f.clock = f.clock.Add(time.Minute)
	if err := f.pause(linkv1alpha1.UpgradePausedFor_UPGRADE_PAUSED_FOR_DRAIN_HELD, heldPod()); err != nil {
		t.Fatal(err)
	}
	if v := f.view(); v.PausedAt == nil || !v.PausedAt.Equal(f.clock) || held() != 2 {
		t.Fatalf("the next held pause: paused at %v, rang %d", v.PausedAt, held())
	}
	// A pause between steps, which a person asked for, does not ring.
	if _, ok := f.resume().(server.ResumeUpgradeRequest200JSONResponse); !ok {
		t.Fatal("not resumed")
	}
	if _, _, _, err := f.report(linkv1alpha1.UpgradePhase_UPGRADE_PHASE_RUNNING, "pending", nil); err != nil {
		t.Fatal(err)
	}
	f.clock = f.clock.Add(time.Minute)
	f.write(func(q store.Queries) error {
		r, err := q.GetUpgradeRequest(f.ctx, f.id)
		if err != nil {
			return err
		}
		r.PauseAfterEachStep = true
		_, err = q.UpdateUpgradeRequest(f.ctx, r)
		return err
	})
	if err := f.pause(linkv1alpha1.UpgradePausedFor_UPGRADE_PAUSED_FOR_STEP); err != nil {
		t.Fatal(err)
	}
	if held() != 2 {
		t.Fatalf("a pause between steps rang: %d", held())
	}
}

// A hold the hub cannot read leaves the budgets unread, not passed; a
// problem of the reading of the whole cluster too.
func TestHoldsTheHubCannotReadAreNotNothingHeld(t *testing.T) {
	clear := func(s string) *linkv1alpha1.ObservedValue {
		return &linkv1alpha1.ObservedValue{Form: &linkv1alpha1.ObservedValue_Clear{Clear: s}}
	}
	ver := &linkv1alpha1.ObservedObject{Machine: stepMachine, Kind: content.KindVersion, Fields: []*linkv1alpha1.ObservedField{{Path: "tag", Value: clear("v1.14.5")}}}
	for name, v := range map[string]View{
		"no names": {Objects: []*linkv1alpha1.ObservedObject{ver, {Machine: stepMachine, Kind: content.KindDrainHold}}},
		"the cluster's reading": {Objects: []*linkv1alpha1.ObservedObject{ver},
			Problems: []*linkv1alpha1.Problem{{What: content.KindDrainHold, Code: "too-many"}}},
	} {
		if h := HoldsOf("cl-1", v, []string{stepMachine}); !h.Unread || len(h.Machines) != 0 {
			t.Errorf("%s: %+v", name, h)
		}
	}
}

// Holds of a snapshot with no mark that its pass read the budgets leave
// the check unknown, also from the session whose Hello said a held drain
// pauses.
func TestHoldsWithoutTheReadMarkSayNothing(t *testing.T) {
	f := newHeldFixture(t, true)
	clear := func(s string) *linkv1alpha1.ObservedValue {
		return &linkv1alpha1.ObservedValue{Form: &linkv1alpha1.ObservedValue_Clear{Clear: s}}
	}
	v := View{Objects: []*linkv1alpha1.ObservedObject{{Machine: stepMachine, Kind: content.KindVersion, Fields: []*linkv1alpha1.ObservedField{{Path: "tag", Value: clear("v1.14.5")}}}}}
	o, _, err := ObservationOf(f.ctx, "cl-1", v, f.clock)
	if err != nil {
		t.Fatal(err)
	}
	o.Holds.Epoch = f.epoch
	f.write(func(q store.Queries) error {
		_, err := WriteObservation(f.ctx, q, "cl-1", o, f.clock)
		return err
	})
	f.s.versions = upgradetargets.Fixed{List: upgradetargets.List{Versions: []string{"v1.14.7"}, Source: server.TalosVersionSourceFile, ListedAt: f.clock}}
	resp, err := f.s.GetUpgradeTargets(f.ctx, server.GetUpgradeTargetsRequestObject{ClusterId: "cl-1"})
	if err != nil {
		t.Fatal(err)
	}
	if got := resp.(server.GetUpgradeTargets200JSONResponse); got.Budgets.Reason != server.UpgradeCheckReasonBudgetsUnread {
		t.Fatalf("no mark: %+v", got.Budgets)
	}
}
