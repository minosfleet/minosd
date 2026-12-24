package apiserver

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/auth"
	core "github.com/minosfleet/minosd/internal/intent"
	view "github.com/minosfleet/minosd/internal/intent/intentview"
	"github.com/minosfleet/minosd/internal/store"
)

const addHead = "version: v1alpha1\nmachine:\n  type: !kept\n  token: !kept\n"

// addHub is a cluster of three machines whose settings (a text, and a layer
// for workers) cover the first two: the third joined later. The import
// "ci-1" read the third as machine and rendered it as rendered.
func addHub(t *testing.T, change func(row *store.ClusterIntent), third view.ImportMachine) (*chosenHub, func(ids ...string) server.ResolveConfigImportResponseObject) {
	t.Helper()
	h := newChosenHub(t, true, "10.5.0.2", "10.5.0.3", "10.5.0.4")
	text := "machine:\n  sysctls:\n    vm.common: \"1\"\n"
	h.write(func(q store.Queries) error {
		if err := q.PutIntentLayer(h.ctx, store.IntentLayer{ID: "ly-w", ClusterID: "cl-1", Target: `{"kind":"role","role":"worker"}`,
			Patches: "machine:\n  sysctls:\n    vm.worker: \"1\"\n", SavedByKind: "anonymous", Etag: "e"}); err != nil {
			return err
		}
		if _, err := q.NextClusterIntentVersion(h.ctx, "cl-1"); err != nil {
			return err
		}
		row := store.ClusterIntent{ClusterID: "cl-1", ID: "in-1", Patches: text, Version: 1, Digest: "d", Form: core.FormSettings, Contract: "1.14",
			SavedByKind: "anonymous", Etag: "e", CoversBy: store.CoversImport, MachineIds: store.NullString(ptr(`["` + h.ids[0] + `","` + h.ids[1] + `"]`))}
		if change != nil {
			change(&row)
		}
		return q.PutClusterIntent(h.ctx, row)
	})
	third.ID, third.Role = h.ids[2], "worker"
	h.putReadImport("ci-1", []view.ImportMachine{{ID: h.ids[0], Role: "controlplane", Text: addHead, Rendered: addHead, RenderedVersion: 1}, third})
	op := auth.WithPrincipal(h.ctx, &auth.Principal{Kind: auth.KindUser, UserID: "us-1", Grants: []auth.Grant{{Role: auth.Operator, Clusters: []string{"cl-1"}}}})
	return h, func(ids ...string) server.ResolveConfigImportResponseObject {
		t.Helper()
		return h.addMachines(op, ids...)
	}
}

func (h *chosenHub) addMachines(ctx context.Context, ids ...string) server.ResolveConfigImportResponseObject {
	h.t.Helper()
	key := "k-" + time.Now().Format("150405.000000000")
	resp, err := h.s.ResolveConfigImport(ctx, server.ResolveConfigImportRequestObject{ClusterId: "cl-1", Id: "ci-1", Params: server.ResolveConfigImportParams{IdempotencyKey: &key},
		Body: &server.ConfigImportResolution{IntentVersion: 1, AddMachines: ids}})
	if err != nil {
		h.t.Fatal(err)
	}
	return resp
}

const addRendered = addHead + "  sysctls:\n    vm.common: \"1\"\n    vm.worker: \"1\"\n    vm.base: \"1\"\n"

// A machine that joined is taken into the settings with what it holds
// otherwise than the version renders it, Talos's defaults included, in a
// layer of its own; no other part's text changes, and the version covers it
// besides the others.
func TestAJoinedMachineIsTakenIntoTheSettings(t *testing.T) {
	h, add := addHub(t, nil, view.ImportMachine{Rendered: addRendered, RenderedVersion: 1,
		Text: addHead + "  sysctls:\n    vm.common: \"2\"\n    vm.worker: \"1\"\n    vm.own: \"1\"\n"})
	made, ok := add(h.ids[2]).(server.ResolveConfigImport201JSONResponse)
	if !ok {
		t.Fatalf("not added: %#v", add(h.ids[2]))
	}
	row, layers := h.intentRow(), h.layersOf()
	if row.Version != 2 || row.Patches != "machine:\n  sysctls:\n    vm.common: \"1\"\n" || row.Form != core.FormSettings || row.Contract != "1.14" || row.CoversBy != store.CoversImport ||
		made.Body.MachineIds == nil || !slices.Equal(*made.Body.MachineIds, slices.Sorted(slices.Values(h.ids))) {
		t.Errorf("version 2: %+v", row)
	}
	want := "machine:\n  sysctls:\n    vm.common: \"2\"\n    vm.base: !remove\n    vm.own: \"1\"\n"
	if len(layers) != 2 || layers["ly-w"] != "machine:\n  sysctls:\n    vm.worker: \"1\"\n" || layers[h.ids[2]] != want {
		t.Errorf("the layers: %q, want %s's\n%s", layers, h.ids[2], want)
	}
}

