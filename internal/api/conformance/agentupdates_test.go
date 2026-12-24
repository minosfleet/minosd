package conformance_test

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/minosfleet/minosd/internal/agentimage"
	"github.com/minosfleet/minosd/internal/api/client"
)

// wantUpdateConflict holds a 409 to the rule it names.
func wantUpdateConflict(t *testing.T, what string, status int, body []byte, why client.AgentUpdateConflict) {
	t.Helper()
	wantStatus(t, what, status, http.StatusConflict, body)
	var p client.AgentUpdateProblem
	if err := json.Unmarshal(body, &p); err != nil || p.Conflict != why {
		t.Errorf("%s: the conflict is not %s: %s", what, why, body)
	}
}

func testAgentUpdates(t *testing.T, h *harness) {
	ctx := context.Background()
	imgs, err := h.c.GetAgentImagesWithResponse(ctx)
	if err != nil || imgs.JSON200 == nil || imgs.JSON200.AgentManageImage == nil {
		t.Fatalf("the hub's images: %v", err)
	}
	target := *imgs.JSON200.AgentManageImage
	repo := agentimage.Repository(target)
	older := repo + ":older@sha256:" + strings.Repeat("0", 64)
	other := "registry.example.test/someone/else:v1@sha256:" + strings.Repeat("0", 64)
	cl := attach(t, h, "updated")
	create := func(key *string) *client.CreateAgentUpdateResponse {
		t.Helper()
		var params *client.CreateAgentUpdateParams
		if key != nil {
			params = &client.CreateAgentUpdateParams{IdempotencyKey: key}
		}
		resp, err := h.c.CreateAgentUpdateWithResponse(ctx, cl.Id, params)
		if err != nil {
			t.Fatal(err)
		}
		return resp
	}
	read := func(id string) client.AgentUpdate {
		t.Helper()
		got, err := h.c.GetAgentUpdateWithResponse(ctx, cl.Id, id)
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "read agent update", got.StatusCode(), http.StatusOK, got.Body)
		return *got.JSON200
	}

	t.Run("an agent that observes is not updated from the hub", func(t *testing.T) {
		// It says no image either.
		if err := h.srv.SayAgentImage(cl.Id, older); err != nil {
			t.Fatal(err)
		}
		r := create(nil)
		wantUpdateConflict(t, "observe", r.StatusCode(), r.Body, client.AgentUpdateConflictAgentObserves)
		c, err := h.c.GetClusterWithResponse(ctx, cl.Id)
		if err != nil || c.JSON200 == nil {
			t.Fatal(err)
		}
		if c.JSON200.Attachment.AgentImage != nil {
			t.Errorf("an agent that observes is shown an image: %s", *c.JSON200.Attachment.AgentImage)
		}
	})
	if err := h.srv.SetAgentMode(cl.Id, true, true); err != nil {
		t.Fatal(err)
	}
	t.Run("no update while the setting apply is report", func(t *testing.T) {
		if err := h.srv.SayAgentImage(cl.Id, older); err != nil {
			t.Fatal(err)
		}
		r := create(nil)
		wantUpdateConflict(t, "report", r.StatusCode(), r.Body, client.AgentUpdateConflictApplyOff)
	})
	allowApply(t, h, cl)
	t.Run("the rules that refuse an update", func(t *testing.T) {
		if err := h.srv.SayAgentImage(cl.Id, ""); err != nil {
			t.Fatal(err)
		}
		r := create(nil)
		wantUpdateConflict(t, "no image said", r.StatusCode(), r.Body, client.AgentUpdateConflictImageUnknown)
		for image, why := range map[string]client.AgentUpdateConflict{
			target: client.AgentUpdateConflictSameImage,
			other:  client.AgentUpdateConflictOtherRepository,
		} {
			if err := h.srv.SayAgentImage(cl.Id, image); err != nil {
				t.Fatal(err)
			}
			r := create(nil)
			wantUpdateConflict(t, image, r.StatusCode(), r.Body, why)
		}
		missing, err := h.c.CreateAgentUpdateWithResponse(ctx, "cl-none", nil)
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "no cluster", missing.StatusCode(), http.StatusNotFound, missing.Body)
	})

	var first client.AgentUpdate
	t.Run("an update is made, read and listed; one is open at a time", func(t *testing.T) {
		if err := h.srv.SayAgentImage(cl.Id, older); err != nil {
			t.Fatal(err)
		}
		c, err := h.c.GetClusterWithResponse(ctx, cl.Id)
		if err != nil || c.JSON200 == nil || c.JSON200.Attachment.AgentImage == nil || *c.JSON200.Attachment.AgentImage != older {
			t.Fatalf("the cluster does not show the agent's image: %v %s", err, c.Body)
		}
		key := "agent-update-1"
		r := create(&key)
		wantStatus(t, "create", r.StatusCode(), http.StatusCreated, r.Body)
		first = *r.JSON201
		if first.State != client.AgentUpdateRequested || first.FromImage != older || first.ToImage != target || first.ClusterId != cl.Id || first.Reason != nil {
			t.Errorf("the update made: %+v", first)
		}
		if loc := r.HTTPResponse.Header.Get("Location"); loc != "/api/v1alpha1/clusters/"+cl.Id+"/agent-updates/"+first.Id {
			t.Errorf("Location %q", loc)
		}
		again := create(&key)
		wantStatus(t, "the same key again", again.StatusCode(), http.StatusCreated, again.Body)
		if again.JSON201.Id != first.Id {
			t.Errorf("the same key made another update: %s", again.JSON201.Id)
		}
		second := create(nil)
		wantUpdateConflict(t, "a second open update", second.StatusCode(), second.Body, client.AgentUpdateConflictUpdateOpen)
		// No apply request while it is open.
		if r, err := h.c.CreateClusterIntentWithResponse(ctx, cl.Id, nil, client.ClusterIntentCreate{Contract: ptr("1.14"), Patches: ptr(intentV1)}); err != nil || r.StatusCode() != http.StatusCreated {
			t.Fatalf("create intent: %v", err)
		}
		if err := h.srv.CoverMachines(cl.Id, importAddresses[0]); err != nil {
			t.Fatal(err)
		}
		ar, err := h.c.CreateApplyRequestWithResponse(ctx, cl.Id, nil, client.ApplyRequestCreate{IntentVersion: 1})
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "an apply request during an update", ar.StatusCode(), http.StatusConflict, ar.Body)
		var p client.ApplyProblem
		if err := json.Unmarshal(ar.Body, &p); err != nil || p.Conflict != client.ApplyConflictAgentUpdateOpen {
			t.Errorf("the apply request's conflict: %s", ar.Body)
		}
		if got := read(first.Id); got.Id != first.Id || got.State != client.AgentUpdateRequested {
			t.Errorf("read back: %+v", got)
		}
		list, err := h.c.ListAgentUpdatesWithResponse(ctx, cl.Id, &client.ListAgentUpdatesParams{State: &[]client.AgentUpdateState{client.AgentUpdateRequested}})
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "list", list.StatusCode(), http.StatusOK, list.Body)
		if len(list.JSON200.Items) != 1 || list.JSON200.Items[0].Id != first.Id {
			t.Errorf("the list: %s", list.Body)
		}
		none, err := h.c.GetAgentUpdateWithResponse(ctx, cl.Id, "au-none")
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "no update", none.StatusCode(), http.StatusNotFound, none.Body)
	})

	t.Run("done when the agent comes back with the new image", func(t *testing.T) {
		if err := h.srv.ReportAgentUpdate(first.Id, ""); err != nil {
			t.Fatal(err)
		}
		got := read(first.Id)
		if got.State != client.AgentUpdateSent || got.SentAt == nil || got.PatchedAt == nil {
			t.Errorf("after the agent changed its Deployment: %+v", got)
		}
		if err := h.srv.SayAgentImage(cl.Id, target); err != nil {
			t.Fatal(err)
		}
		got = read(first.Id)
		if got.State != client.AgentUpdateDone || got.EndedAt == nil || got.Reason != nil {
			t.Errorf("after the agent came back: %+v", got)
		}
	})

	t.Run("refused with the agent's word", func(t *testing.T) {
		if err := h.srv.SayAgentImage(cl.Id, older); err != nil {
			t.Fatal(err)
		}
		r := create(nil)
		wantStatus(t, "create", r.StatusCode(), http.StatusCreated, r.Body)
		if err := h.srv.ReportAgentUpdate(r.JSON201.Id, "noRight"); err != nil {
			t.Fatal(err)
		}
		got := read(r.JSON201.Id)
		if got.State != client.AgentUpdateRefused || got.Reason == nil || *got.Reason != client.AgentUpdateReasonNoRight {
			t.Errorf("a refused update: %+v", got)
		}
	})

	t.Run("an agent switched to observe fails the open update", func(t *testing.T) {
		r := create(nil)
		wantStatus(t, "create", r.StatusCode(), http.StatusCreated, r.Body)
		if err := h.srv.SetAgentMode(cl.Id, false, false); err != nil {
			t.Fatal(err)
		}
		if err := h.srv.SayAgentImage(cl.Id, ""); err != nil {
			t.Fatal(err)
		}
		got := read(r.JSON201.Id)
		if got.State != client.AgentUpdateFailed || got.Reason == nil || *got.Reason != client.AgentUpdateReasonAgentObserves {
			t.Errorf("an update of an agent that observes now: %+v", got)
		}
	})
}

