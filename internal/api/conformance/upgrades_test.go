package conformance_test

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/agentimage"
	"github.com/minosfleet/minosd/internal/api/client"
	"github.com/minosfleet/minosd/internal/api/memory"
	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/hub/apiserver"
)

// wantUpgradeConflict holds a 409 to the rule it names.
func wantUpgradeConflict(t *testing.T, what string, status int, body []byte, why client.UpgradeConflict) {
	t.Helper()
	wantStatus(t, what, status, http.StatusConflict, body)
	var p client.UpgradeProblem
	if err := json.Unmarshal(body, &p); err != nil || p.Conflict != why {
		t.Errorf("%s: the conflict is not %s: %s", what, why, body)
	}
}

// wantUpgradeRule holds a 422 to the rule it names; "" for a 422 without one.
func wantUpgradeRule(t *testing.T, what string, status int, body []byte, rule client.UpgradeCreateRule) {
	t.Helper()
	wantStatus(t, what, status, http.StatusUnprocessableEntity, body)
	var p client.UpgradeCreateProblem
	if err := json.Unmarshal(body, &p); err != nil {
		t.Fatalf("%s: %v: %s", what, err, body)
	}
	switch {
	case rule == "" && p.Rule != nil:
		t.Errorf("%s: a rule where none was broken: %s", what, body)
	case rule != "" && (p.Rule == nil || *p.Rule != rule):
		t.Errorf("%s: the rule is not %s: %s", what, rule, body)
	}
}

