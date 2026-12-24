package conformance_test

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/api/client"
	"github.com/minosfleet/minosd/internal/api/server"
)

// The revert of an apply: a request the cluster does not have is 404, a
// stale etag 412, both with nothing made.
func testRevert(t *testing.T, h *harness) {
	ctx := context.Background()
	cl := attach(t, h, "reverted")
	created, err := h.c.CreateClusterIntentWithResponse(ctx, cl.Id, nil, client.ClusterIntentCreate{Contract: ptr("1.14"), Patches: ptr("machine:\n  sysctls:\n    revert.zero: \"1\"\n")})
	if err != nil {
		t.Fatal(err)
	}
	wantStatus(t, "create intent", created.StatusCode(), http.StatusCreated, created.Body)
	in := intentNow(t, h, cl.Id)
	dry := true
	r, err := h.c.RevertClusterIntentWithResponse(ctx, cl.Id, &client.RevertClusterIntentParams{IfMatch: `"` + in.Etag + `"`},
		client.IntentRevertRequest{ApplyRequestId: "apl-none", DryRun: &dry})
	if err != nil {
		t.Fatal(err)
	}
	wantStatus(t, "revert of no request", r.StatusCode(), http.StatusNotFound, r.Body)
	r, err = h.c.RevertClusterIntentWithResponse(ctx, cl.Id, &client.RevertClusterIntentParams{IfMatch: `"stale"`},
		client.IntentRevertRequest{ApplyRequestId: "apl-none", DryRun: &dry})
	if err != nil {
		t.Fatal(err)
	}
	wantStatus(t, "revert with a stale etag", r.StatusCode(), http.StatusPreconditionFailed, r.Body)
	if now := intentNow(t, h, cl.Id); now.Version != in.Version || now.Etag != in.Etag {
		t.Error("a refused revert made a version")
	}

	// The 200 answer: a cluster whose last version was applied to a machine.
	if err := h.srv.Observe(cl.Id, observation(cl.Id, time.Date(2026, 11, 21, 0, 0, 0, 0, time.UTC))); err != nil {
		t.Fatal(err)
	}
	cur, _ := h.c.GetClusterWithResponse(ctx, cl.Id)
	set, err := h.c.ReplaceClusterWithResponse(ctx, cl.Id, &client.ReplaceClusterParams{IfMatch: quoted(cur.JSON200.Etag)}, client.ClusterReplace{Name: cl.Name, Apply: ptr(client.OnRequest)})
	if err != nil {
		t.Fatal(err)
	}
	wantStatus(t, "onRequest", set.StatusCode(), http.StatusOK, set.Body)
	if err := h.srv.SetAgentMode(cl.Id, true, true); err != nil {
		t.Fatal(err)
	}
	// A version that covers the machine, applied first: the version a revert
	// goes back to.
	if err := h.srv.CoverMachines(cl.Id, "10.5.0.2"); err != nil {
		t.Fatal(err)
	}
	in = intentNow(t, h, cl.Id)
	one, err := h.c.ReplaceClusterIntentWithResponse(ctx, cl.Id, &client.ReplaceClusterIntentParams{IfMatch: quoted(in.Etag)},
		client.ClusterIntentReplace{Patches: ptr("machine:\n  sysctls:\n    revert.one: \"1\"\n")})
	if err != nil {
		t.Fatal(err)
	}
	wantStatus(t, "the version that covers the machine", one.StatusCode(), http.StatusOK, one.Body)
	in = intentNow(t, h, cl.Id)
	first := newApplyRequest(t, h, cl.Id, in.Version)
	if err := h.srv.ReportApply(first.Id, server.ApplyDone, nil, []server.MachineApplyProgress{step("10.5.0.2", true, server.MachineApplyConfirmed, "")}); err != nil {
		t.Fatal(err)
	}
	r, err = h.c.RevertClusterIntentWithResponse(ctx, cl.Id, &client.RevertClusterIntentParams{IfMatch: quoted(in.Etag)},
		client.IntentRevertRequest{ApplyRequestId: first.Id, DryRun: &dry})
	if err != nil {
		t.Fatal(err)
	}
	wantStatus(t, "the revert of the first apply", r.StatusCode(), http.StatusConflict, r.Body)
	two, err := h.c.ReplaceClusterIntentWithResponse(ctx, cl.Id, &client.ReplaceClusterIntentParams{IfMatch: quoted(in.Etag)},
		client.ClusterIntentReplace{Patches: ptr("machine:\n  sysctls:\n    revert.one: \"2\"\n    revert.two: \"1\"\n")})
	if err != nil {
		t.Fatal(err)
	}
	wantStatus(t, "the next version", two.StatusCode(), http.StatusOK, two.Body)
	ar := newApplyRequest(t, h, cl.Id, two.JSON200.Version)
	if err := h.srv.ReportApply(ar.Id, server.ApplyDone, nil, []server.MachineApplyProgress{step("10.5.0.2", true, server.MachineApplyConfirmed, "")}); err != nil {
		t.Fatal(err)
	}
	// A dry run changes nothing and leaves no audit entry; the revert below leaves one.
	reverts := func() int {
		n := 0
		for _, e := range auditLog(t, h) {
			if e.Action == "revertClusterIntent" && e.Outcome == client.AuditOutcomeSuccess {
				n++
			}
		}
		return n
	}
	before := reverts()
	r, err = h.c.RevertClusterIntentWithResponse(ctx, cl.Id, &client.RevertClusterIntentParams{IfMatch: quoted(two.JSON200.Etag)},
		client.IntentRevertRequest{ApplyRequestId: ar.Id, DryRun: &dry})
	if err != nil {
		t.Fatal(err)
	}
	wantStatus(t, "the dry run", r.StatusCode(), http.StatusOK, r.Body)
	got := map[string]client.IntentRevertAction{}
	for _, p := range r.JSON200.Paths {
		got[p.Path] = p.Action
	}
	// The added path is not named again: each machine goes back to Talos's
	// base there.
	if got["machine.sysctls.\"revert.one\""] != client.IntentRevertRestores || got["machine.sysctls.\"revert.two\""] != client.IntentRevertUnset ||
		r.JSON200.Intent != nil || r.JSON200.RevertedVersion != two.JSON200.Version || r.JSON200.EarlierVersion != two.JSON200.Version-1 {
		t.Errorf("the dry run: %s", r.Body)
	}
	no := false
	r, err = h.c.RevertClusterIntentWithResponse(ctx, cl.Id, &client.RevertClusterIntentParams{IfMatch: quoted(two.JSON200.Etag)},
		client.IntentRevertRequest{ApplyRequestId: ar.Id, DryRun: &no})
	if err != nil {
		t.Fatal(err)
	}
	wantStatus(t, "the revert", r.StatusCode(), http.StatusOK, r.Body)
	if got := reverts(); got != before+1 {
		t.Errorf("the dry run and the revert left %d successful revert entries, want the revert's one", got-before)
	}
	if r.JSON200.Intent == nil || r.JSON200.Intent.Patches == nil || *r.JSON200.Intent.Patches != "machine:\n  sysctls:\n    revert.one: \"1\"\n" ||
		r.JSON200.Intent.Version != two.JSON200.Version+1 || r.JSON200.Intent.Removals != nil {
		t.Errorf("the revert's version: %s", r.Body)
	}
	if now := intentNow(t, h, cl.Id); now.Version != r.JSON200.Intent.Version {
		t.Errorf("the intent after the revert is version %d", now.Version)
	}
}

