package conformance_test

import (
	"context"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/api/client"
	"github.com/minosfleet/minosd/internal/api/memory"
	intent "github.com/minosfleet/minosd/internal/intent/intentview"
)

// TestAnIntentStartsInSettings: a create needs a contract, a layer needs an
// intent, and an import is saved where the read gives every machine's
// settings, else refused with the reason. The refusals name the ways to
// start.
func TestAnIntentStartsInSettings(t *testing.T) {
	eachBackend(t, func(t *testing.T, kind string) {
		h := newHarnessOf(t, kind)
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
		if r.JSON201.Contract == nil || *r.JSON201.Contract != contract || r.JSON201.OldForm != nil {
			t.Errorf("with a contract: %s", r.Body)
		}
		l = layer()
		wantStatus(t, "a layer of an intent", l.StatusCode(), http.StatusCreated, l.Body)

		for name, c := range map[string]struct {
			contract string
			ready    bool
		}{
			"with-settings":    {"1.14", true},
			"without-settings": {"", false},
		} {
			t.Run("an import "+name, func(t *testing.T) {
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
				p, err := h.c.GetConfigImportProposalWithResponse(ctx, cl.Id, ci.JSON201.Id)
				if err != nil {
					t.Fatal(err)
				}
				wantStatus(t, "the proposal", p.StatusCode(), http.StatusOK, p.Body)
				if (p.JSON200.Settings.State == client.ConfigImportSettingsReady) != c.ready || (len(p.JSON200.Parts) != 0) != c.ready {
					t.Fatalf("the proposal: %s", p.Body)
				}
				s, err := h.c.SaveConfigImportWithResponse(ctx, cl.Id, ci.JSON201.Id, nil, client.ConfigImportSave{})
				if err != nil {
					t.Fatal(err)
				}
				if !c.ready {
					wantImportConflict(t, "the save", s.StatusCode(), s.Body, client.ConfigImportConflictSettingsNotReady)
					return
				}
				wantStatus(t, "the save", s.StatusCode(), http.StatusCreated, s.Body)
				if s.JSON201.OldForm != nil || s.JSON201.Contract == nil {
					t.Errorf("saved as: %s", s.Body)
				}
			})
		}
	})
}

// An intent an earlier release saved in an old form is read, and deleted;
// nothing else is done with it, and each refusal says so by its type.
func TestAnIntentOfAnOldFormIsOnlyRead(t *testing.T) {
	for form, text := range map[string]string{"patches": intentV1, "whole": "version: v1alpha1\nmachine:\n  token: !kept\n  sysctls:\n    vm.swappiness: \"10\"\n"} {
		t.Run(form, func(t *testing.T) { oldFormIsOnlyRead(t, form, text) })
	}
}

func oldFormIsOnlyRead(t *testing.T, form, text string) {
	eachBackend(t, func(t *testing.T, kind string) {
		if form == "whole" && kind == inMemory {
			t.Skip("the in-memory server keeps the patches form alone")
		}
		h := newHarnessOf(t, kind)
		ctx := context.Background()
		cl := attach(t, h, "old-form")
		if err := h.srv.OldIntent(cl.Id, form, text); err != nil {
			t.Fatal(err)
		}
		cl = allowApply(t, h, cl)
		before := intentNow(t, h, cl.Id)
		if before.OldForm == nil || !*before.OldForm || before.Patches == nil || *before.Patches != text {
			t.Fatalf("the intent of an old form is read as %+v", before)
		}
		contract := client.TalosLine("1.14")
		layer := client.IntentLayerWrite{Target: roleTarget(t, client.Worker), Patches: layerText("w-1")}
		edits := client.IntentFieldEdits{Edits: []client.IntentFieldEdit{{Document: "v1alpha1", Path: "machine.sysctls{=vm.swappiness}", Type: client.IntentFieldTypeString, Value: "10"}}}
		for what, call := range map[string]func() (int, []byte, error){
			"a replace of its text": func() (int, []byte, error) {
				text := layerText("x")
				return code(h.c.ReplaceClusterIntentWithResponse(ctx, cl.Id, &client.ReplaceClusterIntentParams{IfMatch: quoted(before.Etag)}, client.ClusterIntentReplace{Patches: &text}))
			},
			"a contract for it": func() (int, []byte, error) {
				return code(h.c.ReplaceClusterIntentWithResponse(ctx, cl.Id, &client.ReplaceClusterIntentParams{IfMatch: quoted(before.Etag)}, client.ClusterIntentReplace{Patches: before.Patches, Contract: &contract}))
			},
			"a layer": func() (int, []byte, error) {
				return code(h.c.CreateIntentLayerWithResponse(ctx, cl.Id, nil, layer))
			},
			"an edit of its text": func() (int, []byte, error) {
				return code(h.c.EditClusterIntentWithResponse(ctx, cl.Id, &client.EditClusterIntentParams{IfMatch: quoted(before.Etag)}, edits))
			},
			"a delete of a layer": func() (int, []byte, error) {
				return code(h.c.DeleteIntentLayerWithResponse(ctx, cl.Id, "ly-none", nil))
			},
			"a delete of a layer its caller read": func() (int, []byte, error) {
				return code(h.c.DeleteIntentLayerWithResponse(ctx, cl.Id, "ly-none", &client.DeleteIntentLayerParams{IfMatch: ptr(quoted(before.Etag))}))
			},
			"an apply": func() (int, []byte, error) {
				return code(h.c.CreateApplyRequestWithResponse(ctx, cl.Id, nil, client.ApplyRequestCreate{IntentVersion: before.Version}))
			},
		} {
			got, body, err := call()
			if err != nil {
				t.Fatal(err)
			}
			wantStatus(t, what, got, http.StatusConflict, body)
			if !strings.Contains(string(body), "old") {
				t.Errorf("%s: the refusal does not say why: %s", what, body)
			}
		}
		if after := intentNow(t, h, cl.Id); after.Version != before.Version || after.Etag != before.Etag {
			t.Errorf("a refused write changed the intent: %+v, was %+v", after, before)
		}
		if r, err := h.c.DeleteClusterIntentWithResponse(ctx, cl.Id, nil); err != nil || r.StatusCode() != http.StatusNoContent {
			t.Fatalf("its delete: %v %d %s", err, r.StatusCode(), r.Body)
		}
		// With no intent there is no form to speak of: a layer is not there.
		r, err := h.c.DeleteIntentLayerWithResponse(ctx, cl.Id, "ly-none", nil)
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "a delete of a layer of no intent", r.StatusCode(), http.StatusNotFound, r.Body)
	})
}

