package link

import (
	"context"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/hub/apiserver"
	"github.com/minosfleet/minosd/internal/store"
)

// withLayer gives the cluster's intent a layer for the workers.
func (s *stand) withLayer(clusterID string) {
	s.write(func(ctx context.Context, q store.Queries) error {
		return q.PutIntentLayer(ctx, store.IntentLayer{ID: "ly-1", ClusterID: clusterID, Target: `{"kind":"role","role":"worker"}`,
			Patches: "machine:\n  sysctls:\n    vm.layer: \"1\"\n", SavedByKind: "anonymous", Etag: "e"})
	})
}

// agentTakesLayers records the epoch of the Hello that said the agent takes
// layers (0: none said it).
func (s *stand) agentTakesLayers(clusterID string, epoch uint64) {
	s.write(func(ctx context.Context, q store.Queries) error {
		_, err := q.SetClusterAgentMode(ctx, clusterID, store.AgentObserve, false, int64(epoch), 0, 0)
		return err
	})
}

// An agent that did not say it takes layers is given an intent of the text
// alone as before, and no intent that has layers, so that it never compares
// or applies the text without them; an agent that said so is given the
// layers, also of an intent that has no text.
func TestLayersReachOnlyAnAgentThatTakesThem(t *testing.T) {
	s := newStand(t)
	s.withIntents()
	s.server.intentSet = apiserver.LinkIntent
	a, e := s.joined("cl-1", "s1")
	s.saveIntent("cl-1", intentText, 2)
	if resp, _, err := s.readIntent(a.id, e, "s1"); err != nil || resp.GetIntent().GetPatches() != intentText || len(resp.GetIntent().GetLayers()) != 0 {
		t.Fatalf("an intent of the text alone to an agent of an earlier version: %v, %v", resp, err)
	}
	s.withLayer("cl-1")
	if resp, _, err := s.readIntent(a.id, e, "s1"); err != nil || resp.GetNone() == nil {
		t.Errorf("an intent with layers to an agent that does not take them: %v, %v; want none", resp, err)
	}
	s.agentTakesLayers("cl-1", e)
	resp, _, err := s.readIntent(a.id, e, "s1")
	if err != nil || resp.GetIntent().GetPatches() != intentText || len(resp.GetIntent().GetLayers()) != 1 || resp.GetIntent().GetLayers()[0].GetRole().GetRole() != "worker" {
		t.Errorf("an intent with layers to an agent that takes them: %v, %v", resp, err)
	}
	// An intent of layers only.
	s.saveIntent("cl-1", "", 3)
	if resp, _, err := s.readIntent(a.id, e, "s1"); err != nil || resp.GetIntent().GetPatches() != "" || len(resp.GetIntent().GetLayers()) != 1 {
		t.Errorf("an intent of layers only to an agent that takes them: %v, %v", resp, err)
	}
	s.agentTakesLayers("cl-1", 0)
	if resp, _, err := s.readIntent(a.id, e, "s1"); err != nil || resp.GetNone() == nil {
		t.Errorf("an intent of layers only to an agent that does not take them: %v, %v; want none", resp, err)
	}
}

// The Hello's word that the agent takes layers is kept with the epoch it
// opens, through the link's own Hello, in either mode; the layers reach
// the agent in that session. A later Hello that does not say it takes the
// capability back, and the layers no longer reach the agent.
func TestTheHelloCarriesTheCapabilityForItsSession(t *testing.T) {
	s := newStand(t)
	s.withIntents()
	s.withApply(time.Minute)
	s.server.intentSet = apiserver.LinkIntent
	a, _ := s.joined("cl-1", "s1")
	s.saveIntent("cl-1", intentText, 2)
	s.withLayer("cl-1")

	req := helloOf("s1")
	req.IntentLayers = true
	hr, reason := helloTo(t, s.server, a.id, req)
	if reason != "" || hr.GetSession() == nil {
		t.Fatalf("no session: %v %q", hr, reason)
	}
	epoch := hr.GetSession().GetEpoch()
	if c := s.clusterRow("cl-1"); c.AgentLayersEpoch != int64(epoch) {
		t.Fatalf("the Hello's word kept as epoch %d, want %d", c.AgentLayersEpoch, epoch)
	}
	if resp, _, err := s.readIntent(a.id, epoch, "s1"); err != nil || len(resp.GetIntent().GetLayers()) != 1 {
		t.Errorf("the layers in the session whose Hello said it: %v, %v", resp, err)
	}

	// A Hello through a hub that does not record the word opens another
	// epoch and leaves the column as it was: the agent is then taken not
	// to take layers.
	var later int64
	s.write(func(ctx context.Context, q store.Queries) (err error) {
		later, err = q.OpenLinkSession(ctx, "cl-1", string(a.id.Binding), "s1")
		return err
	})
	if c := s.clusterRow("cl-1"); c.AgentLayersEpoch != int64(epoch) {
		t.Fatalf("the word was rewritten: %d", c.AgentLayersEpoch)
	}
	if resp, _, err := s.readIntent(a.id, uint64(later), "s1"); err != nil || resp.GetNone() == nil {
		t.Errorf("the layers in a session whose Hello the hub did not record: %v, %v; want none", resp, err)
	}

	req.IntentLayers = false
	hr, reason = helloTo(t, s.server, a.id, req)
	if reason != "" || hr.GetSession() == nil {
		t.Fatalf("no session: %v %q", hr, reason)
	}
	if c := s.clusterRow("cl-1"); c.AgentLayersEpoch != 0 {
		t.Errorf("a Hello without the word left the capability at epoch %d", c.AgentLayersEpoch)
	}
	if resp, _, err := s.readIntent(a.id, hr.GetSession().GetEpoch(), "s1"); err != nil || resp.GetNone() == nil {
		t.Errorf("the layers after a Hello that did not say it: %v, %v; want none", resp, err)
	}
}
