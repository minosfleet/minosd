package apiserver

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/auth"
	"github.com/minosfleet/minosd/internal/link/linkv1alpha1"
	"github.com/minosfleet/minosd/internal/store"
)

// wait reports the machine as waiting for the holds in its drain.
func (f *heldFixture) wait(takes bool, deleted []string, holds ...*linkv1alpha1.DrainHold) {
	f.t.Helper()
	f.rev++
	m := &linkv1alpha1.UpgradeMachineStep{Machine: stepMachine, ControlPlane: true, State: "draining", Reason: "cordonedByRun", Holds: holds, DeletedPods: deleted}
	if len(holds) > 0 {
		m.HeldUntilMicros, m.TakesPicks = f.clock.Add(5*time.Minute).UnixMicro(), takes
	}
	req := &linkv1alpha1.UpgradeProgressRequest{Epoch: uint64(f.epoch), Stream: "s1", Request: f.id, Phase: linkv1alpha1.UpgradePhase_UPGRADE_PHASE_RUNNING,
		Revision: f.rev, Machines: []*linkv1alpha1.UpgradeMachineStep{m}}
	f.write(func(q store.Queries) error {
		_, _, _, _, err := f.link.Progress(f.ctx, q, "cl-1", req, f.clock)
		return err
	})
}

func (f *heldFixture) deleteNow(pods ...server.PodPick) server.DeleteHeldPodsResponseObject {
	f.t.Helper()
	op := asOperator(f.ctx)
	resp, err := f.s.DeleteHeldPods(op, server.DeleteHeldPodsRequestObject{ClusterId: "cl-1", Id: f.id, Body: &server.DeleteHeldPodsJSONRequestBody{Pods: pods}})
	if err != nil {
		f.t.Fatal(err)
	}
	return resp
}

// asOperator is a call of the cluster's operator.
func asOperator(ctx context.Context) context.Context {
	return auth.WithPrincipal(ctx, &auth.Principal{Kind: auth.KindUser, UserID: "us-op", Grants: []auth.Grant{{Role: auth.Operator, Clusters: []string{"cl-1"}}}})
}

func waitConflict(resp server.DeleteHeldPodsResponseObject) server.UpgradeConflict {
	if p, ok := resp.(server.DeleteHeldPods409ApplicationProblemPlusJSONResponse); ok {
		return p.Conflict
	}
	return ""
}

// given are the picks the agent's next poll is given.
func (f *heldFixture) given() (picks []*linkv1alpha1.HeldPodPick) {
	f.t.Helper()
	f.write(func(q store.Queries) error {
		_, resume, p, _, err := f.link.Offer(f.ctx, q, "cl-1", f.epoch, f.clock)
		if resume != nil {
			f.t.Errorf("a resume of a request that is not paused: %v", resume)
		}
		picks = p.GetPicks()
		return err
	})
	return picks
}

func (f *heldFixture) podEntries() (n int) {
	f.t.Helper()
	f.write(func(q store.Queries) error {
		entries, err := q.ListAuditEvents(f.ctx, store.AuditFromStart(false, 100))
		for _, e := range entries {
			if e.Action == auditPodDelete && e.ActorID.String == "us-op" && strings.Contains(e.Reason.String, "istiod-7d9f8-x2x on "+stepMachine) {
				n++
			}
		}
		return err
	})
	return n
}

var istiodPick = server.PodPick{Namespace: "istio-system", Pod: "istiod-7d9f8-x2x", PodUid: heldUID}

