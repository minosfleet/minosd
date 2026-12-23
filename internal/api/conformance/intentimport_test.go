package conformance_test

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/api/client"
	"github.com/minosfleet/minosd/internal/api/memory"
	"github.com/minosfleet/minosd/internal/hub"
	intent "github.com/minosfleet/minosd/internal/intent/intentview"
)

// testIntentImport: the proposal from the agent's report is no longer
// made; the answer names the config import.
func testIntentImport(t *testing.T, h *harness) {
	ctx := context.Background()
	cl := attach(t, h, "import-gone")
	resp, err := h.c.GetIntentImportProposalWithResponse(ctx, cl.Id)
	if err != nil {
		t.Fatal(err)
	}
	wantStatus(t, "the old import", resp.StatusCode(), http.StatusConflict, resp.Body)
	if p := resp.ApplicationproblemJSON409; p == nil || p.Conflict != client.IntentImportConflictUseConfigImport || p.Detail == nil || !strings.Contains(*p.Detail, "createConfigImport") {
		t.Errorf("the old import: %s", resp.Body)
	}
	missing, err := h.c.GetIntentImportProposalWithResponse(ctx, "cl-nosuchcluster")
	if err != nil {
		t.Fatal(err)
	}
	wantStatus(t, "no such cluster", missing.StatusCode(), http.StatusNotFound, missing.Body)
}

// TestAnIntentStartsInSettings: without the tests' option no request
// starts an intent in the patches form: a create needs a contract, a layer
// needs an intent, and an import that names no form is of settings where
// the read gives every machine's, else whole with the reason. The
// refusals name the ways to start.
func TestAnIntentStartsInSettings(t *testing.T) {
	eachBackend(t, func(t *testing.T, kind string) {
		h := newHarnessOfHub(t, kind, func(o *hub.APIOptions) { o.PatchesStart = false })
		if m, ok := h.srv.(*memory.Server); ok {
			m.PatchesStart = false
		}
		ctx := context.Background()
		text := "machine:\n  sysctls:\n    vm.max_map_count: \"262144\"\n"
		cl := attach(t, h, "starts")
		for what, body := range map[string]client.ClusterIntentCreate{"a text": {Patches: &text}, "no text": {}} {
			r, err := h.c.CreateClusterIntentWithResponse(ctx, cl.Id, nil, body)
			if err != nil {
				t.Fatal(err)
			}
			wantStatus(t, what+" without a contract", r.StatusCode(), http.StatusUnprocessableEntity, r.Body)
			if !strings.Contains(string(r.Body), "createConfigImport") {
				t.Errorf("%s without a contract: the refusal names no way to start: %s", what, r.Body)
			}
		}
		var target client.IntentLayerTarget
		if err := target.FromIntentLayerRoleTarget(client.IntentLayerRoleTarget{Kind: client.IntentLayerTargetRole, Role: client.Worker}); err != nil {
			t.Fatal(err)
		}
		layer := func() *client.CreateIntentLayerResponse {
			r, err := h.c.CreateIntentLayerWithResponse(ctx, cl.Id, nil, client.IntentLayerWrite{Target: target, Patches: text})
			if err != nil {
				t.Fatal(err)
			}
			return r
		}
		l := layer()
		wantStatus(t, "a layer with no intent", l.StatusCode(), http.StatusConflict, l.Body)
		if !strings.Contains(string(l.Body), "createConfigImport") {
			t.Errorf("a layer with no intent: the refusal names no way to start: %s", l.Body)
		}
		if r, err := h.c.GetClusterIntentWithResponse(ctx, cl.Id); err != nil || r.StatusCode() != http.StatusNotFound {
			t.Fatalf("a refused start left an intent: %v %s", err, r.Body)
		}
		contract := client.TalosLine("1.14")
		r, err := h.c.CreateClusterIntentWithResponse(ctx, cl.Id, nil, client.ClusterIntentCreate{Patches: &text, Contract: &contract})
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "with a contract", r.StatusCode(), http.StatusCreated, r.Body)
		if r.JSON201.Form != client.IntentFormSettings {
			t.Errorf("with a contract the form is %q", r.JSON201.Form)
		}
		l = layer()
		wantStatus(t, "a layer of an intent", l.StatusCode(), http.StatusCreated, l.Body)

		for name, c := range map[string]struct {
			contract string
			form     client.IntentForm
		}{
			"with-settings":    {"1.14", client.IntentFormSettings},
			"without-settings": {"", client.IntentFormWhole},
		} {
			t.Run("an import that names no form, "+name, func(t *testing.T) {
				cl := attach(t, h, "starts-"+name)
				o := observation(cl.Id, time.Date(2026, 12, 23, 0, 0, 0, 0, time.UTC))
				var read []intent.ImportMachine
				for i := range o.Machines {
					a := importAddresses[i]
					o.Machines[i].UID, o.Machines[i].Machine.Addresses = a, []string{a}
					m := importedMachine(memory.MachineID(cl.Id, a), string(o.Machines[i].Machine.Role), "m-"+a, "a")
					m.Contract, m.Settings = c.contract, text
					if c.contract == "" {
						m.Settings, m.SettingsReason = "", "notFixpoint"
					}
					read = append(read, m)
				}
				if err := h.srv.Observe(cl.Id, o); err != nil {
					t.Fatal(err)
				}
				if err := h.srv.SayConfigImport(cl.Id, "allowed"); err != nil {
					t.Fatal(err)
				}
				ci, err := h.c.CreateConfigImportWithResponse(ctx, cl.Id, nil, client.ConfigImportCreate{})
				if err != nil {
					t.Fatal(err)
				}
				wantStatus(t, "create the import", ci.StatusCode(), http.StatusCreated, ci.Body)
				if err := h.srv.ReadConfigImport(ci.JSON201.Id, read, nil); err != nil {
					t.Fatal(err)
				}
				p, err := h.c.GetConfigImportProposalWithResponse(ctx, cl.Id, ci.JSON201.Id, nil)
				if err != nil {
					t.Fatal(err)
				}
				wantStatus(t, "the proposal", p.StatusCode(), http.StatusOK, p.Body)
				if p.JSON200.Form != c.form || len(p.JSON200.Parts) == 0 || p.JSON200.Settings == nil || (p.JSON200.Settings.State == client.ConfigImportSettingsReady) != (c.form == client.IntentFormSettings) {
					t.Fatalf("the proposal: %s", p.Body)
				}
				s, err := h.c.SaveConfigImportWithResponse(ctx, cl.Id, ci.JSON201.Id, nil, client.ConfigImportSave{})
				if err != nil {
					t.Fatal(err)
				}
				wantStatus(t, "the save", s.StatusCode(), http.StatusCreated, s.Body)
				if s.JSON201.Form != c.form || (s.JSON201.Contract != nil) != (c.contract != "") {
					t.Errorf("saved as: %s", s.Body)
				}
			})
		}
	})
}
