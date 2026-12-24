package link

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect"

	"github.com/minosfleet/minosd/internal/api/ids"
	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/hub/apiserver"
	intent "github.com/minosfleet/minosd/internal/intent/intentview"
	"github.com/minosfleet/minosd/internal/link/linkclient"
	"github.com/minosfleet/minosd/internal/link/linkv1alpha1"
	"github.com/minosfleet/minosd/internal/pki"
	"github.com/minosfleet/minosd/internal/store"
)

// The apply calls are asked of the server directly, as an identity the
// certificate check verified, as the intent's are; the requests are the
// API's rows, written by the hub's own hooks (apiserver.ApplyLink).

// withApply gives the stand's server the hub's apply hooks, with lost as
// the bound of a quiet request.
func (s *stand) withApply(lost time.Duration) {
	s.server.apply = &apiserver.ApplyLink{Lost: lost}
	s.server.applyWords = true
	s.server.intentReport = (&apiserver.IntentReports{Store: s.store}).Prepare
	s.server.intentSet = apiserver.LinkIntent
	s.server.configImport = &apiserver.ImportLink{}
}

// helloMode asks for a session saying the mode, as the present agent does.
func (s *stand) helloMode(id pki.AgentIdentity, stream string, mode linkv1alpha1.AgentMode) *linkv1alpha1.Session {
	s.t.Helper()
	req := helloOf(stream)
	req.Mode, req.IntentSettings, req.ChosenMachines = mode, true, true
	resp, reason := helloTo(s.t, s.server, id, req)
	if reason != "" || resp.GetSession() == nil {
		s.t.Fatalf("no session: %v, refused %q", resp, reason)
	}
	return resp.GetSession()
}

// clusterRow reads a cluster's row.
func (s *stand) clusterRow(id string) store.Cluster {
	var c store.Cluster
	s.write(func(ctx context.Context, q store.Queries) (err error) {
		c, err = q.GetCluster(ctx, id)
		return err
	})
	return c
}

// request records an apply request of the cluster as the API does, with
// the cluster taking requests and the intent at version 1: on chosen
// machines, 10.5.0.2 and .3 when none is named, bound to what each was judged on.
func (s *stand) request(clusterID, id string, chosen ...string) {
	s.saveIntent(clusterID, intentText, 1)
	if len(chosen) == 0 {
		chosen = []string{"10.5.0.2", "10.5.0.3"}
	}
	shown := make([]string, 0, len(chosen))
	for _, m := range chosen {
		shown = append(shown, `"`+m+`":"`+strings.Repeat("a", 64)+`"`)
	}
	now := s.now()
	s.write(func(ctx context.Context, q store.Queries) error {
		if _, err := q.SetClusterApply(ctx, clusterID, store.ApplyOnRequest); err != nil {
			return err
		}
		r := store.ApplyRequest{ID: id, ClusterID: clusterID, IntentVersion: 1, IntentDigest: intent.Digest(intentText),
			State: "pending", RequestedByKind: "user", RequestedByID: sql.NullString{String: "us-1", Valid: true},
			CreatedAt: store.Micros(now), UpdatedAt: store.Micros(now), Machines: "[]",
			ChosenMachines: sql.NullString{String: `["` + strings.Join(chosen, `","`) + `"]`, Valid: true},
			Shown:          sql.NullString{String: "{" + strings.Join(shown, ",") + "}", Valid: true}}
		return q.InsertApplyRequest(ctx, r)
	})
}

func (s *stand) applyRow(id string) store.ApplyRequest {
	var r store.ApplyRequest
	s.write(func(ctx context.Context, q store.Queries) (err error) {
		r, err = q.GetApplyRequest(ctx, id)
		return err
	})
	return r
}

func (s *stand) poll(id pki.AgentIdentity, epoch uint64, stream string) (*linkv1alpha1.ApplyPollResponse, Refusal, error) {
	s.t.Helper()
	resp, err := s.server.applyPoll(context.Background(), id, &linkv1alpha1.ApplyPollRequest{Epoch: epoch, Stream: stream}, "test")
	return resp, refusalOf(err), err
}

func (s *stand) progress(id pki.AgentIdentity, req *linkv1alpha1.ApplyProgressRequest) (*linkv1alpha1.ApplyProgressResponse, Refusal, error) {
	s.t.Helper()
	resp, err := s.server.applyProgress(context.Background(), id, req, "test")
	return resp, refusalOf(err), err
}

const (
	reqA = "ar-000000000000000000000001"
	reqB = "ar-000000000000000000000002"
)

func progressOf(epoch uint64, stream, request string, ended bool, machines ...*linkv1alpha1.MachineStep) *linkv1alpha1.ApplyProgressRequest {
	p := &linkv1alpha1.ApplyProgressRequest{Epoch: epoch, Stream: stream, Request: request, Phase: linkv1alpha1.ApplyPhase_APPLY_PHASE_RUNNING, Machines: machines}
	if ended {
		p.Phase = linkv1alpha1.ApplyPhase_APPLY_PHASE_ENDED
	}
	return p
}

