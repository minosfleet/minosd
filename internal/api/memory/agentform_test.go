package memory

import (
	"context"
	"testing"

	"github.com/minosfleet/minosd/internal/api/server"
)

// This server's agents run in a Kubernetes Deployment: observed.agentFormMove
// is said of a joined cluster with a machine on Talos 1.15, and not once it
// is detached, when it has no agent.
func TestAFormToMoveIsNotSaidOfADetachedCluster(t *testing.T) {
	s := New(0)
	id := newCluster(t, s, "c")
	if _, err := s.UseJoinToken(newJoinToken(t, s, id).Secret); err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	s.clusters[id].Observed = &server.ClusterObserved{TalosVersions: []string{"v1.14.7", "v1.15.0"}, Health: server.HealthStatusHealthy}
	s.mu.Unlock()
	said := func() *bool {
		t.Helper()
		resp, err := s.GetCluster(context.Background(), server.GetClusterRequestObject{Id: id})
		if err != nil {
			t.Fatal(err)
		}
		c, ok := resp.(server.GetCluster200JSONResponse)
		if !ok || c.Body.Observed == nil {
			t.Fatalf("read: %#v", resp)
		}
		return c.Body.Observed.AgentFormMove
	}
	if a := said(); a == nil || !*a {
		t.Fatalf("not said of a joined cluster with a machine on 1.15: %v", a)
	}
	if err := s.SetAttachmentState(id, server.AttachmentStateDetached); err != nil {
		t.Fatal(err)
	}
	if a := said(); a != nil {
		t.Errorf("said of a detached cluster: %v", *a)
	}
}
