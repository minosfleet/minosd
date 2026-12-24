package conformance_test

import (
	"context"
	"net/http"
	"slices"
	"testing"

	"github.com/minosfleet/minosd/internal/api/client"
)

// TestTheFleetsApplyRequestsFollowAccess: the list of the whole fleet's
// apply requests shows a caller the requests of exactly the clusters the
// list of clusters shows it, whether the grant names the cluster, matches
// its labels or covers the fleet, through a person or a token, and with
// either kind of state filter (the open states are read from another query
// than the rest). A caller granted nothing is refused, as for the clusters.
func TestTheFleetsApplyRequestsFollowAccess(t *testing.T) {
	ctx := context.Background()
	h := newHarnessOf(t, stored)

	prod := labelled(t, h, "fleet-apply-prod", map[string]string{"env": "prod"})
	dev := labelled(t, h, "fleet-apply-dev", map[string]string{"env": "dev"})
	bare := createCluster(t, h, "fleet-apply-bare")
	// Each cluster has one pending request; prod also one canceled.
	byCluster := map[string]string{}
	for _, cl := range []client.Cluster{prod, dev, bare} {
		if r, err := h.c.CreateClusterIntentWithResponse(ctx, cl.Id, nil, client.ClusterIntentCreate{Contract: ptr("1.14"), Patches: ptr(intentV1)}); err != nil || r.JSON201 == nil {
			t.Fatalf("intent of %s: %v", cl.Name, err)
		}
		allowApply(t, h, cl)
		if cl.Id == prod.Id {
			r := newApplyRequest(t, h, cl.Id, 1)
			byCluster[r.Id] = cl.Id
			if c, err := h.c.CancelApplyRequestWithResponse(ctx, cl.Id, r.Id); err != nil || c.StatusCode() != http.StatusOK {
				t.Fatalf("cancel: %v", err)
			}
		}
		r := newApplyRequest(t, h, cl.Id, 1)
		byCluster[r.Id] = cl.Id
	}

	callers, want := fleetCallers(t, h, prod, dev, bare)
	nobody := h.hub.user(t, "fleet-nobody")
	clustersOf := func(items []client.ApplyRequest) []string {
		var out []string
		for _, r := range items {
			if r.ClusterId != byCluster[r.Id] {
				t.Errorf("request %s says cluster %s, made on %s", r.Id, r.ClusterId, byCluster[r.Id])
			}
			if !slices.Contains(out, r.ClusterId) {
				out = append(out, r.ClusterId)
			}
		}
		slices.Sort(out)
		return out
	}
	for _, c := range callers {
		for _, f := range []struct {
			name   string
			states *[]client.ApplyRequestState
			count  func(cluster string) int
		}{
			{"no filter", nil, func(cl string) int {
				if cl == prod.Id {
					return 2
				}
				return 1
			}},
			{"state pending", &[]client.ApplyRequestState{client.ApplyPending}, func(string) int { return 1 }},
			{"state canceled", &[]client.ApplyRequestState{client.ApplyCanceled}, func(cl string) int {
				if cl == prod.Id {
					return 1
				}
				return 0
			}},
		} {
			// Pages of one: the cursor carries no more than the caller sees.
			var items []client.ApplyRequest
			var cursor *string
			for range 20 {
				resp, err := c.c.ListFleetApplyRequestsWithResponse(ctx, &client.ListFleetApplyRequestsParams{State: f.states, PageSize: ptr(int32(1)), Cursor: cursor})
				if err != nil {
					t.Fatal(err)
				}
				wantStatus(t, c.name+" lists the fleet's apply requests, "+f.name, resp.StatusCode(), http.StatusOK, resp.Body)
				items = append(items, resp.JSON200.Items...)
				if cursor = resp.JSON200.NextCursor; cursor == nil {
					break
				}
			}
			wantCount := 0
			var wantClusters []string
			for _, cl := range want[c.name] {
				if n := f.count(cl); n > 0 {
					wantCount += n
					wantClusters = append(wantClusters, cl)
				}
			}
			if got := clustersOf(items); !slices.Equal(got, wantClusters) || len(items) != wantCount {
				t.Errorf("%s, %s: %d requests of clusters %v, want %d of %v", c.name, f.name, len(items), got, wantCount, wantClusters)
			}
			for _, r := range items {
				if f.states != nil && !slices.Contains(*f.states, r.State) {
					t.Errorf("%s, %s: request %s is %s", c.name, f.name, r.Id, r.State)
				}
			}
		}
	}

	// Granted nothing: refused, as the list of clusters is.
	resp, err := as(t, h, h.hub.session(t, nobody)).ListFleetApplyRequestsWithResponse(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	wantStatus(t, "a caller granted nothing lists the fleet's apply requests", resp.StatusCode(), http.StatusForbidden, resp.Body)

	// The labels change: dev joins env=prod and the caller bound by labels
	// sees its request at the next read.
	if got, body := relabel(t, h.c, h, dev.Id, map[string]string{"env": "prod"}); got != http.StatusOK {
		t.Fatalf("relabel dev: %d %s", got, body)
	}
	r, err := callers[1].c.ListFleetApplyRequestsWithResponse(ctx, &client.ListFleetApplyRequestsParams{State: &[]client.ApplyRequestState{client.ApplyPending}})
	if err != nil || r.JSON200 == nil {
		t.Fatalf("list after the relabel: %v", err)
	}
	if got, want := clustersOf(r.JSON200.Items), sortedOf([]string{prod.Id, dev.Id}); !slices.Equal(got, want) {
		t.Errorf("after dev took env=prod the caller bound by labels sees requests of %v, want %v", got, want)
	}
}

// fleetCaller is one who reads a list of the whole fleet.
type fleetCaller struct {
	name string
	c    *client.ClientWithResponses
}

// fleetCallers makes callers granted in each way (by the cluster's id, by
// its labels, through a group, on the fleet, a narrowed token) and says
// which of prod (env=prod), dev and bare each may read, held to what the
// list of clusters shows it.
func fleetCallers(t *testing.T, h *harness, prod, dev, bare client.Cluster) ([]fleetCaller, map[string][]string) {
	t.Helper()
	ctx := context.Background()
	byID := h.hub.user(t, "fleet-by-id")
	bind(t, h, client.SubjectKindUser, byID, client.Viewer, dev.Id)
	byLabel := h.hub.user(t, "fleet-by-label")
	bindLabels(t, h, client.SubjectKindUser, byLabel, client.Viewer, map[string]string{"env": "prod"})
	byGroup := h.hub.user(t, "fleet-by-group", "fleet-group")
	bind(t, h, client.SubjectKindGroup, "fleet-group", client.Operator, bare.Id, dev.Id)
	fleet := h.hub.user(t, "fleet-all")
	bind(t, h, client.SubjectKindUser, fleet, client.Viewer)
	// A token of the person bound through the group, narrowed to bare.
	tok := issue(t, h, h.hub.session(t, byGroup), client.Viewer, bare.Id)

	callers := []fleetCaller{
		{"bound to dev by id", as(t, h, h.hub.session(t, byID))},
		{"bound by env=prod", as(t, h, h.hub.session(t, byLabel))},
		{"bound to bare and dev through a group", as(t, h, h.hub.session(t, byGroup))},
		{"a viewer of the fleet", as(t, h, h.hub.session(t, fleet))},
		{"a token for bare", as(t, h, &credential{bearer: tok.Secret})},
		{"the bootstrap admin", h.c},
	}
	// What the list of clusters shows each caller is the rule.
	clusters := func(c *client.ClientWithResponses) []string {
		resp, err := c.ListClustersWithResponse(ctx, &client.ListClustersParams{PageSize: ptr(int32(200))})
		if err != nil || resp.JSON200 == nil {
			t.Fatalf("list clusters: %v", err)
		}
		var out []string
		for _, cl := range resp.JSON200.Items {
			if cl.Id == prod.Id || cl.Id == dev.Id || cl.Id == bare.Id {
				out = append(out, cl.Id)
			}
		}
		slices.Sort(out)
		return out
	}
	want := map[string][]string{
		"bound to dev by id":                    {dev.Id},
		"bound by env=prod":                     {prod.Id},
		"bound to bare and dev through a group": sortedOf([]string{bare.Id, dev.Id}),
		"a viewer of the fleet":                 sortedOf([]string{prod.Id, dev.Id, bare.Id}),
		"a token for bare":                      {bare.Id},
		"the bootstrap admin":                   sortedOf([]string{prod.Id, dev.Id, bare.Id}),
	}
	for _, c := range callers {
		if got := clusters(c.c); !slices.Equal(got, want[c.name]) {
			t.Fatalf("%s: the list of clusters shows %v, the test expects %v", c.name, got, want[c.name])
		}
	}
	return callers, want
}