func machineStep(addr string, cp bool, state, reason string) *linkv1alpha1.MachineStep {
	return &linkv1alpha1.MachineStep{Machine: addr, ControlPlane: cp, State: state, Reason: reason, StartedMicros: 1, EndedMicros: 2}
}

// A hub without the hooks answers both calls "unimplemented", as a hub of a
// version without them, and its session does not say that it takes
// requests: an agent of this version never asks it.
func TestAHubWithoutApplyAnswersUnimplemented(t *testing.T) {
	s := newStand(t)
	a, _ := s.joined("cl-1", "s1")
	sess := s.helloMode(a.id, "s1", linkv1alpha1.AgentMode_AGENT_MODE_MANAGE)
	if sess.GetApplyRequests() {
		t.Error("a hub without apply requests says it takes them")
	}
	_, _, err := s.poll(a.id, sess.GetEpoch(), "s1")
	if connect.CodeOf(err) != connect.CodeUnimplemented {
		t.Errorf("a poll: %v; want unimplemented", err)
	}
	_, _, err = s.progress(a.id, progressOf(sess.GetEpoch(), "s1", reqA, false))
	if connect.CodeOf(err) != connect.CodeUnimplemented {
		t.Errorf("a report: %v; want unimplemented", err)
	}
	if c := s.clusterRow("cl-1"); c.AgentMode != store.AgentObserve {
		t.Errorf("a hub without the hooks kept the mode %q", c.AgentMode)
	}
}

// A Hello records the mode it says, and an agent that says none (an older
// one) observes; a Busy Hello records nothing.
func TestTheHelloRecordsTheAgentsMode(t *testing.T) {
	s := newStand(t)
	s.withApply(0)
	a, _ := s.joined("cl-1", "s1")
	sess := s.helloMode(a.id, "s1", linkv1alpha1.AgentMode_AGENT_MODE_MANAGE)
	if !sess.GetApplyRequests() {
		t.Error("the session does not say that the hub takes apply requests")
	}
	if c := s.clusterRow("cl-1"); c.AgentMode != store.AgentManage {
		t.Errorf("after a Hello in the manage mode: %q", c.AgentMode)
	}
	// Another stream while this one is live: Busy, and nothing written.
	req := helloOf("s2")
	resp, _ := helloTo(t, s.server, a.id, req)
	if resp.GetBusy() == nil {
		t.Fatalf("a second stream: %v", resp)
	}
	if c := s.clusterRow("cl-1"); c.AgentMode != store.AgentManage {
		t.Errorf("a Busy Hello changed the mode to %q", c.AgentMode)
	}
	s.helloMode(a.id, "s1", linkv1alpha1.AgentMode_AGENT_MODE_UNSPECIFIED)
	if c := s.clusterRow("cl-1"); c.AgentMode != store.AgentObserve {
		t.Errorf("an agent that says no mode: %q", c.AgentMode)
	}
}

// The hub offers a request only to a session whose Hello said the manage
// mode; an agent that says observe has the open request failed, and is
// offered nothing.
func TestAnOfferGoesOnlyToAnAgentThatManages(t *testing.T) {
	s := newStand(t)
	s.withApply(0)
	a, _ := s.joined("cl-1", "s1")
	s.request("cl-1", reqA)
	e := s.helloMode(a.id, "s1", linkv1alpha1.AgentMode_AGENT_MODE_OBSERVE).GetEpoch()
	resp, reason, err := s.poll(a.id, e, "s1")
	if err != nil || resp.GetNone() == nil {
		t.Fatalf("a poll of an agent that observes: %v, %q, %v; want none", resp, reason, err)
	}
	if r := s.applyRow(reqA); r.State != "failed" || r.Reason.String != "agentObserves" {
		t.Errorf("the request of an agent that observes: %s %s", r.State, r.Reason.String)
	}

	s.request("cl-1", reqB)
	e = s.helloMode(a.id, "s1", linkv1alpha1.AgentMode_AGENT_MODE_MANAGE).GetEpoch()
	resp, _, err = s.poll(a.id, e, "s1")
	o := resp.GetChosen()
	if err != nil || o.GetRequest() != reqB || o.GetIntentVersion() != 1 || o.GetIntentDigest() != intent.Digest(intentText) {
		t.Fatalf("the offer: %v, %v", resp, err)
	}
	if r := s.applyRow(reqB); r.State != "sent" || !r.SentAt.Valid {
		t.Errorf("an offered request: %s", r.State)
	}
	// The answer may be lost: the same request is offered again.
	resp, _, _ = s.poll(a.id, e, "s1")
	if resp.GetChosen().GetRequest() != reqB {
		t.Errorf("a second poll: %v", resp)
	}
	// Under report the hub gives nothing.
	s.write(func(ctx context.Context, q store.Queries) error {
		_, err := q.SetClusterApply(ctx, "cl-1", store.ApplyReport)
		return err
	})
	if resp, _, _ = s.poll(a.id, e, "s1"); resp.GetNone() == nil {
		t.Errorf("a poll under report: %v", resp)
	}
}