// layersOf are the layers' texts, by id, a machine's own by the machine's.
func (h *chosenHub) layersOf() map[string]string {
	h.t.Helper()
	out := map[string]string{}
	if err := h.db.Read(h.ctx, func(q store.Queries) error {
		ls, err := q.ListIntentLayers(h.ctx, "cl-1")
		for _, l := range ls {
			at := l.ID
			for _, id := range h.ids {
				if strings.Contains(l.Target, id) {
					at = id
				}
			}
			out[at] = l.Patches
		}
		return err
	}); err != nil {
		h.t.Fatal(err)
	}
	return out
}

// A machine that holds what reaches it needs no layer, and one that has a
// layer of its own already keeps what it says.
func TestAJoinedMachineWithNothingOfItsOwn(t *testing.T) {
	h, add := addHub(t, nil, view.ImportMachine{Rendered: addRendered, RenderedVersion: 1, Text: addRendered})
	if _, ok := add(h.ids[2]).(server.ResolveConfigImport201JSONResponse); !ok || len(h.layersOf()) != 1 {
		t.Errorf("a machine as rendered: layers %q", h.layersOf())
	}

	h, add = addHub(t, nil, view.ImportMachine{Rendered: addRendered, RenderedVersion: 1, Text: addRendered + "    vm.own: \"1\"\n"})
	h.write(func(q store.Queries) error {
		return q.PutIntentLayer(h.ctx, store.IntentLayer{ID: "ly-3", ClusterID: "cl-1", Target: `{"kind":"machine","machineId":"` + h.ids[2] + `"}`,
			Patches: "machine:\n  sysctls:\n    vm.base: \"1\"\n", SavedByKind: "anonymous", Etag: "e"})
	})
	if _, ok := add(h.ids[2]).(server.ResolveConfigImport201JSONResponse); !ok {
		t.Fatalf("a machine with a layer: %#v", add(h.ids[2]))
	}
	if got, want := h.layersOf()[h.ids[2]], "machine:\n  sysctls:\n    vm.base: \"1\"\n    vm.own: \"1\"\n"; got != want || len(h.layersOf()) != 2 {
		t.Errorf("its layer:\n%s\nwant\n%s", got, want)
	}
}

// A value of the machine's own under a map a broader part replaced whole is
// set inside that map; one the machine lacks there is taken out of it.
func TestAJoinedMachineUnderAMapReplacedWhole(t *testing.T) {
	h, add := addHub(t, func(r *store.ClusterIntent) {
		r.Patches = "machine:\n  nodeLabels: !replace\n    a.example/x: \"1\"\n    b.example/x: \"1\"\n"
	}, view.ImportMachine{RenderedVersion: 1,
		Rendered: addHead + "  sysctls:\n    vm.worker: \"1\"\n  nodeLabels:\n    a.example/x: \"1\"\n    b.example/x: \"1\"\n",
		Text:     addHead + "  sysctls:\n    vm.worker: \"1\"\n  nodeLabels:\n    a.example/x: \"1\"\n    c.example/x: \"1\"\n"})
	if _, ok := add(h.ids[2]).(server.ResolveConfigImport201JSONResponse); !ok {
		t.Fatalf("not added: %#v", add(h.ids[2]))
	}
	if got, want := h.layersOf()[h.ids[2]], "machine:\n  nodeLabels:\n    b.example/x: !remove\n    c.example/x: \"1\"\n"; got != want {
		t.Errorf("its layer:\n%s\nwant\n%s", got, want)
	}
}

