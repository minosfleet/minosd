package conformance_test

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/api/client"
	"github.com/minosfleet/minosd/internal/api/memory"
	"github.com/minosfleet/minosd/internal/api/server"
)

// testUpgradeSteps holds both implementations to the same answers for step
// mode: a request made to pause after each step, the pause asked while it
// runs and the run of the rest without pauses, each only for an agent that
// said it runs them; the step a pause waits before, shown while it is
// paused; and a pause that nothing but a caller ends.
func testUpgradeSteps(t *testing.T, h *harness) {
	ctx := context.Background()
	kube := client.UpgradeKindKubernetes
	cl := attach(t, h, "upgrade-steps")
	if err := h.srv.Observe(cl.Id, kubeObservation(cl.Id, "v1.35.1")); err != nil {
		t.Fatal(err)
	}
	cur, err := h.c.GetClusterWithResponse(ctx, cl.Id)
	if err != nil || cur.JSON200 == nil {
		t.Fatal(err)
	}
	c := *cur.JSON200
	set, err := h.c.ReplaceClusterWithResponse(ctx, c.Id, &client.ReplaceClusterParams{IfMatch: quoted(c.Etag)},
		client.ClusterReplace{Name: c.Name, Description: c.Description, Labels: c.Labels, Apply: ptr(client.OnRequest)})
	if err != nil {
		t.Fatal(err)
	}
	wantStatus(t, "apply onRequest", set.StatusCode(), http.StatusOK, set.Body)
	if err := h.srv.SetAgentMode(cl.Id, true, true); err != nil {
		t.Fatal(err)
	}
	cp1, cp2, w1 := kubeAddresses[0], kubeAddresses[1], kubeAddresses[2]
	create := func(body client.UpgradeRequestCreate) *client.CreateUpgradeRequestResponse {
		t.Helper()
		r, err := h.c.CreateUpgradeRequestWithResponse(ctx, cl.Id, nil, body)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	read := func(id string) client.UpgradeRequest {
		t.Helper()
		got, err := h.c.GetUpgradeRequestWithResponse(ctx, cl.Id, id)
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "read upgrade request", got.StatusCode(), http.StatusOK, got.Body)
		return *got.JSON200
	}
	pause := func(id string) *client.PauseUpgradeRequestResponse {
		t.Helper()
		r, err := h.c.PauseUpgradeRequestWithResponse(ctx, cl.Id, id)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	rest := func(id string) *client.RunUpgradeRequestWithoutPausesResponse {
		t.Helper()
		r, err := h.c.RunUpgradeRequestWithoutPausesWithResponse(ctx, cl.Id, id)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	cancel := func(id string) {
		t.Helper()
		r, err := h.c.CancelUpgradeRequestWithResponse(ctx, cl.Id, id)
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "cancel", r.StatusCode(), http.StatusOK, r.Body)
	}
	machines := func(state server.MachineUpgradeState) []server.MachineUpgradeProgress {
		return []server.MachineUpgradeProgress{
			{Machine: cp1, ControlPlane: true, State: state},
			{Machine: cp2, ControlPlane: true, State: state},
			{Machine: w1, State: state},
		}
	}
	stepping := client.UpgradeRequestCreate{Kind: kube, ToVersion: "v1.36.7", PauseAfterEachStep: ptr(true)}

	t.Run("an agent that does not say it runs steps is given none, and takes no pause asked while it runs", func(t *testing.T) {
		if err := h.srv.SetAgentUpgradesKubernetes(cl.Id); err != nil {
			t.Fatal(err)
		}
		r := create(stepping)
		wantUpgradeConflict(t, "a request in steps", r.StatusCode(), r.Body, client.UpgradeConflictAgentCannotStep)
		r = create(client.UpgradeRequestCreate{Kind: kube, ToVersion: "v1.36.7"})
		wantStatus(t, "a request without steps", r.StatusCode(), http.StatusCreated, r.Body)
		id := r.JSON201.Id
		if r.JSON201.PauseAfterEachStep || r.JSON201.RunsWithoutPauses || r.JSON201.NextStep != nil {
			t.Errorf("a request made without steps: %s", r.Body)
		}
		p := pause(id)
		wantUpgradeConflict(t, "a pause asked of an agent that does not say it", p.StatusCode(), p.Body, client.UpgradeConflictAgentCannotStep)
		w := rest(id)
		wantUpgradeConflict(t, "a run without pauses asked of an agent that does not say it", w.StatusCode(), w.Body, client.UpgradeConflictAgentCannotStep)
		if got := read(id); got.PauseAfterEachStep || got.RunsWithoutPauses {
			t.Errorf("a refused action changed the request: %+v", got)
		}
		cancel(id)
		p = pause(id)
		wantUpgradeConflict(t, "a pause of an ended request", p.StatusCode(), p.Body, client.UpgradeConflictEnded)
		w = rest(id)
		wantUpgradeConflict(t, "a run without pauses of an ended request", w.StatusCode(), w.Body, client.UpgradeConflictEnded)
		for _, id := range []string{"up-000000000000000000000000"} {
			p := pause(id)
			wantStatus(t, "a pause of no request", p.StatusCode(), http.StatusNotFound, p.Body)
			w := rest(id)
			wantStatus(t, "a run without pauses of no request", w.StatusCode(), http.StatusNotFound, w.Body)
		}
	})

	t.Run("a request in steps pauses before a named step, stays paused, and goes on by a caller", func(t *testing.T) {
		if err := h.srv.SetAgentUpgradesSteps(cl.Id); err != nil {
			t.Fatal(err)
		}
		r := create(stepping)
		wantStatus(t, "a request in steps", r.StatusCode(), http.StatusCreated, r.Body)
		id := r.JSON201.Id
		if !r.JSON201.PauseAfterEachStep || r.JSON201.RunsWithoutPauses || r.JSON201.NextStep != nil {
			t.Errorf("a request made in steps: %s", r.Body)
		}
		if err := h.srv.ReportUpgrade(id, memory.UpgradePhaseRunning, "", machines(server.MachineUpgradePending)); err != nil {
			t.Fatal(err)
		}
		// A worker's step is its kubelet; a step names a machine of the
		// request.
		for name, bad := range map[string]server.UpgradeStep{
			"a worker's images":          {Machine: w1, Part: server.UpgradeStepControlPlaneImages},
			"a worker taken whole":       {Machine: w1, Part: server.UpgradeStepMachine},
			"a machine of no report":     {Machine: "10.5.0.99", Part: server.UpgradeStepKubelet},
			"a part that is not of them": {Machine: cp2, Part: "etcd"},
		} {
			if err := h.srv.ReportUpgradeStep(id, memory.UpgradePhasePaused, "", nil, &bad); err == nil {
				t.Errorf("a pause before %s was taken", name)
			}
		}
		done := machines(server.MachineUpgradePending)
		done[0].State = server.MachineUpgradeDone
		if err := h.srv.ReportUpgradeStep(id, memory.UpgradePhasePaused, "", done, &server.UpgradeStep{Machine: cp2, Part: server.UpgradeStepControlPlaneImages}); err != nil {
			t.Fatal(err)
		}
		got := read(id)
		if got.State != client.UpgradePaused || got.NextStep == nil || got.NextStep.Machine != cp2 || got.NextStep.Part != client.UpgradeStepControlPlaneImages ||
			got.NextStep.MachineId == nil || *got.NextStep.MachineId != memory.MachineID(cl.Id, cp2) {
			t.Fatalf("paused before the images of %s: %+v", cp2, got)
		}
		re, err := h.c.ResumeUpgradeRequestWithResponse(ctx, cl.Id, id, client.ResumeUpgradeRequestJSONRequestBody{})
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "resume", re.StatusCode(), http.StatusOK, re.Body)
		if re.JSON200.State != client.UpgradeRunning || re.JSON200.NextStep != nil || !re.JSON200.PauseAfterEachStep {
			t.Errorf("resumed: %s", re.Body)
		}
		if err := h.srv.ReportUpgrade(id, memory.UpgradePhaseRunning, "", done); err != nil {
			t.Fatal(err)
		}
		if err := h.srv.ReportUpgradeStep(id, memory.UpgradePhasePaused, "", done, &server.UpgradeStep{Machine: w1, Part: server.UpgradeStepKubelet}); err != nil {
			t.Fatal(err)
		}
		if got := read(id); got.State != client.UpgradePaused || got.NextStep == nil || got.NextStep.Machine != w1 || got.NextStep.Part != client.UpgradeStepKubelet {
			t.Fatalf("paused before the kubelet of %s: %+v", w1, got)
		}

		// The rest without pauses: a paused request goes on as by a resume.
		w := rest(id)
		wantStatus(t, "run without pauses", w.StatusCode(), http.StatusOK, w.Body)
		if got := *w.JSON200; got.State != client.UpgradeRunning || !got.RunsWithoutPauses || got.PauseAfterEachStep || got.NextStep != nil {
			t.Errorf("run without pauses: %s", w.Body)
		}
		w = rest(id)
		wantStatus(t, "run without pauses again", w.StatusCode(), http.StatusOK, w.Body)
		if got := *w.JSON200; got.State != client.UpgradeRunning || !got.RunsWithoutPauses || got.PauseAfterEachStep {
			t.Errorf("run without pauses again: %s", w.Body)
		}
		if err := h.srv.ReportUpgrade(id, memory.UpgradePhaseRunning, "", done); err != nil {
			t.Fatal(err)
		}
		// Paused again while it runs: in steps from the next step.
		p := pause(id)
		wantStatus(t, "pause after this step", p.StatusCode(), http.StatusOK, p.Body)
		if got := *p.JSON200; got.State != client.UpgradeRunning || got.RunsWithoutPauses || !got.PauseAfterEachStep {
			t.Errorf("pause after this step: %s", p.Body)
		}
		p = pause(id)
		wantStatus(t, "pause after this step again", p.StatusCode(), http.StatusOK, p.Body)
		// Pods are deleted only while the agent says that the request waits
		// for them.
		del := func() *client.DeleteHeldPodsResponse {
			t.Helper()
			d, err := h.c.DeleteHeldPodsWithResponse(ctx, cl.Id, id, client.HeldPodPicks{Pods: []client.PodPick{{Namespace: "default", Pod: "web-0", PodUid: "00000000-0000-4000-8000-000000000001"}}})
			if err != nil {
				t.Fatal(err)
			}
			return d
		}
		d := del()
		wantUpgradeConflict(t, "a deletion of a pod the request does not wait for", d.StatusCode(), d.Body, client.UpgradeConflictPodNotHeld)
		cancel(id)
		d = del()
		wantUpgradeConflict(t, "a deletion of a pod of a canceled request", d.StatusCode(), d.Body, client.UpgradeConflictCancelRequested)
		p = pause(id)
		wantUpgradeConflict(t, "a pause of a request a caller canceled", p.StatusCode(), p.Body, client.UpgradeConflictCancelRequested)
		w = rest(id)
		wantUpgradeConflict(t, "a run without pauses of a request a caller canceled", w.StatusCode(), w.Body, client.UpgradeConflictCancelRequested)
		if err := h.srv.ReportUpgrade(id, memory.UpgradePhaseEnded, server.UpgradeReasonCanceled, done); err != nil {
			t.Fatal(err)
		}
		if got := read(id); got.State != client.UpgradeCanceled || got.NextStep != nil {
			t.Errorf("after the end: %+v", got)
		}
	})

	t.Run("a pause the agent reports after a caller ran the rest without pauses is resumed at once", func(t *testing.T) {
		r := create(stepping)
		wantStatus(t, "a request in steps", r.StatusCode(), http.StatusCreated, r.Body)
		id := r.JSON201.Id
		if err := h.srv.ReportUpgrade(id, memory.UpgradePhaseRunning, "", machines(server.MachineUpgradePending)); err != nil {
			t.Fatal(err)
		}
		w := rest(id)
		wantStatus(t, "run without pauses", w.StatusCode(), http.StatusOK, w.Body)
		if err := h.srv.ReportUpgradeStep(id, memory.UpgradePhasePaused, "", machines(server.MachineUpgradePending), &server.UpgradeStep{Machine: cp1, Part: server.UpgradeStepMachine}); err != nil {
			t.Fatal(err)
		}
		if got := read(id); got.State != client.UpgradeRunning || got.NextStep != nil {
			t.Errorf("a pause after the run without pauses: %+v", got)
		}
		cancel(id)
		if err := h.srv.ReportUpgrade(id, memory.UpgradePhaseEnded, server.UpgradeReasonCanceled, nil); err != nil {
			t.Fatal(err)
		}
	})

	// Last: the clock of the link moves on, and stays moved.
	t.Run("nothing ends a pause but a caller", func(t *testing.T) {
		r := create(stepping)
		wantStatus(t, "a request in steps", r.StatusCode(), http.StatusCreated, r.Body)
		id := r.JSON201.Id
		if err := h.srv.ReportUpgrade(id, memory.UpgradePhaseRunning, "", machines(server.MachineUpgradePending)); err != nil {
			t.Fatal(err)
		}
		next := &server.UpgradeStep{Machine: cp1, Part: server.UpgradeStepMachine}
		if err := h.srv.ReportUpgradeStep(id, memory.UpgradePhasePaused, "", machines(server.MachineUpgradePending), next); err != nil {
			t.Fatal(err)
		}
		// Two days without a word of the agent, and the agent then says it
		// is paused still.
		h.srv.Advance(49 * time.Hour)
		if err := h.srv.ReportUpgradeStep(id, memory.UpgradePhasePaused, "", machines(server.MachineUpgradePending), next); err != nil {
			t.Fatalf("a long pause was not kept: %v", err)
		}
		if got := read(id); got.State != client.UpgradePaused || got.EndedAt != nil || got.NextStep == nil || got.NextStep.Machine != cp1 {
			t.Fatalf("after a long pause: %+v", got)
		}
		re, err := h.c.ResumeUpgradeRequestWithResponse(ctx, cl.Id, id, client.ResumeUpgradeRequestJSONRequestBody{})
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "resume after a long pause", re.StatusCode(), http.StatusOK, re.Body)
		if err := h.srv.ReportUpgrade(id, memory.UpgradePhaseRunning, "", machines(server.MachineUpgradePending)); err != nil {
			t.Fatal(err)
		}
		cancel(id)
	})
}

// The pause, the resume and the run without pauses each leave an audit
// entry, on both servers.
func TestTheStepActionsAreAudited(t *testing.T) {
	for _, kind := range []string{inMemory, stored} {
		t.Run(kind, func(t *testing.T) {
			h := newHarnessOf(t, kind)
			testUpgradeSteps(t, h)
			n := map[string]int{}
			for _, e := range auditLog(t, h) {
				n[e.Action]++
			}
			for _, a := range []string{"resumeUpgradeRequest", "pauseUpgradeRequest", "runUpgradeRequestWithoutPauses"} {
				if n[a] == 0 {
					t.Errorf("no audit entry of %s", a)
				}
			}
		})
	}
}
