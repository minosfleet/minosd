package linkclient

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"connectrpc.com/connect"

	"github.com/minosfleet/minosd/internal/link/linkv1alpha1"
	"github.com/minosfleet/minosd/internal/link/linkv1alpha1/linkv1alpha1connect"
)

// oldHub is a hub of a version before the intent calls: its link handler
// knows the calls it had, and the library answers any other path of the
// service as a call it does not have.
type oldHub struct {
	linkv1alpha1connect.UnimplementedAgentLinkHandler
}

// A hub without the intent calls (or without the hand-over) is told apart
// from every other failure:
// the agent stops asking until its next session, and nothing else of the
// link changes. Both ways an older hub can answer are covered: a handler
// of the service that lacks the method, and a server that routes nothing
// there.
func TestAHubWithoutTheIntentCallsIsUnimplemented(t *testing.T) {
	ca := newCA(t)
	chain, key, err := ca.IssueServer(nil, []net.IP{net.ParseIP("127.0.0.1")})
	if err != nil {
		t.Fatal(err)
	}
	path, handler := linkv1alpha1connect.NewAgentLinkHandler(oldHub{})
	for name, h := range map[string]http.Handler{
		"a handler without the methods": handler,
		"a server without the paths":    http.NotFoundHandler(),
	} {
		t.Run(name, func(t *testing.T) {
			mux := http.NewServeMux()
			mux.Handle(path, h)
			hub := httptest.NewUnstartedServer(mux)
			hub.EnableHTTP2 = true
			hub.TLS = &tls.Config{Certificates: []tls.Certificate{{Certificate: chain, PrivateKey: key}}, MinVersion: tls.VersionTLS13}
			hub.StartTLS()
			defer hub.Close()
			mem := &MemoryStore{}
			c2, err := New(Config{HubURL: hub.URL, HubCAPEM: ca.CertificatePEM(), ClusterID: "cl-1", Store: mem})
			if err != nil {
				t.Fatal(err)
			}
			defer c2.Close()
			agentKey, der, _ := signed(t, ca, "cl-1", nil)
			if err := mem.Save(context.Background(), &Identity{Key: agentKey, Certificate: der}); err != nil {
				t.Fatal(err)
			}
			if ok, err := c2.Load(context.Background()); !ok || err != nil {
				t.Fatalf("load: %v %v", ok, err)
			}
			if _, _, err := c2.Intent(context.Background(), 1, "s1"); !errors.Is(err, ErrUnimplemented) {
				t.Errorf("Intent to an older hub: %v, want ErrUnimplemented", err)
			}
			err = c2.ReportIntent(context.Background(), 1, "s1", IntentReport{Machine: "10.0.0.1", IntentVersion: 1,
				IntentDigest: "sha256:" + strings.Repeat("0", 64), TalosVersion: "v1.14.5", Paths: []PathResult{{Document: "v1alpha1", Path: "machine.install.disk", State: Matches}}})
			if !errors.Is(err, ErrUnimplemented) {
				t.Errorf("IntentReport to an older hub: %v, want ErrUnimplemented", err)
			}
			// A hub before the hand-over has no HandOver either: the
			// session then ends by the hub's timeout.
			if err := c2.HandOver(context.Background(), 1, "s1", ""); !errors.Is(err, ErrUnimplemented) {
				t.Errorf("HandOver to an older hub: %v, want ErrUnimplemented", err)
			}
		})
	}
}

// Only the code of a missing call is "unimplemented": the hub's refusal
// keeps its own meaning, also when it comes with that code.
func TestARefusalIsNotUnimplemented(t *testing.T) {
	try := &attempt{reason: "fenced"}
	if err := unimplemented(try, "intent", connect.NewError(connect.CodeUnimplemented, errors.New("x"))); !errors.Is(err, ErrFenced) {
		t.Errorf("a refusal with a reason: %v, want ErrFenced", err)
	}
	if err := unimplemented(&attempt{}, "intent", connect.NewError(connect.CodeUnavailable, errors.New("x"))); errors.Is(err, ErrUnimplemented) {
		t.Errorf("an unavailable hub was taken for one without the call: %v", err)
	}
}

// matchHub keeps the IntentMatch call it was sent.
type matchHub struct {
	linkv1alpha1connect.UnimplementedAgentLinkHandler
	got chan *linkv1alpha1.IntentMatchRequest
}

func (h *matchHub) IntentMatch(_ context.Context, r *connect.Request[linkv1alpha1.IntentMatchRequest]) (*connect.Response[linkv1alpha1.IntentMatchResponse], error) {
	h.got <- r.Msg
	return connect.NewResponse(&linkv1alpha1.IntentMatchResponse{Reply: &linkv1alpha1.IntentMatchResponse_Taken{Taken: &linkv1alpha1.IntentMatchTaken{}}}), nil
}

// The agent says, in each IntentMatch, that it holds every layer that says
// a role to that role: without it the hub keeps none of its matches of
// such a layer.
func TestTheAgentSaysItHoldsLayersToTheirRole(t *testing.T) {
	ca := newCA(t)
	chain, key, err := ca.IssueServer(nil, []net.IP{net.ParseIP("127.0.0.1")})
	if err != nil {
		t.Fatal(err)
	}
	h := &matchHub{got: make(chan *linkv1alpha1.IntentMatchRequest, 1)}
	path, handler := linkv1alpha1connect.NewAgentLinkHandler(h)
	mux := http.NewServeMux()
	mux.Handle(path, handler)
	hub := httptest.NewUnstartedServer(mux)
	hub.EnableHTTP2 = true
	hub.TLS = &tls.Config{Certificates: []tls.Certificate{{Certificate: chain, PrivateKey: key}}, MinVersion: tls.VersionTLS13}
	hub.StartTLS()
	defer hub.Close()
	mem := &MemoryStore{}
	c, err := New(Config{HubURL: hub.URL, HubCAPEM: ca.CertificatePEM(), ClusterID: "cl-1", Store: mem})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	agentKey, der, _ := signed(t, ca, "cl-1", nil)
	if err := mem.Save(context.Background(), &Identity{Key: agentKey, Certificate: der}); err != nil {
		t.Fatal(err)
	}
	if ok, err := c.Load(context.Background()); !ok || err != nil {
		t.Fatalf("load: %v %v", ok, err)
	}
	if err := c.IntentMatch(context.Background(), 1, "s1", 2, "sha256:"+strings.Repeat("0", 64),
		[]MatchOutcome{{Layer: "ly-1", State: MatchOtherRole, Machines: []string{"10.0.0.1"}}, {Layer: "cp-0", State: MatchMatched, Machines: []string{"10.0.0.2"}, Member: true}}); err != nil {
		t.Fatal(err)
	}
	got := <-h.got
	if !got.GetRoles() || len(got.GetOutcomes()) != 1 || got.GetOutcomes()[0].GetState() != linkv1alpha1.IntentMatchState_INTENT_MATCH_STATE_OTHER_ROLE {
		t.Errorf("the call: %v", got)
	}
	// A member's outcome goes with the members, not with the layers.
	if len(got.GetMembers()) != 1 || got.GetMembers()[0].GetLayer() != "cp-0" || got.GetMembers()[0].GetMachines()[0] != "10.0.0.2" {
		t.Errorf("the members of the call: %v", got.GetMembers())
	}
}
