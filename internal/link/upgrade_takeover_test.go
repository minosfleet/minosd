package link

import (
	"context"
	"database/sql"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/hub/apiserver"
	"github.com/minosfleet/minosd/internal/link/linkv1alpha1"
	"github.com/minosfleet/minosd/internal/store"
)

// A second worker, for the pause and for a machine that joins the view.
const upWorker2 = "10.5.0.4"

// startedStep is a step that began a minute before the stand's clock.
func (s *stand) startedStep(machine string, cp bool, state string) *linkv1alpha1.UpgradeMachineStep {
	st := upStep(machine, cp, state)
	st.StartedMicros = s.now().Add(-time.Minute).UnixMicro()
	return st
}

// A request that runs when its session ends is given, as a takeover, to the
// cluster's next session that runs upgrade requests, with the last step of
// each machine; until that session reports it, each of its polls is given
// it again. From the move on, the earlier session's reports change nothing.
func TestARunningUpgradeIsTakenOverByTheNextSession(t *testing.T) {
	s, a, e := givenUpgrade(t, nil)
	rebooting := s.startedStep(upWorker, false, "rebooting")
	if _, _, err := s.upgradeReport(a.id, upgradeOf(e, "s1", upA, upRunning, "", upStep(upCP, true, "done"), rebooting)); err != nil {
		t.Fatal(err)
	}
	before := s.upgradeRow(upA)
	e2 := s.helloUpgrades(a.id, "s1", linkv1alpha1.AgentMode_AGENT_MODE_MANAGE, true).GetEpoch()
	// The earlier session is no longer the active one: its report is fenced.
	if resp, _, err := s.upgradeReport(a.id, upgradeOf(e, "s1", upA, upRunning, "", upStep(upCP, true, "done"), upStep(upWorker, false, "checking"))); err != nil || resp.GetFenced() == nil {
		t.Errorf("a report of the session taken over from: %v, %v", resp, err)
	}
	// Not before the run was quiet for two report periods: the earlier
	// agent process may still be changing a machine. Nothing else is given
	// meanwhile.
	s.advance(apiserver.UpgradeTakeoverQuiet - time.Second)
	if resp, _, err := s.poll(a.id, e2, "s1"); err != nil || resp.GetUpgrade() != nil || resp.GetOffer() != nil || resp.GetUpdate() != nil {
		t.Errorf("given before the run was quiet: %v, %v", resp, err)
	}
	s.advance(time.Second)
	for i := range 2 {
		resp, _, err := s.poll(a.id, e2, "s1")
		o := resp.GetUpgrade()
		if err != nil || o.GetRequest() != upA || o.GetResumed() || !o.GetTakeover() || len(o.GetLast()) != 2 {
			t.Fatalf("poll %d: the takeover: %v, %v", i, resp, err)
		}
		if !slices.Equal(o.GetMachines(), []string{upCP, upWorker}) {
			t.Errorf("poll %d: the takeover's machines %v, want the frozen list", i, o.GetMachines())
		}
		w := o.GetLast()[1]
		if w.GetMachine() != upWorker || w.GetState() != "rebooting" || w.GetStartedMicros() != rebooting.GetStartedMicros() || w.GetFromVersion() != "v1.13.12" ||
			o.GetLast()[0].GetState() != "done" || !o.GetLast()[0].GetControlPlane() {
			t.Errorf("poll %d: the last steps: %v", i, o.GetLast())
		}
	}
	r := s.upgradeRow(upA)
	if r.State != "running" || r.SentEpoch.Int64 != int64(e2) || !r.TakeoverSent || r.Machines != before.Machines {
		t.Errorf("after the takeover: %+v", r)
	}
	resp, _, err := s.upgradeReport(a.id, upgradeOf(e2, "s1", upA, upRunning, "", upStep(upCP, true, "done"), s.startedStep(upWorker, false, "checking")))
	if err != nil || resp.GetTaken() == nil || resp.GetTaken().GetStop() {
		t.Fatalf("the first report of the session that took over: %v, %v", resp, err)
	}
	if r := s.upgradeRow(upA); r.TakeoverSent || !strings.Contains(r.Machines, `"checking"`) {
		t.Errorf("after the first report: %+v", r)
	}
	if resp, _, err := s.poll(a.id, e2, "s1"); err != nil || resp.GetUpgrade() != nil {
		t.Errorf("a takeover given after the session reported: %v, %v", resp, err)
	}
	// The hooks answer a report of the earlier session "unknown" (the
	// agent stops the run) and change nothing, should it reach a hub that
	// still holds that session active.
	kept := s.upgradeRow(upA)
	link := &apiserver.UpgradeLink{}
	var known bool
	s.write(func(ctx context.Context, q store.Queries) (err error) {
		known, _, _, _, err = link.Progress(ctx, q, "cl-1", upgradeOf(e, "s1", upA, upRunning, "", upStep(upCP, true, "done"), upStep(upWorker, false, "done")), s.now())
		return err
	})
	if r := s.upgradeRow(upA); known || r.Machines != kept.Machines || r.UpdatedAt != kept.UpdatedAt {
		t.Errorf("a report of the session taken over from: known %v, %+v", known, r)
	}
}

