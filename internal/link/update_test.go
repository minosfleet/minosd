package link

import (
	"context"
	"testing"
	"time"

	"connectrpc.com/connect"

	"github.com/minosfleet/minosd/internal/hub/agentimages"
	"github.com/minosfleet/minosd/internal/hub/apiserver"
	"github.com/minosfleet/minosd/internal/link/linkv1alpha1"
	"github.com/minosfleet/minosd/internal/pki"
	"github.com/minosfleet/minosd/internal/store"
)

const (
	updOld    = "registry.example/minosd/minosd-agent-manage:v1@sha256:1111111111111111111111111111111111111111111111111111111111111111"
	updTarget = "registry.example/minosd/minosd-agent-manage:v2@sha256:2222222222222222222222222222222222222222222222222222222222222222"
	updA      = "au-000000000000000000000001"
)

// withUpdates gives the stand's server the hub's apply and update hooks.
func (s *stand) withUpdates() {
	s.withApply(0)
	s.server.update = &apiserver.UpdateLink{Images: agentimages.Fixed{Manage: updTarget, ManageBundle: testBundle{}}}
}

// testBundle stands in for the signature of the hub's manage image: the
// link relays it, and the agent's own tests check real ones.
type testBundle struct{}

var testBundleJSON = []byte(`{"mediaType":"application/vnd.dev.sigstore.bundle.v0.3+json"}`)

func (testBundle) Bundle(context.Context) ([]byte, error) { return testBundleJSON, nil }
func (testBundle) Peek() ([]byte, error, bool)            { return testBundleJSON, nil, true }

// helloUpdates asks for a session in the mode, saying the image and
// whether the agent takes updates.
func (s *stand) helloUpdates(id pki.AgentIdentity, stream string, mode linkv1alpha1.AgentMode, image string, takes bool) *linkv1alpha1.Session {
	s.t.Helper()
	req := helloOf(stream)
	req.Mode, req.AgentImage, req.AgentUpdates = mode, image, takes
	resp, reason := helloTo(s.t, s.server, id, req)
	if reason != "" || resp.GetSession() == nil {
		s.t.Fatalf("no session: %v, refused %q", resp, reason)
	}
	return resp.GetSession()
}

func (s *stand) agentImage(clusterID string) store.AgentImage {
	var a store.AgentImage
	s.write(func(ctx context.Context, q store.Queries) (err error) {
		a, err = q.GetAgentImage(ctx, clusterID)
		return err
	})
	return a
}

// updateRequest records an agent update of the cluster as the API does.
func (s *stand) updateRequest(clusterID, id string) {
	now := s.now()
	s.write(func(ctx context.Context, q store.Queries) error {
		// The hub takes an update only under the setting onRequest.
		if _, err := q.SetClusterApply(ctx, clusterID, store.ApplyOnRequest); err != nil {
			return err
		}
		return q.InsertAgentUpdate(ctx, store.AgentUpdate{ID: id, ClusterID: clusterID, FromImage: updOld, ToImage: updTarget,
			State: "requested", RequestedByKind: "anonymous", CreatedAt: store.Micros(now), UpdatedAt: store.Micros(now)})
	})
}

func (s *stand) updateRow(id string) store.AgentUpdate {
	var r store.AgentUpdate
	s.write(func(ctx context.Context, q store.Queries) (err error) {
		r, err = q.GetAgentUpdate(ctx, id)
		return err
	})
	return r
}

func (s *stand) updateReport(id pki.AgentIdentity, req *linkv1alpha1.AgentUpdateReportRequest) (*linkv1alpha1.AgentUpdateReportResponse, Refusal, error) {
	s.t.Helper()
	resp, err := s.server.agentUpdateReport(context.Background(), id, req, "test")
	return resp, refusalOf(err), err
}

