package conformance_test

import (
	"context"
	"net/http"
	"slices"
	"testing"

	"github.com/minosfleet/minosd/internal/api/client"
)

// TestTheFleetsUpgradeRequestsFollowAccess: the list of the whole fleet's
// upgrade requests shows a caller the requests of exactly the clusters the
// list of clusters shows it, with either kind of state filter (the open
// states are read from another query than the rest). A caller granted
// nothing is refused.
func TestTheFleetsUpgradeRequestsFollowAccess(t *testing.T) {
	ctx := context.Background()
	h := newHarnessOf(t, stored)

	prod, dev, bare := attach(t, h, "fleet-upgrade-prod"), attach(t, h, "fleet-upgrade-dev"), attach(t, h, "fleet-upgrade-bare")
	for _, l := range []struct{ id, env string }{{prod.Id, "prod"}, {dev.Id, "dev"}} {
		if got, body := relabel(t, h.c, h, l.id, map[string]string{"env": l.env}); got != http.StatusOK {
			t.Fatalf("label %s: %d %s", l.env, got, body)
		}
	}
	// Each cluster has one pending request; prod also one canceled.
	byCluster := map[string]string{}
	for _, cl := range []client.Cluster{prod, dev, bare} {
		allowApply(t, h, cl)
		if cl.Id == prod.Id {
			r := upgradeRequestOf(t, h, cl.Id)
			byCluster[r.Id] = cl.Id
			if c, err := h.c.CancelUpgradeRequestWithResponse(ctx, cl.Id, r.Id); err != nil || c.StatusCode() != http.StatusOK {
				t.Fatalf("cancel: %v", err)
			}
		}
		byCluster[upgradeRequestOf(t, h, cl.Id).Id] = cl.Id
	}
	callers, want := fleetCallers(t, h, prod, dev, bare)

	for _, c := range callers {
		for _, f := range []struct {
			name          string
			states        *[]client.UpgradeRequestState
			ofProd, other int
		}{
			{"no filter", nil, 2, 1},
			{"state pending", &[]client.UpgradeRequestState{client.UpgradePending}, 1, 1},
			{"state canceled", &[]client.UpgradeRequestState{client.UpgradeCanceled}, 1, 0},
		} {
			// Pages of one: the cursor carries no more than the caller sees.
			got := map[string]int{}
			var cursor *string
			for range 20 {
				resp, err := c.c.ListFleetUpgradeRequestsWithResponse(ctx, &client.ListFleetUpgradeRequestsParams{State: f.states, PageSize: ptr(int32(1)), Cursor: cursor})
				if err != nil {
					t.Fatal(err)
				}
				wantStatus(t, c.name+" lists the fleet's upgrade requests, "+f.name, resp.StatusCode(), http.StatusOK, resp.Body)
				for _, r := range resp.JSON200.Items {
					if r.ClusterId != byCluster[r.Id] || (f.states != nil && !slices.Contains(*f.states, r.State)) {
						t.Errorf("%s, %s: request %s of %s is %s", c.name, f.name, r.Id, r.ClusterId, r.State)
					}
					got[r.ClusterId]++
				}
				if cursor = resp.JSON200.NextCursor; cursor == nil {
					break
				}
			}
			for _, cl := range []client.Cluster{prod, dev, bare} {
				n := 0
				if slices.Contains(want[c.name], cl.Id) {
					if n = f.other; cl.Id == prod.Id {
						n = f.ofProd
					}
				}
				if got[cl.Id] != n {
					t.Errorf("%s, %s: %d requests of %s, want %d", c.name, f.name, got[cl.Id], cl.Name, n)
				}
			}
		}
	}

	resp, err := as(t, h, h.hub.session(t, h.hub.user(t, "fleet-nobody"))).ListFleetUpgradeRequestsWithResponse(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	wantStatus(t, "a caller granted nothing lists the fleet's upgrade requests", resp.StatusCode(), http.StatusForbidden, resp.Body)
}