// A pod picked while the request waits for it is given to the agent on each
// poll until the agent no longer says it held, kept with who and when,
// audited once, and said deleted once the agent says so. The request never
// pauses.
func TestAPickDuringTheWaitReachesTheAgent(t *testing.T) {
	f := newHeldFixture(t, true)
	f.wait(true, nil, heldPod())
	if v := f.view(); v.Machines[0].TakesPicks == nil || !*v.Machines[0].TakesPicks {
		t.Fatalf("the wait does not say that it takes picks: %+v", v.Machines[0])
	}
	if got := f.given(); len(got) != 0 {
		t.Fatalf("given before a pick: %v", got)
	}
	for range 2 {
		// The same request twice changes nothing the second time.
		r, ok := f.deleteNow(istiodPick).(server.DeleteHeldPods200JSONResponse)
		if !ok || r.State != server.UpgradeRunning || r.PodDeletions == nil || len(*r.PodDeletions) != 1 {
			t.Fatalf("the pick: %+v", r)
		}
		if d := (*r.PodDeletions)[0]; d.Waits == nil || !*d.Waits || d.DeletedAt != nil || d.Machine != stepMachine || d.By.Id == nil || *d.By.Id != "us-op" {
			t.Fatalf("the record: %+v", d)
		}
	}
	if n := f.podEntries(); n != 1 {
		t.Errorf("audited %d times", n)
	}
	for range 2 {
		if got := f.given(); len(got) != 1 || got[0].GetMachine() != stepMachine || got[0].GetPod().GetUid() != heldUID ||
			got[0].GetPod().GetNamespace() != "istio-system" || got[0].GetPod().GetName() != "istiod-7d9f8-x2x" {
			t.Fatalf("given: %v", got)
		}
	}
	// The agent took it: it no longer says the pod held, and has not deleted
	// it yet.
	f.wait(true, nil)
	if got := f.given(); len(got) != 0 {
		t.Errorf("given while the agent holds nothing: %v", got)
	}
	f.wait(true, []string{heldUID, otherUID})
	if got := f.given(); len(got) != 0 {
		t.Errorf("given after the agent deleted it: %v", got)
	}
	v := f.view()
	if d := (*v.PodDeletions)[0]; len(*v.PodDeletions) != 1 || d.DeletedAt == nil || d.Waits != nil {
		t.Errorf("after the deletion: %+v", *v.PodDeletions)
	}
	first := *(*v.PodDeletions)[0].DeletedAt
	f.clock = f.clock.Add(time.Minute)
	f.wait(true, []string{heldUID})
	if d := (*f.view().PodDeletions)[0]; !d.DeletedAt.Equal(first) {
		t.Errorf("the time of the deletion moved: %v, then %v", first, d.DeletedAt)
	}
}

// What the running request does not wait for is not deleted for it.
func TestPicksOutsideTheWaitAreRefused(t *testing.T) {
	f := newHeldFixture(t, true)
	if c := waitConflict(f.deleteNow(istiodPick)); c != server.UpgradeConflictPodNotHeld {
		t.Errorf("before the agent said anything: %q", c)
	}
	f.wait(true, nil)
	if c := waitConflict(f.deleteNow(istiodPick)); c != server.UpgradeConflictPodNotHeld {
		t.Errorf("while nothing holds: %q", c)
	}
	f.wait(true, nil, heldPod())
	other := istiodPick
	other.PodUid = otherUID
	for name, picks := range map[string][]server.PodPick{"another UID": {other}, "twice": {istiodPick, istiodPick}, "one held, one not": {istiodPick, other}} {
		if c := waitConflict(f.deleteNow(picks...)); c != server.UpgradeConflictPodNotHeld {
			t.Errorf("%s: %q", name, c)
		}
	}
	if got := f.given(); len(got) != 0 || f.podEntries() != 0 {
		t.Errorf("a refused pick was given or audited: %v", got)
	}
	// An agent of an earlier release waits and takes none.
	f.wait(false, nil, heldPod())
	if c := waitConflict(f.deleteNow(istiodPick)); c != server.UpgradeConflictAgentCannotDeletePods {
		t.Errorf("an agent that takes none: %q", c)
	}
	if v := f.view(); v.Machines[0].TakesPicks == nil || *v.Machines[0].TakesPicks {
		t.Errorf("the view: %+v", v.Machines[0])
	}
	// At the pause they go with the resume.
	if err := f.pause(linkv1alpha1.UpgradePausedFor_UPGRADE_PAUSED_FOR_DRAIN_HELD, heldPod()); err != nil {
		t.Fatal(err)
	}
	if c := waitConflict(f.deleteNow(istiodPick)); c != server.UpgradeConflictPodNotHeld {
		t.Errorf("at the pause: %q", c)
	}
}

