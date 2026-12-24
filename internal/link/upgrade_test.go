package link

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect"

	"github.com/minosfleet/minosd/internal/hub/apiserver"
	"github.com/minosfleet/minosd/internal/link/linkclient"
	"github.com/minosfleet/minosd/internal/link/linkv1alpha1"
	"github.com/minosfleet/minosd/internal/pki"
	"github.com/minosfleet/minosd/internal/store"
)

// The upgrade calls are asked of the server directly, as an identity the
// certificate check verified; the requests are the API's rows, written by
// the hub's own hooks (apiserver.UpgradeLink).

const (
	upA = "up-000000000000000000000001"
	upB = "up-000000000000000000000002"
	// The cluster's machines, as its view names them.
	upCP     = "10.5.0.2"
	upWorker = "10.5.0.3"
)

var upDigest = "sha256:" + strings.Repeat("ab", 32)

// withUpgrades gives the stand's server the hub's apply, update and upgrade
// hooks.
func (s *stand) withUpgrades() {
	s.withUpdates()
	s.server.upgrade = &apiserver.UpgradeLink{}
}

// helloUpgrades asks for a session in the mode, saying whether the agent
// runs upgrade requests.
func (s *stand) helloUpgrades(id pki.AgentIdentity, stream string, mode linkv1alpha1.AgentMode, runs bool) *linkv1alpha1.Session {
	s.t.Helper()
	req := helloOf(stream)
	req.Mode, req.UpgradeRequests, req.IntentSettings, req.ChosenMachines = mode, runs, true, true
	resp, reason := helloTo(s.t, s.server, id, req)
	if reason != "" || resp.GetSession() == nil {
		s.t.Fatalf("no session: %v, refused %q", resp, reason)
	}
	return resp.GetSession()
}

// upgradeCluster gives the cluster the setting onRequest and two machines in
// its view, a control plane and a worker.
func (s *stand) upgradeCluster(clusterID string) {
	s.write(func(ctx context.Context, q store.Queries) error {
		if _, err := q.SetClusterApply(ctx, clusterID, store.ApplyOnRequest); err != nil {
			return err
		}
		for _, a := range []string{upCP, upWorker} {
			if err := s.upgradeMachine(ctx, q, clusterID, a); err != nil {
				return err
			}
		}
		return nil
	})
}

// upgradeMachine puts a machine in the cluster's view, named by its
// address as the hub names machines.
func (s *stand) upgradeMachine(ctx context.Context, q store.Queries, clusterID, addr string) error {
	id := apiserver.MachineID(clusterID, addr)
	return q.UpsertMachine(ctx, store.Machine{ID: id, ClusterID: clusterID, Doc: `{"id":"` + id + `","addresses":["` + addr + `"]}`})
}

// upgradeRequest records an upgrade request of the cluster as the API does,
// made at the stand's clock less age.
func (s *stand) upgradeRequest(clusterID, id string, age time.Duration, edit func(r *store.UpgradeRequest)) {
	at := store.Micros(s.now().Add(-age))
	r := store.UpgradeRequest{ID: id, ClusterID: clusterID, Kind: "talos", ToVersion: "v1.14.7", Drain: true, DrainTimeoutSeconds: 600,
		State: "pending", RequestedByKind: "user", RequestedByID: sql.NullString{String: "us-1", Valid: true}, CreatedAt: at, UpdatedAt: at, Machines: "[]"}
	if edit != nil {
		edit(&r)
	}
	s.write(func(ctx context.Context, q store.Queries) error { return q.InsertUpgradeRequest(ctx, r) })
}

func (s *stand) upgradeRow(id string) store.UpgradeRequest {
	var r store.UpgradeRequest
	s.write(func(ctx context.Context, q store.Queries) (err error) {
		r, err = q.GetUpgradeRequest(ctx, id)
		return err
	})
	return r
}

func (s *stand) upgradeReport(id pki.AgentIdentity, req *linkv1alpha1.UpgradeProgressRequest) (*linkv1alpha1.UpgradeProgressResponse, Refusal, error) {
	s.t.Helper()
	resp, err := s.server.upgradeProgress(context.Background(), id, req, "test")
	return resp, refusalOf(err), err
}

func upgradeOf(epoch uint64, stream, request string, phase linkv1alpha1.UpgradePhase, reason string, machines ...*linkv1alpha1.UpgradeMachineStep) *linkv1alpha1.UpgradeProgressRequest {
	return &linkv1alpha1.UpgradeProgressRequest{Epoch: epoch, Stream: stream, Request: request, Phase: phase, Reason: reason, Machines: machines}
}

func withNext(r *linkv1alpha1.UpgradeProgressRequest, machine string, part linkv1alpha1.UpgradeStepPart) *linkv1alpha1.UpgradeProgressRequest {
	r.Next = &linkv1alpha1.UpgradeStep{Machine: machine, Part: part}
	return r
}

func upStep(machine string, cp bool, state string) *linkv1alpha1.UpgradeMachineStep {
	return &linkv1alpha1.UpgradeMachineStep{Machine: machine, ControlPlane: cp, State: state, FromVersion: "v1.13.12"}
}

const (
	upRunning = linkv1alpha1.UpgradePhase_UPGRADE_PHASE_RUNNING
	upPaused  = linkv1alpha1.UpgradePhase_UPGRADE_PHASE_PAUSED
	upEnded   = linkv1alpha1.UpgradePhase_UPGRADE_PHASE_ENDED
)

// A hub without the upgrade hooks says nothing of upgrade requests, offers
// none and answers a report "unimplemented".
func TestAHubWithoutUpgradesAnswersUnimplemented(t *testing.T) {
	s := newStand(t)
	s.withUpdates()
	a, _ := s.joined("cl-1", "s1")
	sess := s.helloUpgrades(a.id, "s1", linkv1alpha1.AgentMode_AGENT_MODE_MANAGE, true)
	if sess.GetUpgradeRequests() {
		t.Error("a hub without upgrade requests says it takes them")
	}
	_, _, err := s.upgradeReport(a.id, upgradeOf(sess.GetEpoch(), "s1", upA, upRunning, ""))
	if connect.CodeOf(err) != connect.CodeUnimplemented {
		t.Errorf("a report: %v; want unimplemented", err)
	}
	if c := s.clusterRow("cl-1"); c.AgentUpgrades {
		t.Error("a hub without upgrade requests recorded that the agent runs them")
	}
}