// A replace that names another contract keeps the text, the layers and the
// machines and makes one new version, whose old comparisons no longer stand.
// The same replace again changes nothing.
func TestAReplaceChangesTheContract(t *testing.T) {
	eachBackend(t, func(t *testing.T, kind string) {
		h := newHarnessOf(t, kind)
		ctx := context.Background()
		cl := attach(t, h, "contract")
		text, from, to := "machine:\n  sysctls:\n    vm.max_map_count: \"262144\"\n", client.TalosLine("1.14"), client.TalosLine("1.13")
		made, err := h.c.CreateClusterIntentWithResponse(ctx, cl.Id, nil, client.ClusterIntentCreate{Patches: &text, Contract: &from})
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "create", made.StatusCode(), http.StatusCreated, made.Body)
		l, err := h.c.CreateIntentLayerWithResponse(ctx, cl.Id, nil, client.IntentLayerWrite{Target: roleTarget(t, client.Worker), Patches: layerText("w-1")})
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "a layer", l.StatusCode(), http.StatusCreated, l.Body)
		if err := h.srv.CoverMachines(cl.Id, importAddresses[0]); err != nil {
			t.Fatal(err)
		}
		before := intentNow(t, h, cl.Id)
		if before.MachineIds == nil || len(*before.MachineIds) != 1 {
			t.Fatalf("the intent does not cover the one machine: %+v", before)
		}
		replace := func(etag string, contract client.TalosLine) (int, []byte) {
			r, err := h.c.ReplaceClusterIntentWithResponse(ctx, cl.Id, &client.ReplaceClusterIntentParams{IfMatch: quoted(etag)}, client.ClusterIntentReplace{Patches: &text, Contract: &contract})
			if err != nil {
				t.Fatal(err)
			}
			return r.StatusCode(), r.Body
		}
		got, body := replace(before.Etag, "1.2")
		wantStatus(t, "an unknown contract", got, http.StatusUnprocessableEntity, body)
		got, body = replace("stale", to)
		wantStatus(t, "another contract with a stale etag", got, http.StatusPreconditionFailed, body)
		if now := intentNow(t, h, cl.Id); now.Version != before.Version {
			t.Fatalf("a refused contract made version %d of %d", now.Version, before.Version)
		}
		for range 2 {
			got, body = replace(before.Etag, to)
			wantStatus(t, "another contract", got, http.StatusOK, body)
			now := intentNow(t, h, cl.Id)
			if now.Version != before.Version+1 || now.Contract == nil || *now.Contract != to || now.Patches == nil || *now.Patches != text || !reflect.DeepEqual(now.MachineIds, before.MachineIds) {
				t.Fatalf("after another contract: %+v, before %+v", now, before)
			}
		}
		if r, err := h.c.GetIntentLayerWithResponse(ctx, cl.Id, l.JSON201.Id); err != nil || r.StatusCode() != http.StatusOK || r.JSON200.Patches == nil {
			t.Errorf("the layer over another contract: %v %s", err, r.Body)
		}
	})
}