// An intent started with a contract is of the settings form, keeps its
// contract over a write, covers no machine and is applied to none.
func testSettingsByHand(t *testing.T, h *harness) {
	ctx := context.Background()
	cl := attach(t, h, "by-hand")
	text := "machine:\n  sysctls:\n    hand.one: \"1\"\n"
	bad, err := h.c.CreateClusterIntentWithResponse(ctx, cl.Id, nil, client.ClusterIntentCreate{Patches: &text, Contract: ptr("1.2")})
	if err != nil {
		t.Fatal(err)
	}
	wantStatus(t, "a contract nobody makes a base for", bad.StatusCode(), http.StatusUnprocessableEntity, bad.Body)
	made, err := h.c.CreateClusterIntentWithResponse(ctx, cl.Id, nil, client.ClusterIntentCreate{Patches: &text, Contract: ptr("1.14")})
	if err != nil {
		t.Fatal(err)
	}
	wantStatus(t, "settings by hand", made.StatusCode(), http.StatusCreated, made.Body)
	next := "machine:\n  sysctls:\n    hand.one: !remove\n    hand.two: \"1\"\n"
	put, err := h.c.ReplaceClusterIntentWithResponse(ctx, cl.Id, &client.ReplaceClusterIntentParams{IfMatch: quoted(made.JSON201.Etag)}, client.ClusterIntentReplace{Patches: &next})
	if err != nil {
		t.Fatal(err)
	}
	wantStatus(t, "a write over it, in its form", put.StatusCode(), http.StatusOK, put.Body)
	for name, in := range map[string]client.ClusterIntent{"created": *made.JSON201, "written": *put.JSON200, "read": intentNow(t, h, cl.Id)} {
		if in.OldForm != nil || in.Contract == nil || *in.Contract != "1.14" || in.MachineIds == nil || len(*in.MachineIds) != 0 {
			t.Errorf("%s: %+v", name, in)
		}
	}
}