func testUpgrades(t *testing.T, h *harness) {
	ctx := context.Background()
	cl := attach(t, h, "upgraded")
	obs := observation(cl.Id, time.Date(2026, 11, 21, 0, 0, 0, 0, time.UTC))
	// Every machine is read at the address that stands first in its
	// addresses, as a real view names machines: a request of every machine
	// is given as a request of those addresses.
	renamed := map[string]string{"uuid-cp-1": "10.5.0.2", "uuid-cp-2": "10.5.0.3", "uuid-w-1": "10.5.0.5"}
	for i, m := range obs.Machines {
		a := renamed[m.UID]
		obs.Machines[i].UID, obs.Machines[i].Machine.Addresses = a, []string{a}
	}
	// What named the machines by their former ids is not needed here.
	obs.Changes, obs.Settings = nil, nil
	obs.Health.Conditions, obs.Health.EtcdMembers = obs.Health.Conditions[:1], nil
	// A machine read at the address that stands first in its addresses:
	// one a request can be limited to.
	named := obs.Machines[2]
	named.UID, named.Machine.Hostname, named.Machine.Addresses = "10.5.0.4", "w-named", []string{"10.5.0.4", "10.6.0.4"}
	obs.Machines = append(obs.Machines, named)
	if err := h.srv.Observe(cl.Id, obs); err != nil {
		t.Fatal(err)
	}
	mc := memory.MachineID(cl.Id, "10.5.0.4")
	create := func(key *string, body client.UpgradeRequestCreate) *client.CreateUpgradeRequestResponse {
		t.Helper()
		var params *client.CreateUpgradeRequestParams
		if key != nil {
			params = &client.CreateUpgradeRequestParams{IdempotencyKey: key}
		}
		resp, err := h.c.CreateUpgradeRequestWithResponse(ctx, cl.Id, params, body)
		if err != nil {
			t.Fatal(err)
		}
		return resp
	}
	plain := client.UpgradeRequestCreate{Kind: client.UpgradeKindTalos, ToVersion: "v1.14.7"}
	pausing := client.UpgradeRequestCreate{Kind: client.UpgradeKindTalos, ToVersion: "v1.14.7", PauseAfterFirstWorker: ptr(true)}
	read := func(id string) client.UpgradeRequest {
		t.Helper()
		got, err := h.c.GetUpgradeRequestWithResponse(ctx, cl.Id, id)
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "read upgrade request", got.StatusCode(), http.StatusOK, got.Body)
		return *got.JSON200
	}
	cancel := func(id string) *client.CancelUpgradeRequestResponse {
		t.Helper()
		r, err := h.c.CancelUpgradeRequestWithResponse(ctx, cl.Id, id)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	resume := func(id string) *client.ResumeUpgradeRequestResponse {
		t.Helper()
		r, err := h.c.ResumeUpgradeRequestWithResponse(ctx, cl.Id, id, client.ResumeUpgradeRequestJSONRequestBody{})
		if err != nil {
			t.Fatal(err)
		}
		return r
	}

	t.Run("no request while the setting apply is report, or the agent observes", func(t *testing.T) {
		r := create(nil, plain)
		wantUpgradeConflict(t, "report", r.StatusCode(), r.Body, client.UpgradeConflictApplyOff)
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
		r = create(nil, plain)
		wantUpgradeConflict(t, "observe", r.StatusCode(), r.Body, client.UpgradeConflictAgentObserves)
		missing, err := h.c.CreateUpgradeRequestWithResponse(ctx, "cl-none", nil, plain)
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "no cluster", missing.StatusCode(), http.StatusNotFound, missing.Body)
	})
	if err := h.srv.SetAgentMode(cl.Id, true, true); err != nil {
		t.Fatal(err)
	}
	t.Run("no request while the agent has not said that it runs them", func(t *testing.T) {
		r := create(nil, plain)
		wantUpgradeConflict(t, "an agent that runs no upgrade", r.StatusCode(), r.Body, client.UpgradeConflictAgentCannotUpgrade)
		list, err := h.c.ListUpgradeRequestsWithResponse(ctx, cl.Id, nil)
		if err != nil {
			t.Fatal(err)
		}
		if len(list.JSON200.Items) != 0 {
			t.Errorf("a refused request was kept: %s", list.Body)
		}
	})
	t.Run("no named schematic while the agent has not said that it takes one", func(t *testing.T) {
		if err := h.srv.SetAgentUpgradesNoSchematic(cl.Id); err != nil {
			t.Fatal(err)
		}
		r := create(nil, client.UpgradeRequestCreate{Kind: client.UpgradeKindTalos, ToVersion: "v1.14.7", Schematic: ptr("ce4c980550dd2ab1b17bbf2b08801c7eb59418eafe8f279833297925d67c7515"), SchematicOverride: ptr(true)})
		wantUpgradeConflict(t, "an agent that takes no schematic", r.StatusCode(), r.Body, client.UpgradeConflictAgentCannotNameSchematic)
		list, err := h.c.ListUpgradeRequestsWithResponse(ctx, cl.Id, nil)
		if err != nil {
			t.Fatal(err)
		}
		if len(list.JSON200.Items) != 0 {
			t.Errorf("a refused request was kept: %s", list.Body)
		}
	})
	if err := h.srv.SetAgentUpgrades(cl.Id, true); err != nil {
		t.Fatal(err)
	}

	t.Run("a schematic out of its form, and an acknowledgement without one, are refused", func(t *testing.T) {
		r := create(nil, client.UpgradeRequestCreate{Kind: client.UpgradeKindTalos, ToVersion: "v1.14.7", SchematicOverride: ptr(true)})
		wantUpgradeRule(t, "an acknowledgement without a schematic", r.StatusCode(), r.Body, client.UpgradeRuleOverrideWithoutSchematic)
		for _, s := range []string{strings.ToUpper("ce4c980550dd2ab1b17bbf2b08801c7eb59418eafe8f279833297925d67c7515"), "ce4c980550dd2ab1b17bbf2b08801c7eb59418eafe8f279833297925d67c7515"[:63], ""} {
			r := create(nil, client.UpgradeRequestCreate{Kind: client.UpgradeKindTalos, ToVersion: "v1.14.7", Schematic: ptr(s)})
			if code := r.StatusCode(); code != http.StatusBadRequest && code != http.StatusUnprocessableEntity {
				t.Errorf("the schematic %q: %d %s", s, code, r.Body)
			}
		}
		list, err := h.c.ListUpgradeRequestsWithResponse(ctx, cl.Id, nil)
		if err != nil {
			t.Fatal(err)
		}
		if len(list.JSON200.Items) != 0 {
			t.Errorf("a refused request was kept: %s", list.Body)
		}
	})

	t.Run("a version that is not one, and machines that are not the cluster's, are refused", func(t *testing.T) {
		for version, rule := range map[string]client.UpgradeCreateRule{
			"1.14.7":         client.UpgradeRuleNotAVersion,
			"v1.14":          client.UpgradeRuleNotAVersion,
			"v01.14.7":       client.UpgradeRuleNotAVersion,
			"v1.14.7 ":       client.UpgradeRuleNotAVersion,
			"v1.14.7+build":  client.UpgradeRuleNotAVersion,
			"v1.15.0-beta.1": client.UpgradeRulePreRelease,
		} {
			r := create(nil, client.UpgradeRequestCreate{Kind: client.UpgradeKindTalos, ToVersion: version})
			wantUpgradeRule(t, version, r.StatusCode(), r.Body, rule)
		}
		r := create(nil, client.UpgradeRequestCreate{Kind: client.UpgradeKindTalos, ToVersion: "v1.14.7", MachineIds: &[]string{mc, "mc-0000000000000000"}})
		wantUpgradeRule(t, "an unknown machine", r.StatusCode(), r.Body, client.UpgradeRuleUnknownMachine)
		r = create(nil, client.UpgradeRequestCreate{Kind: client.UpgradeKindTalos, ToVersion: "v1.14.7", MachineIds: &[]string{mc, mc}})
		wantUpgradeRule(t, "a machine twice", r.StatusCode(), r.Body, client.UpgradeRuleMachineTwice)
		list, err := h.c.ListUpgradeRequestsWithResponse(ctx, cl.Id, nil)
		if err != nil {
			t.Fatal(err)
		}
		if len(list.JSON200.Items) != 0 {
			t.Errorf("a refused request was kept: %s", list.Body)
		}
	})

	var first client.UpgradeRequest
	t.Run("created then read gives back what was sent", func(t *testing.T) {
		sent := client.UpgradeRequestCreate{
			Kind: client.UpgradeKindTalos, ToVersion: "v1.15.0-beta.1", AllowPreRelease: ptr(true), MachineIds: &[]string{mc},
			WorkersAtOnce: ptr("5"), Drain: ptr(false), DrainTimeoutSeconds: ptr(int32(900)),
			PauseAfterFirstWorker: ptr(true), AllowTwoControlPlanes: ptr(true),
			Schematic: ptr("ce4c980550dd2ab1b17bbf2b08801c7eb59418eafe8f279833297925d67c7515"), SchematicOverride: ptr(true),
		}
		key := "upgrade-1"
		r := create(&key, sent)
		wantStatus(t, "create", r.StatusCode(), http.StatusCreated, r.Body)
		first = *r.JSON201
		wantSubset(t, "create", sent, r.Body)
		if first.Id == "" || first.ClusterId != cl.Id || first.State != client.UpgradePending || first.Reason != nil || first.CancelRequested ||
			first.CanceledBy != nil || first.StartedAt != nil || first.EndedAt != nil || len(first.Machines) != 0 {
			t.Errorf("server-set fields: %s", r.Body)
		}
		if loc := r.HTTPResponse.Header.Get("Location"); loc != "/api/v1alpha1/clusters/"+cl.Id+"/upgrade-requests/"+first.Id {
			t.Errorf("Location %q", loc)
		}
		got, err := h.c.GetUpgradeRequestWithResponse(ctx, cl.Id, first.Id)
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "read", got.StatusCode(), http.StatusOK, got.Body)
		wantSame(t, "read after create", got.Body, r.Body)

		again := create(&key, sent)
		wantStatus(t, "the same key again", again.StatusCode(), http.StatusCreated, again.Body)
		if again.JSON201.Id != first.Id {
			t.Errorf("the same key made another request: %s", again.JSON201.Id)
		}
		other := create(&key, plain)
		wantUpgradeRule(t, "the same key with another body", other.StatusCode(), other.Body, "")
		list, err := h.c.ListUpgradeRequestsWithResponse(ctx, cl.Id, nil)
		if err != nil {
			t.Fatal(err)
		}
		if len(list.JSON200.Items) != 1 {
			t.Errorf("the same key made more than one request: %s", list.Body)
		}
	})

	t.Run("a request that names a schematic is given only to an agent that takes one", func(t *testing.T) {
		if err := h.srv.SetAgentUpgradesNoSchematic(cl.Id); err != nil {
			t.Fatal(err)
		}
		if err := h.srv.ReportUpgrade(first.Id, memory.UpgradePhaseRunning, "", nil); err == nil {
			t.Error("given to an agent that does not take a schematic")
		}
		if got := read(first.Id); got.State != client.UpgradePending {
			t.Errorf("withheld, it stays pending: %+v", got)
		}
		if err := h.srv.SetAgentUpgrades(cl.Id, true); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("one request of the cluster runs at a time, with applies and agent updates", func(t *testing.T) {
		second := create(nil, plain)
		wantUpgradeConflict(t, "a second request", second.StatusCode(), second.Body, client.UpgradeConflictRequestOpen)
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
		wantConflict(t, "an apply request during an upgrade", ar.StatusCode(), ar.Body, client.ApplyConflictUpgradeOpen)
		// No agent update.
		imgs, err := h.c.GetAgentImagesWithResponse(ctx)
		if err != nil || imgs.JSON200 == nil || imgs.JSON200.AgentManageImage == nil {
			t.Fatalf("the hub's images: %v", err)
		}
		if err := h.srv.SayAgentImage(cl.Id, agentimage.Repository(*imgs.JSON200.AgentManageImage)+":older@sha256:"+strings.Repeat("0", 64)); err != nil {
			t.Fatal(err)
		}
		au, err := h.c.CreateAgentUpdateWithResponse(ctx, cl.Id, nil)
		if err != nil {
			t.Fatal(err)
		}
		wantUpdateConflict(t, "an agent update during an upgrade", au.StatusCode(), au.Body, client.AgentUpdateConflictUpgradeOpen)
		// The cluster is not deleted from under it.
		del, err := h.c.DeleteClusterWithResponse(ctx, cl.Id)
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "delete during an upgrade", del.StatusCode(), http.StatusConflict, del.Body)

		// Canceled, it ends at once: nobody took it.
		c := cancel(first.Id)
		wantStatus(t, "cancel", c.StatusCode(), http.StatusOK, c.Body)
		if got := *c.JSON200; got.State != client.UpgradeCanceled || got.Reason == nil || *got.Reason != client.UpgradeReasonCanceled ||
			!got.CancelRequested || got.CanceledBy == nil || got.EndedAt == nil {
			t.Errorf("a pending request canceled: %s", c.Body)
		}
		if got := read(first.Id); got.State != client.UpgradeCanceled {
			t.Errorf("read after cancel: %+v", got)
		}
		again := cancel(first.Id)
		wantStatus(t, "cancel again", again.StatusCode(), http.StatusOK, again.Body)
		if again.JSON200.State != client.UpgradeCanceled {
			t.Errorf("canceled again: %s", again.Body)
		}
		re := resume(first.Id)
		wantUpgradeConflict(t, "resume of a canceled request", re.StatusCode(), re.Body, client.UpgradeConflictNotPaused)

		// An apply request is open: no upgrade request.
		ar, err = h.c.CreateApplyRequestWithResponse(ctx, cl.Id, nil, client.ApplyRequestCreate{IntentVersion: 1})
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "an apply request", ar.StatusCode(), http.StatusCreated, ar.Body)
		r := create(nil, plain)
		wantUpgradeConflict(t, "during an apply", r.StatusCode(), r.Body, client.UpgradeConflictApplyOpen)
		if c, err := h.c.CancelApplyRequestWithResponse(ctx, cl.Id, ar.JSON201.Id); err != nil || c.StatusCode() != http.StatusOK {
			t.Fatalf("cancel the apply request: %v", err)
		}
		// An agent update is open: no upgrade request.
		au, err = h.c.CreateAgentUpdateWithResponse(ctx, cl.Id, nil)
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "an agent update", au.StatusCode(), http.StatusCreated, au.Body)
		r = create(nil, plain)
		wantUpgradeConflict(t, "during an agent update", r.StatusCode(), r.Body, client.UpgradeConflictAgentUpdateOpen)
		if err := h.srv.ReportAgentUpdate(au.JSON201.Id, "noRight"); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("left out, the options take their defaults", func(t *testing.T) {
		r := create(nil, plain)
		wantStatus(t, "create", r.StatusCode(), http.StatusCreated, r.Body)
		got := *r.JSON201
		if got.Kind != client.UpgradeKindTalos || got.ToVersion != "v1.14.7" || got.AllowPreRelease || !got.Drain || got.DrainTimeoutSeconds != 600 ||
			got.PauseAfterFirstWorker || got.AllowTwoControlPlanes || got.MachineIds != nil || got.WorkersAtOnce != nil {
			t.Errorf("the defaults: %s", r.Body)
		}
		// A pending one ends canceled when the setting goes to report.
		cur, err := h.c.GetClusterWithResponse(ctx, cl.Id)
		if err != nil || cur.JSON200 == nil {
			t.Fatal(err)
		}
		c := *cur.JSON200
		for _, apply := range []client.ApplySetting{client.Report, client.OnRequest} {
			set, err := h.c.ReplaceClusterWithResponse(ctx, c.Id, &client.ReplaceClusterParams{IfMatch: quoted(c.Etag)},
				client.ClusterReplace{Name: c.Name, Description: c.Description, Labels: c.Labels, Apply: ptr(apply)})
			if err != nil {
				t.Fatal(err)
			}
			wantStatus(t, "apply "+string(apply), set.StatusCode(), http.StatusOK, set.Body)
			c = *set.JSON200
		}
		if after := read(got.Id); after.State != client.UpgradeCanceled || after.Reason == nil || *after.Reason != client.UpgradeReasonCanceled {
			t.Errorf("after the setting went to report: %+v", after)
		}
	})

	t.Run("only a paused request is resumed; one the agent has is canceled by its word", func(t *testing.T) {
		r := create(nil, pausing)
		wantStatus(t, "create", r.StatusCode(), http.StatusCreated, r.Body)
		id := r.JSON201.Id
		re := resume(id)
		wantUpgradeConflict(t, "resume of a pending request", re.StatusCode(), re.Body, client.UpgradeConflictNotPaused)
		if got := read(id); got.State != client.UpgradePending {
			t.Errorf("a refused resume changed the request: %+v", got)
		}
		if err := h.srv.ReportUpgrade(id, memory.UpgradePhasePaused, "", nil); err != nil {
			t.Fatal(err)
		}
		re = resume(id)
		wantStatus(t, "resume", re.StatusCode(), http.StatusOK, re.Body)
		if re.JSON200.State != client.UpgradeRunning {
			t.Errorf("resumed: %s", re.Body)
		}
		re = resume(id)
		wantUpgradeConflict(t, "resume of a running request", re.StatusCode(), re.Body, client.UpgradeConflictNotPaused)
		// Given to the agent: marked, and it goes on until the agent stops.
		c := cancel(id)
		wantStatus(t, "cancel of a running request", c.StatusCode(), http.StatusOK, c.Body)
		if got := *c.JSON200; got.State != client.UpgradeRunning || !got.CancelRequested || got.CanceledBy == nil || got.EndedAt != nil {
			t.Errorf("a running request canceled: %s", c.Body)
		}
		// Paused again by the agent after it went on, a request a caller
		// canceled is not resumed.
		if err := h.srv.ReportUpgrade(id, memory.UpgradePhaseRunning, "", nil); err != nil {
			t.Fatal(err)
		}
		if err := h.srv.ReportUpgrade(id, memory.UpgradePhasePaused, "", nil); err != nil {
			t.Fatal(err)
		}
		re = resume(id)
		wantUpgradeConflict(t, "resume of a canceled paused request", re.StatusCode(), re.Body, client.UpgradeConflictNotPaused)
		// An agent that observes ends it.
		if err := h.srv.SetAgentMode(cl.Id, false, false); err != nil {
			t.Fatal(err)
		}
		got := read(id)
		if got.State != client.UpgradeFailed || got.Reason == nil || *got.Reason != client.UpgradeReasonAgentObserves || got.EndedAt == nil {
			t.Errorf("a request of an agent that observes now: %+v", got)
		}
		c = cancel(id)
		wantUpgradeConflict(t, "cancel of a failed request", c.StatusCode(), c.Body, client.UpgradeConflictEnded)
		if err := h.srv.SetAgentMode(cl.Id, true, true); err != nil {
			t.Fatal(err)
		}
		// The hub ended a run the agent had begun: it holds the cluster
		// until the agent reports its own end.
		if err := h.srv.ReportUpgrade(id, memory.UpgradePhaseEnded, server.UpgradeReasonCanceled, nil); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("listed by state; an unknown one is not found", func(t *testing.T) {
		for state, want := range map[client.UpgradeRequestState]int{client.UpgradeCanceled: 2, client.UpgradeFailed: 1, client.UpgradePending: 0} {
			list, err := h.c.ListUpgradeRequestsWithResponse(ctx, cl.Id, &client.ListUpgradeRequestsParams{State: &[]client.UpgradeRequestState{state}})
			if err != nil {
				t.Fatal(err)
			}
			wantStatus(t, "list", list.StatusCode(), http.StatusOK, list.Body)
			if len(list.JSON200.Items) != want {
				t.Errorf("%s: %d requests, want %d: %s", state, len(list.JSON200.Items), want, list.Body)
			}
		}
		none, err := h.c.GetUpgradeRequestWithResponse(ctx, cl.Id, "up-none")
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "no request", none.StatusCode(), http.StatusNotFound, none.Body)
		for name, call := range map[string]func() (int, []byte){
			"cancel": func() (int, []byte) { r := cancel("up-none"); return r.StatusCode(), r.Body },
			"resume": func() (int, []byte) { r := resume("up-none"); return r.StatusCode(), r.Body },
		} {
			code, body := call()
			wantStatus(t, name+" of no request", code, http.StatusNotFound, body)
		}
		other := attach(t, h, "upgraded-other")
		got, err := h.c.GetUpgradeRequestWithResponse(ctx, other.Id, first.Id)
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "a request read under another cluster", got.StatusCode(), http.StatusNotFound, got.Body)
	})

	t.Run("a request is not canceled or resumed under another cluster's path", func(t *testing.T) {
		other := attach(t, h, "upgraded-elsewhere")
		r := create(nil, pausing)
		wantStatus(t, "create", r.StatusCode(), http.StatusCreated, r.Body)
		id := r.JSON201.Id
		if err := h.srv.ReportUpgrade(id, memory.UpgradePhasePaused, "", nil); err != nil {
			t.Fatal(err)
		}
		c, err := h.c.CancelUpgradeRequestWithResponse(ctx, other.Id, id)
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "cancel under another cluster", c.StatusCode(), http.StatusNotFound, c.Body)
		re, err := h.c.ResumeUpgradeRequestWithResponse(ctx, other.Id, id, client.ResumeUpgradeRequestJSONRequestBody{})
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "resume under another cluster", re.StatusCode(), http.StatusNotFound, re.Body)
		if got := readUpgrade(t, h, cl.Id, id); got.State != client.UpgradePaused || got.CancelRequested || got.CanceledBy != nil {
			t.Errorf("a call under another cluster changed the request: %+v", got)
		}
		if c := cancel(id); c.StatusCode() != http.StatusOK {
			t.Fatalf("cancel: %s", c.Body)
		}
		// The agent stops, and says so.
		if err := h.srv.ReportUpgrade(id, memory.UpgradePhaseEnded, server.UpgradeReasonCanceled, nil); err != nil {
			t.Fatal(err)
		}
		if got := read(id); got.State != client.UpgradeCanceled || got.Reason == nil || *got.Reason != client.UpgradeReasonCanceled || got.EndedAt == nil {
			t.Errorf("a canceled run the agent ended: %+v", got)
		}
	})

	// The one machine of the cluster's view that is read at an address,
	// as the agent names machines in its reports.
	const addr = "10.5.0.4"
	digest := "sha256:" + strings.Repeat("ab", 32)
	step := func(state server.MachineUpgradeState) server.MachineUpgradeProgress {
		return server.MachineUpgradeProgress{Machine: addr, State: state, FromVersion: ptr("v1.13.12"), StartedAt: ptr(time.Now().UTC().Truncate(time.Second))}
	}

	t.Run("the agent's reports move the request: running, paused, resumed, done", func(t *testing.T) {
		// Limited to the one machine the agent names by its address: an end
		// without a reason names every machine of the request.
		limited := pausing
		limited.MachineIds = &[]string{mc}
		r := create(nil, limited)
		wantStatus(t, "create", r.StatusCode(), http.StatusCreated, r.Body)
		id := r.JSON201.Id
		if err := h.srv.ReportUpgrade(id, memory.UpgradePhaseRunning, "", []server.MachineUpgradeProgress{step(server.MachineUpgradeInstalling)}); err != nil {
			t.Fatal(err)
		}
		got := read(id)
		if got.State != client.UpgradeRunning || got.StartedAt == nil || got.EndedAt != nil || len(got.Machines) != 1 {
			t.Fatalf("running: %+v", got)
		}
		if m := got.Machines[0]; m.Machine != addr || m.MachineId == nil || *m.MachineId != mc || m.State != client.MachineUpgradeInstalling ||
			m.FromVersion == nil || *m.FromVersion != "v1.13.12" || m.StartedAt == nil || m.InstalledDigest != nil {
			t.Errorf("a machine as the agent reported it: %+v", m)
		}
		installed := step(server.MachineUpgradeDone)
		installed.InstalledDigest = &digest
		if err := h.srv.ReportUpgrade(id, memory.UpgradePhasePaused, "", []server.MachineUpgradeProgress{installed}); err != nil {
			t.Fatal(err)
		}
		if got := read(id); got.State != client.UpgradePaused || got.Machines[0].InstalledDigest == nil || *got.Machines[0].InstalledDigest != digest {
			t.Errorf("paused: %+v", got)
		}
		// Only the resume, which a caller asks for, lets it go on.
		if err := h.srv.ReportUpgrade(id, memory.UpgradePhaseRunning, "", []server.MachineUpgradeProgress{installed}); err == nil {
			t.Error("a run that went on from its pause without a resume was taken")
		}
		if got := read(id); got.State != client.UpgradePaused {
			t.Errorf("a refused report changed the request: %+v", got)
		}
		if re := resume(id); re.StatusCode() != http.StatusOK {
			t.Fatalf("resume: %s", re.Body)
		}
		// A pause the agent says before it took the resume leaves it
		// running.
		if err := h.srv.ReportUpgrade(id, memory.UpgradePhasePaused, "", []server.MachineUpgradeProgress{installed}); err != nil {
			t.Fatal(err)
		}
		if got := read(id); got.State != client.UpgradeRunning {
			t.Errorf("a pause before the resume was taken: %+v", got)
		}
		if err := h.srv.ReportUpgrade(id, memory.UpgradePhaseRunning, "", []server.MachineUpgradeProgress{installed}); err != nil {
			t.Fatal(err)
		}
		// Nobody canceled it: it does not end canceled.
		if err := h.srv.ReportUpgrade(id, memory.UpgradePhaseEnded, server.UpgradeReasonCanceled, []server.MachineUpgradeProgress{installed}); err == nil {
			t.Error("a run that ended canceled, which nobody canceled, was taken")
		}
		// Done only when every machine is.
		if err := h.srv.ReportUpgrade(id, memory.UpgradePhaseEnded, "", []server.MachineUpgradeProgress{step(server.MachineUpgradeFailed)}); err == nil {
			t.Error("a run that ended done with a failed machine was taken")
		}
		if err := h.srv.ReportUpgrade(id, memory.UpgradePhaseEnded, "", []server.MachineUpgradeProgress{installed}); err != nil {
			t.Fatal(err)
		}
		got = read(id)
		if got.State != client.UpgradeDone || got.Reason != nil || got.EndedAt == nil || got.Machines[0].State != client.MachineUpgradeDone {
			t.Errorf("done: %+v", got)
		}
		// Final: the agent is told to stop, and nothing changes.
		if err := h.srv.ReportUpgrade(id, memory.UpgradePhaseRunning, "", []server.MachineUpgradeProgress{step(server.MachineUpgradeChecking)}); err != nil {
			t.Fatal(err)
		}
		if after := read(id); after.State != client.UpgradeDone || after.Machines[0].State != client.MachineUpgradeDone {
			t.Errorf("a final request changed: %+v", after)
		}
	})

	t.Run("a run refused before any machine fails with its reason; a machine not the cluster's is refused", func(t *testing.T) {
		r := create(nil, plain)
		wantStatus(t, "create", r.StatusCode(), http.StatusCreated, r.Body)
		id := r.JSON201.Id
		if err := h.srv.ReportUpgrade(id, memory.UpgradePhaseRunning, "", []server.MachineUpgradeProgress{{Machine: "10.9.9.9", State: server.MachineUpgradePending}}); err == nil {
			t.Error("a machine that is not the cluster's was taken")
		}
		if err := h.srv.ReportUpgrade(id, memory.UpgradePhasePaused, "", nil); err == nil {
			t.Error("a pause of a request that asked for none was taken")
		}
		if err := h.srv.ReportUpgrade(id, memory.UpgradePhaseEnded, server.UpgradeReasonPathRefused, []server.MachineUpgradeProgress{step(server.MachineUpgradeDone)}); err == nil {
			t.Error("a run refused before any machine, with a machine done, was taken")
		}
		if err := h.srv.ReportUpgrade(id, memory.UpgradePhaseEnded, server.UpgradeReasonPathRefused, []server.MachineUpgradeProgress{step(server.MachineUpgradePending)}); err != nil {
			t.Fatal(err)
		}
		if got := read(id); got.State != client.UpgradeFailed || got.Reason == nil || *got.Reason != client.UpgradeReasonPathRefused || got.EndedAt == nil {
			t.Errorf("refused before any machine: %+v", got)
		}
	})

	every := func(state server.MachineUpgradeState, addrs ...string) []server.MachineUpgradeProgress {
		var out []server.MachineUpgradeProgress
		for _, a := range addrs {
			m := step(state)
			m.Machine = a
			out = append(out, m)
		}
		return out
	}
	frozen := []string{"10.5.0.2", "10.5.0.3", "10.5.0.5", addr}

	t.Run("a request of every machine is given for the machines of the view then", func(t *testing.T) {
		r := create(nil, plain)
		wantStatus(t, "create", r.StatusCode(), http.StatusCreated, r.Body)
		id := r.JSON201.Id
		if err := h.srv.ReportUpgrade(id, memory.UpgradePhaseRunning, "", every(server.MachineUpgradePending, frozen...)); err != nil {
			t.Fatal(err)
		}
		// A machine joins the cluster's view after the request was given.
		joined := obs
		joined.Machines = append(slices.Clone(obs.Machines), obs.Machines[2])
		joined.Machines[len(joined.Machines)-1].UID = "10.5.0.9"
		joined.Machines[len(joined.Machines)-1].Machine.Addresses = []string{"10.5.0.9"}
		joined.Machines[len(joined.Machines)-1].Machine.Hostname = "w-joined"
		if err := h.srv.Observe(cl.Id, joined); err != nil {
			t.Fatal(err)
		}
		if err := h.srv.ReportUpgrade(id, memory.UpgradePhaseRunning, "", append(every(server.MachineUpgradePending, frozen...), every(server.MachineUpgradePending, "10.5.0.9")...)); err == nil {
			t.Error("a machine that joined later, reported as part of the request, was taken")
		}
		if err := h.srv.ReportUpgrade(id, memory.UpgradePhaseRunning, "", append(every(server.MachineUpgradePending, frozen...), every(server.MachineUpgradeNotChosen, "10.5.0.9")...)); err != nil {
			t.Errorf("a machine that joined later, reported notChosen: %v", err)
		}
		if err := h.srv.ReportUpgrade(id, memory.UpgradePhaseEnded, "", append(every(server.MachineUpgradeDone, frozen...), every(server.MachineUpgradeNotChosen, "10.5.0.9")...)); err != nil {
			t.Fatal(err)
		}
		if got := read(id); got.State != client.UpgradeDone {
			t.Errorf("every machine of the request done: %+v", got)
		}
		if err := h.srv.Observe(cl.Id, obs); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("a machine's reason is the agent's; a report naming no machine keeps them", func(t *testing.T) {
		if hub, mem := apiserver.MachineUpgradeReasons(), memory.MachineUpgradeReasons(); !slices.Equal(hub, mem) || len(hub) == 0 {
			t.Fatalf("the hub's reasons %v are not the in-memory server's %v", hub, mem)
		}
		if hub, mem := apiserver.ManifestsReasons(), memory.ManifestsReasons(); !slices.Equal(hub, mem) || len(hub) == 0 {
			t.Fatalf("the hub's manifests reasons %v are not the in-memory server's %v", hub, mem)
		}
		limited := plain
		limited.MachineIds = &[]string{mc}
		r := create(nil, limited)
		wantStatus(t, "create", r.StatusCode(), http.StatusCreated, r.Body)
		id := r.JSON201.Id
		for _, why := range memory.MachineUpgradeReasons() {
			m := step(server.MachineUpgradeFailed)
			m.Reason = ptr(why)
			if err := h.srv.ReportUpgrade(id, memory.UpgradePhaseRunning, "", []server.MachineUpgradeProgress{m}); err != nil {
				t.Errorf("the reason %s: %v", why, err)
			}
		}
		m := step(server.MachineUpgradeFailed)
		m.Reason = ptr("melted")
		if err := h.srv.ReportUpgrade(id, memory.UpgradePhaseRunning, "", []server.MachineUpgradeProgress{m}); err == nil {
			t.Error("a reason off the list was taken")
		}
		if err := h.srv.ReportUpgrade(id, memory.UpgradePhaseRunning, "", []server.MachineUpgradeProgress{step(server.MachineUpgradeInstalling)}); err != nil {
			t.Fatal(err)
		}
		if err := h.srv.ReportUpgrade(id, memory.UpgradePhaseRunning, "", nil); err != nil {
			t.Fatal(err)
		}
		if got := read(id); len(got.Machines) != 1 || got.Machines[0].State != client.MachineUpgradeInstalling {
			t.Errorf("a report naming no machine changed them: %+v", got.Machines)
		}
		if err := h.srv.ReportUpgrade(id, memory.UpgradePhaseEnded, "", []server.MachineUpgradeProgress{step(server.MachineUpgradeDone)}); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("an agent that says it no longer runs upgrade requests ends them: notTaken, agentLost", func(t *testing.T) {
		r := create(nil, plain)
		wantStatus(t, "create", r.StatusCode(), http.StatusCreated, r.Body)
		if err := h.srv.SetAgentUpgrades(cl.Id, false); err != nil {
			t.Fatal(err)
		}
		if got := read(r.JSON201.Id); got.State != client.UpgradeFailed || got.Reason == nil || *got.Reason != client.UpgradeReasonNotTaken || got.EndedAt == nil {
			t.Errorf("a pending request: %+v", got)
		}
		again := create(nil, plain)
		wantUpgradeConflict(t, "an agent that runs none now", again.StatusCode(), again.Body, client.UpgradeConflictAgentCannotUpgrade)
		if err := h.srv.SetAgentUpgrades(cl.Id, true); err != nil {
			t.Fatal(err)
		}
		r = create(nil, plain)
		wantStatus(t, "create", r.StatusCode(), http.StatusCreated, r.Body)
		if err := h.srv.ReportUpgrade(r.JSON201.Id, memory.UpgradePhaseRunning, "", []server.MachineUpgradeProgress{step(server.MachineUpgradeInstalling)}); err != nil {
			t.Fatal(err)
		}
		if err := h.srv.SetAgentUpgrades(cl.Id, false); err != nil {
			t.Fatal(err)
		}
		if got := read(r.JSON201.Id); got.State != client.UpgradeFailed || got.Reason == nil || *got.Reason != client.UpgradeReasonAgentLost || len(got.Machines) != 1 {
			t.Errorf("a running request: %+v", got)
		}
		if err := h.srv.SetAgentUpgrades(cl.Id, true); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("a run is taken over by the agent's next session; one the hub ended holds the cluster", func(t *testing.T) {
		// A cluster of its own: the run the hub ends holds it.
		own := attach(t, h, "upgraded-taken-over")
		if err := h.srv.Observe(own.Id, obs); err != nil {
			t.Fatal(err)
		}
		if err := h.srv.SetAgentMode(own.Id, true, true); err != nil {
			t.Fatal(err)
		}
		cur, err := h.c.GetClusterWithResponse(ctx, own.Id)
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
		if err := h.srv.SetAgentUpgrades(own.Id, true); err != nil {
			t.Fatal(err)
		}
		createOwn := func(body client.UpgradeRequestCreate) string {
			t.Helper()
			r, err := h.c.CreateUpgradeRequestWithResponse(ctx, own.Id, nil, body)
			if err != nil {
				t.Fatal(err)
			}
			wantStatus(t, "create", r.StatusCode(), http.StatusCreated, r.Body)
			return r.JSON201.Id
		}
		limited := pausing
		limited.MachineIds = &[]string{memory.MachineID(own.Id, addr)}
		id := createOwn(limited)
		if err := h.srv.ReportUpgrade(id, memory.UpgradePhasePaused, "", []server.MachineUpgradeProgress{step(server.MachineUpgradeDone)}); err != nil {
			t.Fatal(err)
		}
		// The agent's pod restarts: its next session takes the run over
		// once the run was quiet for two minutes. Nobody resumed it: it
		// stays paused, the new session's report that moves no machine is
		// taken, and one that moves a machine is refused.
		if err := h.srv.SetAgentUpgrades(own.Id, true); err != nil {
			t.Fatal(err)
		}
		if err := h.srv.ReportUpgrade(id, memory.UpgradePhaseRunning, "", []server.MachineUpgradeProgress{step(server.MachineUpgradeDone)}); err == nil {
			t.Error("a run taken over before it was quiet for two minutes")
		}
		h.srv.Advance(2 * time.Minute)
		if err := h.srv.ReportUpgrade(id, memory.UpgradePhaseRunning, "", []server.MachineUpgradeProgress{step(server.MachineUpgradeDone)}); err != nil {
			t.Fatalf("the session that took the run over: %v", err)
		}
		if got := readUpgrade(t, h, own.Id, id); got.State != client.UpgradePaused {
			t.Errorf("taken over paused, not resumed: %+v", got)
		}
		// A machine the kept report did not name, reported notChosen, did
		// not move.
		other := step(server.MachineUpgradeNotChosen)
		other.Machine = "10.5.0.2"
		if err := h.srv.ReportUpgrade(id, memory.UpgradePhaseRunning, "", []server.MachineUpgradeProgress{step(server.MachineUpgradeDone), other}); err != nil {
			t.Errorf("a machine not named before, reported notChosen: %v", err)
		}
		if err := h.srv.ReportUpgrade(id, memory.UpgradePhaseRunning, "", []server.MachineUpgradeProgress{step(server.MachineUpgradeInstalling)}); err == nil {
			t.Error("a machine that moved while the run is paused and nobody resumed it was taken")
		}
		if err := h.srv.ReportUpgrade(id, memory.UpgradePhasePaused, "", []server.MachineUpgradeProgress{step(server.MachineUpgradeDone)}); err != nil {
			t.Fatal(err)
		}
		if got := readUpgrade(t, h, own.Id, id); got.State != client.UpgradePaused {
			t.Errorf("paused again: %+v", got)
		}
		// Quiet is counted from the last report, also after the clock was
		// moved on: a third session waits its two minutes again.
		if err := h.srv.SetAgentUpgrades(own.Id, true); err != nil {
			t.Fatal(err)
		}
		if err := h.srv.ReportUpgrade(id, memory.UpgradePhaseRunning, "", []server.MachineUpgradeProgress{step(server.MachineUpgradeDone)}); err == nil {
			t.Error("a run taken over again before it was quiet for two minutes")
		}
		h.srv.Advance(2 * time.Minute)
		if err := h.srv.ReportUpgrade(id, memory.UpgradePhaseRunning, "", []server.MachineUpgradeProgress{step(server.MachineUpgradeDone)}); err != nil {
			t.Fatalf("the third session: %v", err)
		}
		// A session that does not run them ends it agentLost; it holds the
		// cluster until its drain timeout and ten minutes past its end.
		if err := h.srv.SetAgentUpgrades(own.Id, false); err != nil {
			t.Fatal(err)
		}
		if got := readUpgrade(t, h, own.Id, id); got.State != client.UpgradeFailed || got.Reason == nil || *got.Reason != client.UpgradeReasonAgentLost {
			t.Fatalf("lost: %+v", got)
		}
		if err := h.srv.SetAgentUpgrades(own.Id, true); err != nil {
			t.Fatal(err)
		}
		next := createOwn(plain)
		if err := h.srv.ReportUpgrade(next, memory.UpgradePhaseRunning, "", nil); err == nil {
			t.Error("another upgrade request was given while a lost run holds the cluster")
		}
		if got := readUpgrade(t, h, own.Id, next); got.State != client.UpgradePending {
			t.Errorf("a request given while a lost run holds the cluster: %+v", got)
		}
	})
}

// readUpgrade reads a request under the cluster it belongs to.
func readUpgrade(t *testing.T, h *harness, clusterID, id string) client.UpgradeRequest {
	t.Helper()
	got, err := h.c.GetUpgradeRequestWithResponse(context.Background(), clusterID, id)
	if err != nil {
		t.Fatal(err)
	}
	wantStatus(t, "read upgrade request", got.StatusCode(), http.StatusOK, got.Body)
	return *got.JSON200
}

// newUpgradeRequest attaches a cluster whose agent manages and asks for an
// upgrade of it, which stays pending (no agent moves it).
func newUpgradeRequest(t *testing.T, h *harness, name string) client.UpgradeRequest {
	t.Helper()
	cl := attach(t, h, name)
	allowApply(t, h, cl)
	return upgradeRequestOf(t, h, cl.Id)
}

// upgradeRequestOf has the cluster's agent say that it runs upgrade
// requests, and asks for an upgrade of the cluster, which must take one.
func upgradeRequestOf(t *testing.T, h *harness, clusterID string) client.UpgradeRequest {
	t.Helper()
	if err := h.srv.SetAgentUpgrades(clusterID, true); err != nil {
		t.Fatal(err)
	}
	r, err := h.c.CreateUpgradeRequestWithResponse(context.Background(), clusterID, nil, client.UpgradeRequestCreate{Kind: client.UpgradeKindTalos, ToVersion: "v1.14.7", AllowTwoControlPlanes: ptr(true)})
	if err != nil {
		t.Fatal(err)
	}
	wantStatus(t, "create upgrade request", r.StatusCode(), http.StatusCreated, r.Body)
	return *r.JSON201
}
