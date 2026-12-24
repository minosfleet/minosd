package conformance_test

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/api/client"
)

// The check of a description: what a save refuses it refuses the same way;
// what a save takes and a machine cannot is an error with its layer file and
// line; nothing is saved by either.
func testDescriptionCheck(t *testing.T, h *harness) {
	ctx := context.Background()
	cl := attach(t, h, "checked-description")
	if err := h.srv.Observe(cl.Id, observation(cl.Id, time.Date(2026, 12, 18, 0, 0, 0, 0, time.UTC))); err != nil {
		t.Fatal(err)
	}
	with := func(layer string) client.ClusterDescriptionWrite {
		w := aDescription("1")
		w.Files[1].Text = ptr(layer)
		return w
	}
	check := func(t *testing.T, id string, w client.ClusterDescriptionWrite) *client.CheckClusterDescriptionResponse {
		t.Helper()
		r, err := h.c.CheckClusterDescriptionWithResponse(ctx, id, w)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	if r := check(t, "cl-none", aDescription("1")); r.StatusCode() != http.StatusNotFound || r.ApplicationproblemJSON404 == nil {
		t.Errorf("no such cluster: %d %s", r.StatusCode(), r.Body)
	}
	r := check(t, cl.Id, aDescription("1"))
	if r.JSON200 == nil || len(r.JSON200.Problems) != 0 || !slices.Equal(r.JSON200.Unseen, []string{"w-1"}) || len(r.JSON200.Unchecked) != 0 {
		t.Errorf("a good one: %d %s", r.StatusCode(), r.Body)
	}
	// w-1 runs 1.13, which has no such document: the description's own line,
	// 1.14, has it, so a save takes it.
	bad := with("# one\nmachine:\n  sysctls:\n    a.b: \"1\"\n---\napiVersion: v1alpha1\nkind: KubeNodeConfig\nlabels:\n  tier: gold\n")
	r = check(t, cl.Id, bad)
	if r.JSON200 == nil || len(r.JSON200.Problems) == 0 {
		t.Fatalf("a document w-1 does not know: %d %s", r.StatusCode(), r.Body)
	}
	p := r.JSON200.Problems[0]
	if p.Severity != client.IntentValidationError || p.File != "layers/all.yaml" || p.Line == nil || *p.Line < 5 || *p.Line > 7 || !slices.Equal(p.Machines, []string{"w-1"}) {
		t.Errorf("the problem: %s", r.Body)
	}
	// A save's refusal, word for word.
	secret := with("cluster:\n  token: abcdef.0123456789abcdef\n")
	r = check(t, cl.Id, secret)
	saved, err := h.c.CreateClusterDescriptionWithResponse(ctx, cl.Id, nil, secret)
	if err != nil {
		t.Fatal(err)
	}
	if r.StatusCode() != http.StatusUnprocessableEntity || string(r.Body) != string(saved.Body) || strings.Contains(string(r.Body), "0123456789abcdef") {
		t.Errorf("a secret: %d %s\nthe save: %d %s", r.StatusCode(), r.Body, saved.StatusCode(), saved.Body)
	}
	if g, err := h.c.GetClusterDescriptionWithResponse(ctx, cl.Id); err != nil || g.StatusCode() != http.StatusNotFound {
		t.Errorf("a check saved: %v %d", err, g.StatusCode())
	}

	// Saved, the description asks for the upgrade of the machine that runs
	// an older Talos: the cluster's read says so, and starts none.
	if r, err := h.c.CreateClusterDescriptionWithResponse(ctx, cl.Id, nil, aDescription("1")); err != nil || r.StatusCode() != http.StatusCreated {
		t.Fatalf("save: %v %s", err, r.Body)
	}
	g, err := h.c.GetClusterWithResponse(ctx, cl.Id)
	if err != nil || g.JSON200 == nil || g.JSON200.Observed == nil {
		t.Fatalf("read: %v", err)
	}
	if g.JSON200.LeadBy != client.LeadByHub {
		t.Errorf("led by %s", g.JSON200.LeadBy)
	}
	asked := g.JSON200.Observed.RequestedUpgrades
	if asked == nil || len(*asked) == 0 || (*asked)[0].Kind != client.UpgradeKindTalos || (*asked)[0].FromVersion != "v1.13.12" || (*asked)[0].ToVersion != "v1.14.7" || (*asked)[0].File != "cluster.yaml" {
		t.Errorf("asked for: %s", g.Body)
	}
}
