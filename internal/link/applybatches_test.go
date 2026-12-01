package link

import (
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/link/linkv1alpha1"
)

// The Hello's word that the agent takes batches is kept with the epoch it
// opens, in the manage mode only; a later Hello that does not say it takes
// it back.
func TestTheHelloCarriesBatchesForItsSession(t *testing.T) {
	s := newStand(t)
	s.withApply(time.Minute)
	a, _ := s.joined("cl-1", "s1")

	req := helloOf("s1")
	req.Mode, req.ApplyBatches = linkv1alpha1.AgentMode_AGENT_MODE_MANAGE, true
	hr, reason := helloTo(t, s.server, a.id, req)
	if reason != "" || hr.GetSession() == nil {
		t.Fatalf("no session: %v %q", hr, reason)
	}
	if c := s.clusterRow("cl-1"); c.AgentBatchesEpoch != int64(hr.GetSession().GetEpoch()) {
		t.Fatalf("the Hello's word kept as epoch %d, want %d", c.AgentBatchesEpoch, hr.GetSession().GetEpoch())
	}

	req.ApplyBatches = false
	if hr, reason = helloTo(t, s.server, a.id, req); reason != "" || hr.GetSession() == nil {
		t.Fatalf("no session: %v %q", hr, reason)
	}
	if c := s.clusterRow("cl-1"); c.AgentBatchesEpoch != 0 {
		t.Errorf("a Hello without the word left the capability at epoch %d", c.AgentBatchesEpoch)
	}

	// An agent that observes runs no request: the word means nothing then.
	req.Mode, req.ApplyBatches = linkv1alpha1.AgentMode_AGENT_MODE_OBSERVE, true
	if hr, reason = helloTo(t, s.server, a.id, req); reason != "" || hr.GetSession() == nil {
		t.Fatalf("no session: %v %q", hr, reason)
	}
	if c := s.clusterRow("cl-1"); c.AgentBatchesEpoch != 0 {
		t.Errorf("an observing agent's word kept as epoch %d", c.AgentBatchesEpoch)
	}
}