// newAgentUpdate attaches a cluster whose agent manages and asks for its
// update (agentUpdateOf).
func newAgentUpdate(t *testing.T, h *harness, name string) client.AgentUpdate {
	t.Helper()
	cl := attach(t, h, name)
	allowApply(t, h, cl)
	return agentUpdateOf(t, h, cl.Id)
}

// agentUpdateOf has the cluster's agent, in the manage mode, say an older
// image of the hub's repository, and asks for its update.
func agentUpdateOf(t *testing.T, h *harness, clusterID string) client.AgentUpdate {
	t.Helper()
	ctx := context.Background()
	imgs, err := h.c.GetAgentImagesWithResponse(ctx)
	if err != nil || imgs.JSON200 == nil || imgs.JSON200.AgentManageImage == nil {
		t.Fatalf("the hub's images: %v", err)
	}
	if err := h.srv.SayAgentImage(clusterID, agentimage.Repository(*imgs.JSON200.AgentManageImage)+":older@sha256:"+strings.Repeat("0", 64)); err != nil {
		t.Fatal(err)
	}
	r, err := h.c.CreateAgentUpdateWithResponse(ctx, clusterID, nil)
	if err != nil {
		t.Fatal(err)
	}
	wantStatus(t, "create agent update", r.StatusCode(), http.StatusCreated, r.Body)
	return *r.JSON201
}