// Every Hello records whether the agent runs upgrade requests: only a
// manage agent that says so, false otherwise. When it is false the
// cluster's open request ends: pending notTaken, one the agent was given
// agentLost.
func TestTheHelloRecordsWhetherTheAgentRunsUpgrades(t *testing.T) {
	s := newStand(t)
	s.withUpgrades()
	a, _ := s.joined("cl-1", "s1")
	s.upgradeCluster("cl-1")
	sess := s.helloUpgrades(a.id, "s1", linkv1alpha1.AgentMode_AGENT_MODE_MANAGE, true)
	if !sess.GetUpgradeRequests() {
		t.Error("the session does not say that the hub takes upgrade requests")
	}
	if c := s.clusterRow("cl-1"); !c.AgentUpgrades || c.AgentUpgradesEpoch != int64(sess.GetEpoch()) {
		t.Fatalf("a manage agent that runs upgrade requests is not recorded with its session: %+v", c)
	}
	s.helloUpgrades(a.id, "s1", linkv1alpha1.AgentMode_AGENT_MODE_OBSERVE, true)
	if s.clusterRow("cl-1").AgentUpgrades {
		t.Error("an agent that observes is recorded as running upgrade requests")
	}
	s.helloUpgrades(a.id, "s1", linkv1alpha1.AgentMode_AGENT_MODE_MANAGE, true)
	s.upgradeRequest("cl-1", upA, 0, nil)
	// A manage agent of a version that does not say it: the request
	// nothing will run ends.
	s.helloUpgrades(a.id, "s1", linkv1alpha1.AgentMode_AGENT_MODE_MANAGE, false)
	if s.clusterRow("cl-1").AgentUpgrades {
		t.Error("an agent that does not say it is recorded as running upgrade requests")
	}
	if r := s.upgradeRow(upA); r.State != "failed" || r.Reason.String != "notTaken" || !r.EndedAt.Valid {
		t.Errorf("a pending request of an agent that runs none now: %+v", r)
	}
	// One the agent was given ends agentLost.
	e := s.helloUpgrades(a.id, "s1", linkv1alpha1.AgentMode_AGENT_MODE_MANAGE, true).GetEpoch()
	s.upgradeRequest("cl-1", upB, 0, nil)
	if resp, _, err := s.poll(a.id, e, "s1"); err != nil || resp.GetUpgrade().GetRequest() != upB {
		t.Fatalf("not given: %v, %v", resp, err)
	}
	s.helloUpgrades(a.id, "s1", linkv1alpha1.AgentMode_AGENT_MODE_MANAGE, false)
	if r := s.upgradeRow(upB); r.State != "failed" || r.Reason.String != "agentLost" {
		t.Errorf("a sent request of an agent that runs none now: %+v", r)
	}
}

// An upgrade request is given in the reply of a poll only to a manage agent
// that said it runs them, under the setting onRequest, while no apply
// request or agent update of the cluster is open, and never one that waited
// longer than its bound: that one ends notTaken first.
func TestAnUpgradeIsOfferedOnlyThroughItsGate(t *testing.T) {
	s := newStand(t)
	s.withUpgrades()
	a, _ := s.joined("cl-1", "s1")
	s.upgradeCluster("cl-1")
	none := func(what string, e uint64) {
		t.Helper()
		resp, _, err := s.poll(a.id, e, "s1")
		if err != nil || resp.GetUpgrade() != nil || resp.GetUpgradeResume() != nil {
			t.Errorf("%s: %v, %v", what, resp, err)
		}
	}
	// Observe: nothing, whatever it says. (Each request is made after the
	// Hello: a Hello that cannot run it ends the open one.)
	e := s.helloUpgrades(a.id, "s1", linkv1alpha1.AgentMode_AGENT_MODE_OBSERVE, true).GetEpoch()
	s.upgradeRequest("cl-1", upA, 0, nil)
	none("an agent that observes", e)
	if r := s.upgradeRow(upA); r.State != "pending" {
		t.Fatalf("ended by the poll: %+v", r)
	}
	// Manage, without the word: nothing.
	e = s.helloUpgrades(a.id, "s1", linkv1alpha1.AgentMode_AGENT_MODE_MANAGE, false).GetEpoch()
	s.upgradeRequest("cl-1", upB, 0, nil)
	none("an agent that does not say it runs them", e)
	if r := s.upgradeRow(upB); r.State != "pending" {
		t.Fatalf("ended by the poll: %+v", r)
	}
	e = s.helloUpgrades(a.id, "s1", linkv1alpha1.AgentMode_AGENT_MODE_MANAGE, true).GetEpoch()
	// The setting report: nothing.
	s.write(func(ctx context.Context, q store.Queries) error {
		_, err := q.SetClusterApply(ctx, "cl-1", store.ApplyReport)
		return err
	})
	none("the setting report", e)
	s.upgradeCluster("cl-1")
	// An apply request open beside it (the API refuses one; a hub of an
	// earlier version on the same database, or a row written around the
	// rule): neither is given, each waits for the other.
	s.request("cl-1", reqA)
	none("with an apply request open", e)
	if resp, _, _ := s.poll(a.id, e, "s1"); resp.GetOffer() != nil || resp.GetChosen() != nil {
		t.Errorf("an apply request was given while an upgrade request is open: %v", resp)
	}
	s.write(func(ctx context.Context, q store.Queries) error {
		r, err := q.GetApplyRequest(ctx, reqA)
		if err != nil {
			return err
		}
		r.State, r.EndedAt = "canceled", sql.NullInt64{Int64: store.Micros(s.now()), Valid: true}
		_, err = q.UpdateApplyRequest(ctx, r)
		return err
	})
	// An agent update open beside it, which this agent does not take:
	// nothing.
	s.updateRequest("cl-1", updA)
	none("with an agent update open", e)
	s.write(func(ctx context.Context, q store.Queries) error {
		u, err := q.GetAgentUpdate(ctx, updA)
		if err != nil {
			return err
		}
		u.State, u.EndedAt = "refused", sql.NullInt64{Int64: store.Micros(s.now()), Valid: true}
		_, err = q.UpdateAgentUpdate(ctx, u)
		return err
	})
	resp, _, err := s.poll(a.id, e, "s1")
	if err != nil || resp.GetUpgrade().GetRequest() != upB {
		t.Fatalf("the upgrade: %v, %v", resp, err)
	}
	if r := s.upgradeRow(upB); r.State != "sent" || r.SentEpoch.Int64 != int64(e) || !r.SentAt.Valid {
		t.Errorf("after it was given: %+v", r)
	}
	// Asked again in the same session (the answer may have been lost): the
	// same request.
	if resp, _, err := s.poll(a.id, e, "s1"); err != nil || resp.GetUpgrade().GetRequest() != upB {
		t.Errorf("asked again: %v, %v", resp, err)
	}
}