// A hub without the update hooks says nothing of updates, offers none and
// answers a report "unimplemented".
func TestAHubWithoutUpdatesAnswersUnimplemented(t *testing.T) {
	s := newStand(t)
	s.withApply(0)
	a, _ := s.joined("cl-1", "s1")
	sess := s.helloUpdates(a.id, "s1", linkv1alpha1.AgentMode_AGENT_MODE_MANAGE, updOld, true)
	if sess.GetAgentUpdates() {
		t.Error("a hub without updates says it takes them")
	}
	_, _, err := s.updateReport(a.id, &linkv1alpha1.AgentUpdateReportRequest{Epoch: sess.GetEpoch(), Stream: "s1", Request: updA})
	if connect.CodeOf(err) != connect.CodeUnimplemented {
		t.Errorf("a report: %v; want unimplemented", err)
	}
}

// The Hello keeps the image an agent in the manage mode says and its word
// that it takes updates, and nothing of either from an agent that
// observes or an image of another form.
func TestTheHelloKeepsTheAgentsImage(t *testing.T) {
	s := newStand(t)
	s.withUpdates()
	a, _ := s.joined("cl-1", "s1")
	sess := s.helloUpdates(a.id, "s1", linkv1alpha1.AgentMode_AGENT_MODE_MANAGE, updOld, true)
	if !sess.GetAgentUpdates() {
		t.Error("the session does not say that the hub takes agent updates")
	}
	if got := s.agentImage("cl-1"); got.Image.String != updOld || got.UpdatesEpoch != int64(sess.GetEpoch()) {
		t.Errorf("kept %+v", got)
	}
	s.helloUpdates(a.id, "s1", linkv1alpha1.AgentMode_AGENT_MODE_MANAGE, "not an image", true)
	if got := s.agentImage("cl-1"); got.Image.Valid {
		t.Errorf("an image of another form was kept: %+v", got)
	}
	s.helloUpdates(a.id, "s1", linkv1alpha1.AgentMode_AGENT_MODE_OBSERVE, updOld, true)
	if got := s.agentImage("cl-1"); got.Image.Valid || got.UpdatesEpoch != 0 {
		t.Errorf("an agent that observes is kept saying %+v", got)
	}
}

// An update is given in the reply of a poll, only to the session whose
// Hello said the manage mode and that it takes updates, with the signature
// bundle; while it is open no apply request is given.
func TestAnUpdateIsGivenInThePollOfAManageAgentThatTakesIt(t *testing.T) {
	s := newStand(t)
	s.withUpdates()
	a, _ := s.joined("cl-1", "s1")
	s.updateRequest("cl-1", updA)
	e := s.helloUpdates(a.id, "s1", linkv1alpha1.AgentMode_AGENT_MODE_MANAGE, updOld, false).GetEpoch()
	if resp, _, err := s.poll(a.id, e, "s1"); err != nil || resp.GetNone() == nil {
		t.Errorf("an agent that does not take updates: %v, %v", resp, err)
	}
	e = s.helloUpdates(a.id, "s1", linkv1alpha1.AgentMode_AGENT_MODE_OBSERVE, "", true).GetEpoch()
	if resp, _, err := s.poll(a.id, e, "s1"); err != nil || resp.GetNone() == nil {
		t.Errorf("an agent that observes: %v, %v", resp, err)
	}
	s.updateRequest("cl-1", "au-000000000000000000000002")
	// An apply request open beside it (the API refuses one; two hub
	// processes, or a row written around the rule) is not given.
	s.request("cl-1", reqA)
	e = s.helloUpdates(a.id, "s1", linkv1alpha1.AgentMode_AGENT_MODE_MANAGE, updOld, true).GetEpoch()
	resp, _, err := s.poll(a.id, e, "s1")
	if err != nil || resp.GetUpdate().GetRequest() != "au-000000000000000000000002" || resp.GetUpdate().GetImage() != updTarget ||
		string(resp.GetUpdate().GetBundle()) != string(testBundleJSON) {
		t.Fatalf("the update: %v, %v", resp, err)
	}
	if resp, _, err := s.poll(a.id, e, "s1"); err != nil || resp.GetOffer() != nil {
		t.Errorf("an apply request was given while the update is sent: %v, %v", resp, err)
	}
	if r := s.updateRow("au-000000000000000000000002"); r.State != "sent" || r.SentEpoch.Int64 != int64(e) {
		t.Errorf("after it was given: %+v", r)
	}
}