// A request limited to chosen machines goes, in a reply of its own, only
// to a session whose Hello said that it takes one; an agent that did not
// say so (of an earlier version) has it failed, and is never offered it as
// a request of every machine.
func TestAChosenRequestGoesOnlyToAnAgentThatTakesIt(t *testing.T) {
	s := newStand(t)
	s.withApply(0)
	a, _ := s.joined("cl-1", "s1")
	s.request("cl-1", reqA, "10.5.0.3")
	says := helloOf("s1")
	says.Mode, says.IntentSettings = linkv1alpha1.AgentMode_AGENT_MODE_MANAGE, true
	hr, reason := helloTo(t, s.server, a.id, says)
	if reason != "" || hr.GetSession() == nil {
		t.Fatalf("no session: %v %q", hr, reason)
	}
	e := hr.GetSession().GetEpoch()
	if c := s.clusterRow("cl-1"); c.AgentChooses {
		t.Error("an agent that said nothing of chosen machines is held to take them")
	}
	resp, _, err := s.poll(a.id, e, "s1")
	if err != nil || resp.GetNone() == nil {
		t.Fatalf("a chosen request to an agent that cannot take it: %v, %v; want none", resp, err)
	}
	if r := s.applyRow(reqA); r.State != "failed" || r.Reason.String != "agentCannotChoose" {
		t.Errorf("the request: %s %s", r.State, r.Reason.String)
	}

	s.request("cl-1", reqB, "10.5.0.3", "10.5.0.2")
	req := helloOf("s1")
	req.Mode, req.IntentSettings, req.ChosenMachines = linkv1alpha1.AgentMode_AGENT_MODE_MANAGE, true, true
	hr, reason = helloTo(t, s.server, a.id, req)
	if reason != "" || hr.GetSession() == nil {
		t.Fatalf("no session: %v %q", hr, reason)
	}
	if c := s.clusterRow("cl-1"); !c.AgentChooses {
		t.Error("the Hello's word that the agent takes chosen machines was not kept")
	}
	resp, _, err = s.poll(a.id, hr.GetSession().GetEpoch(), "s1")
	o := resp.GetChosen()
	if err != nil || resp.GetOffer() != nil || o.GetRequest() != reqB || strings.Join(o.GetMachines(), " ") != "10.5.0.3 10.5.0.2" {
		t.Fatalf("the chosen offer: %v, %v", resp, err)
	}

	// Observing, an agent's word of chosen machines means nothing.
	req.Mode = linkv1alpha1.AgentMode_AGENT_MODE_OBSERVE
	helloTo(t, s.server, a.id, req)
	if c := s.clusterRow("cl-1"); c.AgentChooses {
		t.Error("an observing agent is held to take chosen machines")
	}
}

// A request made while the cluster's agent observes (its Hello said so
// before the request) is not offered: the poll reads the mode the Hello
// recorded.
func TestARequestIsNotOfferedToASessionThatObserves(t *testing.T) {
	s := newStand(t)
	s.withApply(0)
	a, _ := s.joined("cl-1", "s1")
	e := s.helloMode(a.id, "s1", linkv1alpha1.AgentMode_AGENT_MODE_OBSERVE).GetEpoch()
	s.request("cl-1", reqA)
	if resp, _, err := s.poll(a.id, e, "s1"); err != nil || resp.GetNone() == nil {
		t.Errorf("a poll of a session that observes: %v, %v; want none", resp, err)
	}
	if r := s.applyRow(reqA); r.State != "pending" {
		t.Errorf("the request was taken from a session that observes: %s", r.State)
	}
}

// A request is offered only for the intent it names: one whose intent was
// replaced since fails, and nothing is offered.
func TestARequestOfAReplacedIntentIsNotOffered(t *testing.T) {
	s := newStand(t)
	s.withApply(0)
	a, _ := s.joined("cl-1", "s1")
	s.request("cl-1", reqA)
	s.saveIntent("cl-1", "machine:\n  install:\n    disk: /dev/sdb\n", 2)
	e := s.helloMode(a.id, "s1", linkv1alpha1.AgentMode_AGENT_MODE_MANAGE).GetEpoch()
	if resp, _, _ := s.poll(a.id, e, "s1"); resp.GetNone() == nil {
		t.Errorf("a poll: %v", resp)
	}
	if r := s.applyRow(reqA); r.State != "failed" || r.Reason.String != "intentChanged" {
		t.Errorf("the request: %s %s", r.State, r.Reason.String)
	}
}