// A takeover goes only to a later session of the agent that runs upgrade
// requests in the manage mode; a session that does not ends the request
// agentLost (then it holds the cluster, below). While the request is open,
// nothing else is given to the session that took it.
func TestATakeoverGoesOnlyToASessionThatRunsUpgrades(t *testing.T) {
	s, a, e := givenUpgrade(t, nil)
	if _, _, err := s.upgradeReport(a.id, upgradeOf(e, "s1", upA, upRunning, "", upStep(upCP, true, "installing"))); err != nil {
		t.Fatal(err)
	}
	// An apply request and an agent update wait beside it (rows written
	// around the API's refusal, as a hub of an earlier version could).
	s.request("cl-1", reqA)
	s.updateRequest("cl-1", updA)
	e2 := s.helloUpgrades(a.id, "s1", linkv1alpha1.AgentMode_AGENT_MODE_MANAGE, true).GetEpoch()
	s.advance(apiserver.UpgradeTakeoverQuiet)
	resp, _, err := s.poll(a.id, e2, "s1")
	if err != nil || resp.GetUpgrade().GetRequest() != upA {
		t.Fatalf("the takeover, with others waiting: %v, %v", resp, err)
	}
	if _, _, err := s.upgradeReport(a.id, upgradeOf(e2, "s1", upA, upRunning, "", upStep(upCP, true, "installed"))); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if resp, _, err := s.poll(a.id, e2, "s1"); err != nil || resp.GetOffer() != nil || resp.GetChosen() != nil || resp.GetUpdate() != nil || resp.GetUpgrade() != nil {
			t.Errorf("given beside the open request: %v, %v", resp, err)
		}
	}
	// A session in the manage mode that does not say it runs them: the
	// request ends agentLost, and is never given.
	e3 := s.helloUpgrades(a.id, "s1", linkv1alpha1.AgentMode_AGENT_MODE_MANAGE, false).GetEpoch()
	if resp, _, err := s.poll(a.id, e3, "s1"); err != nil || resp.GetUpgrade() != nil {
		t.Errorf("given to a session that does not run upgrades: %v, %v", resp, err)
	}
	if r := s.upgradeRow(upA); r.State != "failed" || r.Reason.String != "agentLost" || r.SentEpoch.Int64 != int64(e2) {
		t.Errorf("after a session that does not run upgrades: %+v", r)
	}
	// Nor, ended, to a later session that runs them.
	e4 := s.helloUpgrades(a.id, "s1", linkv1alpha1.AgentMode_AGENT_MODE_MANAGE, true).GetEpoch()
	if resp, _, err := s.poll(a.id, e4, "s1"); err != nil || resp.GetUpgrade() != nil {
		t.Errorf("an ended request taken over: %v, %v", resp, err)
	}
}

