package conformance_test

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/api/client"
	"github.com/minosfleet/minosd/internal/api/memory"
)

// What a caller may do is asked of the cluster in the address. An operator of
// one cluster who puts the id of another cluster's object after it is told
// that there is no such object: else a role on one cluster would be enough
// to cancel another's applies, to read the records of its join tokens and to
// have the configuration of its machines read.
func TestAnObjectIsReachedOnlyThroughItsOwnCluster(t *testing.T) {
	ctx := context.Background()
	h := newHarnessOf(t, stored)
	mine, other := attach(t, h, "own-mine"), attach(t, h, "own-other")
	obs := observation(other.Id, time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC))
	for i, a := range []string{"10.5.0.2", "10.5.0.3", "10.5.0.5"} {
		obs.Machines[i].UID, obs.Machines[i].Machine.Addresses = a, []string{a}
	}
	obs.Changes, obs.Settings = nil, nil
	obs.Health.Conditions, obs.Health.EtcdMembers = obs.Health.Conditions[:1], nil
	for _, cl := range []client.Cluster{mine, other} {
		if err := h.srv.Observe(cl.Id, obs); err != nil {
			t.Fatal(err)
		}
		allowApply(t, h, cl)
		if err := h.srv.SetAgentUpgrades(cl.Id, true); err != nil {
			t.Fatal(err)
		}
	}
	// The other cluster's objects.
	jt, err := h.c.CreateJoinTokenWithResponse(ctx, other.Id, nil, client.JoinTokenCreate{ExpiresAt: later(time.Hour)})
	if err != nil || jt.JSON201 == nil {
		t.Fatalf("join token: %v", err)
	}
	linked := createCluster(t, h, "own-linked")
	al, _ := newLink(t, h, linked.Id)
	in, err := h.c.CreateClusterIntentWithResponse(ctx, other.Id, nil, client.ClusterIntentCreate{Contract: ptr("1.14"), Patches: ptr(intentV1)})
	if err != nil || in.JSON201 == nil {
		t.Fatalf("intent: %v", err)
	}
	ar := newApplyRequest(t, h, other.Id, in.JSON201.Version)
	if r, err := h.c.CancelApplyRequestWithResponse(ctx, other.Id, ar.Id); err != nil || r.StatusCode() != http.StatusOK {
		t.Fatalf("cancel: %v %d", err, r.StatusCode())
	}
	layer := newLayer(t, h, other.Id, client.IntentLayerWrite{Target: roleTarget(t, client.Worker), Patches: layerText("theirs")})
	up, err := h.c.CreateUpgradeRequestWithResponse(ctx, other.Id, nil, client.UpgradeRequestCreate{Kind: client.UpgradeKindTalos, ToVersion: "v1.14.7"})
	if err != nil || up.JSON201 == nil {
		t.Fatalf("upgrade request: %v %s", err, up.Body)
	}
	if err := h.srv.SetAgentUpgradesChecks(other.Id); err != nil {
		t.Fatal(err)
	}
	if r, err := h.c.CancelUpgradeRequestWithResponse(ctx, other.Id, up.JSON201.Id); err != nil || r.JSON200 == nil {
		t.Fatalf("cancel the upgrade request: %v", err)
	} else {
		*up.JSON201 = *r.JSON200
	}
	uc, err := h.c.CreateUpgradeCheckWithResponse(ctx, other.Id, nil, client.UpgradeCheckRequestCreate{Kind: client.UpgradeKindTalos, ToVersion: "v1.14.7"})
	if err != nil || uc.JSON201 == nil {
		t.Fatalf("upgrade check: %v %s", err, uc.Body)
	}
	ci := newConfigImport(t, h, "own-imported")
	au := newAgentUpdate(t, h, "own-updated")

	user := h.hub.user(t, "operator-of-one")
	bind(t, h, client.SubjectKindUser, user, client.Operator, mine.Id)
	cred := h.hub.session(t, user)
	at := "/api/v1alpha1/clusters/" + mine.Id
	for _, c := range []struct{ method, path, body string }{
		{http.MethodGet, "/join-tokens/" + jt.JSON201.Id, ""},
		{http.MethodDelete, "/join-tokens/" + jt.JSON201.Id, ""},
		{http.MethodGet, "/attach-links/" + al.Id, ""},
		{http.MethodDelete, "/attach-links/" + al.Id, ""},
		{http.MethodGet, "/intent/layers/" + layer.Id, ""},
		{http.MethodGet, "/apply-requests/" + ar.Id, ""},
		{http.MethodPost, "/apply-requests/" + ar.Id + "/cancel", ""},
		{http.MethodGet, "/upgrade-requests/" + up.JSON201.Id, ""},
		{http.MethodPost, "/upgrade-requests/" + up.JSON201.Id + "/cancel", ""},
		{http.MethodGet, "/upgrade-checks/" + uc.JSON201.Id, ""},
		{http.MethodDelete, "/upgrade-checks/" + uc.JSON201.Id, ""},
		{http.MethodGet, "/agent-updates/" + au.Id, ""},
		{http.MethodGet, "/config-imports/" + ci.Id, ""},
		{http.MethodGet, "/config-imports/" + ci.Id + "/proposal", ""},
		{http.MethodDelete, "/config-imports/" + ci.Id, ""},
	} {
		got, body := status(t, h, cred, c.method, at+c.path, c.body)
		if got != http.StatusNotFound {
			t.Errorf("%s %s with the id of another cluster's object: %d, want 404: %.200s", c.method, c.path, got, body)
		}
	}
	// Each is still there, and as it was, for who may see it.
	if r, err := h.c.GetJoinTokenWithResponse(ctx, other.Id, jt.JSON201.Id); err != nil || r.JSON200 == nil {
		t.Errorf("the other cluster's join token is gone: %v", err)
	}
	if r, err := h.c.GetAttachLinkWithResponse(ctx, linked.Id, al.Id); err != nil || r.JSON200 == nil {
		t.Errorf("the other cluster's attach link is gone: %v", err)
	}
	if r, err := h.c.GetUpgradeRequestWithResponse(ctx, other.Id, up.JSON201.Id); err != nil || r.JSON200 == nil || r.JSON200.State != up.JSON201.State {
		t.Errorf("the other cluster's upgrade request changed: %v %s", err, r.Body)
	}

	if r, err := h.c.GetUpgradeCheckWithResponse(ctx, other.Id, uc.JSON201.Id); err != nil || r.JSON200 == nil || r.JSON200.State != client.UpgradeCheckPending {
		t.Errorf("the other cluster's check changed: %v %s", err, r.Body)
	}

	emptyIntent(t, h, mine.Id)
	// A machine of another cluster is no target of this one's layers and
	// no machine of its config imports.
	theirs := memory.MachineID(other.Id, "10.5.0.5")
	target, _ := json.Marshal(machineTarget(t, theirs))
	if got, body := status(t, h, cred, http.MethodPost, at+"/intent/layers", `{"target":`+string(target)+`,"patches":"machine:\n  sysctls:\n    vm.swappiness: \"1\"\n"}`); got != http.StatusUnprocessableEntity {
		t.Errorf("a layer for another cluster's machine: %d, want 422: %.200s", got, body)
	}
	if err := h.srv.SayConfigImport(mine.Id, "allowed"); err != nil {
		t.Fatal(err)
	}
	if got, body := status(t, h, cred, http.MethodPost, at+"/config-imports", `{"machineIds":["`+theirs+`"]}`); got != http.StatusUnprocessableEntity {
		t.Errorf("a config import of another cluster's machine: %d, want 422: %.200s", got, body)
	}
}

// Events about users, roles and tokens go to those who manage access. A
// viewer of the whole fleet hears of its clusters alone, not of who was
// given a right.
func TestAFleetViewerHearsNoAccessEvents(t *testing.T) {
	h := newHarnessOf(t, stored)
	cl := attach(t, h, "own-heard")
	user := h.hub.user(t, "fleet-viewer")
	bind(t, h, client.SubjectKindUser, user, client.Viewer)
	stream := openStreamAs(t, h, h.hub.session(t, user))
	createUser(t, h, "another-person")
	allowApply(t, h, cl)
	for _, e := range readEvents(t, stream, func(e sse) bool { return strings.Contains(e.data, cl.Id) }) {
		if !strings.Contains(e.data, cl.Id) {
			t.Errorf("a fleet viewer is sent %s", e.data)
		}
	}
}