// A report runs the request and its end ends it; a cancel asks the agent
// to stop; a request the cluster does not have is unknown; another
// session's report is Fenced and changes nothing.
func TestAReportRunsAndEndsTheRequest(t *testing.T) {
	s := newStand(t)
	s.withApply(0)
	a, _ := s.joined("cl-1", "s1")
	b, eb := s.joined("cl-2", "s1")
	s.machine("cl-1", "10.5.0.2")
	s.request("cl-1", reqA)
	e := s.helloMode(a.id, "s1", linkv1alpha1.AgentMode_AGENT_MODE_MANAGE).GetEpoch()
	if resp, _, _ := s.poll(a.id, e, "s1"); resp.GetChosen() == nil {
		t.Fatalf("no offer: %v", resp)
	}

	resp, reason, err := s.progress(a.id, progressOf(e+7, "s1", reqA, false))
	if err != nil || resp.GetFenced() == nil {
		t.Errorf("another session's report: %v, %q, %v", resp, reason, err)
	}
	if r := s.applyRow(reqA); r.State != "sent" {
		t.Errorf("a Fenced report changed the request: %s", r.State)
	}
	// Another cluster's agent does not know the request.
	if resp, _, err := s.progress(b.id, progressOf(eb, "s1", reqA, false)); err != nil || resp.GetUnknown() == nil {
		t.Errorf("another cluster's report: %v, %v", resp, err)
	}

	resp, _, err = s.progress(a.id, progressOf(e, "s1", reqA, false, machineStep("10.5.0.2", true, "applying", "")))
	if err != nil || resp.GetTaken() == nil || resp.GetTaken().GetStop() {
		t.Fatalf("a running report: %v, %v", resp, err)
	}
	if r := s.applyRow(reqA); r.State != "running" || !r.StartedAt.Valid || !strings.Contains(r.Machines, `"applying"`) {
		t.Errorf("running: %+v", r)
	}
	s.write(func(ctx context.Context, q store.Queries) error {
		r, err := q.GetApplyRequest(ctx, reqA)
		if err != nil {
			return err
		}
		r.CancelRequested = true
		_, err = q.UpdateApplyRequest(ctx, r)
		return err
	})
	resp, _, _ = s.progress(a.id, progressOf(e, "s1", reqA, false, machineStep("10.5.0.2", true, "applying", "")))
	if !resp.GetTaken().GetStop() {
		t.Errorf("a canceled request is not stopped: %v", resp)
	}
	resp, _, err = s.progress(a.id, progressOf(e, "s1", reqA, true,
		machineStep("10.5.0.2", true, "confirmed", ""), machineStep("10.5.0.3", false, "skipped", "canceled")))
	if err != nil || !resp.GetTaken().GetStop() {
		t.Fatalf("the end: %v, %v", resp, err)
	}
	if r := s.applyRow(reqA); r.State != "canceled" || r.Reason.String != "canceled" || !r.EndedAt.Valid {
		t.Errorf("ended under a cancel: %+v", r)
	}
	// A late copy of the end changes nothing and stops.
	if resp, _, _ := s.progress(a.id, progressOf(e, "s1", reqA, true, machineStep("10.5.0.2", true, "confirmed", ""), machineStep("10.5.0.3", false, "skipped", "canceled"))); !resp.GetTaken().GetStop() {
		t.Errorf("a late copy: %v", resp)
	}
}

// An end that names no reason and not every machine of the run is refused:
// nothing of it is taken for the end.
func TestAnEndNamesEveryMachineOfTheRun(t *testing.T) {
	s := newStand(t)
	s.withApply(0)
	a, _ := s.joined("cl-1", "s1")
	s.request("cl-1", reqA)
	e := s.helloMode(a.id, "s1", linkv1alpha1.AgentMode_AGENT_MODE_MANAGE).GetEpoch()
	s.poll(a.id, e, "s1")
	for name, machines := range map[string][]*linkv1alpha1.MachineStep{"none": nil, "one of two": {machineStep("10.5.0.2", true, "confirmed", "")}} {
		if _, reason, err := s.progress(a.id, progressOf(e, "s1", reqA, true, machines...)); reason != RefusedReport {
			t.Errorf("%s: refused %q, %v; want %s", name, reason, err, RefusedReport)
		}
		if r := s.applyRow(reqA); r.State != "sent" {
			t.Errorf("%s: the request is %s", name, r.State)
		}
	}
}

// Every machine confirmed or already meeting the intent is done; any other
// end is failed; a refusal of the run is its reason.
func TestTheEndOfARunIsJudgedByItsMachines(t *testing.T) {
	cases := []struct {
		name          string
		machines      []*linkv1alpha1.MachineStep
		refused       string
		state, reason string
	}{
		{"all confirmed", []*linkv1alpha1.MachineStep{machineStep("10.5.0.2", true, "confirmed", ""), machineStep("10.5.0.3", false, "refused", "noChange")}, "", "done", ""},
		{"a rollback", []*linkv1alpha1.MachineStep{machineStep("10.5.0.2", true, "confirmed", ""), machineStep("10.5.0.3", false, "rolledBack", "gatesFailed")}, "", "failed", "machineNotConfirmed"},
		{"refused before any machine", nil, "membersUnknown", "failed", "membersUnknown"},
		{"the agent read another intent", nil, "intentChanged", "failed", "intentChanged"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s := newStand(t)
			s.withApply(0)
			a, _ := s.joined("cl-1", "s1")
			s.request("cl-1", reqA)
			e := s.helloMode(a.id, "s1", linkv1alpha1.AgentMode_AGENT_MODE_MANAGE).GetEpoch()
			s.poll(a.id, e, "s1")
			p := progressOf(e, "s1", reqA, true, c.machines...)
			p.Refused = c.refused
			if _, reason, err := s.progress(a.id, p); err != nil {
				t.Fatalf("refused %q: %v", reason, err)
			}
			if r := s.applyRow(reqA); r.State != c.state || r.Reason.String != c.reason {
				t.Errorf("%s %s; want %s %s", r.State, r.Reason.String, c.state, c.reason)
			}
		})
	}
}