// The bound of a quiet agent still ends a request no session took over.
// A takeover counts it again from the move, once for a session that
// reported: a session given it that never reported gives the next one no
// more time.
func TestTheBoundEndsAnUpgradeNoSessionTookOver(t *testing.T) {
	t.Run("no later session asks", func(t *testing.T) {
		s, a, e := givenUpgrade(t, nil)
		if _, _, err := s.upgradeReport(a.id, upgradeOf(e, "s1", upA, upRunning, "", upStep(upCP, true, "rebooting"))); err != nil {
			t.Fatal(err)
		}
		e2 := s.helloUpgrades(a.id, "s1", linkv1alpha1.AgentMode_AGENT_MODE_MANAGE, true).GetEpoch()
		s.advance(apiserver.ApplyLost)
		if resp, _, err := s.poll(a.id, e2, "s1"); err != nil || resp.GetUpgrade() != nil {
			t.Errorf("taken over past its bound: %v, %v", resp, err)
		}
		if r := s.upgradeRow(upA); r.State != "failed" || r.Reason.String != "agentLost" || r.SentEpoch.Int64 != int64(e) {
			t.Errorf("past its bound: %+v", r)
		}
	})
	t.Run("a session that took it over never reports", func(t *testing.T) {
		s, a, e := givenUpgrade(t, nil)
		if _, _, err := s.upgradeReport(a.id, upgradeOf(e, "s1", upA, upRunning, "", upStep(upCP, true, "rebooting"))); err != nil {
			t.Fatal(err)
		}
		s.advance(5 * time.Minute)
		e2 := s.helloUpgrades(a.id, "s1", linkv1alpha1.AgentMode_AGENT_MODE_MANAGE, true).GetEpoch()
		if resp, _, err := s.poll(a.id, e2, "s1"); err != nil || resp.GetUpgrade().GetRequest() != upA {
			t.Fatalf("the takeover: %v, %v", resp, err)
		}
		moved := s.now()
		s.advance(apiserver.ApplyLost - time.Second)
		e3 := s.helloUpgrades(a.id, "s1", linkv1alpha1.AgentMode_AGENT_MODE_MANAGE, true).GetEpoch()
		if resp, _, err := s.poll(a.id, e3, "s1"); err != nil || resp.GetUpgrade().GetRequest() != upA {
			t.Fatalf("the second takeover: %v, %v", resp, err)
		}
		s.advance(time.Second)
		if resp, _, err := s.poll(a.id, e3, "s1"); err != nil || resp.GetUpgrade() != nil {
			t.Errorf("given past the bound of the first takeover: %v, %v", resp, err)
		}
		r := s.upgradeRow(upA)
		if r.State != "failed" || r.Reason.String != "agentLost" || r.EndedAt.Int64 != store.Micros(moved.Add(apiserver.ApplyLost)) {
			t.Errorf("a takeover nobody reported: %+v", r)
		}
	})
}

// A request the hub ended (agentLost, or a cancel past its bound) after
// the agent began it, without the agent's own end, holds the cluster for
// its drain timeout and the bound of a quiet agent past its end: no apply
// request, agent update or other upgrade request is given until then. The
// agent's own end lets it go at once.
func TestAnUpgradeTheHubEndedHoldsTheCluster(t *testing.T) {
	lostRun := func(t *testing.T) (*stand, agent, uint64, uint64) {
		t.Helper()
		s, a, e := givenUpgrade(t, nil)
		if _, _, err := s.upgradeReport(a.id, upgradeOf(e, "s1", upA, upRunning, "", upStep(upCP, true, "draining"))); err != nil {
			t.Fatal(err)
		}
		// A session that does not run upgrade requests ends it agentLost.
		e2 := s.helloUpgrades(a.id, "s1", linkv1alpha1.AgentMode_AGENT_MODE_MANAGE, false).GetEpoch()
		if r := s.upgradeRow(upA); r.State != "failed" || r.Reason.String != "agentLost" || r.AgentEnded {
			t.Fatalf("not lost: %+v", r)
		}
		return s, a, e, e2
	}
	nothing := func(t *testing.T, s *stand, a agent, e uint64, what string) {
		t.Helper()
		if resp, _, err := s.poll(a.id, e, "s1"); err != nil || resp.GetOffer() != nil || resp.GetChosen() != nil || resp.GetUpdate() != nil || resp.GetUpgrade() != nil {
			t.Errorf("%s: given while a lost run holds the cluster: %v, %v", what, resp, err)
		}
	}
	t.Run("held, then let go past its bound", func(t *testing.T) {
		s, a, _, e2 := lostRun(t)
		s.request("cl-1", reqB)
		s.updateRequest("cl-1", updA)
		nothing(t, s, a, e2, "an apply request")
		hold := 600*time.Second + apiserver.ApplyLost
		s.advance(hold - time.Second)
		// A pending apply request waits for ten minutes at most: a new one.
		s.request("cl-1", reqA)
		nothing(t, s, a, e2, "a second before its bound")
		s.advance(time.Second)
		if resp, _, err := s.poll(a.id, e2, "s1"); err != nil || resp.GetOffer() == nil && resp.GetChosen() == nil {
			t.Errorf("the apply request past the bound: %v, %v", resp, err)
		}
	})
	t.Run("another upgrade request waits", func(t *testing.T) {
		s, a, _, _ := lostRun(t)
		e3 := s.helloUpgrades(a.id, "s1", linkv1alpha1.AgentMode_AGENT_MODE_MANAGE, true).GetEpoch()
		s.upgradeRequest("cl-1", upB, 0, nil)
		nothing(t, s, a, e3, "another upgrade request")
		s.advance(600*time.Second + apiserver.ApplyLost)
		if resp, _, err := s.poll(a.id, e3, "s1"); err != nil || resp.GetUpgrade().GetRequest() != upB {
			t.Errorf("an upgrade request past the bound: %v, %v", resp, err)
		}
	})
	t.Run("the agent's own end lets it go", func(t *testing.T) {
		s, a, e, e2 := lostRun(t)
		s.request("cl-1", reqA)
		nothing(t, s, a, e2, "before the agent's end")
		// The agent's end, as the hooks keep it (its session is no longer
		// the active one on the link).
		link := &apiserver.UpgradeLink{}
		s.write(func(ctx context.Context, q store.Queries) error {
			_, _, _, _, err := link.Progress(ctx, q, "cl-1", upgradeOf(e, "s1", upA, upEnded, "canceled", upStep(upCP, true, "done"), upStep(upWorker, false, "skipped")), s.now())
			return err
		})
		if r := s.upgradeRow(upA); !r.AgentEnded {
			t.Fatalf("the agent's end was not kept: %+v", r)
		}
		if resp, _, err := s.poll(a.id, e2, "s1"); err != nil || resp.GetOffer() == nil && resp.GetChosen() == nil {
			t.Errorf("the apply request after the agent's end: %v, %v", resp, err)
		}
	})
	t.Run("a request the agent never began holds nothing", func(t *testing.T) {
		s, a, _ := givenUpgrade(t, nil)
		e2 := s.helloUpgrades(a.id, "s1", linkv1alpha1.AgentMode_AGENT_MODE_MANAGE, false).GetEpoch()
		if r := s.upgradeRow(upA); r.State != "failed" || r.StartedAt.Valid {
			t.Fatalf("not lost: %+v", r)
		}
		s.request("cl-1", reqA)
		if resp, _, err := s.poll(a.id, e2, "s1"); err != nil || resp.GetOffer() == nil && resp.GetChosen() == nil {
			t.Errorf("an apply request after a request never begun: %v, %v", resp, err)
		}
	})
}

