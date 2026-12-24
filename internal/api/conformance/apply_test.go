package conformance_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/api/client"
	"github.com/minosfleet/minosd/internal/api/memory"
	"github.com/minosfleet/minosd/internal/api/server"
)

// allowApply sets the cluster's setting apply to onRequest, with the
// cluster's own fields as they are, and has its agent say the manage mode.
func allowApply(t *testing.T, h *harness, cl client.Cluster) client.Cluster {
	t.Helper()
	ctx := context.Background()
	cur, err := h.c.GetClusterWithResponse(ctx, cl.Id)
	if err != nil || cur.JSON200 == nil {
		t.Fatalf("read cluster: %v", err)
	}
	c := *cur.JSON200
	resp, err := h.c.ReplaceClusterWithResponse(ctx, c.Id, &client.ReplaceClusterParams{IfMatch: quoted(c.Etag)},
		client.ClusterReplace{Name: c.Name, Description: c.Description, Labels: c.Labels, Apply: ptr(client.OnRequest)})
	if err != nil {
		t.Fatal(err)
	}
	wantStatus(t, "apply onRequest", resp.StatusCode(), http.StatusOK, resp.Body)
	if err := h.srv.SetAgentMode(c.Id, true, true); err != nil {
		t.Fatal(err)
	}
	return *resp.JSON200
}

// newApplyRequest makes a request of the cluster's intent version for the
// machines at the addresses (one control plane when none is named), which
// must be allowed.
func newApplyRequest(t *testing.T, h *harness, clusterID string, version int64, addrs ...string) client.ApplyRequest {
	t.Helper()
	if addrs == nil {
		addrs = importAddresses[:1]
	}
	if err := h.srv.CoverMachines(clusterID, addrs...); err != nil {
		t.Fatal(err)
	}
	resp, err := h.c.CreateApplyRequestWithResponse(context.Background(), clusterID, nil, client.ApplyRequestCreate{IntentVersion: version})
	if err != nil {
		t.Fatal(err)
	}
	wantStatus(t, "create apply request", resp.StatusCode(), http.StatusCreated, resp.Body)
	return *resp.JSON201
}

// wantConflict holds a 409 to the rule it names.
func wantConflict(t *testing.T, what string, status int, body []byte, why client.ApplyConflict) {
	t.Helper()
	wantStatus(t, what, status, http.StatusConflict, body)
	var p client.ApplyProblem
	if err := json.Unmarshal(body, &p); err != nil || p.Conflict != why {
		t.Errorf("%s: the conflict is not %s: %s", what, why, body)
	}
}

func readApply(t *testing.T, h *harness, clusterID, id string) client.ApplyRequest {
	t.Helper()
	got, err := h.c.GetApplyRequestWithResponse(context.Background(), clusterID, id)
	if err != nil {
		t.Fatal(err)
	}
	wantStatus(t, "read apply request", got.StatusCode(), http.StatusOK, got.Body)
	return *got.JSON200
}

func step(addr string, cp bool, state server.MachineApplyState, reason server.MachineApplyReason) server.MachineApplyProgress {
	m := server.MachineApplyProgress{Machine: addr, ControlPlane: cp, State: state}
	if reason != "" {
		m.Reason = &reason
	}
	return m
}

// applyKept is how many requests of a cluster the hub keeps.
const applyKept = 100