// A request that stayed pending for thirty minutes ends notTaken before
// any offer: a request made long ago is never run by surprise.
func TestAnOldPendingUpgradeIsNeverOffered(t *testing.T) {
	s := newStand(t)
	s.withUpgrades()
	a, _ := s.joined("cl-1", "s1")
	s.upgradeCluster("cl-1")
	e := s.helloUpgrades(a.id, "s1", linkv1alpha1.AgentMode_AGENT_MODE_MANAGE, true).GetEpoch()
	s.upgradeRequest("cl-1", upA, apiserver.UpgradeNotTaken, nil)
	resp, _, err := s.poll(a.id, e, "s1")
	if err != nil || resp.GetUpgrade() != nil {
		t.Errorf("an old request was given: %v, %v", resp, err)
	}
	r := s.upgradeRow(upA)
	if r.State != "failed" || r.Reason.String != "notTaken" || r.EndedAt.Int64 != r.CreatedAt+apiserver.UpgradeNotTaken.Microseconds() {
		t.Errorf("an old request: %+v", r)
	}
	// One a moment younger is given.
	s.upgradeRequest("cl-1", upB, apiserver.UpgradeNotTaken-time.Second, nil)
	if resp, _, err := s.poll(a.id, e, "s1"); err != nil || resp.GetUpgrade().GetRequest() != upB {
		t.Errorf("a younger request: %v, %v", resp, err)
	}
}

// The offer carries the request as the API recorded it.
func TestAnUpgradeOfferCarriesTheRequest(t *testing.T) {
	s := newStand(t)
	s.withUpgrades()
	a, _ := s.joined("cl-1", "s1")
	s.upgradeCluster("cl-1")
	e := s.helloUpgrades(a.id, "s1", linkv1alpha1.AgentMode_AGENT_MODE_MANAGE, true).GetEpoch()
	s.upgradeRequest("cl-1", upA, 0, func(r *store.UpgradeRequest) {
		r.ToVersion, r.AllowPreRelease = "v1.15.0-beta.1", true
		r.ChosenMachines = sql.NullString{String: `["` + upWorker + `"]`, Valid: true}
		r.WorkersAtOnce = sql.NullString{String: "10%", Valid: true}
		r.Drain, r.DrainTimeoutSeconds, r.PauseAfterFirstWorker, r.AllowTwoControlPlanes = false, 900, true, true
	})
	resp, _, err := s.poll(a.id, e, "s1")
	o := resp.GetUpgrade()
	if err != nil || o.GetRequest() != upA || o.GetKind() != linkv1alpha1.UpgradeKind_UPGRADE_KIND_TALOS || o.GetToVersion() != "v1.15.0-beta.1" ||
		len(o.GetMachines()) != 1 || o.GetMachines()[0] != upWorker || o.GetBatchPercent() != 10 || o.GetBatchCount() != 0 ||
		o.GetDrain() || o.GetDrainTimeoutSeconds() != 900 || !o.GetPauseAfterFirstWorker() || !o.GetAllowTwoControlPlanes() {
		t.Errorf("the offer: %v, %v", resp, err)
	}
}

// given makes the cluster's request upA and gives it to a manage agent
// that runs upgrade requests; it returns the agent and the session.
func givenUpgrade(t *testing.T, edit func(r *store.UpgradeRequest)) (*stand, agent, uint64) {
	t.Helper()
	s := newStand(t)
	s.withUpgrades()
	a, _ := s.joined("cl-1", "s1")
	s.upgradeCluster("cl-1")
	e := s.helloUpgrades(a.id, "s1", linkv1alpha1.AgentMode_AGENT_MODE_MANAGE, true).GetEpoch()
	s.upgradeRequest("cl-1", upA, 0, edit)
	if resp, _, err := s.poll(a.id, e, "s1"); err != nil || resp.GetUpgrade().GetRequest() != upA {
		t.Fatalf("not given: %v, %v", resp, err)
	}
	return s, a, e
}

// A report is taken in the session the request was given in: it moves the
// request to running with its machines, a pause to paused, and its end to
// the end; the hub's resume is given in the next poll until the agent says
// it went on.
func TestUpgradeReportsMoveTheRequest(t *testing.T) {
	s, a, e := givenUpgrade(t, func(r *store.UpgradeRequest) { r.PauseAfterFirstWorker = true })
	installing := upStep(upCP, true, "installing")
	installing.StartedMicros = s.now().UnixMicro()
	resp, _, err := s.upgradeReport(a.id, upgradeOf(e, "s1", upA, upRunning, "", installing, upStep(upWorker, false, "pending")))
	if err != nil || resp.GetTaken() == nil || resp.GetTaken().GetStop() {
		t.Fatalf("running: %v, %v", resp, err)
	}
	r := s.upgradeRow(upA)
	if r.State != "running" || !r.StartedAt.Valid || r.HeardAt.Int64 != store.Micros(s.now()) || !strings.Contains(r.Machines, `"installing"`) ||
		!strings.Contains(r.Machines, `"fromVersion":"v1.13.12"`) {
		t.Errorf("running: %+v", r)
	}
	done := upStep(upCP, true, "done")
	done.InstalledDigest = upDigest
	worker := upStep(upWorker, false, "done")
	worker.InstalledDigest = upDigest
	if resp, _, err := s.upgradeReport(a.id, upgradeOf(e, "s1", upA, upPaused, "", done, worker)); err != nil || resp.GetTaken() == nil {
		t.Fatalf("paused: %v, %v", resp, err)
	}
	if r := s.upgradeRow(upA); r.State != "paused" || !strings.Contains(r.Machines, upDigest) {
		t.Errorf("paused: %+v", r)
	}
	// Paused, it is not given a resume nobody asked for.
	if resp, _, _ := s.poll(a.id, e, "s1"); resp.GetUpgradeResume() != nil || resp.GetUpgrade() != nil {
		t.Errorf("a paused request without a resume: %v", resp)
	}
	// Only the resume lets the run go on.
	if _, reason, err := s.upgradeReport(a.id, upgradeOf(e, "s1", upA, upRunning, "", done, worker)); reason != RefusedReport || !stopAsked(err) {
		t.Errorf("a run that went on without the resume: refused %q, %v", reason, err)
	}
	if r := s.upgradeRow(upA); r.State != "paused" {
		t.Errorf("a refused report changed the request: %+v", r)
	}
	// A caller resumes it, as the API does.
	s.write(func(ctx context.Context, q store.Queries) error {
		r, err := q.GetUpgradeRequest(ctx, upA)
		if err != nil {
			return err
		}
		r.State, r.ResumeAsked = "running", true
		_, err = q.UpdateUpgradeRequest(ctx, r)
		return err
	})
	for range 2 {
		if resp, _, err := s.poll(a.id, e, "s1"); err != nil || resp.GetUpgradeResume().GetRequest() != upA {
			t.Errorf("the resume: %v, %v", resp, err)
		}
	}
	// A pause said before the resume was taken leaves it running.
	if _, _, err := s.upgradeReport(a.id, upgradeOf(e, "s1", upA, upPaused, "", done, worker)); err != nil {
		t.Fatal(err)
	}
	if r := s.upgradeRow(upA); r.State != "running" || !r.ResumeAsked {
		t.Errorf("a pause before the resume was taken: %+v", r)
	}
	if _, _, err := s.upgradeReport(a.id, upgradeOf(e, "s1", upA, upRunning, "", done, worker)); err != nil {
		t.Fatal(err)
	}
	if r := s.upgradeRow(upA); r.State != "running" || r.ResumeAsked {
		t.Errorf("the agent went on: %+v", r)
	}
	if resp, _, _ := s.poll(a.id, e, "s1"); resp.GetUpgradeResume() != nil {
		t.Errorf("a resume after the agent went on: %v", resp)
	}
	resp, _, err = s.upgradeReport(a.id, upgradeOf(e, "s1", upA, upEnded, "", done, worker))
	if err != nil || !resp.GetTaken().GetStop() {
		t.Fatalf("the end: %v, %v", resp, err)
	}
	if r := s.upgradeRow(upA); r.State != "done" || r.Reason.Valid || !r.EndedAt.Valid {
		t.Errorf("done: %+v", r)
	}
	// Final: stop, and nothing changes.
	if resp, _, err := s.upgradeReport(a.id, upgradeOf(e, "s1", upA, upRunning, "", upStep(upCP, true, "checking"))); err != nil || !resp.GetTaken().GetStop() {
		t.Errorf("a report of a final request: %v, %v", resp, err)
	}
	if r := s.upgradeRow(upA); r.State != "done" || strings.Contains(r.Machines, "checking") {
		t.Errorf("a final request changed: %+v", r)
	}
}