// A request of every machine is given as a request of the machines of the
// view when it is first given: a machine that joins later is notChosen,
// and the request is done when every machine of that list is.
func TestAnUpgradeOfEveryMachineIsFrozenWhenGiven(t *testing.T) {
	s, a, e := givenUpgrade(t, nil)
	r := s.upgradeRow(upA)
	if r.FrozenMachines.String != `["`+upCP+`","`+upWorker+`"]` || r.ChosenMachines.Valid {
		t.Fatalf("the frozen list: %+v", r)
	}
	s.write(func(ctx context.Context, q store.Queries) error { return s.upgradeMachine(ctx, q, "cl-1", upWorker2) })
	if _, reason, _ := s.upgradeReport(a.id, upgradeOf(e, "s1", upA, upRunning, "", upStep(upCP, true, "installing"), upStep(upWorker, false, "pending"), upStep(upWorker2, false, "pending"))); reason != RefusedReport {
		t.Errorf("a machine that joined later, reported as part of the request: refused %q", reason)
	}
	if _, _, err := s.upgradeReport(a.id, upgradeOf(e, "s1", upA, upRunning, "", upStep(upCP, true, "installing"), upStep(upWorker, false, "pending"), upStep(upWorker2, false, "notChosen"))); err != nil {
		t.Errorf("a machine that joined later, reported notChosen: %v", err)
	}
	// Asked again in the same session: the same frozen list.
	if resp, _, _ := s.poll(a.id, e, "s1"); resp.GetUpgrade() != nil {
		t.Errorf("a running request given again: %v", resp)
	}
	if _, _, err := s.upgradeReport(a.id, upgradeOf(e, "s1", upA, upEnded, "", upStep(upCP, true, "done"), upStep(upWorker, false, "alreadyAt"), upStep(upWorker2, false, "notChosen"))); err != nil {
		t.Fatal(err)
	}
	if r := s.upgradeRow(upA); r.State != "done" {
		t.Errorf("every machine of the frozen list done: %+v", r)
	}
}

