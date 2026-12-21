package apiserver

import (
	"strings"
	"testing"

	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/auth"
	"github.com/minosfleet/minosd/internal/link/linkv1alpha1"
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
			// Nor does a layer of the whole form become one by keys.
			h.write(func(q store.Queries) error {
				return q.PutIntentLayer(h.ctx, store.IntentLayer{ID: "ly-r", ClusterID: "cl-1", Target: `{"kind":"role","role":"worker"}`,
					Patches: "machine: {}\n", SavedByKind: "anonymous", Etag: "er"})
			})
			rr, err := h.s.ReplaceIntentLayer(h.ctx, server.ReplaceIntentLayerRequestObject{ClusterId: "cl-1", LayerId: "ly-r",
				Params: server.ReplaceIntentLayerParams{IfMatch: `"er"`}, Body: &w})
			if err != nil {
				t.Fatal(err)
			}
			if p, ok := rr.(server.ReplaceIntentLayer422ApplicationProblemPlusJSONResponse); !ok || p.Detail == nil || *p.Detail != matchWholeForm {
				t.Errorf("the whole form's refusal of a replace: %#v", rr)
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
	h.write(func(q store.Queries) error {
		_, err := q.SetClusterAgentIntentSettings(h.ctx, "cl-1", epoch)
		return err
	})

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
	// Compared on both machines, the request is made; it is offered while
	// the keys match the machine, and fails when they match none.
	for _, id := range h.ids {
		h.write(func(q store.Queries) error {
			return q.PutIntentReport(h.ctx, store.IntentReport{MachineID: id, ClusterID: "cl-1", IntentVersion: 1, IntentDigest: in.GetDigest(),
				TalosVersion: "v1.14.5", ReportedAt: store.Micros(h.clock), Paths: "[]"})
		})
	}
	create := func() server.CreateApplyRequestResponseObject {
		t.Helper()
		resp := h.create()
		if p, ok := resp.(server.CreateApplyRequest409ApplicationProblemPlusJSONResponse); ok && p.Conflict == server.ApplyConflictWarningsNotAcknowledged && p.Warnings != nil {
			body := &server.ApplyRequestCreate{IntentVersion: 1, AcknowledgedWarnings: p.Warnings}
			key := "k-ack-" + t.Name()
			var err error
			if resp, err = h.s.CreateApplyRequest(h.ctx, server.CreateApplyRequestRequestObject{ClusterId: "cl-1", Body: body,
				Params: server.CreateApplyRequestParams{IdempotencyKey: &key}}); err != nil {
				t.Fatal(err)
			}
		}
		return resp
	}
	made := h.made(create())
	h.write(func(q store.Queries) error {
		row, err := q.GetApplyRequest(h.ctx, made.Id)
		if err != nil {
			return err
		}
		c, err := q.GetCluster(h.ctx, "cl-1")
		if err != nil {
			return err
		}
		o, why, err := h.link.offerOf(h.ctx, q, c, row, epoch)
		if err != nil {
			return err
		}
		if o == nil || why != "" {
			t.Fatalf("not offered while the keys match the machine: %v %q", o, why)
		}
		if o.GetIntentDigest() != in.GetDigest() || len(o.GetShown()) != 2 {
			t.Errorf("the offer: digest %q (want %q), shown %v", o.GetIntentDigest(), in.GetDigest(), o.GetShown())
		}
		return nil
	})
	if _, err := h.said(in, &linkv1alpha1.IntentMatchOutcome{Layer: "ly-k", State: linkv1alpha1.IntentMatchState_INTENT_MATCH_STATE_NONE}); err != nil {
		t.Fatal(err)
	}
	var o *linkv1alpha1.ApplyOffer
	h.write(func(q store.Queries) (err error) {
		o, _, err = h.link.Offer(h.ctx, q, "cl-1", epoch, h.clock)
		return err
	})
	if o != nil {
		t.Fatalf("offered after the keys matched none: %v", o)
	}
	if got := h.read(made.Id); got.Reason == nil || *got.Reason != server.ApplyReasonMachineLayerUnresolved {
		t.Errorf("the request after the keys matched none: %s %v, want %s", got.State, got.Reason, server.ApplyReasonMachineLayerUnresolved)
	}
}

// In the settings form a layer by keys counts, in the paths' summaries and
// in the parts reports are held to, on the machine the agent matched it
// to alone, and on none before: not on every machine, as a labels layer.
func TestASettingsKeyedLayerCountsOnItsMachineAlone(t *testing.T) {
	h := newChosenHub(t, true, "10.5.0.2", "10.5.0.3")
	h.putSettings(settingsText, "1.14")
	target := matchTarget(t, `{"kind":"match","match":{"hostname":"node-1"}}`)
	h.write(func(q store.Queries) error {
		return q.PutIntentLayer(h.ctx, store.IntentLayer{ID: "ly-k", ClusterID: "cl-1", Target: target, Patches: keyedText, SavedByKind: "anonymous", Etag: "e"})
	})
	epoch := h.agentSays(true)
	h.agentMatches(epoch)
	h.write(func(q store.Queries) error {
		_, err := q.SetClusterAgentIntentSettings(h.ctx, "cl-1", epoch)
		return err
	})
	in, _ := h.linkIntent()
	check := func(when, held string) {
		t.Helper()
		var set intentSet
		var machines []server.Machine
		if err := h.db.Read(h.ctx, func(q store.Queries) (err error) {
			if set, _, err = readIntentSet(h.ctx, q, "cl-1"); err != nil {
				return err
			}
			machines, err = clusterMachines(h.ctx, q, "cl-1")
			return err
		}); err != nil {
			t.Fatal(err)
		}
		var reports []server.IntentReport
		for _, m := range machines {
			reports = append(reports, server.IntentReport{ClusterId: "cl-1", MachineId: m.Id, Comparison: server.Current, Paths: []server.IntentPathResult{}})
		}
		want := 0
		if held != "" {
			want = 1
		}
		seen := false
		for _, sum := range set.pathSummaries(reports, machines) {
			if sum.LayerId != nil && *sum.LayerId == "ly-k" {
				seen = true
				if int(sum.Matches) != want || sum.NotCompared != 0 {
					t.Errorf("%s: %s matches on %d machines, %d not compared; want %d, 0", when, sum.Path, sum.Matches, sum.NotCompared, want)
				}
			}
		}
		if !seen {
			t.Errorf("%s: no summary of the keyed layer", when)
		}
		parts, err := set.wholeParts()
		if err != nil {
			t.Fatal(err)
		}
		for _, p := range parts {
			if p.ID == "ly-k" && (!p.ForMachine || p.Machine != held) {
				t.Errorf("%s: the keyed part as reports are held to it: for one machine %v, machine %q, want %q", when, p.ForMachine, p.Machine, held)
			}
		}
	}
	check("held to none", "")
	if _, err := h.said(in, matchedAt("10.5.0.3")); err != nil {
		t.Fatal(err)
	}
	check("held to 10.5.0.3", h.ids[1])
}
