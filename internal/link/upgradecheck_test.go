package link

import (
	"context"
	"math"
	"slices"
	"strings"
	"testing"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/proto"

	"github.com/minosfleet/minosd/internal/link/linkv1alpha1"
	"github.com/minosfleet/minosd/internal/pki"
	"github.com/minosfleet/minosd/internal/store"
)

const ucA = "uc-000000000000000000000001"

func (s *stand) helloChecks(id pki.AgentIdentity, stream string, checks bool) *linkv1alpha1.Session {
	s.t.Helper()
	req := helloOf(stream)
	req.Mode, req.UpgradeRequests, req.UpgradeChecks = linkv1alpha1.AgentMode_AGENT_MODE_MANAGE, true, checks
	resp, reason := helloTo(s.t, s.server, id, req)
	if reason != "" || resp.GetSession() == nil {
		s.t.Fatalf("no session: %v, refused %q", resp, reason)
	}
	return resp.GetSession()
}

func (s *stand) checkRequest(clusterID, id string) {
	s.write(func(ctx context.Context, q store.Queries) error {
		return q.InsertUpgradeCheck(ctx, store.UpgradeCheck{ID: id, ClusterID: clusterID, Kind: "talos", ToVersion: "v1.14.7", State: "pending", RequestedByKind: "anonymous", CreatedAt: store.Micros(s.now())})
	})
}

func (s *stand) checkState(clusterID string) (state string) {
	s.write(func(ctx context.Context, q store.Queries) error {
		rows, err := q.ListUpgradeChecks(ctx, clusterID)
		if len(rows) == 1 {
			state = rows[0].State
		}
		return err
	})
	return state
}

func (s *stand) checkReport(id pki.AgentIdentity, req *linkv1alpha1.UpgradeCheckReportRequest) (*linkv1alpha1.UpgradeCheckReportResponse, Refusal, error) {
	resp, err := s.server.upgradeCheckReport(context.Background(), id, req, "test")
	return resp, refusalOf(err), err
}

// A check goes to a session whose Hello said that the agent answers them,
// after any request; its answer is taken once, from that session only.
func TestACheckGoesOverTheLink(t *testing.T) {
	s := newStand(t)
	s.withUpgrades()
	a, _ := s.joined("cl-1", "s1")
	b, eb := s.joined("cl-2", "s1")
	s.upgradeCluster("cl-1")
	s.checkRequest("cl-1", ucA)
	if resp, _, err := s.poll(a.id, s.helloChecks(a.id, "s1", false).GetEpoch(), "s1"); err != nil || resp.GetNone() == nil {
		t.Errorf("a poll of an agent that answers none: %v %v", resp, err)
	}
	e := s.helloChecks(a.id, "s1", true).GetEpoch()
	resp, _, err := s.poll(a.id, e, "s1")
	if o := resp.GetUpgradeCheck(); err != nil || o.GetRequest() != ucA || o.GetToVersion() != "v1.14.7" {
		t.Fatalf("a poll: %v %v", resp, err)
	}
	answer := func(epoch uint64) *linkv1alpha1.UpgradeCheckReportRequest {
		return &linkv1alpha1.UpgradeCheckReportRequest{Epoch: epoch, Stream: "s1", Request: ucA, Refused: "twoControlPlanes"}
	}
	if r, _, err := s.checkReport(b.id, answer(eb)); err != nil || r.GetUnknown() == nil {
		t.Errorf("another cluster's answer: %v %v", r, err)
	}
	if r, _, err := s.checkReport(a.id, answer(e-1)); err != nil || r.GetFenced() == nil {
		t.Errorf("an earlier session's answer: %v %v", r, err)
	}
	bad := answer(e)
	bad.Refused = "theyAreAllFine"
	if _, reason, _ := s.checkReport(a.id, bad); reason != RefusedReport {
		t.Errorf("a word off the list: %q", reason)
	}
	if got := s.checkState("cl-1"); got != "checking" {
		t.Errorf("before its answer it is %s", got)
	}
	if r, _, err := s.checkReport(a.id, answer(e)); err != nil || r.GetTaken() == nil {
		t.Errorf("the answer: %v %v", r, err)
	}
	if got := s.checkState("cl-1"); got != "ready" {
		t.Errorf("after its answer it is %s", got)
	}
	if r, _, err := s.checkReport(a.id, answer(e)); err != nil || r.GetUnknown() == nil {
		t.Errorf("the answer again: %v %v", r, err)
	}
	// A request goes before a check, and ends it.
	s.write(func(ctx context.Context, q store.Queries) error {
		_, err := q.DeleteUpgradeCheck(ctx, "cl-1", ucA)
		return err
	})
	s.checkRequest("cl-1", ucA)
	s.upgradeRequest("cl-1", upA, 0, nil)
	if resp, _, err := s.poll(a.id, e, "s1"); err != nil || resp.GetUpgrade().GetRequest() != upA {
		t.Errorf("a request beside a check: %v %v", resp, err)
	}
	if got := s.checkState("cl-1"); got != "failed" {
		t.Errorf("after the request was given the check is %s", got)
	}
}