// What cannot be taken in is refused by name, and nothing is written.
func TestAJoinedMachineIsRefusedByName(t *testing.T) {
	good := view.ImportMachine{Text: addRendered, Rendered: addRendered, RenderedVersion: 1}
	for name, c := range map[string]struct {
		change func(*store.ClusterIntent)
		third  func(m view.ImportMachine) view.ImportMachine
		add    func(ids []string) []string
		want   server.ConfigImportConflict
	}{
		"covered already": {add: func(ids []string) []string { return ids[:1] }, want: server.ConfigImportConflictMachineCovered},
		"not read":        {add: func([]string) []string { return []string{"m-nowhere"} }, want: server.ConfigImportConflictNotResolved},
		"named twice":     {add: func(ids []string) []string { return []string{ids[2], ids[2]} }, want: server.ConfigImportConflictMachineCovered},
		"covered by keys": {change: func(r *store.ClusterIntent) { r.CoversBy, r.MachineIds = store.CoversMatch, store.NullString(nil) }, want: server.ConfigImportConflictNotResolved},
		"not rendered":    {third: func(m view.ImportMachine) view.ImportMachine { m.Rendered, m.RenderedReason = "", "unknown"; return m }, want: server.ConfigImportConflictNotResolved},
		"an older agent":  {third: func(m view.ImportMachine) view.ImportMachine { m.Rendered = ""; return m }, want: server.ConfigImportConflictNotResolved},
		"too much of its own": {third: func(m view.ImportMachine) view.ImportMachine {
			for i := range 2001 {
				m.Text += fmt.Sprintf("    k%d: \"1\"\n", i)
			}
			return m
		}, want: server.ConfigImportConflictNotResolved},
		"rendered before":    {third: func(m view.ImportMachine) view.ImportMachine { m.RenderedVersion = 9; return m }, want: server.ConfigImportConflictIntentChanged},
		"cannot be compared": {third: func(m view.ImportMachine) view.ImportMachine { m.Rendered = "machine: [\n"; return m }, want: server.ConfigImportConflictNotResolved},
	} {
		t.Run(name, func(t *testing.T) {
			third := good
			if c.third != nil {
				third = c.third(good)
			}
			h, add := addHub(t, c.change, third)
			ids := h.ids[2:]
			if c.add != nil {
				ids = c.add(h.ids)
			}
			p, ok := add(ids...).(server.ResolveConfigImport409ApplicationProblemPlusJSONResponse)
			if !ok || p.Conflict != c.want {
				t.Errorf("%#v, want 409 %s", add(ids...), c.want)
			}
			if row := h.intentRow(); row.Version != 1 || len(h.layersOf()) != 1 {
				t.Errorf("a refusal wrote version %d, layers %q", row.Version, h.layersOf())
			}
		})
	}
}

// The parts that would reach the machine are held to what it holds before
// they are written: a layer of its own already there that gives what the
// machine does not hold is not kept silently.
func TestAJoinedMachineWhoseLayerGivesWhatItDoesNotHold(t *testing.T) {
	h, add := addHub(t, nil, view.ImportMachine{Rendered: addRendered, RenderedVersion: 1, Text: addRendered + "    vm.own: \"1\"\n"})
	h.write(func(q store.Queries) error {
		return q.PutIntentLayer(h.ctx, store.IntentLayer{ID: "ly-3", ClusterID: "cl-1", Target: `{"kind":"machine","machineId":"` + h.ids[2] + `"}`,
			Patches: "machine:\n  sysctls:\n    vm.stale: \"1\"\n", SavedByKind: "anonymous", Etag: "e"})
	})
	p, ok := add(h.ids[2]).(server.ResolveConfigImport409ApplicationProblemPlusJSONResponse)
	if !ok || p.Conflict != server.ConfigImportConflictNotResolved || h.intentRow().Version != 1 {
		t.Errorf("%#v", add(h.ids[2]))
	}
}

// The layer passes the checks of any saved settings: a machine that holds
// what no settings may say is refused, 422, with the place.
func TestAJoinedMachineWhoseValueSettingsMayNotSay(t *testing.T) {
	h, add := addHub(t, nil, view.ImportMachine{Rendered: addRendered, RenderedVersion: 1,
		Text: addRendered + "  ca:\n    crt: bm90IGEga2V5\n"})
	if _, ok := add(h.ids[2]).(server.ResolveConfigImport422ApplicationProblemPlusJSONResponse); !ok || h.intentRow().Version != 1 {
		t.Errorf("%#v", add(h.ids[2]))
	}
}

// An intent that holds a text the hub refuses now is saved again first.
func TestAJoinedMachineBesideATextTheHubRefuses(t *testing.T) {
	h, add := addHub(t, func(r *store.ClusterIntent) { r.Patches = "machine:\n  token: abcdef.0123456789abcdef\n" },
		view.ImportMachine{Text: addRendered, Rendered: addRendered, RenderedVersion: 1})
	if p, ok := add(h.ids[2]).(server.ResolveConfigImport409ApplicationProblemPlusJSONResponse); !ok || p.Conflict != server.ConfigImportConflictNotResolved || h.intentRow().Version != 1 {
		t.Errorf("a text the hub refuses: %#v", add(h.ids[2]))
	}
}