// A request of every machine waits while the view cannot name every
// machine by its address, or names none: given then, an empty list would
// read as every machine, and a machine left out would not be upgraded.
func TestAnUpgradeOfEveryMachineWaitsForAViewThatNamesThem(t *testing.T) {
	s := newStand(t)
	s.withUpgrades()
	a, _ := s.joined("cl-1", "s1")
	s.write(func(ctx context.Context, q store.Queries) error {
		_, err := q.SetClusterApply(ctx, "cl-1", store.ApplyOnRequest)
		return err
	})
	e := s.helloUpgrades(a.id, "s1", linkv1alpha1.AgentMode_AGENT_MODE_MANAGE, true).GetEpoch()
	s.upgradeRequest("cl-1", upA, 0, nil)
	if resp, _, err := s.poll(a.id, e, "s1"); err != nil || resp.GetUpgrade() != nil {
		t.Errorf("given with no machine in the view: %v, %v", resp, err)
	}
	s.write(func(ctx context.Context, q store.Queries) error {
		if err := s.upgradeMachine(ctx, q, "cl-1", upCP); err != nil {
			return err
		}
		return q.UpsertMachine(ctx, store.Machine{ID: apiserver.MachineID("cl-1", upWorker), ClusterID: "cl-1", Doc: "{}"})
	})
	// A machine the view names by no address: the request can never be
	// given as asked, and ends at once.
	if resp, _, err := s.poll(a.id, e, "s1"); err != nil || resp.GetUpgrade() != nil {
		t.Errorf("given with a machine the view names by no address: %v, %v", resp, err)
	}
	if r := s.upgradeRow(upA); r.State != "failed" || r.Reason.String != "refused" || r.FrozenMachines.Valid {
		t.Errorf("a machine named by no address: %+v", r)
	}
	s.write(func(ctx context.Context, q store.Queries) error { return s.upgradeMachine(ctx, q, "cl-1", upWorker) })
	s.upgradeRequest("cl-1", upB, 0, nil)
	if resp, _, err := s.poll(a.id, e, "s1"); err != nil || !slices.Equal(resp.GetUpgrade().GetMachines(), []string{upCP, upWorker}) {
		t.Errorf("given with the view's machines: %v, %v", resp, err)
	}
}

// A view of more machines than an offer carries: a request of every
// machine ends at once, and does not hold the cluster.
func TestAnUpgradeOfMoreMachinesThanAnOfferCarriesEnds(t *testing.T) {
	s := newStand(t)
	s.withUpgrades()
	a, _ := s.joined("cl-1", "s1")
	s.upgradeCluster("cl-1")
	s.write(func(ctx context.Context, q store.Queries) error {
		for i := range 255 {
			if err := s.upgradeMachine(ctx, q, "cl-1", fmt.Sprintf("10.6.%d.%d", i/200, 1+i%200)); err != nil {
				return err
			}
		}
		return nil
	})
	e := s.helloUpgrades(a.id, "s1", linkv1alpha1.AgentMode_AGENT_MODE_MANAGE, true).GetEpoch()
	s.upgradeRequest("cl-1", upA, 0, nil)
	if resp, _, err := s.poll(a.id, e, "s1"); err != nil || resp.GetUpgrade() != nil {
		t.Errorf("given for 257 machines: %v, %v", resp, err)
	}
	if r := s.upgradeRow(upA); r.State != "failed" || r.Reason.String != "refused" {
		t.Errorf("257 machines: %+v", r)
	}
	s.request("cl-1", reqA)
	if resp, _, err := s.poll(a.id, e, "s1"); err != nil || resp.GetOffer() == nil && resp.GetChosen() == nil {
		t.Errorf("an apply request after it: %v, %v", resp, err)
	}
	// 256 are given.
	s.write(func(ctx context.Context, q store.Queries) error {
		_, err := q.DeleteMachine(ctx, apiserver.MachineID("cl-1", "10.6.1.55"))
		return err
	})
	s.write(func(ctx context.Context, q store.Queries) error {
		r, err := q.GetApplyRequest(ctx, reqA)
		if err != nil {
			return err
		}
		r.State, r.EndedAt = "canceled", sql.NullInt64{Int64: store.Micros(s.now()), Valid: true}
		_, err = q.UpdateApplyRequest(ctx, r)
		return err
	})
	s.upgradeRequest("cl-1", upB, 0, nil)
	if resp, _, err := s.poll(a.id, e, "s1"); err != nil || len(resp.GetUpgrade().GetMachines()) != 256 {
		t.Errorf("given for 256 machines: %d machines, %v", len(resp.GetUpgrade().GetMachines()), err)
	}
}

