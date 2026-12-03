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
	created, err := h.c.CreateClusterIntentWithResponse(ctx, cl.Id, nil, client.ClusterIntentCreate{Patches: ptr("machine:\n  sysctls:\n    revert.one: \"1\"\n")})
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

	// The 200 answer: a cluster whose version 2 was applied to a machine.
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
	in = intentNow(t, h, cl.Id)
	two, err := h.c.ReplaceClusterIntentWithResponse(ctx, cl.Id, &client.ReplaceClusterIntentParams{IfMatch: quoted(in.Etag)},
		client.ClusterIntentReplace{Patches: ptr("machine:\n  sysctls:\n    revert.one: \"2\"\n    revert.two: \"1\"\n")})
	if err != nil {
		t.Fatal(err)
	}
	wantStatus(t, "version 2", two.StatusCode(), http.StatusOK, two.Body)
	ar := newApplyRequest(t, h, cl.Id, two.JSON200.Version)
	if err := h.srv.ReportApply(ar.Id, server.ApplyDone, nil, []server.MachineApplyProgress{step("10.5.0.2", true, server.MachineApplyConfirmed, "")}); err != nil {
		t.Fatal(err)
	}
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
	// No record of the machines in this run: the added path is unknown.
	if got["machine.sysctls.\"revert.one\""] != client.IntentRevertRestores || got["machine.sysctls.\"revert.two\""] != client.IntentRevertUnknown ||
		r.JSON200.Intent != nil || r.JSON200.RevertedVersion != two.JSON200.Version || r.JSON200.EarlierVersion != two.JSON200.Version-1 {
		t.Errorf("the dry run: %s", r.Body)
	}
	no := false
	r, err = h.c.RevertClusterIntentWithResponse(ctx, cl.Id, &client.RevertClusterIntentParams{IfMatch: quoted(two.JSON200.Etag)},
		client.IntentRevertRequest{ApplyRequestId: ar.Id, DryRun: &no, Choices: &[]client.IntentRevertChoice{{Document: "v1alpha1", Path: "machine.sysctls.\"revert.two\"", Action: client.IntentRevertLeave}}})
	if err != nil {
		t.Fatal(err)
	}
	wantStatus(t, "the revert", r.StatusCode(), http.StatusOK, r.Body)
	if r.JSON200.Intent == nil || r.JSON200.Intent.Patches == nil || *r.JSON200.Intent.Patches != "machine:\n  sysctls:\n    revert.one: \"1\"\n" ||
		r.JSON200.Intent.Version != two.JSON200.Version+1 || r.JSON200.Intent.Removals != nil {
		t.Errorf("the revert's version: %s", r.Body)
	}
	if now := intentNow(t, h, cl.Id); now.Version != r.JSON200.Intent.Version {
		t.Errorf("the intent after the revert is version %d", now.Version)
	}
}

// The apply of version 1 reverts to the empty intent before it (D147): the
// dry run answers 200 with earlierVersion 0 and names the path version 1
// set; before, it was refused noEarlierVersion.
func testRevertOfTheFirstVersion(t *testing.T, h *harness) {
	ctx := context.Background()
	cl := attach(t, h, "reverted-first")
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
	one, err := h.c.CreateClusterIntentWithResponse(ctx, cl.Id, nil, client.ClusterIntentCreate{Patches: ptr("machine:\n  sysctls:\n    first.one: \"1\"\n")})
	if err != nil {
		t.Fatal(err)
	}
	wantStatus(t, "version 1", one.StatusCode(), http.StatusCreated, one.Body)
	ar := newApplyRequest(t, h, cl.Id, one.JSON201.Version)
	if err := h.srv.ReportApply(ar.Id, server.ApplyDone, nil, []server.MachineApplyProgress{step("10.5.0.2", true, server.MachineApplyConfirmed, "")}); err != nil {
		t.Fatal(err)
	}
	dry := true
	r, err := h.c.RevertClusterIntentWithResponse(ctx, cl.Id, &client.RevertClusterIntentParams{IfMatch: quoted(one.JSON201.Etag)},
		client.IntentRevertRequest{ApplyRequestId: ar.Id, DryRun: &dry})
	if err != nil {
		t.Fatal(err)
	}
	wantStatus(t, "the dry run of version 1", r.StatusCode(), http.StatusOK, r.Body)
	if r.JSON200.RevertedVersion != 1 || r.JSON200.EarlierVersion != 0 || len(r.JSON200.Paths) != 1 || r.JSON200.Paths[0].Path != "machine.sysctls.\"first.one\"" {
		t.Errorf("the dry run of version 1: %s", r.Body)
	}
}