// stopAsked says that a refusal asks the agent to stop the run.
func stopAsked(err error) bool {
	var cerr *connect.Error
	return errors.As(err, &cerr) && cerr.Meta().Get(UpgradeStopHeader) == "1"
}

// A canceled request is answered stop; it ends canceled only when a caller
// canceled it.
func TestACanceledUpgradeIsToldToStop(t *testing.T) {
	s, a, e := givenUpgrade(t, nil)
	if _, reason, _ := s.upgradeReport(a.id, upgradeOf(e, "s1", upA, upEnded, "canceled", upStep(upCP, true, "skipped"))); reason != RefusedReport {
		t.Errorf("an end canceled nobody canceled: refused %q", reason)
	}
	s.write(func(ctx context.Context, q store.Queries) error {
		r, err := q.GetUpgradeRequest(ctx, upA)
		if err != nil {
			return err
		}
		r.CancelRequested = true
		_, err = q.UpdateUpgradeRequest(ctx, r)
		return err
	})
	resp, _, err := s.upgradeReport(a.id, upgradeOf(e, "s1", upA, upRunning, "", upStep(upCP, true, "rebooting")))
	if err != nil || !resp.GetTaken().GetStop() {
		t.Errorf("a canceled request: %v, %v", resp, err)
	}
	if _, _, err := s.upgradeReport(a.id, upgradeOf(e, "s1", upA, upEnded, "canceled", upStep(upCP, true, "done"), upStep(upWorker, false, "skipped"))); err != nil {
		t.Fatal(err)
	}
	if r := s.upgradeRow(upA); r.State != "canceled" || r.Reason.String != "canceled" {
		t.Errorf("canceled: %+v", r)
	}
}

