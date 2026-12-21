package apiserver

import (
	"strings"
	"testing"

	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/auth"
	"github.com/minosfleet/minosd/internal/store"
)

const keyedText = "machine:\n  sysctls:\n    vm.swappiness: \"7\"\n"

// keyedTarget is a target that names its machine by a host name, as the
// API takes it.
func keyedTarget(t *testing.T) server.IntentLayerTarget {
	t.Helper()
	var tg server.IntentLayerTarget
	if err := tg.UnmarshalJSON([]byte(`{"kind":"match","match":{"hostname":"node-1"}}`)); err != nil {
		t.Fatal(err)
	}
	return tg
}

// A layer that names its machine by keys is taken on an intent of the
// settings form, as on one of the patches form, and refused on one of the
// whole form, created or replaced.
func TestAKeyedLayerIsTakenByTheSettingsForm(t *testing.T) {
	for _, form := range []server.IntentForm{server.IntentFormSettings, server.IntentFormWhole} {
		h := newChosenHub(t, true, "10.5.0.2", "10.5.0.3")
		h.putSettings(settingsText, "1.14")
		if form == server.IntentFormWhole {
			h.write(func(q store.Queries) error {
				return q.PutClusterIntent(h.ctx, store.ClusterIntent{ClusterID: "cl-1", ID: "in-1", Patches: "", Version: 1,
					Form: string(server.IntentFormWhole), SavedByKind: "anonymous", Etag: "e3", MachineIds: h.covers()})
			})
		}
		w := server.IntentLayerWrite{Target: keyedTarget(t), Patches: keyedText}
		resp, err := h.s.CreateIntentLayer(h.ctx, server.CreateIntentLayerRequestObject{ClusterId: "cl-1", Body: &w})
		if err != nil {
			t.Fatal(err)
		}
		made, took := resp.(server.CreateIntentLayer201JSONResponse)
		if took != (form == server.IntentFormSettings) {
			t.Fatalf("%s: a keyed layer created: %#v", form, resp)
		}
		if form == server.IntentFormWhole {
			p, ok := resp.(server.CreateIntentLayer422ApplicationProblemPlusJSONResponse)
			if !ok || p.Detail == nil || *p.Detail != matchWholeForm {
				t.Errorf("the whole form's refusal: %#v", resp)
			}
			continue
		}
		rr, err := h.s.ReplaceIntentLayer(h.ctx, server.ReplaceIntentLayerRequestObject{ClusterId: "cl-1", LayerId: made.Body.Id,
			Params: server.ReplaceIntentLayerParams{IfMatch: `"` + made.Body.Etag + `"`}, Body: &w})
		if err != nil {
			t.Fatal(err)
		}
		if _, ok := rr.(server.ReplaceIntentLayer200JSONResponse); !ok {
			t.Errorf("a keyed layer replaced on the settings form: %#v", rr)
		}
	}
}

// An intent of the settings form with a layer that names its machine by
// keys goes to an agent that builds the form and matches keys, the layer
// with its keys and, once the agent said, the machine's address; an apply
// waits for the match as in the patches form. Its rendering holds the
// layer to the machine matched: none before, that machine alone after.
func TestASettingsIntentHoldsAKeyedLayerToItsMachine(t *testing.T) {
	h := newChosenHub(t, true, "10.5.0.2", "10.5.0.3")
	h.putSettings(settingsText, "1.14")
	target := matchTarget(t, `{"kind":"match","match":{"hostname":"node-1"}}`)
	h.write(func(q store.Queries) error {
		return q.PutIntentLayer(h.ctx, store.IntentLayer{ID: "ly-k", ClusterID: "cl-1", Target: target, Patches: keyedText, SavedByKind: "anonymous", Etag: "e"})
	})
	epoch := h.agentSays(true)
	h.agentMatches(epoch)
	h.write(func(q store.Queries) error { _, err := q.SetClusterAgentIntentSettings(h.ctx, "cl-1", epoch); return err })

	in, _ := h.linkIntent()
	if in == nil || in.GetForm() != "settings" || len(in.GetLayers()) != 1 || in.GetLayers()[0].GetMatch().GetHostname() != "node-1" {
		t.Fatalf("the settings intent with a keyed layer as given: %v", in)
	}
	if p, ok := h.create().(server.CreateApplyRequest409ApplicationProblemPlusJSONResponse); !ok || p.Conflict != server.ApplyConflictMachineLayerUnresolved {
		t.Fatalf("a request before the agent matched: %#v", p)
	}
	swappiness := func(id string) (bool, []string) {
		t.Helper()
		op := auth.WithPrincipal(h.ctx, &auth.Principal{Kind: auth.KindUser, UserID: "us-1", Grants: []auth.Grant{{Role: auth.Operator, Clusters: []string{"cl-1"}}}})
		resp, err := h.s.RenderClusterIntent(op, server.RenderClusterIntentRequestObject{ClusterId: "cl-1", MachineId: id})
		if err != nil {
			t.Fatal(err)
		}
		r, ok := resp.(server.RenderClusterIntent200JSONResponse)
		if !ok {
			t.Fatalf("the rendering of %s: %#v", id, resp)
		}
		for _, f := range r.Fields {
			if strings.Contains(f.Path, "vm.swappiness") {
				return f.LayerId != nil && *f.LayerId == "ly-k", r.LabelLayerIds
			}
		}
		return false, r.LabelLayerIds
	}
	for _, id := range h.ids {
		if got, labels := swappiness(id); got || len(labels) > 0 {
			t.Errorf("%s before the agent matched: the keyed layer reaches it %v, decided in the cluster %v", id, got, labels)
		}
	}
	if _, err := h.said(in, matchedAt("10.5.0.3")); err != nil {
		t.Fatal(err)
	}
	if in, _ = h.linkIntent(); in.GetLayers()[0].GetMatch().GetResolved() != "10.5.0.3" {
		t.Errorf("resolved to %q, want 10.5.0.3", in.GetLayers()[0].GetMatch().GetResolved())
	}
	if got, _ := swappiness(h.ids[0]); got {
		t.Errorf("the keyed layer reaches a machine it was not matched to")
	}
	if got, _ := swappiness(h.ids[1]); !got {
		t.Errorf("the keyed layer does not reach the machine it was matched to")
	}
	if p, ok := h.create().(server.CreateApplyRequest409ApplicationProblemPlusJSONResponse); ok && p.Conflict == server.ApplyConflictMachineLayerUnresolved || ok && p.Conflict == server.ApplyConflictIntentRefused {
		t.Errorf("a request after the agent matched: %#v", p)
	}
}