// A report is taken only in the session the update was given in, in the
// form of the link; a refusal ends the update with the agent's word.
func TestAnUpdateReport(t *testing.T) {
	s := newStand(t)
	s.withUpdates()
	a, _ := s.joined("cl-1", "s1")
	s.updateRequest("cl-1", updA)
	e := s.helloUpdates(a.id, "s1", linkv1alpha1.AgentMode_AGENT_MODE_MANAGE, updOld, true).GetEpoch()
	if resp, _, _ := s.poll(a.id, e, "s1"); resp.GetUpdate().GetRequest() != updA {
		t.Fatalf("not given: %v", resp)
	}
	for name, req := range map[string]*linkv1alpha1.AgentUpdateReportRequest{
		"no epoch":            {Stream: "s1", Request: updA},
		"another id form":     {Epoch: e, Stream: "s1", Request: reqA},
		"a word of free text": {Epoch: e, Stream: "s1", Request: updA, Refused: "no right!"},
	} {
		if _, reason, _ := s.updateReport(a.id, req); reason != RefusedRequest {
			t.Errorf("%s: refused %q, want %q", name, reason, RefusedRequest)
		}
	}
	if _, reason, _ := s.updateReport(a.id, &linkv1alpha1.AgentUpdateReportRequest{Epoch: e, Stream: "s1", Request: updA, Refused: "unheardOf"}); reason != RefusedReport {
		t.Errorf("a word outside the list: refused %q", reason)
	}
	resp, _, err := s.updateReport(a.id, &linkv1alpha1.AgentUpdateReportRequest{Epoch: e, Stream: "s1", Request: "au-000000000000000000000009"})
	if err != nil || resp.GetUnknown() == nil {
		t.Errorf("an update not given: %v, %v", resp, err)
	}
	resp, _, err = s.updateReport(a.id, &linkv1alpha1.AgentUpdateReportRequest{Epoch: e, Stream: "s1", Request: updA, Refused: "noRight"})
	if err != nil || resp.GetTaken() == nil {
		t.Fatalf("the refusal: %v, %v", resp, err)
	}
	if r := s.updateRow(updA); r.State != "refused" || r.Reason.String != "noRight" {
		t.Errorf("after the refusal: %+v", r)
	}
}

// saidHooks records what the link hands the update hooks of a Hello.
type saidHooks struct {
	apiserver.UpdateLink
	image  string
	epoch  int64
	manage bool
}

func (h *saidHooks) Hello(_ context.Context, _ store.Queries, _ string, _ int64, manage bool, image string, epoch int64, _ time.Time) (func(), error) {
	h.manage, h.image, h.epoch = manage, image, epoch
	return nil, nil
}

// The link itself hands the hooks no image and no word of updates from an
// agent that observes, and no image of another form.
func TestTheLinkPassesNoImageOfAnObservingAgent(t *testing.T) {
	s := newStand(t)
	s.withApply(0)
	h := &saidHooks{}
	s.server.update = h
	a, _ := s.joined("cl-1", "s1")
	s.helloUpdates(a.id, "s1", linkv1alpha1.AgentMode_AGENT_MODE_OBSERVE, updOld, true)
	if h.manage || h.image != "" || h.epoch != 0 {
		t.Errorf("an agent that observes: %+v", h)
	}
	s.helloUpdates(a.id, "s1", linkv1alpha1.AgentMode_AGENT_MODE_MANAGE, "registry.example/x:v1", true)
	if h.image != "" || h.epoch == 0 {
		t.Errorf("an image not pinned: %+v", h)
	}
	sess := s.helloUpdates(a.id, "s1", linkv1alpha1.AgentMode_AGENT_MODE_MANAGE, updOld, true)
	if !h.manage || h.image != updOld || h.epoch != int64(sess.GetEpoch()) {
		t.Errorf("a manage agent: %+v", h)
	}
}