// What a report may not carry is refused, and the refusal asks the agent
// to stop the run: out of the link's form (RefusedRequest), or off the
// contract's lists and rules (RefusedReport). Nothing changes.
func TestUpgradeReportsAreRefusedOutsideTheirRules(t *testing.T) {
	if UpgradeStopHeader != linkclient.UpgradeStopHeader {
		t.Fatalf("the hub sets %q and the agent reads %q", UpgradeStopHeader, linkclient.UpgradeStopHeader)
	}
	s, a, e := givenUpgrade(t, func(r *store.UpgradeRequest) {
		r.ChosenMachines = sql.NullString{String: `["` + upCP + `"]`, Valid: true}
	})
	before := s.upgradeRow(upA)
	with := func(edit func(m *linkv1alpha1.UpgradeMachineStep)) *linkv1alpha1.UpgradeMachineStep {
		m := upStep(upCP, true, "installing")
		edit(m)
		return m
	}
	for name, c := range map[string]struct {
		req  *linkv1alpha1.UpgradeProgressRequest
		want Refusal
	}{
		"no epoch":                   {upgradeOf(0, "s1", upA, upRunning, ""), RefusedRequest},
		"an apply request's id":      {upgradeOf(e, "s1", reqA, upRunning, ""), RefusedRequest},
		"no phase":                   {upgradeOf(e, "s1", upA, 0, ""), RefusedRequest},
		"a reason while it runs":     {upgradeOf(e, "s1", upA, upRunning, "gateFailed"), RefusedRequest},
		"a reason of free text":      {upgradeOf(e, "s1", upA, upEnded, "gate failed"), RefusedRequest},
		"a state of free text":       {upgradeOf(e, "s1", upA, upRunning, "", with(func(m *linkv1alpha1.UpgradeMachineStep) { m.State = "two words" })), RefusedRequest},
		"a version over its bound":   {upgradeOf(e, "s1", upA, upRunning, "", with(func(m *linkv1alpha1.UpgradeMachineStep) { m.FromVersion = "v" + strings.Repeat("1", 64) })), RefusedRequest},
		"a digest over its bound":    {upgradeOf(e, "s1", upA, upRunning, "", with(func(m *linkv1alpha1.UpgradeMachineStep) { m.InstalledDigest = upDigest + "0" })), RefusedRequest},
		"a state off the list":       {upgradeOf(e, "s1", upA, upRunning, "", with(func(m *linkv1alpha1.UpgradeMachineStep) { m.State = "melting" })), RefusedReport},
		"not an address":             {upgradeOf(e, "s1", upA, upRunning, "", with(func(m *linkv1alpha1.UpgradeMachineStep) { m.Machine = "cp-1" })), RefusedReport},
		"a machine twice":            {upgradeOf(e, "s1", upA, upRunning, "", upStep(upCP, true, "pending"), upStep(upCP, true, "pending")), RefusedReport},
		"not a version":              {upgradeOf(e, "s1", upA, upRunning, "", with(func(m *linkv1alpha1.UpgradeMachineStep) { m.FromVersion = "1.13.12" })), RefusedReport},
		"a pre-release of free text": {upgradeOf(e, "s1", upA, upRunning, "", with(func(m *linkv1alpha1.UpgradeMachineStep) { m.FromVersion = "v1.13.12-anything-at-all" })), RefusedReport},
		"not a digest":               {upgradeOf(e, "s1", upA, upRunning, "", with(func(m *linkv1alpha1.UpgradeMachineStep) { m.InstalledDigest = "sha512:ab" })), RefusedReport},
		"not the cluster's":          {upgradeOf(e, "s1", upA, upRunning, "", upStep(upCP, true, "pending"), upStep("10.9.9.9", false, "notChosen")), RefusedReport},
		"a chosen one not chosen":    {upgradeOf(e, "s1", upA, upRunning, "", upStep(upCP, true, "notChosen")), RefusedReport},
		"another one as chosen":      {upgradeOf(e, "s1", upA, upRunning, "", upStep(upCP, true, "pending"), upStep(upWorker, false, "pending")), RefusedReport},
		"an end off the list":        {upgradeOf(e, "s1", upA, upEnded, "melted", upStep(upCP, true, "failed")), RefusedReport},
		"done with a machine not":    {upgradeOf(e, "s1", upA, upEnded, "", upStep(upCP, true, "failed")), RefusedReport},
		"done naming no machine":     {upgradeOf(e, "s1", upA, upEnded, "", upStep(upWorker, false, "notChosen")), RefusedReport},
		"refused after a change":     {upgradeOf(e, "s1", upA, upEnded, "pathRefused", upStep(upCP, true, "installed")), RefusedReport},
		"a pause not asked for":      {upgradeOf(e, "s1", upA, upPaused, "", upStep(upCP, true, "done")), RefusedReport},
		"an end nobody canceled":     {upgradeOf(e, "s1", upA, upEnded, "canceled", upStep(upCP, true, "skipped")), RefusedReport},
		"a step with a run":          {withNext(upgradeOf(e, "s1", upA, upRunning, "", upStep(upCP, true, "pending")), upCP, linkv1alpha1.UpgradeStepPart_UPGRADE_STEP_PART_MACHINE), RefusedRequest},
		"a step with an end":         {withNext(upgradeOf(e, "s1", upA, upEnded, "canceled", upStep(upCP, true, "pending")), upCP, linkv1alpha1.UpgradeStepPart_UPGRADE_STEP_PART_MACHINE), RefusedRequest},
		"a step of no machine":       {withNext(upgradeOf(e, "s1", upA, upPaused, "", upStep(upCP, true, "pending")), "", linkv1alpha1.UpgradeStepPart_UPGRADE_STEP_PART_MACHINE), RefusedRequest},
		"a step over its bound":      {withNext(upgradeOf(e, "s1", upA, upPaused, "", upStep(upCP, true, "pending")), strings.Repeat("1", 65), linkv1alpha1.UpgradeStepPart_UPGRADE_STEP_PART_MACHINE), RefusedRequest},
		"a step of no part":          {withNext(upgradeOf(e, "s1", upA, upPaused, "", upStep(upCP, true, "pending")), upCP, 0), RefusedRequest},
		"a step of an unknown part":  {withNext(upgradeOf(e, "s1", upA, upPaused, "", upStep(upCP, true, "pending")), upCP, 9), RefusedRequest},
	} {
		_, reason, err := s.upgradeReport(a.id, c.req)
		if reason != c.want {
			t.Errorf("%s: refused %q, want %q", name, reason, c.want)
		}
		if !stopAsked(err) {
			t.Errorf("%s: the refusal does not ask to stop: %v", name, err)
		}
	}
	if r := s.upgradeRow(upA); r.State != before.State || r.Machines != before.Machines || r.UpdatedAt != before.UpdatedAt {
		t.Errorf("a refused report changed the request: %+v", r)
	}
	// A report of a request that was never given.
	s.write(func(ctx context.Context, q store.Queries) error {
		r, err := q.GetUpgradeRequest(ctx, upA)
		if err != nil {
			return err
		}
		r.State, r.EndedAt = "canceled", sql.NullInt64{Int64: 1, Valid: true}
		_, err = q.UpdateUpgradeRequest(ctx, r)
		return err
	})
	s.upgradeRequest("cl-1", upB, 0, nil)
	if _, reason, _ := s.upgradeReport(a.id, upgradeOf(e, "s1", upB, upRunning, "")); reason != RefusedReport {
		t.Errorf("a request not given: refused %q", reason)
	}
}

// A report names a request of the cluster given to this session: any
// other is unknown (the agent stops and reports it no more), and one of
// another session than the active one is fenced. Neither changes it.
func TestAnUpgradeReportOfAnotherSessionChangesNothing(t *testing.T) {
	s, a, e := givenUpgrade(t, nil)
	if resp, _, err := s.upgradeReport(a.id, upgradeOf(e, "s1", upB, upRunning, "")); err != nil || resp.GetUnknown() == nil {
		t.Errorf("a request the cluster does not have: %v, %v", resp, err)
	}
	// Another cluster's request is not this one's.
	b, _ := s.joined("cl-2", "t1")
	eb := s.helloUpgrades(b.id, "t1", linkv1alpha1.AgentMode_AGENT_MODE_MANAGE, true).GetEpoch()
	if resp, _, err := s.upgradeReport(b.id, upgradeOf(eb, "t1", upA, upRunning, "")); err != nil || resp.GetUnknown() == nil {
		t.Errorf("another cluster's request: %v, %v", resp, err)
	}
	if resp, _, err := s.upgradeReport(a.id, upgradeOf(e+100, "s1", upA, upRunning, "")); err != nil || resp.GetFenced() == nil {
		t.Errorf("a session that is not the active one: %v, %v", resp, err)
	}
	// A new session of the agent does not run what an earlier one was
	// given.
	e2 := s.helloUpgrades(a.id, "s1", linkv1alpha1.AgentMode_AGENT_MODE_MANAGE, true).GetEpoch()
	if resp, _, err := s.upgradeReport(a.id, upgradeOf(e2, "s1", upA, upRunning, "", upStep(upCP, true, "installing"))); err != nil || resp.GetUnknown() == nil {
		t.Errorf("a report of a later session: %v, %v", resp, err)
	}
	if r := s.upgradeRow(upA); r.State != "sent" || r.Machines != "[]" {
		t.Errorf("a report not taken changed the request: %+v", r)
	}
	// Asked for from that session, the sent request ends agentLost: the
	// session it was given to may run it unheard.
	if resp, _, err := s.poll(a.id, e2, "s1"); err != nil || resp.GetUpgrade() != nil {
		t.Errorf("given to a second session: %v, %v", resp, err)
	}
	if r := s.upgradeRow(upA); r.State != "failed" || r.Reason.String != "agentLost" {
		t.Errorf("a sent request asked for from another session: %+v", r)
	}
}