// A report is held to the closed lists whole: nothing of a refused one is
// kept, and the refusal names a rule, never what the agent sent.
func TestAReportIsHeldToTheClosedLists(t *testing.T) {
	const plant = "secret-plant-7c1"
	cases := map[string]*linkv1alpha1.MachineStep{
		"a state off the list":   machineStep("10.5.0.2", true, "kept"+"Plant", ""),
		"a reason off the list":  machineStep("10.5.0.2", true, "failed", "talosSaid"),
		"a machine not an addr":  machineStep("node-"+plant, true, "failed", ""),
		"an address with a zone": machineStep("fe80::1%eth0", true, "failed", ""),
	}
	for name, m := range cases {
		t.Run(name, func(t *testing.T) {
			s := newStand(t)
			s.withApply(0)
			a, _ := s.joined("cl-1", "s1")
			s.request("cl-1", reqA)
			e := s.helloMode(a.id, "s1", linkv1alpha1.AgentMode_AGENT_MODE_MANAGE).GetEpoch()
			s.poll(a.id, e, "s1")
			_, reason, err := s.progress(a.id, progressOf(e, "s1", reqA, true, m))
			if err == nil || (reason != RefusedReport && reason != RefusedRequest) {
				t.Errorf("taken: %q, %v", reason, err)
			}
			if r := s.applyRow(reqA); r.State != "sent" || r.Machines != "[]" {
				t.Errorf("a refused report changed the request: %+v", r)
			}
			if strings.Contains(s.logs.String(), plant) || (err != nil && strings.Contains(err.Error(), plant)) {
				t.Error("what the agent sent is in the log or the answer")
			}
		})
	}
	t.Run("a refusal of the run off the list", func(t *testing.T) {
		s := newStand(t)
		s.withApply(0)
		a, _ := s.joined("cl-1", "s1")
		s.request("cl-1", reqA)
		e := s.helloMode(a.id, "s1", linkv1alpha1.AgentMode_AGENT_MODE_MANAGE).GetEpoch()
		s.poll(a.id, e, "s1")
		p := progressOf(e, "s1", reqA, true)
		p.Refused = "talosSaid"
		if _, reason, _ := s.progress(a.id, p); reason != RefusedReport {
			t.Errorf("refused %q", reason)
		}
	})
	t.Run("the form", func(t *testing.T) {
		s := newStand(t)
		s.withApply(0)
		a, _ := s.joined("cl-1", "s1")
		e := s.helloMode(a.id, "s1", linkv1alpha1.AgentMode_AGENT_MODE_MANAGE).GetEpoch()
		for what, p := range map[string]*linkv1alpha1.ApplyProgressRequest{
			"a request that is no id":  progressOf(e, "s1", "ar-x", false),
			"no phase":                 {Epoch: e, Stream: "s1", Request: reqA},
			"a refusal while running":  {Epoch: e, Stream: "s1", Request: reqA, Phase: linkv1alpha1.ApplyPhase_APPLY_PHASE_RUNNING, Refused: "busy"},
			"a refusal with machines":  {Epoch: e, Stream: "s1", Request: reqA, Phase: linkv1alpha1.ApplyPhase_APPLY_PHASE_ENDED, Refused: "busy", Machines: []*linkv1alpha1.MachineStep{machineStep("10.5.0.2", true, "failed", "")}},
			"a negative time":          progressOf(e, "s1", reqA, false, &linkv1alpha1.MachineStep{Machine: "10.5.0.2", State: "applying", StartedMicros: -1}),
			"more machines than a run": progressOf(e, "s1", reqA, false, manyMachines(maxApplyMachines+1)...),
			"a reason that is no word": progressOf(e, "s1", reqA, false, machineStep("10.5.0.2", true, "failed", "two words")),
		} {
			if _, reason, _ := s.progress(a.id, p); reason != RefusedRequest {
				t.Errorf("%s: refused %q; want %q", what, reason, RefusedRequest)
			}
		}
	})
}

func manyMachines(n int) []*linkv1alpha1.MachineStep {
	out := make([]*linkv1alpha1.MachineStep, n)
	for i := range out {
		out[i] = machineStep("10.6.0."+string(rune('0'+i%10)), false, "pending", "")
	}
	return out
}

