package conformance_test

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/api/client"
)

// testAgentFormMove: a cluster attached by a join token has its agent in a
// Kubernetes Deployment. A Talos upgrade, or its check, to 1.15 or later is
// refused, and nothing is kept; a machine already on 1.15 is said in
// observed.agentFormMove, absent before.
func testAgentFormMove(t *testing.T, h *harness) {
	ctx := context.Background()
	cl := attach(t, h, "agent-form")
	// The agent's session, which the hub's store holds with its binding
	// of a Kubernetes Deployment, as an enrolment through the link makes it.
	if err := h.srv.SetAgentUpgrades(cl.Id, true); err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 12, 30, 0, 0, 0, 0, time.UTC)
	if err := h.srv.Observe(cl.Id, observation(cl.Id, at)); err != nil {
		t.Fatal(err)
	}
	read := func() client.Cluster {
		t.Helper()
		r, err := h.c.GetClusterWithResponse(ctx, cl.Id)
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "read the cluster", r.StatusCode(), http.StatusOK, r.Body)
		return *r.JSON200
	}

	t.Run("a Talos upgrade to 1.15 is refused and nothing is kept", func(t *testing.T) {
		for _, to := range []string{"v1.15.0", "v1.16.2"} {
			r, err := h.c.CreateUpgradeRequestWithResponse(ctx, cl.Id, nil, client.UpgradeRequestCreate{Kind: client.UpgradeKindTalos, ToVersion: to})
			if err != nil {
				t.Fatal(err)
			}
			wantUpgradeRule(t, to, r.StatusCode(), r.Body, client.UpgradeRuleAgentFormMove)
			c, err := h.c.CreateUpgradeCheckWithResponse(ctx, cl.Id, nil, client.UpgradeCheckRequestCreate{Kind: client.UpgradeKindTalos, ToVersion: to})
			if err != nil {
				t.Fatal(err)
			}
			wantUpgradeRule(t, to+" checked", c.StatusCode(), c.Body, client.UpgradeRuleAgentFormMove)
		}
		list, err := h.c.ListUpgradeRequestsWithResponse(ctx, cl.Id, nil)
		if err != nil {
			t.Fatal(err)
		}
		checks, err := h.c.ListUpgradeChecksWithResponse(ctx, cl.Id, nil)
		if err != nil {
			t.Fatal(err)
		}
		if len(list.JSON200.Items) != 0 || len(checks.JSON200.Items) != 0 {
			t.Errorf("a refusal kept something: %s %s", list.Body, checks.Body)
		}
	})

	t.Run("a machine on 1.15 is said, and none before", func(t *testing.T) {
		if o := read().Observed; o == nil || o.AgentFormMove != nil {
			t.Fatalf("on 1.14 and 1.13: %+v", o)
		}
		obs := observation(cl.Id, at.Add(time.Minute))
		obs.Machines[1].Machine.Versions.Talos = "v1.15.0"
		if err := h.srv.Observe(cl.Id, obs); err != nil {
			t.Fatal(err)
		}
		if o := read().Observed; o == nil || o.AgentFormMove == nil || !*o.AgentFormMove {
			t.Errorf("a control plane on 1.15: %+v", o)
		}
	})
}