// The plan computes what adding a machine would save and saves nothing;
// the save is bound to the version it names, and a retry with its key gives
// the version it made once, whose text the record does not keep.
func TestAddingAMachineIsPlannedBoundAndReplayed(t *testing.T) {
	h, _ := addHub(t, nil, view.ImportMachine{Rendered: addRendered, RenderedVersion: 1, Text: addRendered + "    vm.own: \"1\"\n"})
	op := auth.WithPrincipal(h.ctx, &auth.Principal{Kind: auth.KindUser, UserID: "us-1", Grants: []auth.Grant{{Role: auth.Operator, Clusters: []string{"cl-1"}}}})
	body := server.ConfigImportResolution{IntentVersion: 1, AddMachines: h.ids[2:]}
	plan, err := h.s.PlanConfigImportResolution(op, server.PlanConfigImportResolutionRequestObject{ClusterId: "cl-1", Id: "ci-1", Body: &body})
	if err != nil {
		t.Fatal(err)
	}
	p, ok := plan.(server.PlanConfigImportResolution200JSONResponse)
	if !ok || p.IntentVersion != 1 || len(p.Parts) == 0 || !strings.Contains(p.Parts[len(p.Parts)-1].Text, "vm.own") {
		t.Fatalf("plan: %#v", plan)
	}
	if h.intentRow().Version != 1 || len(h.layersOf()) != 1 {
		t.Errorf("the plan saved: version %d, layers %q", h.intentRow().Version, h.layersOf())
	}
	send := func(key string, body server.ConfigImportResolution) server.ResolveConfigImportResponseObject {
		t.Helper()
		resp, err := h.s.ResolveConfigImport(op, server.ResolveConfigImportRequestObject{ClusterId: "cl-1", Id: "ci-1", Body: &body, Params: server.ResolveConfigImportParams{IdempotencyKey: &key}})
		if err != nil {
			t.Fatal(err)
		}
		return resp
	}
	stale := body
	stale.IntentVersion = 2
	if p, ok := send("k-stale", stale).(server.ResolveConfigImport409ApplicationProblemPlusJSONResponse); !ok || p.Conflict != server.ConfigImportConflictIntentChanged {
		t.Errorf("bound to another version: %#v", p)
	}
	const key = "k-replay"
	first, ok := send(key, body).(server.ResolveConfigImport201JSONResponse)
	if !ok || first.Body.Version != 2 {
		t.Fatalf("not added in a new version: %#v", first)
	}
	again, ok := send(key, body).(server.ResolveConfigImport201JSONResponse)
	if !ok || again.Body.Version != 2 || again.Body.Patches == nil || first.Body.Patches == nil || *again.Body.Patches != *first.Body.Patches || h.intentRow().Version != 2 {
		t.Errorf("a retry gave %#v, want version 2 as first answered", again)
	}
	h.recordKeepsNoText(op, "resolveConfigImport/cl-1/ci-1", key)
}

// recordKeepsNoText holds the idempotency record of an answer to keeping no
// text of the intent: a retry reads it from the version saved.
func (h *chosenHub) recordKeepsNoText(ctx context.Context, scope, key string) {
	h.t.Helper()
	h.write(func(q store.Queries) error {
		rec, err := q.GetIdempotencyKey(ctx, idemScope(ctx, scope), key)
		if err == nil && strings.Contains(rec.Response, "sysctls") {
			h.t.Errorf("the idempotency record keeps the text: %s", rec.Response)
		}
		return err
	})
}

// A saved import is replayed as first answered, from a record that keeps no
// text.
func TestASavedImportIsReplayedWithoutAKeptText(t *testing.T) {
	h := newChosenHub(t, true, "10.5.0.2", "10.5.0.3")
	var ms []view.ImportMachine
	for i, role := range []string{"controlplane", "worker"} {
		ms = append(ms, view.ImportMachine{ID: h.ids[i], Role: role, Text: addHead + "  sysctls:\n    net.core.somaxconn: \"1024\"\n", Settings: settingsText, Contract: "1.14"})
	}
	h.putReadImport("ci-1", ms)
	// The hub's counter of versions starts where the intent seeded is.
	h.write(func(q store.Queries) error { _, err := q.NextClusterIntentVersion(h.ctx, "cl-1"); return err })
	op := auth.WithPrincipal(h.ctx, &auth.Principal{Kind: auth.KindUser, UserID: "us-1", Grants: []auth.Grant{{Role: auth.Operator, Clusters: []string{"cl-1"}}}})
	key, v := "k-save", int64(1)
	send := func() server.SaveConfigImport201JSONResponse {
		t.Helper()
		resp, err := h.s.SaveConfigImport(op, server.SaveConfigImportRequestObject{ClusterId: "cl-1", Id: "ci-1", Body: &server.ConfigImportSave{IntentVersion: &v},
			Params: server.SaveConfigImportParams{IdempotencyKey: &key}})
		if err != nil {
			t.Fatal(err)
		}
		got, ok := resp.(server.SaveConfigImport201JSONResponse)
		if !ok || got.Body.Patches == nil || *got.Body.Patches != settingsText {
			t.Fatalf("not saved: %#v", resp)
		}
		return got
	}
	first := send()
	h.recordKeepsNoText(op, "saveConfigImport/cl-1/ci-1", key)
	if again := send(); again.Body.Version != first.Body.Version || *again.Body.Patches != *first.Body.Patches {
		t.Errorf("a retry gave version %d, want %d with the same text:\n%s", again.Body.Version, first.Body.Version, *again.Body.Patches)
	}
}