// A pick does not outlive the wait it was made in: not the pause, whose
// plain resume deletes nothing, and not another session of the agent.
func TestAWaitPickDoesNotOutliveItsWait(t *testing.T) {
	f := newHeldFixture(t, true)
	f.wait(true, nil, heldPod())
	if waitConflict(f.deleteNow(istiodPick)) != "" {
		t.Fatal("refused")
	}
	if err := f.pause(linkv1alpha1.UpgradePausedFor_UPGRADE_PAUSED_FOR_DRAIN_HELD, heldPod()); err != nil {
		t.Fatal(err)
	}
	if d := (*f.view().PodDeletions)[0]; d.Waits != nil || d.DeletedAt != nil {
		t.Errorf("at the pause: %+v", d)
	}
	if _, ok := f.resume().(server.ResumeUpgradeRequest200JSONResponse); !ok {
		t.Fatal("the resume was refused")
	}
	if _, r := f.poll(); len(r.GetDeletePods()) != 0 {
		t.Fatalf("a plain resume gave %v", r)
	}
	f.wait(true, nil, heldPod())
	if got := f.given(); len(got) != 0 {
		t.Fatalf("given again after the pause: %v", got)
	}
	if waitConflict(f.deleteNow(istiodPick)) != "" {
		t.Fatal("a new pick of the new wait was refused")
	}
	f.clock = f.clock.Add(UpgradeTakeoverQuiet + time.Minute)
	f.hello(true)
	if c := waitConflict(f.deleteNow(istiodPick)); c != server.UpgradeConflictPodNotHeld {
		t.Errorf("a pick between the sessions: %q", c)
	}
	if o, _ := f.poll(); !o.GetTakeover() {
		t.Fatalf("not taken over: %v", o)
	}
	if c := waitConflict(f.deleteNow(istiodPick)); c != server.UpgradeConflictPodNotHeld {
		t.Errorf("a pick before the new session said what it waits for: %q", c)
	}
	if v := f.view(); *v.Machines[0].TakesPicks || slices.ContainsFunc(*v.PodDeletions, func(d server.UpgradePodDeletion) bool { return d.Waits != nil }) {
		t.Errorf("the view between the sessions: takes picks %v, %+v", *v.Machines[0].TakesPicks, *v.PodDeletions)
	}
	f.rev = 0
	f.wait(true, nil, heldPod())
	if got := f.given(); len(got) != 0 {
		t.Errorf("another session was given %v", got)
	}
}

// A canceled request, and one that ended, delete nothing.
func TestACanceledRequestDeletesNoPod(t *testing.T) {
	f := newHeldFixture(t, true)
	f.wait(true, nil, heldPod())
	if waitConflict(f.deleteNow(istiodPick)) != "" {
		t.Fatal("refused")
	}
	op := asOperator(f.ctx)
	if _, err := f.s.CancelUpgradeRequest(op, server.CancelUpgradeRequestRequestObject{ClusterId: "cl-1", Id: f.id}); err != nil {
		t.Fatal(err)
	}
	if got := f.given(); len(got) != 0 {
		t.Errorf("given after the cancel: %v", got)
	}
	if v := f.view(); *v.Machines[0].TakesPicks || (*v.PodDeletions)[0].Waits != nil {
		t.Errorf("the view after the cancel: takes picks %v, %+v", *v.Machines[0].TakesPicks, *v.PodDeletions)
	}
	if c := waitConflict(f.deleteNow(istiodPick)); c != server.UpgradeConflictCancelRequested {
		t.Errorf("after the cancel: %q", c)
	}
}

// What a machine says it deleted is recorded for that machine's picks only.
func TestADeletionIsRecordedForItsOwnMachine(t *testing.T) {
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	r := store.UpgradeRequest{}
	if err := setDeletions(&r, []upgradePodDeletion{{Machine: stepMachine, Namespace: "istio-system", Pod: "istiod", PodUID: heldUID, Wait: true}}); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		machine string
		want    bool
	}{{"10.5.0.99", false}, {stepMachine, true}} {
		if err := keepDeleted(&r, []*linkv1alpha1.UpgradeMachineStep{{Machine: c.machine, DeletedPods: []string{heldUID}}}, now); err != nil {
			t.Fatal(err)
		}
		dels, err := upgradeDeletionsOf(r)
		if err != nil || len(dels) != 1 || (dels[0].DeletedAt != 0) != c.want || dels[0].Wait == c.want {
			t.Errorf("said by %s: %+v, %v", c.machine, dels, err)
		}
	}
}