// A server without the hub's hooks answers unimplemented, as one of an
// earlier version.
func TestAHubWithoutChecksAnswersUnimplemented(t *testing.T) {
	s := newStand(t)
	a, e := s.joined("cl-1", "s1")
	if _, _, err := s.checkReport(a.id, &linkv1alpha1.UpgradeCheckReportRequest{Epoch: e, Stream: "s1", Request: ucA}); connect.CodeOf(err) != connect.CodeUnimplemented {
		t.Errorf("%v", err)
	}
}

// An answer is held to its form and its bounds before anything is asked of
// the store, and the largest one of the form fits the body the link reads.
func TestACheckAnswersForm(t *testing.T) {
	type R = linkv1alpha1.UpgradeCheckReportRequest
	good := func() *R {
		return &R{Epoch: 1, Stream: "s1", Request: ucA, ManifestsRead: true,
			Findings:  []*linkv1alpha1.UpgradeCheckFinding{{Kind: "flag", Component: "kubelet", Value: "x", Machines: []string{upCP}}},
			Manifests: []*linkv1alpha1.UpgradeCheckManifest{{Action: "create", Kind: "Service", Name: "x"}}}
	}
	if !upgradeCheckForm(good()) {
		t.Fatal("the good one is refused")
	}
	for name, edit := range map[string]func(r *R){
		"no epoch":                       func(r *R) { r.Epoch = 0 },
		"an epoch past the store's":      func(r *R) { r.Epoch = math.MaxInt64 + 1 },
		"no stream":                      func(r *R) { r.Stream = "" },
		"an upgrade request's id":        func(r *R) { r.Request = upA },
		"a word of two":                  func(r *R) { r.Refused = "two words" },
		"timed out and findings":         func(r *R) { r.TimedOut = true },
		"manifests not read":             func(r *R) { r.ManifestsRead = false },
		"too many findings":              func(r *R) { r.Findings = slices.Repeat(r.Findings, maxCheckFindings+1) },
		"too many manifests":             func(r *R) { r.Manifests = slices.Repeat(r.Manifests, maxCheckManifests+1) },
		"a finding's name too long":      func(r *R) { r.Findings[0].Value = strings.Repeat("x", maxFindingName) },
		"a finding on too many machines": func(r *R) { r.Findings[0].Machines = slices.Repeat([]string{upCP}, maxApplyMachines+1) },
		"a finding on no name":           func(r *R) { r.Findings[0].Machines = []string{""} },
		"an object's name too long":      func(r *R) { r.Manifests[0].Name = strings.Repeat("x", maxObjectName+1) },
		"an action of two words":         func(r *R) { r.Manifests[0].Action = "a b" },
	} {
		r := good()
		edit(r)
		if upgradeCheckForm(r) {
			t.Errorf("%s was taken", name)
		}
	}
	long := strings.Repeat("x", maxObjectName)
	most := &R{Epoch: math.MaxInt64, Stream: strings.Repeat("s", 64), Request: ucA, Refused: strings.Repeat("w", 32), Machine: strings.Repeat("m", maxApplyMachine),
		FindingsMore: true, ManifestsMore: true, ManifestsRead: true,
		Findings: slices.Repeat([]*linkv1alpha1.UpgradeCheckFinding{{Kind: "flag", Component: "kubelet", Value: strings.Repeat("v", maxFindingName-13), Objects: math.MaxUint32,
			Machines: slices.Repeat([]string{strings.Repeat("m", maxApplyMachine)}, maxApplyMachines)}}, maxCheckFindings),
		Manifests: slices.Repeat([]*linkv1alpha1.UpgradeCheckManifest{{Action: "create", Group: long, Kind: long, Namespace: long, Name: long}}, maxCheckManifests)}
	if !upgradeCheckForm(most) {
		t.Error("the largest of the form is refused")
	}
	if n := proto.Size(most); n > maxUpgradeCheckBytes {
		t.Errorf("the largest answer is %d bytes, the link reads %d", n, maxUpgradeCheckBytes)
	}
}
