//go:build devserver

package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/api/memory"
	"github.com/minosfleet/minosd/internal/api/server"
)

// TestDevPathsWalkAWizard takes a new cluster through what the console's
// wizards wait for: its link fetched once, the agent joined, its goodbye.
func TestDevPathsWalkAWizard(t *testing.T) {
	srv := memory.New(time.Millisecond)
	h, err := newHandler(srv, "")
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	created, err := srv.CreateCluster(ctx, server.CreateClusterRequestObject{Body: &server.ClusterCreate{Name: "wz"}})
	if err != nil {
		t.Fatal(err)
	}
	id := created.(server.CreateCluster201JSONResponse).Body.Id
	issued, err := srv.CreateAttachLink(ctx, server.CreateAttachLinkRequestObject{ClusterId: id})
	if err != nil {
		t.Fatal(err)
	}
	url := issued.(server.CreateAttachLink201JSONResponse).Body.SecretUrl
	value := url[strings.LastIndex(url, "/")+1:]

	post := func(path string) int {
		r := httptest.NewRequest(http.MethodPost, path, nil)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w.Code
	}
	state := func() server.AttachmentState {
		resp, err := srv.GetCluster(ctx, server.GetClusterRequestObject{Id: id})
		if err != nil {
			t.Fatal(err)
		}
		return resp.(server.GetCluster200JSONResponse).Body.Attachment.State
	}

	if got := post("/dev/attach/" + value); got != http.StatusNoContent {
		t.Fatalf("first fetch: %d", got)
	}
	if got := post("/dev/attach/" + value); got != http.StatusNotFound {
		t.Errorf("second fetch: %d, want 404: a link works once", got)
	}
	if got := post("/dev/clusters/" + id + "/enrol"); got != http.StatusNoContent {
		t.Fatalf("enrol: %d", got)
	}
	if got := state(); got != server.AttachmentStateConnected {
		t.Errorf("after enrol: %s", got)
	}
	if got := post("/dev/clusters/" + id + "/goodbye"); got != http.StatusNoContent {
		t.Fatalf("goodbye: %d", got)
	}
	if got := state(); got != server.AttachmentStateDetached {
		t.Errorf("after goodbye: %s", got)
	}
	if got := post("/dev/clusters/" + id + "/silence"); got != http.StatusNoContent || state() != server.AttachmentStateDisconnected {
		t.Errorf("silence: %d, %s", got, state())
	}
	if got := post("/dev/clusters/cl-none/enrol"); got != http.StatusNotFound {
		t.Errorf("enrol of no cluster: %d", got)
	}
	r := httptest.NewRequest(http.MethodGet, "/dev/clusters/"+id+"/goodbye", nil)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusMethodNotAllowed {
		t.Errorf("GET of a dev path: %d, want 405", w.Code)
	}
}

// TestDevPathsWalkAnApply takes an apply request of the demo fleet through
// what the console waits for: the agent's mode, the request taken, run and
// ended, and the history the demo starts with.
func TestDevPathsWalkAnApply(t *testing.T) {
	srv := memory.New(time.Millisecond)
	if err := seed(srv, "demo", time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	h, err := newHandler(srv, "")
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	ids, err := clusterIDs(ctx, srv, "prod-us-gw")
	if err != nil {
		t.Fatal(err)
	}
	id := ids[0]
	post := func(path string) int {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(http.MethodPost, path, nil))
		return w.Code
	}
	list := func() []server.ApplyRequest {
		resp, err := srv.ListApplyRequests(ctx, server.ListApplyRequestsRequestObject{ClusterId: id})
		if err != nil {
			t.Fatal(err)
		}
		return resp.(server.ListApplyRequests200JSONResponse).Items
	}
	seeded := list()
	if len(seeded) != 3 || seeded[0].State != server.ApplyDone || seeded[1].State != server.ApplyCanceled || seeded[2].State != server.ApplyFailed {
		t.Fatalf("the demo's history: %+v", seeded)
	}
	if n := len(seeded[2].Machines); n != 24 || seeded[2].Machines[1].State != server.MachineApplyRolledBack || !seeded[2].Machines[0].ControlPlane {
		t.Errorf("the failed rollout's machines: %+v", seeded[2].Machines)
	}
	if got := post("/dev/clusters/" + id + "/apply/run"); got != http.StatusNotFound {
		t.Errorf("a step with no open request: %d, want 404", got)
	}
	if err := askApply(ctx, srv, id); err != nil {
		t.Fatal(err)
	}
	for _, step := range []string{"take", "run", "fail"} {
		if got := post("/dev/clusters/" + id + "/apply/" + step); got != http.StatusNoContent {
			t.Fatalf("%s: %d", step, got)
		}
	}
	if got := list()[0]; got.State != server.ApplyFailed || got.Reason == nil || *got.Reason != server.ApplyReasonMachineNotConfirmed {
		t.Errorf("after fail: %+v", got)
	}
	if got := post("/dev/clusters/" + id + "/mode/observe"); got != http.StatusNoContent {
		t.Fatalf("mode: %d", got)
	}
	if got := post("/dev/clusters/" + id + "/mode/admin"); got != http.StatusNotFound {
		t.Errorf("an unknown mode: %d, want 404", got)
	}
	resp, err := srv.GetCluster(ctx, server.GetClusterRequestObject{Id: id})
	if err != nil {
		t.Fatal(err)
	}
	if m := resp.(server.GetCluster200JSONResponse).Body.Attachment.Mode; m != server.Observe {
		t.Errorf("mode after observe: %s", m)
	}
}