// A request the agent stops speaking of fails agentLost once the bound
// passes; a report of it afterwards is kept for its machines and answered
// "stop". A request nobody takes fails notTaken.
func TestAQuietRequestIsLost(t *testing.T) {
	s := newStand(t)
	s.withApply(time.Minute)
	a, _ := s.joined("cl-1", "s1")
	s.request("cl-1", reqA)
	e := s.helloMode(a.id, "s1", linkv1alpha1.AgentMode_AGENT_MODE_MANAGE).GetEpoch()
	s.poll(a.id, e, "s1")
	if resp, _, _ := s.progress(a.id, progressOf(e, "s1", reqA, false, machineStep("10.5.0.2", true, "applying", ""))); resp.GetTaken().GetStop() {
		t.Fatalf("a running request is stopped: %v", resp)
	}
	s.advance(59 * time.Second)
	s.poll(a.id, e, "s1")
	if r := s.applyRow(reqA); r.State != "running" {
		t.Fatalf("before the bound: %s", r.State)
	}
	s.advance(2 * time.Second)
	if resp, _, _ := s.poll(a.id, e, "s1"); resp.GetNone() == nil {
		t.Errorf("a poll after the bound: %v", resp)
	}
	if r := s.applyRow(reqA); r.State != "failed" || r.Reason.String != "agentLost" {
		t.Errorf("after the bound: %s %s", r.State, r.Reason.String)
	}
	resp, _, err := s.progress(a.id, progressOf(e, "s1", reqA, true, machineStep("10.5.0.2", true, "failed", "canceled"), machineStep("10.5.0.3", false, "skipped", "canceled")))
	if err != nil || !resp.GetTaken().GetStop() {
		t.Errorf("a late report: %v, %v", resp, err)
	}
	if r := s.applyRow(reqA); r.State != "failed" || !strings.Contains(r.Machines, `"canceled"`) {
		t.Errorf("a late report's machines are not kept: %+v", r)
	}

	// A request offered again and again, and never taken, is lost too.
	s.request("cl-1", reqB)
	for range 3 {
		if resp, _, _ := s.poll(a.id, e, "s1"); resp.GetChosen().GetRequest() != reqB {
			t.Fatalf("no offer: %v; the request %+v", resp, s.applyRow(reqB))
		}
		s.advance(20 * time.Second)
	}
	if resp, _, _ := s.poll(a.id, e, "s1"); resp.GetNone() == nil {
		t.Errorf("a request offered for longer than the bound is offered still: %v", resp)
	}
	if r := s.applyRow(reqB); r.State != "failed" || r.Reason.String != "agentLost" {
		t.Errorf("a request never taken: %s %s", r.State, r.Reason.String)
	}

	s.request("cl-1", "ar-000000000000000000000003")
	s.advance(time.Minute)
	if err := apiserver.SweepApplyRequests(context.Background(), s.store, nil, nil, time.Minute, s.now()); err != nil {
		t.Fatal(err)
	}
	if r := s.applyRow("ar-000000000000000000000003"); r.State != "failed" || r.Reason.String != string(server.ApplyReasonNotTaken) {
		t.Errorf("a request nobody took: %s %s", r.State, r.Reason.String)
	}
}

// The ids the API gives requests are in the form the link takes, on the
// hub's side and in the agent's client (linkclient's own test holds the
// same).
func TestTheAPIsRequestIDsAreInTheLinksForm(t *testing.T) {
	for range 20 {
		if id := ids.New("ar"); !ApplyRequestIDRE.MatchString(id) {
			t.Fatalf("the API's id %q is not in the link's form", id)
		}
	}
}

// A request is offered in one session only: polled from another session
// while it is sent, it fails rather than being given to a second run.
func TestASentRequestIsNotOfferedInAnotherSession(t *testing.T) {
	s := newStand(t)
	s.withApply(0)
	a, _ := s.joined("cl-1", "s1")
	s.request("cl-1", reqA)
	e := s.helloMode(a.id, "s1", linkv1alpha1.AgentMode_AGENT_MODE_MANAGE).GetEpoch()
	if resp, _, _ := s.poll(a.id, e, "s1"); resp.GetChosen().GetRequest() != reqA {
		t.Fatalf("no offer: %v", resp)
	}
	e2 := s.helloMode(a.id, "s1", linkv1alpha1.AgentMode_AGENT_MODE_MANAGE).GetEpoch()
	if resp, _, _ := s.poll(a.id, e2, "s1"); resp.GetNone() == nil {
		t.Errorf("a sent request offered in another session: %v", resp)
	}
	if r := s.applyRow(reqA); r.State != "failed" || r.Reason.String != "agentLost" {
		t.Errorf("the request: %s %s", r.State, r.Reason.String)
	}
}

// The intent replaced while the run goes: the next answer is stop.
func TestAReplacedIntentStopsTheRun(t *testing.T) {
	s := newStand(t)
	s.withApply(0)
	a, _ := s.joined("cl-1", "s1")
	s.request("cl-1", reqA)
	e := s.helloMode(a.id, "s1", linkv1alpha1.AgentMode_AGENT_MODE_MANAGE).GetEpoch()
	s.poll(a.id, e, "s1")
	running := progressOf(e, "s1", reqA, false, machineStep("10.5.0.2", true, "applying", ""))
	if resp, _, _ := s.progress(a.id, running); resp.GetTaken() == nil || resp.GetTaken().GetStop() {
		t.Fatalf("a running report: %v", resp)
	}
	s.saveIntent("cl-1", "machine:\n  install:\n    disk: /dev/sdb\n", 2)
	if resp, _, _ := s.progress(a.id, running); !resp.GetTaken().GetStop() {
		t.Errorf("a run of a replaced intent is not stopped: %v", resp)
	}
	if r := s.applyRow(reqA); r.State != "running" {
		t.Errorf("the request ends on the agent's word, not before: %s", r.State)
	}
}