// A request given to the agent that it says nothing of for ten minutes ends
// agentLost; what the agent says of its machines afterwards is kept, and it
// is told to stop.
func TestAQuietUpgradeEndsAgentLost(t *testing.T) {
	s, a, e := givenUpgrade(t, nil)
	if _, _, err := s.upgradeReport(a.id, upgradeOf(e, "s1", upA, upRunning, "", upStep(upCP, true, "installing"))); err != nil {
		t.Fatal(err)
	}
	s.advance(apiserver.ApplyLost - time.Second)
	if _, _, err := s.poll(a.id, e, "s1"); err != nil {
		t.Fatal(err)
	}
	if r := s.upgradeRow(upA); r.State != "running" {
		t.Fatalf("ended before its bound: %+v", r)
	}
	s.advance(time.Second)
	if _, _, err := s.poll(a.id, e, "s1"); err != nil {
		t.Fatal(err)
	}
	r := s.upgradeRow(upA)
	if r.State != "failed" || r.Reason.String != "agentLost" || r.EndedAt.Int64 != r.HeardAt.Int64+apiserver.ApplyLost.Microseconds() {
		t.Fatalf("not lost: %+v", r)
	}
	resp, _, err := s.upgradeReport(a.id, upgradeOf(e, "s1", upA, upRunning, "", upStep(upCP, true, "rebooting")))
	if err != nil || !resp.GetTaken().GetStop() {
		t.Errorf("a report of a lost request: %v, %v", resp, err)
	}
	if r := s.upgradeRow(upA); r.State != "failed" || !strings.Contains(r.Machines, "rebooting") {
		t.Errorf("a lost request does not keep what the agent said: %+v", r)
	}
	// Until the agent's own end; nothing after it.
	if _, _, err := s.upgradeReport(a.id, upgradeOf(e, "s1", upA, upEnded, "machineFailed", upStep(upCP, true, "failed"))); err != nil {
		t.Fatal(err)
	}
	ended := s.upgradeRow(upA)
	if !ended.AgentEnded || !strings.Contains(ended.Machines, `"failed"`) || ended.Reason.String != "agentLost" {
		t.Errorf("the agent's end of a lost request: %+v", ended)
	}
	if _, _, err := s.upgradeReport(a.id, upgradeOf(e, "s1", upA, upRunning, "", upStep(upCP, true, "checking"))); err != nil {
		t.Fatal(err)
	}
	if r := s.upgradeRow(upA); r.Machines != ended.Machines {
		t.Errorf("a lost request changed after the agent's end: %s", r.Machines)
	}
}

// setUpgrade changes the request's row as the API would.
func (s *stand) setUpgrade(id string, edit func(r *store.UpgradeRequest)) {
	s.write(func(ctx context.Context, q store.Queries) error {
		r, err := q.GetUpgradeRequest(ctx, id)
		if err != nil {
			return err
		}
		edit(&r)
		_, err = q.UpdateUpgradeRequest(ctx, r)
		return err
	})
}

func (s *stand) cancelUpgrade(id string) {
	s.setUpgrade(id, func(r *store.UpgradeRequest) {
		r.CancelRequested, r.CancelAt = true, sql.NullInt64{Int64: store.Micros(s.now()), Valid: true}
	})
}

// A sent request a caller canceled is not given again: the poll ends it
// canceled. The agent changes no machine before a report of the request was
// taken without stop; what it says afterwards is kept until its own end.
func TestASentUpgradeACallerCanceledIsNotGivenAgain(t *testing.T) {
	s, a, e := givenUpgrade(t, nil)
	s.cancelUpgrade(upA)
	if resp, _, err := s.poll(a.id, e, "s1"); err != nil || resp.GetUpgrade() != nil {
		t.Fatalf("a canceled sent request given again: %v, %v", resp, err)
	}
	if r := s.upgradeRow(upA); r.State != "canceled" || r.Reason.String != "canceled" || r.Machines != "[]" {
		t.Fatalf("canceled at the poll: %+v", r)
	}
	resp, _, err := s.upgradeReport(a.id, upgradeOf(e, "s1", upA, upRunning, "", upStep(upCP, true, "pending")))
	if err != nil || !resp.GetTaken().GetStop() {
		t.Errorf("a report of a request canceled at the poll: %v, %v", resp, err)
	}
	if _, _, err := s.upgradeReport(a.id, upgradeOf(e, "s1", upA, upEnded, "canceled", upStep(upCP, true, "skipped"))); err != nil {
		t.Fatal(err)
	}
	r := s.upgradeRow(upA)
	if r.State != "canceled" || !r.AgentEnded || !strings.Contains(r.Machines, `"skipped"`) {
		t.Errorf("what the agent said of a request canceled at the poll: %+v", r)
	}
	if _, _, err := s.upgradeReport(a.id, upgradeOf(e, "s1", upA, upRunning, "", upStep(upCP, true, "installing"))); err != nil {
		t.Fatal(err)
	}
	if after := s.upgradeRow(upA); after.Machines != r.Machines {
		t.Errorf("changed after the agent's end: %s", after.Machines)
	}
}

// pausedUpgrade gives a request that pauses after its first worker, has the
// agent pause it, and has a caller resume it.
func pausedUpgrade(t *testing.T) (*stand, agent, uint64) {
	t.Helper()
	s, a, e := givenUpgrade(t, func(r *store.UpgradeRequest) { r.PauseAfterFirstWorker = true })
	if _, _, err := s.upgradeReport(a.id, upgradeOf(e, "s1", upA, upPaused, "", upStep(upCP, true, "done"), upStep(upWorker, false, "done"))); err != nil {
		t.Fatal(err)
	}
	s.setUpgrade(upA, func(r *store.UpgradeRequest) { r.State, r.ResumeAsked = "running", true })
	return s, a, e
}

// The resume goes only to the session the request was given to: a later
// session that takes the request over is told in the takeover that it was
// resumed, and is given no separate resume.
func TestTheResumeGoesOnlyToItsSession(t *testing.T) {
	s, a, _ := pausedUpgrade(t)
	e2 := s.helloUpgrades(a.id, "s1", linkv1alpha1.AgentMode_AGENT_MODE_MANAGE, true).GetEpoch()
	s.advance(apiserver.UpgradeTakeoverQuiet)
	if resp, _, err := s.poll(a.id, e2, "s1"); err != nil || resp.GetUpgradeResume() != nil || !resp.GetUpgrade().GetResumed() {
		t.Errorf("another session was given the resume: %v, %v", resp, err)
	}
}