// A machine's reason is one word of the agent's closed list; a running
// report that names no machine leaves the machines as they were.
func TestAnUpgradeReportKeepsItsMachinesAndTheirReasons(t *testing.T) {
	s, a, e := givenUpgrade(t, nil)
	failed := upStep(upCP, true, "failed")
	failed.Reason = "melted"
	if _, reason, err := s.upgradeReport(a.id, upgradeOf(e, "s1", upA, upEnded, "machineFailed", failed, upStep(upWorker, false, "skipped"))); reason != RefusedReport || !stopAsked(err) {
		t.Errorf("a machine's reason off the list: refused %q, %v", reason, err)
	}
	if _, _, err := s.upgradeReport(a.id, upgradeOf(e, "s1", upA, upRunning, "", upStep(upCP, true, "installing"), upStep(upWorker, false, "pending"))); err != nil {
		t.Fatal(err)
	}
	before := s.upgradeRow(upA).Machines
	if _, _, err := s.upgradeReport(a.id, upgradeOf(e, "s1", upA, upRunning, "")); err != nil {
		t.Fatal(err)
	}
	if r := s.upgradeRow(upA); r.Machines != before || !strings.Contains(r.Machines, "installing") {
		t.Errorf("a report naming no machine changed them: %s, was %s", r.Machines, before)
	}
	failed.Reason = "etcdUnhealthy"
	if _, _, err := s.upgradeReport(a.id, upgradeOf(e, "s1", upA, upEnded, "gateFailed", failed, upStep(upWorker, false, "skipped"))); err != nil {
		t.Errorf("a machine's reason of the list: %v", err)
	}
}

// pausingUpgrade gives a request that pauses after its first worker, on a
// control plane and two workers.
func pausingUpgrade(t *testing.T, edit func(r *store.UpgradeRequest)) (*stand, agent, uint64) {
	t.Helper()
	s, a, e := givenUpgrade(t, func(r *store.UpgradeRequest) {
		r.PauseAfterFirstWorker = true
		r.ChosenMachines = sql.NullString{String: `["` + upCP + `","` + upWorker + `","` + upWorker2 + `"]`, Valid: true}
		if edit != nil {
			edit(r)
		}
	})
	s.write(func(ctx context.Context, q store.Queries) error { return s.upgradeMachine(ctx, q, "cl-1", upWorker2) })
	return s, a, e
}

// A request taken over while paused: the session that takes it is told
// whether the pause was resumed. Not resumed, its run reports running
// until it comes to its pause, and the hub holds the pause by the machines;
// resumed, the takeover carries the resume and no separate resume is
// given.
func TestAPausedUpgradeIsTakenOver(t *testing.T) {
	paused := func(t *testing.T) (*stand, agent, uint64) {
		t.Helper()
		s, a, e := pausingUpgrade(t, nil)
		if _, _, err := s.upgradeReport(a.id, upgradeOf(e, "s1", upA, upPaused, "", upStep(upCP, true, "done"), upStep(upWorker, false, "done"), upStep(upWorker2, false, "pending"))); err != nil {
			t.Fatal(err)
		}
		return s, a, e
	}
	t.Run("not resumed", func(t *testing.T) {
		s, a, _ := paused(t)
		e2 := s.helloUpgrades(a.id, "s1", linkv1alpha1.AgentMode_AGENT_MODE_MANAGE, true).GetEpoch()
		s.advance(apiserver.UpgradeTakeoverQuiet)
		resp, _, err := s.poll(a.id, e2, "s1")
		if err != nil || resp.GetUpgrade().GetRequest() != upA || resp.GetUpgrade().GetResumed() || len(resp.GetUpgrade().GetLast()) != 3 {
			t.Fatalf("the takeover: %v, %v", resp, err)
		}
		if r := s.upgradeRow(upA); r.State != "paused" || !r.PauseHeld {
			t.Errorf("taken over paused, nobody resumed it: %+v", r)
		}
		steps := []*linkv1alpha1.UpgradeMachineStep{upStep(upCP, true, "done"), upStep(upWorker, false, "done"), upStep(upWorker2, false, "pending")}
		if _, _, err := s.upgradeReport(a.id, upgradeOf(e2, "s1", upA, upRunning, "", steps...)); err != nil {
			t.Fatalf("the run reports before its pause: %v", err)
		}
		if r := s.upgradeRow(upA); r.State != "paused" {
			t.Errorf("a report that moves no machine took it out of its pause: %+v", r)
		}
		if _, reason, err := s.upgradeReport(a.id, upgradeOf(e2, "s1", upA, upRunning, "", upStep(upCP, true, "done"), upStep(upWorker, false, "done"), upStep(upWorker2, false, "installing"))); reason != RefusedReport || !stopAsked(err) {
			t.Errorf("a takeover that went past the pause: refused %q", reason)
		}
		if _, _, err := s.upgradeReport(a.id, upgradeOf(e2, "s1", upA, upPaused, "", steps...)); err != nil {
			t.Fatal(err)
		}
		if r := s.upgradeRow(upA); r.State != "paused" || r.Resumed {
			t.Errorf("paused again: %+v", r)
		}
	})
	t.Run("resumed", func(t *testing.T) {
		s, a, e := paused(t)
		s.setUpgrade(upA, func(r *store.UpgradeRequest) { r.State, r.ResumeAsked, r.Resumed = "running", true, true })
		if resp, _, _ := s.poll(a.id, e, "s1"); resp.GetUpgradeResume().GetRequest() != upA {
			t.Fatalf("no resume in the session: %v", resp)
		}
		e2 := s.helloUpgrades(a.id, "s1", linkv1alpha1.AgentMode_AGENT_MODE_MANAGE, true).GetEpoch()
		s.advance(apiserver.UpgradeTakeoverQuiet)
		for range 2 {
			resp, _, err := s.poll(a.id, e2, "s1")
			if err != nil || resp.GetUpgrade().GetRequest() != upA || !resp.GetUpgrade().GetResumed() || resp.GetUpgradeResume() != nil {
				t.Errorf("the takeover of a resumed request: %v, %v", resp, err)
			}
		}
		if r := s.upgradeRow(upA); r.ResumeAsked || !r.Resumed || r.State != "running" || r.PauseHeld {
			t.Errorf("after the takeover: %+v", r)
		}
		if _, _, err := s.upgradeReport(a.id, upgradeOf(e2, "s1", upA, upRunning, "", upStep(upCP, true, "done"), upStep(upWorker, false, "done"), upStep(upWorker2, false, "installing"))); err != nil {
			t.Errorf("the second worker after a resume carried by the takeover: %v", err)
		}
		if resp, _, _ := s.poll(a.id, e2, "s1"); resp.GetUpgradeResume() != nil || resp.GetUpgrade() != nil {
			t.Errorf("a resume after the takeover: %v", resp)
		}
	})
}