// Nothing of a final request changes; a request the hub ended without the
// agent (lost) takes the agent's machines until its own end, and nothing
// after it.
func TestNothingFinalChanges(t *testing.T) {
	s := newStand(t)
	s.withApply(time.Minute)
	a, _ := s.joined("cl-1", "s1")
	s.request("cl-1", reqA)
	e := s.helloMode(a.id, "s1", linkv1alpha1.AgentMode_AGENT_MODE_MANAGE).GetEpoch()
	s.poll(a.id, e, "s1")
	s.progress(a.id, progressOf(e, "s1", reqA, true, machineStep("10.5.0.2", true, "confirmed", ""), machineStep("10.5.0.3", false, "confirmed", "")))
	done := s.applyRow(reqA)
	if done.State != "done" || !done.AgentEnded {
		t.Fatalf("the end: %+v", done)
	}
	resp, _, _ := s.progress(a.id, progressOf(e, "s1", reqA, true, machineStep("10.5.0.2", true, "failed", "overwritten"), machineStep("10.5.0.3", false, "confirmed", "")))
	if !resp.GetTaken().GetStop() {
		t.Errorf("a report of a done request: %v", resp)
	}
	if r := s.applyRow(reqA); r.Machines != done.Machines || r.UpdatedAt != done.UpdatedAt {
		t.Errorf("a done request changed: %s", r.Machines)
	}

	s.request("cl-1", reqB)
	s.poll(a.id, e, "s1")
	s.progress(a.id, progressOf(e, "s1", reqB, false, machineStep("10.5.0.2", true, "applying", "")))
	s.advance(2 * time.Minute)
	s.poll(a.id, e, "s1")
	if r := s.applyRow(reqB); r.Reason.String != "agentLost" {
		t.Fatalf("not lost: %+v", r)
	}
	s.progress(a.id, progressOf(e, "s1", reqB, false, machineStep("10.5.0.2", true, "applying", ""), machineStep("10.5.0.3", false, "pending", "")))
	s.progress(a.id, progressOf(e, "s1", reqB, true, machineStep("10.5.0.2", true, "rolledBack", "canceled"), machineStep("10.5.0.3", false, "skipped", "canceled")))
	lost := s.applyRow(reqB)
	if lost.State != "failed" || !lost.AgentEnded || !strings.Contains(lost.Machines, `"rolledBack"`) {
		t.Errorf("a lost request does not hold the agent's end: %+v", lost)
	}
	s.progress(a.id, progressOf(e, "s1", reqB, true, machineStep("10.5.0.2", true, "confirmed", ""), machineStep("10.5.0.3", false, "confirmed", "")))
	if r := s.applyRow(reqB); r.Machines != lost.Machines {
		t.Errorf("a lost request changed after the agent's end: %s", r.Machines)
	}
}

// A refused report asks the agent to stop, by the header both ends name.
func TestARefusedReportCarriesStop(t *testing.T) {
	if ApplyStopHeader != linkclient.ApplyStopHeader {
		t.Fatalf("the hub sets %q and the agent reads %q", ApplyStopHeader, linkclient.ApplyStopHeader)
	}
	s := newStand(t)
	s.withApply(0)
	a, _ := s.joined("cl-1", "s1")
	s.request("cl-1", reqA)
	e := s.helloMode(a.id, "s1", linkv1alpha1.AgentMode_AGENT_MODE_MANAGE).GetEpoch()
	s.poll(a.id, e, "s1")
	for what, p := range map[string]*linkv1alpha1.ApplyProgressRequest{
		"off the lists": progressOf(e, "s1", reqA, false, machineStep("10.5.0.2", true, "keptPlant", "")),
		"out of form":   progressOf(e, "s1", reqA, false, machineStep("10.5.0.2", true, "two words", "")),
	} {
		_, _, err := s.progress(a.id, p)
		var cerr *connect.Error
		if !errors.As(err, &cerr) || cerr.Meta().Get(ApplyStopHeader) != "1" {
			t.Errorf("%s: the refusal does not ask to stop: %v", what, err)
		}
	}
}

// The newest requests of a cluster are kept; ended ones beyond them go.
func TestOldRequestsAreNotKeptForEver(t *testing.T) {
	s := newStand(t)
	s.withApply(0)
	s.joined("cl-1", "s1")
	s.request("cl-1", reqA)
	s.write(func(ctx context.Context, q store.Queries) error {
		for i := range store.ApplyRequestsKept + 5 {
			now := int64(1000 + i)
			if err := q.InsertApplyRequest(ctx, store.ApplyRequest{ID: fmt.Sprintf("ar-old-%03d", i), ClusterID: "cl-1", IntentVersion: 1,
				IntentDigest: "d", State: "done", RequestedByKind: "user", CreatedAt: now, UpdatedAt: now, Machines: "[]"}); err != nil {
				return err
			}
		}
		ids, err := q.DeleteApplyRequestsBeyond(ctx, "cl-1", store.ApplyRequestsKept)
		if err == nil && len(ids) != 6 {
			t.Errorf("deleted %d, want 6 (the open request is among the newest)", len(ids))
		}
		return err
	})
	if r := s.applyRow(reqA); r.State != "pending" {
		t.Errorf("the open request was deleted: %+v", r)
	}
}