// No resume is given once a caller asked to cancel the request.
func TestNoResumeAfterACancel(t *testing.T) {
	s, a, e := pausedUpgrade(t)
	if resp, _, _ := s.poll(a.id, e, "s1"); resp.GetUpgradeResume().GetRequest() != upA {
		t.Fatalf("no resume before the cancel: %v", resp)
	}
	s.cancelUpgrade(upA)
	if resp, _, err := s.poll(a.id, e, "s1"); err != nil || resp.GetUpgradeResume() != nil {
		t.Errorf("a resume after the cancel: %v, %v", resp, err)
	}
}

// An end without a reason is done only when it is true: a request of every
// machine names every machine of the cluster's view, each done or already
// at the version; a skipped machine is not done.
func TestAnUpgradeIsDoneOnlyWhenEveryMachineIs(t *testing.T) {
	s, a, e := givenUpgrade(t, nil)
	for name, ms := range map[string][]*linkv1alpha1.UpgradeMachineStep{
		"no machine":        nil,
		"one machine named": {upStep(upCP, true, "done")},
		"a skipped machine": {upStep(upCP, true, "done"), upStep(upWorker, false, "skipped")},
	} {
		if _, reason, err := s.upgradeReport(a.id, upgradeOf(e, "s1", upA, upEnded, "", ms...)); reason != RefusedReport || !stopAsked(err) {
			t.Errorf("%s: refused %q, %v", name, reason, err)
		}
	}
	if r := s.upgradeRow(upA); r.State != "sent" {
		t.Fatalf("a refused end changed the request: %+v", r)
	}
	if _, _, err := s.upgradeReport(a.id, upgradeOf(e, "s1", upA, upEnded, "", upStep(upCP, true, "done"), upStep(upWorker, false, "alreadyAt"))); err != nil {
		t.Fatal(err)
	}
	if r := s.upgradeRow(upA); r.State != "done" {
		t.Errorf("every machine done or already at the version: %+v", r)
	}
}

// A canceled request the agent keeps running is followed for its drain and
// the bound of a quiet agent from the cancel, then ends agentLost, however
// often the agent reports it.
func TestACanceledUpgradeIsNotFollowedForEver(t *testing.T) {
	s, a, e := givenUpgrade(t, nil)
	report := func() {
		t.Helper()
		if _, _, err := s.upgradeReport(a.id, upgradeOf(e, "s1", upA, upRunning, "", upStep(upCP, true, "draining"))); err != nil {
			t.Fatal(err)
		}
	}
	report()
	s.cancelUpgrade(upA)
	cancelAt := s.upgradeRow(upA).CancelAt.Int64
	bound := 600*time.Second + apiserver.ApplyLost
	for passed := time.Duration(0); passed+5*time.Minute < bound; passed += 5 * time.Minute {
		s.advance(5 * time.Minute)
		report()
	}
	if r := s.upgradeRow(upA); r.State != "running" {
		t.Fatalf("ended before its bound: %+v", r)
	}
	s.advance(5 * time.Minute)
	if _, _, err := s.poll(a.id, e, "s1"); err != nil {
		t.Fatal(err)
	}
	r := s.upgradeRow(upA)
	if r.State != "failed" || r.Reason.String != "agentLost" || r.EndedAt.Int64 != cancelAt+bound.Microseconds() {
		t.Errorf("a canceled request past its bound: %+v", r)
	}
}

// The hub's sweep ends what waited too long also when nobody touches the
// cluster, at the moment each bound ran out.
func TestTheSweepEndsUpgradesThatWaitedTooLong(t *testing.T) {
	s, a, e := givenUpgrade(t, nil)
	if _, _, err := s.upgradeReport(a.id, upgradeOf(e, "s1", upA, upRunning, "", upStep(upCP, true, "installing"))); err != nil {
		t.Fatal(err)
	}
	s.attach("cl-3")
	s.upgradeRequest("cl-3", upB, 0, nil)
	sweep := func() {
		t.Helper()
		if err := apiserver.SweepUpgradeRequests(context.Background(), s.store, nil, nil, 0, 0, s.now()); err != nil {
			t.Fatal(err)
		}
	}
	s.advance(apiserver.ApplyLost)
	sweep()
	if r := s.upgradeRow(upA); r.State != "failed" || r.Reason.String != "agentLost" {
		t.Errorf("a quiet running request: %+v", r)
	}
	if r := s.upgradeRow(upB); r.State != "pending" {
		t.Errorf("a pending request ended before its bound: %+v", r)
	}
	s.advance(apiserver.UpgradeNotTaken)
	sweep()
	if r := s.upgradeRow(upB); r.State != "failed" || r.Reason.String != "notTaken" || r.EndedAt.Int64 != r.CreatedAt+apiserver.UpgradeNotTaken.Microseconds() {
		t.Errorf("an old pending request: %+v", r)
	}
}

// An end without a reason that names no machine is refused, also when the
// cluster's view holds none to name.
func TestAnUpgradeEndNamingNoMachineIsRefused(t *testing.T) {
	s, a, e := givenUpgrade(t, nil)
	s.write(func(ctx context.Context, q store.Queries) error {
		for _, m := range []string{upCP, upWorker} {
			if _, err := q.DeleteMachine(ctx, apiserver.MachineID("cl-1", m)); err != nil {
				return err
			}
		}
		return nil
	})
	if _, reason, _ := s.upgradeReport(a.id, upgradeOf(e, "s1", upA, upEnded, "")); reason != RefusedReport {
		t.Errorf("an end naming no machine: refused %q", reason)
	}
	if r := s.upgradeRow(upA); r.State != "sent" {
		t.Errorf("changed: %+v", r)
	}
}

