package link

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	"connectrpc.com/connect"

	"github.com/minosfleet/minosd/internal/hub/apiserver"
	"github.com/minosfleet/minosd/internal/link/linkv1alpha1"
	"github.com/minosfleet/minosd/internal/pki"
	"github.com/minosfleet/minosd/internal/store"
)

func (s *stand) intentMatchCall(id pki.AgentIdentity, req *linkv1alpha1.IntentMatchRequest) (*linkv1alpha1.IntentMatchResponse, Refusal, error) {
	s.t.Helper()
	resp, err := s.server.intentMatch(context.Background(), id, req, "test")
	return resp, refusalOf(err), err
}

// withMatchLayer gives the cluster's intent a layer that names its machine
// by a host name, in the form the API keeps.
func (s *stand) withMatchLayer(clusterID string) {
	s.write(func(ctx context.Context, q store.Queries) error {
		return q.PutIntentLayer(ctx, store.IntentLayer{ID: "ly-k", ClusterID: clusterID, Target: `{"kind":"match","match":{"hostname":"w-1"}}`,
			Patches: "machine:\n  sysctls:\n    vm.keys: \"1\"\n", SavedByKind: "anonymous", Etag: "e"})
	})
}

// The Hello's word that the agent matches keys is kept for its session by
// a hub that takes IntentMatch, whose session says so; a match layer then
// reaches the agent, and what it says of it is taken from the live session
// only, in the form of the call; a hub without the hook answers
// unimplemented and does not say it.
func TestTheMatchOfKeysIsTakenFromTheLiveSessionThatSaidIt(t *testing.T) {
	s := newStand(t)
	s.withIntents()
	s.withApply(time.Minute)
	s.server.intentSet = apiserver.LinkIntent
	a, _ := s.joined("cl-1", "s1")
	s.saveIntent("cl-1", intentText, 2)
	s.withMatchLayer("cl-1")
	// A machine of the view, named by the address it was read at.
	s.write(func(ctx context.Context, q store.Queries) error {
		id := apiserver.MachineID("cl-1", "10.5.0.3")
		return q.UpsertMachine(ctx, store.Machine{ID: id, ClusterID: "cl-1", Doc: `{"id":"` + id + `","addresses":["10.5.0.3"]}`})
	})

	req := helloOf("s1")
	req.IntentLayers, req.IntentMatch = true, true
	hr, reason := helloTo(t, s.server, a.id, req)
	if reason != "" || hr.GetSession().GetIntentMatch() {
		t.Fatalf("a hub without the hook: %v %q", hr, reason)
	}
	if _, _, err := s.intentMatchCall(a.id, &linkv1alpha1.IntentMatchRequest{Epoch: hr.GetSession().GetEpoch(), Stream: "s1"}); connect.CodeOf(err) != connect.CodeUnimplemented {
		t.Errorf("without the hook: %v; want unimplemented", err)
	}
	if resp, _, err := s.readIntent(a.id, hr.GetSession().GetEpoch(), "s1"); err != nil || resp.GetNone() == nil {
		t.Errorf("a match layer where the agent's word was not kept: %v %v; want none", resp, err)
	}

	s.server.intentMatchFn = apiserver.IntentMatch(nil)
	old := hr.GetSession().GetEpoch()
	hr, reason = helloTo(t, s.server, a.id, req)
	if reason != "" || !hr.GetSession().GetIntentMatch() {
		t.Fatalf("a hub with the hook: %v %q", hr, reason)
	}
	live := hr.GetSession().GetEpoch()
	resp, _, err := s.readIntent(a.id, live, "s1")
	in := resp.GetIntent()
	if err != nil || len(in.GetLayers()) != 1 || in.GetLayers()[0].GetMatch().GetHostname() != "w-1" {
		t.Fatalf("the match layer to the agent that matches: %v %v", resp, err)
	}
	outcome := &linkv1alpha1.IntentMatchOutcome{Layer: "ly-k", State: linkv1alpha1.IntentMatchState_INTENT_MATCH_STATE_MATCHED, Machines: []string{"10.5.0.3"}}
	call := func(epoch uint64, o ...*linkv1alpha1.IntentMatchOutcome) *linkv1alpha1.IntentMatchRequest {
		return &linkv1alpha1.IntentMatchRequest{Epoch: epoch, Stream: "s1", IntentVersion: in.GetVersion(), IntentDigest: in.GetDigest(), Outcomes: o}
	}
	if resp, _, err := s.intentMatchCall(a.id, call(old, outcome)); err != nil || resp.GetFenced() == nil {
		t.Errorf("the older session's match: %v %v; want Fenced", resp, err)
	}
	for name, bad := range map[string]*linkv1alpha1.IntentMatchOutcome{
		"no layer":              {State: linkv1alpha1.IntentMatchState_INTENT_MATCH_STATE_NONE},
		"no state":              {Layer: "ly-k"},
		"a state off the list":  {Layer: "ly-k", State: 9},
		"matched, no machine":   {Layer: "ly-k", State: linkv1alpha1.IntentMatchState_INTENT_MATCH_STATE_MATCHED},
		"none with a machine":   {Layer: "ly-k", State: linkv1alpha1.IntentMatchState_INTENT_MATCH_STATE_NONE, Machines: []string{"10.5.0.3"}},
		"several without count": {Layer: "ly-k", State: linkv1alpha1.IntentMatchState_INTENT_MATCH_STATE_SEVERAL},
		"several of one":        {Layer: "ly-k", State: linkv1alpha1.IntentMatchState_INTENT_MATCH_STATE_SEVERAL, Machines: []string{"10.5.0.3"}},
		"one named twice":       {Layer: "ly-k", State: linkv1alpha1.IntentMatchState_INTENT_MATCH_STATE_SEVERAL, Machines: []string{"10.5.0.3", "10.5.0.3"}},
		"matched with two":      {Layer: "ly-k", State: linkv1alpha1.IntentMatchState_INTENT_MATCH_STATE_MATCHED, Machines: []string{"10.5.0.3", "10.5.0.4"}},
		"other role, none":      {Layer: "ly-k", State: linkv1alpha1.IntentMatchState_INTENT_MATCH_STATE_OTHER_ROLE},
		"other role, two":       {Layer: "ly-k", State: linkv1alpha1.IntentMatchState_INTENT_MATCH_STATE_OTHER_ROLE, Machines: []string{"10.5.0.3", "10.5.0.4"}},
	} {
		if _, r, _ := s.intentMatchCall(a.id, call(live, bad)); r != RefusedRequest {
			t.Errorf("%s: refused %q, want %s", name, r, RefusedRequest)
		}
	}
	if _, r, _ := s.intentMatchCall(a.id, call(live, outcome, outcome)); r != RefusedRequest {
		t.Errorf("a layer said twice: refused %q", r)
	}
	if _, r, _ := s.intentMatchCall(a.id, call(live)); r != RefusedRequest {
		t.Errorf("no outcome: refused %q", r)
	}
	if resp, _, err := s.intentMatchCall(a.id, call(live, outcome)); err != nil || resp.GetTaken() == nil {
		t.Fatalf("the live session's match: %v %v", resp, err)
	}
	if resp, _, _ = s.readIntent(a.id, live, "s1"); resp.GetIntent().GetLayers()[0].GetMatch().GetResolved() != "10.5.0.3" {
		t.Errorf("the layer after the match: %v", resp.GetIntent().GetLayers()[0])
	}
	stale := call(live, outcome)
	stale.IntentVersion = 1
	if resp, _, err := s.intentMatchCall(a.id, stale); err != nil || resp.GetChanged() == nil {
		t.Errorf("a match of another version: %v %v; want changed", resp, err)
	}
	// A Hello that does not say it takes the word back.
	req.IntentMatch = false
	hr, _ = helloTo(t, s.server, a.id, req)
	if resp, _, err := s.readIntent(a.id, hr.GetSession().GetEpoch(), "s1"); err != nil || resp.GetNone() == nil {
		t.Errorf("a match layer after a Hello that did not say it: %v %v; want none", resp, err)
	}
}

