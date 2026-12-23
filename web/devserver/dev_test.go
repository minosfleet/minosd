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
	srv.PatchesStart = true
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
	srv.PatchesStart = true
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

// TestDevPathsWalkAnUpgrade takes an upgrade request of the demo fleet
// through what its page shows: the seeded one Talos rolled back, a request
// of chosen machines taken, run, paused, resumed and done, and one stopped
// with its second machine installed and not rebooted.
func TestDevPathsWalkAnUpgrade(t *testing.T) {
	srv := memory.New(time.Millisecond)
	srv.PatchesStart = true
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
	newest := func() server.UpgradeRequest {
		resp, err := srv.ListUpgradeRequests(ctx, server.ListUpgradeRequestsRequestObject{ClusterId: id})
		if err != nil {
			t.Fatal(err)
		}
		items := resp.(server.ListUpgradeRequests200JSONResponse).Items
		if len(items) == 0 {
			t.Fatal("no upgrade request")
		}
		return items[0]
	}
	seeded := newest()
	if seeded.State != server.UpgradeFailed || seeded.Reason == nil || *seeded.Reason != server.UpgradeReasonRolledBackByTalos {
		t.Fatalf("the demo's upgrade: %+v", seeded)
	}
	if n := len(seeded.Machines); n != 24 || seeded.Machines[1].State != server.MachineUpgradeRolledBackByTalos || seeded.Machines[1].MachineId == nil {
		t.Errorf("the rolled back upgrade's machines: %+v", seeded.Machines)
	}
	if got := post("/dev/clusters/" + id + "/upgrade/take"); got != http.StatusNotFound {
		t.Errorf("a step with no open request: %d, want 404", got)
	}
	// The console's wizard offers v1.14.7 on this cluster: no check of it fails.
	read, err := srv.GetUpgradeTargets(ctx, server.GetUpgradeTargetsRequestObject{ClusterId: id})
	if err != nil {
		t.Fatal(err)
	}
	offered := false
	for _, v := range read.(server.GetUpgradeTargets200JSONResponse).Versions {
		if v.Version != "v1.14.7" {
			continue
		}
		offered = true
		for name, c := range map[string]server.UpgradeCheck{"path": v.Checks.Path, "kubernetes": v.Checks.Kubernetes, "etcd": v.Checks.Etcd, "agent": v.Checks.Agent, "open": v.Checks.Open} {
			if c.Result == server.UpgradeCheckFail {
				t.Errorf("v1.14.7: %s fails (%s)", name, c.Reason)
			}
		}
	}
	if !offered {
		t.Error("v1.14.7 is not offered")
	}

	// Three chosen machines: two control planes and a worker, with a pause after the first worker.
	machines, err := rolloutOf(ctx, srv, id)
	if err != nil {
		t.Fatal(err)
	}
	chosen := []string{memory.MachineID(id, machines[0].Machine), memory.MachineID(id, machines[1].Machine), memory.MachineID(id, machines[len(machines)-1].Machine)}
	pause := true
	made, err := srv.CreateUpgradeRequest(ctx, server.CreateUpgradeRequestRequestObject{ClusterId: id, Body: &server.UpgradeRequestCreate{Kind: server.UpgradeKindTalos, ToVersion: "v1.14.7", MachineIds: &chosen, PauseAfterFirstWorker: &pause}})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := made.(server.CreateUpgradeRequest201JSONResponse); !ok {
		t.Fatalf("create: %T %+v", made, made)
	}
	for _, step := range []string{"take", "run", "pause"} {
		if got := post("/dev/clusters/" + id + "/upgrade/" + step); got != http.StatusNoContent {
			t.Fatalf("%s: %d", step, got)
		}
	}
	r := newest()
	if r.State != server.UpgradePaused {
		t.Fatalf("after pause: %s", r.State)
	}
	notChosen := 0
	for _, m := range r.Machines {
		if m.State == server.MachineUpgradeNotChosen {
			notChosen++
		}
	}
	if notChosen != 21 {
		t.Errorf("machines not chosen: %d, want 21", notChosen)
	}
	if _, err := srv.ResumeUpgradeRequest(ctx, server.ResumeUpgradeRequestRequestObject{ClusterId: id, Id: r.Id}); err != nil {
		t.Fatal(err)
	}
	if got := post("/dev/clusters/" + id + "/upgrade/done"); got != http.StatusNoContent {
		t.Fatalf("done: %d", got)
	}
	if r := newest(); r.State != server.UpgradeDone {
		t.Errorf("after done: %s", r.State)
	}

	// Every machine, stopped while the second was installed.
	if _, err := srv.CreateUpgradeRequest(ctx, server.CreateUpgradeRequestRequestObject{ClusterId: id, Body: &server.UpgradeRequestCreate{Kind: server.UpgradeKindTalos, ToVersion: "v1.14.8"}}); err != nil {
		t.Fatal(err)
	}
	if got := post("/dev/clusters/" + id + "/upgrade/take"); got != http.StatusNoContent {
		t.Fatalf("take: %d", got)
	}
	if got := post("/dev/clusters/" + id + "/upgrade/stop"); got != http.StatusNotFound {
		t.Errorf("a stop nobody asked for: %d, want 404", got)
	}
	if _, err := srv.CancelUpgradeRequest(ctx, server.CancelUpgradeRequestRequestObject{ClusterId: id, Id: newest().Id}); err != nil {
		t.Fatal(err)
	}
	if got := post("/dev/clusters/" + id + "/upgrade/stop"); got != http.StatusNoContent {
		t.Fatalf("stop: %d", got)
	}
	if r := newest(); r.State != server.UpgradeCanceled || r.Machines[1].State != server.MachineUpgradeInstalledNotRebooted {
		t.Errorf("after stop: %s %+v", r.State, r.Machines[1])
	}
	if got := post("/dev/clusters/" + id + "/upgrade/nonsense"); got != http.StatusNotFound {
		t.Errorf("an unknown step: %d, want 404", got)
	}

	// In step mode: paused after the first machine, before the second whole;
	// the demo's agent runs upgrades in steps.
	steps := true
	if made, err := srv.CreateUpgradeRequest(ctx, server.CreateUpgradeRequestRequestObject{ClusterId: id, Body: &server.UpgradeRequestCreate{Kind: server.UpgradeKindTalos, ToVersion: "v1.14.8", PauseAfterEachStep: &steps}}); err != nil {
		t.Fatal(err)
	} else if _, ok := made.(server.CreateUpgradeRequest201JSONResponse); !ok {
		t.Fatalf("create in step mode: %T %+v", made, made)
	}
	for _, step := range []string{"take", "step"} {
		if got := post("/dev/clusters/" + id + "/upgrade/" + step); got != http.StatusNoContent {
			t.Fatalf("%s: %d", step, got)
		}
	}
	if r := newest(); r.State != server.UpgradePaused || r.NextStep == nil || r.NextStep.Machine != r.Machines[1].Machine || r.NextStep.Part != server.UpgradeStepMachine {
		t.Errorf("after a step: %s %+v", r.State, r.NextStep)
	}
	if _, err := srv.CancelUpgradeRequest(ctx, server.CancelUpgradeRequestRequestObject{ClusterId: id, Id: newest().Id}); err != nil {
		t.Fatal(err)
	}

	// Another cluster's agent, switched to manage, says it runs upgrades.
	others, err := clusterIDs(ctx, srv, "prod-us-ml")
	if err != nil {
		t.Fatal(err)
	}
	if got := post("/dev/clusters/" + others[0] + "/mode/manage"); got != http.StatusNoContent {
		t.Fatalf("mode: %d", got)
	}
	if got := post("/dev/clusters/" + others[0] + "/runs-upgrades"); got != http.StatusNoContent {
		t.Fatalf("runs-upgrades: %d", got)
	}
	if got := post("/dev/clusters/nonsense/runs-upgrades"); got != http.StatusNotFound {
		t.Errorf("runs-upgrades of no cluster: %d, want 404", got)
	}
}