// The Hello records the session in which the agent said that it takes a
// named schematic: only with upgrade_requests in the manage mode, none when
// the Hello does not say it.
func TestTheHelloRecordsWhetherTheAgentTakesASchematic(t *testing.T) {
	s := newStand(t)
	s.withUpgrades()
	a, _ := s.joined("cl-1", "s1")
	s.upgradeCluster("cl-1")
	hello := func(mode linkv1alpha1.AgentMode, runs, schematic bool) int64 {
		t.Helper()
		req := helloOf("s1")
		req.Mode, req.UpgradeRequests, req.UpgradeSchematic = mode, runs, schematic
		resp, reason := helloTo(t, s.server, a.id, req)
		if reason != "" || resp.GetSession() == nil {
			t.Fatalf("no session: %v, refused %q", resp, reason)
		}
		return int64(resp.GetSession().GetEpoch())
	}
	for _, c := range []struct {
		mode            linkv1alpha1.AgentMode
		runs, schematic bool
		want            bool
	}{
		{linkv1alpha1.AgentMode_AGENT_MODE_MANAGE, true, true, true},
		{linkv1alpha1.AgentMode_AGENT_MODE_MANAGE, true, false, false},
		{linkv1alpha1.AgentMode_AGENT_MODE_MANAGE, false, true, false},
		{linkv1alpha1.AgentMode_AGENT_MODE_OBSERVE, true, true, false},
	} {
		epoch := hello(c.mode, c.runs, c.schematic)
		want := int64(0)
		if c.want {
			want = epoch
		}
		if got := s.clusterRow("cl-1").AgentUpgradeSchematicEpoch; got != want {
			t.Errorf("mode %v, upgrade_requests %v, upgrade_schematic %v: recorded epoch %d, want %d", c.mode, c.runs, c.schematic, got, want)
		}
	}
}

// The Hello records the session in which the agent said that it runs
// upgrade requests of kind kubernetes: only with upgrade_requests in the
// manage mode, none when the Hello does not say it.
func TestTheHelloRecordsWhetherTheAgentRunsKubernetes(t *testing.T) {
	s := newStand(t)
	s.withUpgrades()
	a, _ := s.joined("cl-1", "s1")
	s.upgradeCluster("cl-1")
	for _, c := range []struct {
		mode             linkv1alpha1.AgentMode
		runs, kubernetes bool
		want             bool
	}{
		{linkv1alpha1.AgentMode_AGENT_MODE_MANAGE, true, true, true},
		{linkv1alpha1.AgentMode_AGENT_MODE_MANAGE, true, false, false},
		{linkv1alpha1.AgentMode_AGENT_MODE_MANAGE, false, true, false},
		{linkv1alpha1.AgentMode_AGENT_MODE_OBSERVE, true, true, false},
	} {
		req := helloOf("s1")
		req.Mode, req.UpgradeRequests, req.UpgradeSchematic, req.UpgradeKubernetes = c.mode, c.runs, true, c.kubernetes
		resp, reason := helloTo(t, s.server, a.id, req)
		if reason != "" || resp.GetSession() == nil {
			t.Fatalf("no session: %v, refused %q", resp, reason)
		}
		want := int64(0)
		if c.want {
			want = int64(resp.GetSession().GetEpoch())
		}
		if got := s.clusterRow("cl-1").AgentUpgradeKubernetesEpoch; got != want {
			t.Errorf("mode %v, upgrade_requests %v, upgrade_kubernetes %v: recorded epoch %d, want %d", c.mode, c.runs, c.kubernetes, got, want)
		}
	}
}

// The Hello's word that the agent runs requests in steps is recorded for
// its session, only with upgrade_requests in the manage mode.
func TestTheHelloRecordsWhetherTheAgentRunsSteps(t *testing.T) {
	s := newStand(t)
	s.withUpgrades()
	a, _ := s.joined("cl-1", "s1")
	s.upgradeCluster("cl-1")
	for _, c := range []struct {
		mode        linkv1alpha1.AgentMode
		runs, steps bool
		want        bool
	}{
		{linkv1alpha1.AgentMode_AGENT_MODE_MANAGE, true, true, true},
		{linkv1alpha1.AgentMode_AGENT_MODE_MANAGE, true, false, false},
		{linkv1alpha1.AgentMode_AGENT_MODE_MANAGE, false, true, false},
		{linkv1alpha1.AgentMode_AGENT_MODE_OBSERVE, true, true, false},
	} {
		req := helloOf("s1")
		req.Mode, req.UpgradeRequests, req.UpgradeSchematic, req.UpgradeKubernetes, req.UpgradeSteps = c.mode, c.runs, true, true, c.steps
		resp, reason := helloTo(t, s.server, a.id, req)
		if reason != "" || resp.GetSession() == nil {
			t.Fatalf("no session: %v, refused %q", resp, reason)
		}
		want := int64(0)
		if c.want {
			want = int64(resp.GetSession().GetEpoch())
		}
		if got := s.clusterRow("cl-1").AgentUpgradeStepsEpoch; got != want {
			t.Errorf("mode %v, upgrade_requests %v, upgrade_steps %v: recorded epoch %d, want %d", c.mode, c.runs, c.steps, got, want)
		}
	}
}

// The answer to a report taken says where the run pauses: as asked, after
// each step, or none.
func TestTheTakenReportSaysThePauses(t *testing.T) {
	for _, c := range []struct {
		name string
		edit func(r *store.UpgradeRequest)
		want linkv1alpha1.UpgradePauses
	}{
		{"as asked", func(r *store.UpgradeRequest) { r.PauseAfterFirstWorker = true }, linkv1alpha1.UpgradePauses_UPGRADE_PAUSES_AS_ASKED},
		{"each step", func(r *store.UpgradeRequest) { r.PauseAfterEachStep = true }, linkv1alpha1.UpgradePauses_UPGRADE_PAUSES_EACH_STEP},
		{"none", func(r *store.UpgradeRequest) { r.WithoutPauses = true }, linkv1alpha1.UpgradePauses_UPGRADE_PAUSES_NONE},
	} {
		t.Run(c.name, func(t *testing.T) {
			s := newStand(t)
			s.withUpgrades()
			a, _ := s.joined("cl-1", "s1")
			s.upgradeCluster("cl-1")
			req := helloOf("s1")
			req.Mode, req.UpgradeRequests, req.UpgradeSteps = linkv1alpha1.AgentMode_AGENT_MODE_MANAGE, true, true
			hello, reason := helloTo(t, s.server, a.id, req)
			if reason != "" || hello.GetSession() == nil {
				t.Fatalf("no session: %v, refused %q", hello, reason)
			}
			e := hello.GetSession().GetEpoch()
			s.upgradeRequest("cl-1", upA, 0, c.edit)
			if resp, _, err := s.poll(a.id, e, "s1"); err != nil || resp.GetUpgrade().GetRequest() != upA || resp.GetUpgrade().GetPauses() != c.want {
				t.Fatalf("the offer: %v, %v", resp, err)
			}
			resp, _, err := s.upgradeReport(a.id, upgradeOf(e, "s1", upA, upRunning, "", upStep(upCP, true, "pending"), upStep(upWorker, false, "pending")))
			if err != nil || resp.GetTaken() == nil || resp.GetTaken().GetPauses() != c.want {
				t.Errorf("taken: %v, %v; want %v", resp, err, c.want)
			}
		})
	}
}