func testApply(t *testing.T, h *harness) {
	ctx := context.Background()
	cl := attach(t, h, "applied")
	obs := observation(cl.Id, time.Date(2026, 11, 21, 0, 0, 0, 0, time.UTC))
	// The agent names a machine by the address it reads it at.
	addressed := obs.Machines[0]
	addressed.UID, addressed.Machine.Hostname = "10.5.0.2", "cp-addr"
	obs.Machines = append(obs.Machines, addressed)
	// A machine read at the address that stands first in its addresses,
	// as in the hub's view of every machine: one a request can be limited
	// to. Its host name is a name, not an address.
	named := obs.Machines[2]
	named.UID, named.Machine.Hostname, named.Machine.Addresses = "10.5.0.4", "w-named", []string{"10.5.0.4", "10.6.0.4"}
	obs.Machines = append(obs.Machines, named)
	if err := h.srv.Observe(cl.Id, obs); err != nil {
		t.Fatal(err)
	}
	create := func(version int64, key *string) *client.CreateApplyRequestResponse {
		t.Helper()
		var params *client.CreateApplyRequestParams
		if key != nil {
			params = &client.CreateApplyRequestParams{IdempotencyKey: key}
		}
		resp, err := h.c.CreateApplyRequestWithResponse(ctx, cl.Id, params, client.ApplyRequestCreate{IntentVersion: version})
		if err != nil {
			t.Fatal(err)
		}
		return resp
	}

	t.Run("a cluster reports by default and takes no request", func(t *testing.T) {
		got, err := h.c.GetClusterWithResponse(ctx, cl.Id)
		if err != nil {
			t.Fatal(err)
		}
		if got.JSON200.Apply == nil || *got.JSON200.Apply != client.Report || got.JSON200.Attachment.Mode != client.Observe {
			t.Errorf("a new cluster: %s", got.Body)
		}
		r := create(1, nil)
		wantConflict(t, "report", r.StatusCode(), r.Body, client.ApplyConflictApplyOff)
	})

	t.Run("onRequest, and an agent that observes", func(t *testing.T) {
		cur, _ := h.c.GetClusterWithResponse(ctx, cl.Id)
		resp, err := h.c.ReplaceClusterWithResponse(ctx, cl.Id, &client.ReplaceClusterParams{IfMatch: quoted(cur.JSON200.Etag)},
			client.ClusterReplace{Name: cl.Name, Apply: ptr(client.OnRequest)})
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "onRequest", resp.StatusCode(), http.StatusOK, resp.Body)
		if *resp.JSON200.Apply != client.OnRequest || resp.JSON200.Etag == cur.JSON200.Etag {
			t.Errorf("the setting or the etag: %s", resp.Body)
		}
		r := create(1, nil)
		wantConflict(t, "observe", r.StatusCode(), r.Body, client.ApplyConflictAgentObserves)
		if err := h.srv.SetAgentMode(cl.Id, true, true); err != nil {
			t.Fatal(err)
		}
		got, _ := h.c.GetClusterWithResponse(ctx, cl.Id)
		if got.JSON200.Attachment.Mode != client.Manage {
			t.Errorf("the agent's mode: %s", got.Body)
		}
		r = create(1, nil)
		wantConflict(t, "no intent", r.StatusCode(), r.Body, client.ApplyConflictIntentNotCurrent)
	})

	in, err := h.c.CreateClusterIntentWithResponse(ctx, cl.Id, nil, client.ClusterIntentCreate{Contract: ptr("1.13"), Patches: ptr(intentV1)})
	if err != nil || in.JSON201 == nil {
		t.Fatalf("intent: %v", err)
	}
	version := in.JSON201.Version
	if err := h.srv.CoverMachines(cl.Id, importAddresses[:2]...); err != nil {
		t.Fatal(err)
	}

	var first client.ApplyRequest
	t.Run("created then read gives back what was sent", func(t *testing.T) {
		r := create(version+1, nil)
		wantConflict(t, "a version not current", r.StatusCode(), r.Body, client.ApplyConflictIntentNotCurrent)
		r = create(version, ptr("apply-1"))
		wantStatus(t, "create", r.StatusCode(), http.StatusCreated, r.Body)
		first = *r.JSON201
		if first.IntentVersion != version || first.State != client.ApplyPending || first.ClusterId != cl.Id || len(first.Machines) != 0 ||
			first.CancelRequested || first.RequestedBy.Kind != h.actorKind {
			t.Errorf("created: %s", r.Body)
		}
		if loc := r.HTTPResponse.Header.Get("Location"); loc != "/api/v1alpha1/clusters/"+cl.Id+"/apply-requests/"+first.Id {
			t.Errorf("Location = %q", loc)
		}
		got, err := h.c.GetApplyRequestWithResponse(ctx, cl.Id, first.Id)
		if err != nil {
			t.Fatal(err)
		}
		wantSame(t, "read after create", got.Body, r.Body)
		again := create(version, ptr("apply-1"))
		wantStatus(t, "replay", again.StatusCode(), http.StatusCreated, again.Body)
		if again.JSON201.Id != first.Id {
			t.Errorf("a replay made another request: %s", again.Body)
		}
		other := create(version+7, ptr("apply-1"))
		wantStatus(t, "another body, the same key", other.StatusCode(), http.StatusUnprocessableEntity, other.Body)
		open := create(version, nil)
		wantConflict(t, "a second request", open.StatusCode(), open.Body, client.ApplyConflictRequestOpen)
		list, err := h.c.ListApplyRequestsWithResponse(ctx, cl.Id, &client.ListApplyRequestsParams{State: &[]client.ApplyRequestState{client.ApplyPending}})
		if err != nil {
			t.Fatal(err)
		}
		if len(list.JSON200.Items) != 1 || list.JSON200.Items[0].Id != first.Id {
			t.Errorf("list: %s", list.Body)
		}
		missing, err := h.c.GetApplyRequestWithResponse(ctx, cl.Id, "ar-none")
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "an unknown request", missing.StatusCode(), http.StatusNotFound, missing.Body)
	})
	if first.Id == "" {
		t.Fatal("no request: the create case failed")
	}

	t.Run("the agent's report is shown, and a cancel waits for it", func(t *testing.T) {
		running := []server.MachineApplyProgress{
			step("10.5.0.2", true, server.MachineApplyConfirmed, ""),
			step("10.5.0.3", false, server.MachineApplyApplying, ""),
		}
		if err := h.srv.ReportApply(first.Id, server.ApplyRunning, nil, running); err != nil {
			t.Fatal(err)
		}
		got := readApply(t, h, cl.Id, first.Id)
		if got.State != client.ApplyRunning || len(got.Machines) != 2 || got.Machines[1].State != client.MachineApplyApplying ||
			got.Machines[0].MachineId == nil || *got.Machines[0].MachineId != memory.MachineID(cl.Id, "10.5.0.2") || got.Machines[1].MachineId == nil || *got.Machines[1].MachineId != memory.MachineID(cl.Id, "10.5.0.3") {
			t.Errorf("running: %+v", got)
		}
		c1, err := h.c.CancelApplyRequestWithResponse(ctx, cl.Id, first.Id)
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "cancel", c1.StatusCode(), http.StatusOK, c1.Body)
		if c1.JSON200.State != client.ApplyRunning || !c1.JSON200.CancelRequested || c1.JSON200.CanceledBy == nil {
			t.Errorf("a cancel of a running request: %s", c1.Body)
		}
		ended := []server.MachineApplyProgress{
			step("10.5.0.2", true, server.MachineApplyConfirmed, ""),
			step("10.5.0.3", false, server.MachineApplyFailed, server.MachineApplyReasonCanceled),
		}
		if err := h.srv.ReportApply(first.Id, server.ApplyCanceled, ptr(server.ApplyReasonCanceled), ended); err != nil {
			t.Fatal(err)
		}
		got = readApply(t, h, cl.Id, first.Id)
		if got.State != client.ApplyCanceled || got.Reason == nil || *got.Reason != client.ApplyReasonCanceled || got.EndedAt == nil {
			t.Errorf("canceled: %+v", got)
		}
		c2, err := h.c.CancelApplyRequestWithResponse(ctx, cl.Id, first.Id)
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "cancel again", c2.StatusCode(), http.StatusOK, c2.Body)
	})

	t.Run("a request the agent has not taken is canceled at once", func(t *testing.T) {
		r := newApplyRequest(t, h, cl.Id, version, importAddresses[:2]...)
		c, err := h.c.CancelApplyRequestWithResponse(ctx, cl.Id, r.Id)
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "cancel", c.StatusCode(), http.StatusOK, c.Body)
		if c.JSON200.State != client.ApplyCanceled {
			t.Errorf("canceled: %s", c.Body)
		}
	})

	t.Run("a request limited to chosen machines reads back as sent", func(t *testing.T) {
		if err := h.srv.CoverMachines(cl.Id, "10.5.0.2", "10.5.0.3", "10.5.0.4"); err != nil {
			t.Fatal(err)
		}
		mc := memory.MachineID(cl.Id, "10.5.0.4")
		ask := func(key string, ids ...string) *client.CreateApplyRequestResponse {
			t.Helper()
			resp, err := h.c.CreateApplyRequestWithResponse(ctx, cl.Id, &client.CreateApplyRequestParams{IdempotencyKey: &key},
				client.ApplyRequestCreate{IntentVersion: version, MachineIds: &ids})
			if err != nil {
				t.Fatal(err)
			}
			return resp
		}
		rule := func(what string, r *client.CreateApplyRequestResponse, want client.ApplyMachinesRule) {
			t.Helper()
			wantStatus(t, what, r.StatusCode(), http.StatusUnprocessableEntity, r.Body)
			var p client.ApplyCreateProblem
			if err := json.Unmarshal(r.Body, &p); err != nil || p.Rule == nil || *p.Rule != want {
				t.Errorf("%s: the rule is not %s: %s", what, want, r.Body)
			}
		}
		rule("an unknown machine", ask("chosen-0", mc, "mc-0000000000000000"), client.ApplyMachinesUnknown)
		rule("a machine twice", ask("chosen-1", mc, mc), client.ApplyMachinesTwice)
		// A literal empty list, not null: refused, never a request of
		// every machine (the contract's bound answers 400 first).
		key := "chosen-2"
		empty, err := h.c.CreateApplyRequestWithBodyWithResponse(ctx, cl.Id, &client.CreateApplyRequestParams{IdempotencyKey: &key}, "application/json",
			strings.NewReader(fmt.Sprintf(`{"intentVersion": %d, "machineIds": []}`, version)))
		if err != nil {
			t.Fatal(err)
		}
		if c := empty.StatusCode(); c != http.StatusBadRequest && c != http.StatusUnprocessableEntity {
			t.Errorf("an empty list of machines: %d %s", c, empty.Body)
		}
		if err := h.srv.SetAgentMode(cl.Id, true, false); err != nil {
			t.Fatal(err)
		}
		wantConflict(t, "an agent that cannot choose", ask("chosen-3", mc).StatusCode(), ask("chosen-3", mc).Body, client.ApplyConflictAgentCannotChoose)
		if err := h.srv.SetAgentMode(cl.Id, true, true); err != nil {
			t.Fatal(err)
		}
		r := ask("chosen-4", mc)
		wantStatus(t, "create", r.StatusCode(), http.StatusCreated, r.Body)
		if r.JSON201.MachineIds == nil || len(*r.JSON201.MachineIds) != 1 || (*r.JSON201.MachineIds)[0] != mc {
			t.Errorf("created: %s", r.Body)
		}
		got, err := h.c.GetApplyRequestWithResponse(ctx, cl.Id, r.JSON201.Id)
		if err != nil {
			t.Fatal(err)
		}
		wantSame(t, "read after create", got.Body, r.Body)
		again := ask("chosen-4", mc)
		wantStatus(t, "replay", again.StatusCode(), http.StatusCreated, again.Body)
		if again.JSON201.Id != r.JSON201.Id {
			t.Errorf("a replay made another request: %s", again.Body)
		}
		other := ask("chosen-4", mc, memory.MachineID(cl.Id, "10.5.0.2"))
		wantStatus(t, "other machines, the same key", other.StatusCode(), http.StatusUnprocessableEntity, other.Body)
		if strings.Contains(string(other.Body), `"rule"`) {
			t.Errorf("a key sent before with another body names a rule of the machines: %s", other.Body)
		}
		c, err := h.c.CancelApplyRequestWithResponse(ctx, cl.Id, r.JSON201.Id)
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "cancel", c.StatusCode(), http.StatusOK, c.Body)
	})

	t.Run("a request that is done is not canceled", func(t *testing.T) {
		r := newApplyRequest(t, h, cl.Id, version, importAddresses[:2]...)
		done := []server.MachineApplyProgress{
			step("10.5.0.2", true, server.MachineApplyConfirmed, ""),
			step("10.5.0.3", false, server.MachineApplyRefused, server.MachineApplyReasonNoChange),
		}
		if err := h.srv.ReportApply(r.Id, server.ApplyDone, nil, done); err != nil {
			t.Fatal(err)
		}
		if got := readApply(t, h, cl.Id, r.Id); got.State != client.ApplyDone || got.Reason != nil {
			t.Errorf("done: %+v", got)
		}
		c, err := h.c.CancelApplyRequestWithResponse(ctx, cl.Id, r.Id)
		if err != nil {
			t.Fatal(err)
		}
		wantConflict(t, "cancel of a done request", c.StatusCode(), c.Body, client.ApplyConflictEnded)
	})

	t.Run("a request given to the agent is canceled on its word", func(t *testing.T) {
		r := newApplyRequest(t, h, cl.Id, version)
		if err := h.srv.ReportApply(r.Id, server.ApplySent, nil, nil); err != nil {
			t.Fatal(err)
		}
		c, err := h.c.CancelApplyRequestWithResponse(ctx, cl.Id, r.Id)
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "cancel", c.StatusCode(), http.StatusOK, c.Body)
		if c.JSON200.State != client.ApplySent || !c.JSON200.CancelRequested {
			t.Errorf("a cancel of a sent request: %s", c.Body)
		}
		ended := []server.MachineApplyProgress{step("10.5.0.2", true, server.MachineApplySkipped, server.MachineApplyReasonCanceled)}
		if err := h.srv.ReportApply(r.Id, server.ApplyCanceled, ptr(server.ApplyReasonCanceled), ended); err != nil {
			t.Fatal(err)
		}
		if got := readApply(t, h, cl.Id, r.Id); got.State != client.ApplyCanceled || len(got.Machines) != 1 {
			t.Errorf("canceled on the agent's word: %+v", got)
		}
	})

	t.Run("nothing of a request ended at the hub changes", func(t *testing.T) {
		r := newApplyRequest(t, h, cl.Id, version, importAddresses[:2]...)
		if c, err := h.c.CancelApplyRequestWithResponse(ctx, cl.Id, r.Id); err != nil || c.JSON200 == nil || c.JSON200.State != client.ApplyCanceled {
			t.Fatalf("cancel: %v", err)
		}
		late := []server.MachineApplyProgress{step("10.5.0.2", true, server.MachineApplyApplying, "")}
		_ = h.srv.ReportApply(r.Id, server.ApplyRunning, nil, late)
		got := readApply(t, h, cl.Id, r.Id)
		if got.State != client.ApplyCanceled || len(got.Machines) != 0 {
			t.Errorf("a report after the hub's end changed the request: %+v", got)
		}
	})

	t.Run("a cluster with an open request is not deleted", func(t *testing.T) {
		other := attach(t, h, "applied-gone")
		allowApply(t, h, other)
		if r, err := h.c.CreateClusterIntentWithResponse(ctx, other.Id, nil, client.ClusterIntentCreate{Contract: ptr("1.14"), Patches: ptr(intentV1)}); err != nil || r.JSON201 == nil {
			t.Fatalf("intent: %v", err)
		}
		r := newApplyRequest(t, h, other.Id, 1)
		del, err := h.c.DeleteClusterWithResponse(ctx, other.Id)
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "delete with an open request", del.StatusCode(), http.StatusConflict, del.Body)
		if c, err := h.c.CancelApplyRequestWithResponse(ctx, other.Id, r.Id); err != nil || c.StatusCode() != http.StatusOK {
			t.Fatalf("cancel: %v", err)
		}
		del, err = h.c.DeleteClusterWithResponse(ctx, other.Id)
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "delete after the cancel", del.StatusCode(), http.StatusNoContent, del.Body)
	})

	t.Run("the newest requests of a cluster are kept", func(t *testing.T) {
		kept := applyKept + 1
		var first string
		for i := range kept {
			r := newApplyRequest(t, h, cl.Id, version, importAddresses[:2]...)
			if i == 0 {
				first = r.Id
			}
			if c, err := h.c.CancelApplyRequestWithResponse(ctx, cl.Id, r.Id); err != nil || c.StatusCode() != http.StatusOK {
				t.Fatalf("cancel: %v", err)
			}
		}
		got, err := h.c.GetApplyRequestWithResponse(ctx, cl.Id, first)
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "the oldest beyond the kept", got.StatusCode(), http.StatusNotFound, got.Body)
		list, err := h.c.ListApplyRequestsWithResponse(ctx, cl.Id, &client.ListApplyRequestsParams{PageSize: ptr(int32(200))})
		if err != nil {
			t.Fatal(err)
		}
		if len(list.JSON200.Items) != applyKept {
			t.Errorf("%d requests kept, want %d", len(list.JSON200.Items), applyKept)
		}
	})

	t.Run("report cancels the open request", func(t *testing.T) {
		r := newApplyRequest(t, h, cl.Id, version, importAddresses[:2]...)
		cur, _ := h.c.GetClusterWithResponse(ctx, cl.Id)
		// A client that does not send apply switches requests off.
		resp, err := h.c.ReplaceClusterWithResponse(ctx, cl.Id, &client.ReplaceClusterParams{IfMatch: quoted(cur.JSON200.Etag)},
			client.ClusterReplace{Name: cl.Name})
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "report", resp.StatusCode(), http.StatusOK, resp.Body)
		if *resp.JSON200.Apply != client.Report {
			t.Errorf("absent is not report: %s", resp.Body)
		}
		if got := readApply(t, h, cl.Id, r.Id); got.State != client.ApplyCanceled {
			t.Errorf("the open request under report: %+v", got)
		}
	})

	t.Run("an agent that says observe fails the open request", func(t *testing.T) {
		allowApply(t, h, cl)
		r := newApplyRequest(t, h, cl.Id, version, importAddresses[:2]...)
		if err := h.srv.SetAgentMode(cl.Id, false, false); err != nil {
			t.Fatal(err)
		}
		got := readApply(t, h, cl.Id, r.Id)
		if got.State != client.ApplyFailed || got.Reason == nil || *got.Reason != client.ApplyReasonAgentObserves {
			t.Errorf("an observing agent's request: %+v", got)
		}
		cur, _ := h.c.GetClusterWithResponse(ctx, cl.Id)
		if cur.JSON200.Attachment.Mode != client.Observe {
			t.Errorf("the agent's mode: %s", cur.Body)
		}
	})

	t.Run("an intent replaced since the request is not applied", func(t *testing.T) {
		allowApply(t, h, cl)
		r := newApplyRequest(t, h, cl.Id, version, importAddresses[:2]...)
		cur, _ := h.c.GetClusterIntentWithResponse(ctx, cl.Id)
		rep, err := h.c.ReplaceClusterIntentWithResponse(ctx, cl.Id, &client.ReplaceClusterIntentParams{IfMatch: quoted(cur.JSON200.Etag)}, client.ClusterIntentReplace{Patches: ptr(intentV2)})
		if err != nil || rep.JSON200 == nil {
			t.Fatalf("replace intent: %v", err)
		}
		if h.kind == stored {
			// The hub fails it when the agent asks for it.
			if err := h.srv.ReportApply(r.Id, server.ApplySent, nil, nil); err == nil {
				t.Error("a request of a replaced intent was offered")
			}
			if got := readApply(t, h, cl.Id, r.Id); got.State != client.ApplyFailed || *got.Reason != client.ApplyReasonIntentChanged {
				t.Errorf("a request of a replaced intent: %+v", got)
			}
		}
		version = rep.JSON200.Version
	})

	t.Run("no read carries configuration", func(t *testing.T) {
		list, err := h.c.ListApplyRequestsWithResponse(ctx, cl.Id, nil)
		if err != nil {
			t.Fatal(err)
		}
		for _, needle := range []string{"ip_forward", "sysctls", "machine:"} {
			if strings.Contains(string(list.Body), needle) {
				t.Errorf("the list carries %q: %s", needle, list.Body)
			}
		}
	})
}