// The Hello's word that the agent matches members is kept for its session
// by a hub that takes IntentMatch, and taken back by a Hello that does not
// say it.
func TestTheWordThatTheAgentMatchesMembersIsKeptForItsSession(t *testing.T) {
	s := newStand(t)
	s.withIntents()
	s.withApply(time.Minute)
	s.server.intentSet = apiserver.LinkIntent
	s.server.intentMatchFn = apiserver.IntentMatch(nil)
	a, _ := s.joined("cl-1", "s1")
	epochOf := func() int64 {
		t.Helper()
		var c store.Cluster
		s.write(func(ctx context.Context, q store.Queries) (err error) {
			c, err = q.GetCluster(ctx, "cl-1")
			return err
		})
		return c.AgentIntentMembersEpoch
	}
	req := helloOf("s1")
	req.IntentLayers, req.IntentMatch, req.IntentMembers = true, true, true
	hr, reason := helloTo(t, s.server, a.id, req)
	if reason != "" {
		t.Fatalf("hello: %q", reason)
	}
	if got := epochOf(); got != int64(hr.GetSession().GetEpoch()) {
		t.Errorf("the members epoch: %d, want %d", got, hr.GetSession().GetEpoch())
	}
	req.IntentMembers = false
	if _, reason = helloTo(t, s.server, a.id, req); reason != "" {
		t.Fatalf("hello: %q", reason)
	}
	if got := epochOf(); got != 0 {
		t.Errorf("the members epoch after a Hello that does not say it: %d, want 0", got)
	}
}