// A paused request taken over that nobody resumed: no machine moves,
// control planes included (a control plane left pending, as the agent's
// own machine goes last).
func TestAPausedTakeoverHoldsEveryMachine(t *testing.T) {
	const cp2 = "10.5.0.6"
	s, a, e := pausingUpgrade(t, func(r *store.UpgradeRequest) {
		r.ChosenMachines = sql.NullString{String: `["` + upCP + `","` + cp2 + `","` + upWorker + `","` + upWorker2 + `"]`, Valid: true}
	})
	s.write(func(ctx context.Context, q store.Queries) error { return s.upgradeMachine(ctx, q, "cl-1", cp2) })
	paused := []*linkv1alpha1.UpgradeMachineStep{upStep(upCP, true, "done"), upStep(upWorker, false, "done"), upStep(upWorker2, false, "pending"), upStep(cp2, true, "pending")}
	if _, _, err := s.upgradeReport(a.id, upgradeOf(e, "s1", upA, upPaused, "", paused...)); err != nil {
		t.Fatal(err)
	}
	e2 := s.helloUpgrades(a.id, "s1", linkv1alpha1.AgentMode_AGENT_MODE_MANAGE, true).GetEpoch()
	s.advance(apiserver.UpgradeTakeoverQuiet)
	if resp, _, err := s.poll(a.id, e2, "s1"); err != nil || resp.GetUpgrade().GetResumed() || len(resp.GetUpgrade().GetLast()) != 4 {
		t.Fatalf("the takeover: %v, %v", resp, err)
	}
	for _, st := range []string{"installing", "rebooting"} {
		if _, reason, err := s.upgradeReport(a.id, upgradeOf(e2, "s1", upA, upRunning, "", upStep(upCP, true, "done"), upStep(upWorker, false, "done"), upStep(upWorker2, false, "pending"), upStep(cp2, true, st))); reason != RefusedReport || !stopAsked(err) {
			t.Errorf("a control plane %s while paused, not resumed: refused %q", st, reason)
		}
	}
	// Found at the version already, or passed over by the run's end: no
	// machine moved.
	if _, _, err := s.upgradeReport(a.id, upgradeOf(e2, "s1", upA, upRunning, "", upStep(upCP, true, "done"), upStep(upWorker, false, "done"), upStep(upWorker2, false, "pending"), upStep(cp2, true, "alreadyAt"))); err != nil {
		t.Errorf("a control plane found at the version: %v", err)
	}
	// A caller resumes: the hold ends with it.
	s.setUpgrade(upA, func(r *store.UpgradeRequest) {
		r.State, r.ResumeAsked, r.Resumed, r.PauseHeld = "running", true, true, false
	})
	if _, _, err := s.upgradeReport(a.id, upgradeOf(e2, "s1", upA, upRunning, "", upStep(upCP, true, "done"), upStep(upWorker, false, "done"), upStep(upWorker2, false, "installing"), upStep(cp2, true, "alreadyAt"))); err != nil {
		t.Errorf("after the resume: %v", err)
	}
}