// A sent request canceled at the hub ends canceled when the agent asks in
// the session it was given in: it asks only when it runs nothing.
func TestACanceledSentRequestEndsWhenTheAgentAsksAgain(t *testing.T) {
	s := newStand(t)
	s.withApply(0)
	a, _ := s.joined("cl-1", "s1")
	s.request("cl-1", reqA)
	e := s.helloMode(a.id, "s1", linkv1alpha1.AgentMode_AGENT_MODE_MANAGE).GetEpoch()
	s.poll(a.id, e, "s1")
	s.write(func(ctx context.Context, q store.Queries) error {
		r, err := q.GetApplyRequest(ctx, reqA)
		if err != nil {
			return err
		}
		r.CancelRequested = true
		_, err = q.UpdateApplyRequest(ctx, r)
		return err
	})
	if resp, _, _ := s.poll(a.id, e, "s1"); resp.GetNone() == nil {
		t.Errorf("a canceled request was offered again: %v", resp)
	}
	if r := s.applyRow(reqA); r.State != "canceled" || r.Reason.String != "canceled" {
		t.Errorf("the request: %s %s", r.State, r.Reason.String)
	}
}

// A request never given to an agent has no run to report; a lost request
// takes the agent's end also without machines, and nothing after it.
func TestReportsOfRequestsWithoutARun(t *testing.T) {
	s := newStand(t)
	s.withApply(time.Minute)
	a, _ := s.joined("cl-1", "s1")
	e := s.helloMode(a.id, "s1", linkv1alpha1.AgentMode_AGENT_MODE_MANAGE).GetEpoch()
	s.request("cl-1", reqA)
	if _, reason, _ := s.progress(a.id, progressOf(e, "s1", reqA, false, machineStep("10.5.0.2", true, "applying", ""))); reason != RefusedReport {
		t.Errorf("a report of a request never given: refused %q", reason)
	}
	if r := s.applyRow(reqA); r.State != "pending" {
		t.Errorf("a refused report changed the request: %s", r.State)
	}
	s.write(func(ctx context.Context, q store.Queries) error {
		_, err := q.UpdateApplyRequest(ctx, store.ApplyRequest{ID: reqA, State: "canceled", RequestedByKind: "user", Machines: "[]"})
		return err
	})
	s.request("cl-1", reqB)
	s.poll(a.id, e, "s1")
	s.advance(2 * time.Minute)
	s.poll(a.id, e, "s1")
	end := progressOf(e, "s1", reqB, true)
	end.Refused = "busy"
	s.progress(a.id, end)
	if r := s.applyRow(reqB); r.Reason.String != "agentLost" || !r.AgentEnded {
		t.Errorf("a lost request's end without machines: %+v", r)
	}
	s.progress(a.id, progressOf(e, "s1", reqB, true, machineStep("10.5.0.2", true, "confirmed", ""), machineStep("10.5.0.3", false, "confirmed", "")))
	if r := s.applyRow(reqB); r.Machines != "[]" {
		t.Errorf("a lost request changed after the agent's end: %s", r.Machines)
	}
}

// A released agent names a document its change adds with an empty path in
// its built step. The report is taken: the path is left out of the log and
// counted, and the run goes on.
func TestAnEmptyPathOfABuiltStepIsLeftOut(t *testing.T) {
	s := newStand(t)
	s.withApply(0)
	a, _ := s.joined("cl-1", "s1")
	s.machine("cl-1", "10.5.0.2")
	s.request("cl-1", reqA)
	e := s.helloMode(a.id, "s1", linkv1alpha1.AgentMode_AGENT_MODE_MANAGE).GetEpoch()
	if resp, _, _ := s.poll(a.id, e, "s1"); resp.GetChosen() == nil {
		t.Fatalf("no offer: %v", resp)
	}
	m := machineStep("10.5.0.2", true, "applying", "")
	m.Steps = []*linkv1alpha1.ApplyLogStep{{Step: "built", Outcome: "done", AtMicros: store.Micros(s.now()),
		Paths: []*linkv1alpha1.ApplyLogPath{{Document: "HostnameConfig", Path: ""}}}}
	resp, reason, err := s.progress(a.id, progressOf(e, "s1", reqA, false, m))
	if err != nil || resp.GetTaken() == nil {
		t.Fatalf("a report with an empty path: %v, %q, %v", resp, reason, err)
	}
	r := s.applyRow(reqA)
	if r.State != "running" || strings.Contains(r.Machines, "HostnameConfig") || !strings.Contains(r.Machines, `"pathsLeftOut":1`) {
		t.Errorf("the log kept: %s %s", r.State, r.Machines)
	}
}