// An IntentMatch says at least one outcome, of a layer or of a member; at
// most 1000 members, each once, a member's several naming at most eight
// machines.
func TestTheFormOfAMatchOfMembers(t *testing.T) {
	member := func(id string, state linkv1alpha1.IntentMatchState, machines ...string) *linkv1alpha1.IntentMatchOutcome {
		return &linkv1alpha1.IntentMatchOutcome{Layer: id, State: state, Machines: machines}
	}
	matched := linkv1alpha1.IntentMatchState_INTENT_MATCH_STATE_MATCHED
	several := linkv1alpha1.IntentMatchState_INTENT_MATCH_STATE_SEVERAL
	req := func(members ...*linkv1alpha1.IntentMatchOutcome) *linkv1alpha1.IntentMatchRequest {
		return &linkv1alpha1.IntentMatchRequest{Epoch: 1, Stream: "s1", IntentVersion: 1, IntentDigest: "sha256:" + strings.Repeat("a", 64), Members: members}
	}
	many := func(n int) []*linkv1alpha1.IntentMatchOutcome {
		out := make([]*linkv1alpha1.IntentMatchOutcome, n)
		for i := range out {
			out[i] = member(fmt.Sprintf("m-%d", i), matched, fmt.Sprintf("10.0.%d.%d", i/250, i%250+1))
		}
		return out
	}
	machines := func(n int) []string {
		out := make([]string, n)
		for i := range out {
			out[i] = fmt.Sprintf("10.1.0.%d", i+1)
		}
		return out
	}
	for name, c := range map[string]struct {
		req  *linkv1alpha1.IntentMatchRequest
		took bool
	}{
		"members alone":          {req(member("cp-0", matched, "10.5.0.2")), true},
		"none at all":            {req(), false},
		"a member twice":         {req(member("cp-0", matched, "10.5.0.2"), member("cp-0", matched, "10.5.0.3")), false},
		"a thousand":             {req(many(1000)...), true},
		"a thousand and one":     {req(many(1001)...), false},
		"several of eight":       {req(member("cp-0", several, machines(8)...)), true},
		"several of nine":        {req(member("cp-0", several, machines(9)...)), false},
		"matched with two":       {req(member("cp-0", matched, machines(2)...)), false},
		"a member without an id": {req(member("", matched, "10.5.0.2")), false},
	} {
		if got := intentMatchForm(c.req); got != c.took {
			t.Errorf("%s: taken %v, want %v", name, got, c.took)
		}
	}
	// The largest call of that form is within what the link reads of it.
	big := req()
	for i := range maxIntentMembers {
		big.Members = append(big.Members, member(fmt.Sprintf("%0*d", maxIntentLayer, i), several, func() []string {
			out := make([]string, maxMemberSeveral)
			for j := range out {
				out[j] = fmt.Sprintf("%0*d", maxIntentMachine, j)
			}
			return out
		}()...))
	}
	if !intentMatchForm(big) {
		t.Fatal("the largest call is not of the form")
	}
	if size := proto.Size(big); size > maxIntentMatchBytes {
		t.Errorf("the largest call takes %d bytes, more than the %d the link reads", size, maxIntentMatchBytes)
	}
}

// A match of members is read up to its own bound, past the one of an
// ordinary call: a call of the form above MaxCallBytes is answered; a body
// above the bound is refused before it is read.
func TestAMatchOfMembersOnTheWire(t *testing.T) {
	s := newStand(t)
	s.withIntents()
	s.server.intentMatchFn = apiserver.IntentMatch(nil)
	a, e := s.joined("cl-1", "s1")
	c := s.client(a.cert)
	req := &linkv1alpha1.IntentMatchRequest{Epoch: e, Stream: "s1", IntentVersion: 1, IntentDigest: "sha256:" + strings.Repeat("a", 64)}
	for i := range maxIntentMembers {
		req.Members = append(req.Members, &linkv1alpha1.IntentMatchOutcome{Layer: fmt.Sprintf("member-%04d", i),
			State: linkv1alpha1.IntentMatchState_INTENT_MATCH_STATE_MATCHED, Machines: []string{fmt.Sprintf("10.0.%d.%d", i/250, i%250+1)}})
	}
	body, err := proto.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	if len(body) <= MaxCallBytes {
		t.Fatalf("the call takes %d bytes, not past an ordinary call's bound", len(body))
	}
	if status, refused, text := s.post(c, http.MethodPost, IntentMatchPath, body, nil); status != http.StatusOK || refused != "" {
		t.Errorf("a match of a thousand members: %d %q %s", status, refused, text)
	}
	big := make([]byte, maxIntentMatchBytes+1)
	if status, refused, _ := s.post(c, http.MethodPost, IntentMatchPath, big, nil); refused != string(RefusedRequest) {
		t.Errorf("a match over its bound: %d %q", status, refused)
	}
}