// A paused report taken again clears the resume: a late copy of a report
// from before the pause, taken as the resume, cannot leave the request
// resumed while the agent waits paused.
func TestAPauseTakenAgainIsNotResumed(t *testing.T) {
	s, a, e := pausingUpgrade(t, nil)
	pausedSteps := []*linkv1alpha1.UpgradeMachineStep{upStep(upCP, true, "done"), upStep(upWorker, false, "done"), upStep(upWorker2, false, "pending")}
	if _, _, err := s.upgradeReport(a.id, upgradeOf(e, "s1", upA, upPaused, "", pausedSteps...)); err != nil {
		t.Fatal(err)
	}
	s.setUpgrade(upA, func(r *store.UpgradeRequest) { r.State, r.ResumeAsked, r.Resumed = "running", true, true })
	// A late copy of a running report from before the pause takes the
	// resume; the agent still waits and says paused.
	if _, _, err := s.upgradeReport(a.id, upgradeOf(e, "s1", upA, upRunning, "", upStep(upCP, true, "done"), upStep(upWorker, false, "checking"), upStep(upWorker2, false, "pending"))); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.upgradeReport(a.id, upgradeOf(e, "s1", upA, upPaused, "", pausedSteps...)); err != nil {
		t.Fatal(err)
	}
	if r := s.upgradeRow(upA); r.State != "paused" || r.Resumed {
		t.Errorf("paused again: %+v", r)
	}
}

// A takeover says it is one, also when the earlier session reported no
// machine.
func TestATakeoverSaysSoWithNoStep(t *testing.T) {
	s, a, e := givenUpgrade(t, nil)
	if _, _, err := s.upgradeReport(a.id, upgradeOf(e, "s1", upA, upRunning, "")); err != nil {
		t.Fatal(err)
	}
	e2 := s.helloUpgrades(a.id, "s1", linkv1alpha1.AgentMode_AGENT_MODE_MANAGE, true).GetEpoch()
	s.advance(apiserver.UpgradeTakeoverQuiet)
	resp, _, err := s.poll(a.id, e2, "s1")
	if o := resp.GetUpgrade(); err != nil || o.GetRequest() != upA || !o.GetTakeover() || len(o.GetLast()) != 0 {
		t.Errorf("a takeover with no step: %v, %v", resp, err)
	}
}

// An end that names no machine keeps the machines the agent reported, and
// an end "refused before any machine" is judged over them too.
func TestAnEndNamingNoMachineKeepsThem(t *testing.T) {
	s, a, e := givenUpgrade(t, nil)
	if _, _, err := s.upgradeReport(a.id, upgradeOf(e, "s1", upA, upRunning, "", upStep(upCP, true, "installed"), upStep(upWorker, false, "pending"))); err != nil {
		t.Fatal(err)
	}
	before := s.upgradeRow(upA).Machines
	for _, why := range []string{"pathRefused", "signatureRefused", "refused"} {
		if _, reason, err := s.upgradeReport(a.id, upgradeOf(e, "s1", upA, upEnded, why)); reason != RefusedReport || !stopAsked(err) {
			t.Errorf("%s after a machine was installed, naming none: refused %q", why, reason)
		}
		if _, reason, _ := s.upgradeReport(a.id, upgradeOf(e, "s1", upA, upEnded, why, upStep(upWorker, false, "skipped"))); reason != RefusedReport {
			t.Errorf("%s after a machine was installed, naming another: refused %q", why, reason)
		}
	}
	if _, _, err := s.upgradeReport(a.id, upgradeOf(e, "s1", upA, upEnded, "machineFailed")); err != nil {
		t.Fatal(err)
	}
	if r := s.upgradeRow(upA); r.State != "failed" || r.Reason.String != "machineFailed" || r.Machines != before {
		t.Errorf("an end naming no machine: %+v, machines were %s", r, before)
	}
}
