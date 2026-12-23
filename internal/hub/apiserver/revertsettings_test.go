package apiserver

import (
	"database/sql"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/api/server"
	core "github.com/minosfleet/minosd/internal/intent"
	view "github.com/minosfleet/minosd/internal/intent/intentview"
	"github.com/minosfleet/minosd/internal/store"
)

const (
	settingsBefore = "machine:\n  sysctls:\n    vm.changed: \"1\"\n    vm.same: \"1\"\n"
	settingsAfter  = "machine:\n  sysctls:\n    vm.changed: \"2\"\n    vm.same: \"1\"\n    vm.added: \"1\"\n"
	layerBefore    = "machine:\n  sysctls:\n    vm.layer: \"1\"\n"
	layerAdded     = "machine:\n  sysctls:\n    vm.other: \"1\"\n"
)

// settingsRevertHub is a hub whose settings went from version 2 (a text and
// the layer ly-old) to 3 (another text, ly-old gone, ly-new added), both
// applied to both machines; before is version 2's row as change makes it.
func settingsRevertHub(t *testing.T, change func(h *chosenHub, before *store.ClusterIntent)) (*chosenHub, string) {
	t.Helper()
	return settingsRevertHubOf(t, change, "ly-old", `{"kind":"role","role":"worker"}`)
}

// settingsRevertHubOf is settingsRevertHub with version 2's layer given by
// its id and target.
func settingsRevertHubOf(t *testing.T, change func(h *chosenHub, before *store.ClusterIntent), oldID, oldTarget string) (*chosenHub, string) {
	t.Helper()
	h := newChosenHub(t, true, "10.5.0.2", "10.5.0.3")
	row := func(version int64, text string) store.ClusterIntent {
		return store.ClusterIntent{ClusterID: "cl-1", ID: "in-1", Patches: text, Version: version, Digest: core.Digest(text), Form: string(server.IntentFormSettings), Contract: "1.14",
			SavedByKind: "anonymous", Etag: "e", MachineIds: store.NullString(ptr(`["` + h.ids[0] + `","` + h.ids[1] + `"]`)), CoversBy: store.CoversImport}
	}
	layer := func(id, text string, position int64) store.IntentLayer {
		return store.IntentLayer{ID: id, ClusterID: "cl-1", Target: `{"kind":"role","role":"worker"}`, Patches: text, Position: position, SavedByKind: "anonymous", Etag: "l"}
	}
	applied := func(q store.Queries, id string, version int64, digest string, at time.Time) error {
		return q.InsertApplyRequest(h.ctx, store.ApplyRequest{ID: id, ClusterID: "cl-1", IntentVersion: version, IntentDigest: digest, State: string(server.ApplyDone), RequestedByKind: "anonymous",
			CreatedAt: store.Micros(at), UpdatedAt: store.Micros(at), Machines: `[{"machine":"10.5.0.2","state":"confirmed"},{"machine":"10.5.0.3","state":"confirmed"}]`})
	}
	h.write(func(q store.Queries) error {
		for range 3 {
			if _, err := q.NextClusterIntentVersion(h.ctx, "cl-1"); err != nil {
				return err
			}
		}
		old := layer(oldID, layerBefore, 1)
		old.Target = oldTarget
		if err := q.PutIntentLayer(h.ctx, old); err != nil {
			return err
		}
		before := row(2, settingsBefore)
		if change != nil {
			change(h, &before)
		}
		if err := q.PutClusterIntent(h.ctx, before); err != nil {
			return err
		}
		if err := applied(q, "ar-before", 2, before.Digest, h.clock); err != nil {
			return err
		}
		if _, err := q.DeleteIntentLayer(h.ctx, "cl-1", oldID); err != nil {
			return err
		}
		if err := q.PutIntentLayer(h.ctx, layer("ly-new", layerAdded, 1)); err != nil {
			return err
		}
		after := row(3, settingsAfter)
		if err := q.PutClusterIntent(h.ctx, after); err != nil {
			return err
		}
		return applied(q, "ar-after", 3, after.Digest, h.clock.Add(time.Minute))
	})
	h.clock = h.clock.Add(2 * time.Minute)
	return h, "ar-after"
}

func (h *chosenHub) layersNow() (out []store.IntentLayer) {
	h.t.Helper()
	if err := h.db.Read(h.ctx, func(q store.Queries) (err error) { out, err = q.ListIntentLayers(h.ctx, "cl-1"); return err }); err != nil {
		h.t.Fatal(err)
	}
	return out
}

// A revert of an apply of settings brings the settings before back whole:
// the text and the layers as they were, with no removal and no question,
// under the contract and for the machines the intent has. A dry run says
// the same and writes nothing.
func TestARevertBringsTheSettingsBeforeBack(t *testing.T) {
	h, id := settingsRevertHub(t, nil)
	dry, ok := h.revert(id, true).(server.RevertClusterIntent200JSONResponse)
	if !ok {
		t.Fatalf("the dry run: %#v", h.revert(id, true))
	}
	want := map[string]server.IntentRevertAction{
		`machine.sysctls."vm.changed"`: server.IntentRevertRestores, `machine.sysctls."vm.added"`: server.IntentRevertUnset,
		`machine.sysctls."vm.layer"`: server.IntentRevertRestores, `machine.sysctls."vm.other"`: server.IntentRevertUnset,
	}
	if got := actions(dry.Body); !equalActions(got, want) || dry.Body.EarlierVersion != 2 || dry.Body.RevertedVersion != 3 || dry.Body.Intent != nil {
		t.Errorf("the dry run says %+v", dry.Body)
	}
	if row := h.intentRow(); row.Version != 3 || row.Patches != settingsAfter || h.layersNow()[0].ID != "ly-new" {
		t.Errorf("the dry run wrote: version %d, layers %+v", row.Version, h.layersNow())
	}
	made, ok := h.revert(id, false).(server.RevertClusterIntent200JSONResponse)
	if !ok || made.Body.Intent == nil {
		t.Fatalf("the revert: %#v", made)
	}
	row, layers := h.intentRow(), h.layersNow()
	if row.Version != 4 || row.Patches != settingsBefore || row.Removals != "" || row.Form != string(server.IntentFormSettings) || row.Contract != "1.14" ||
		row.CoversBy != store.CoversImport || !row.MachineIds.Valid {
		t.Errorf("the new version: %+v", row)
	}
	if len(layers) != 1 || layers[0].ID != "ly-old" || layers[0].Patches != layerBefore || layers[0].Target != `{"kind":"role","role":"worker"}` || layers[0].Position != 1 {
		t.Errorf("the layers: %+v", layers)
	}
}

// The version an import saved is what the machines held as they were read:
// the first apply after it is reverted to it, though nothing applied it, and
// a later import counts over an earlier apply. Not when an apply was at work
// since the read began: what was read may not be what they held.
func TestARevertGoesBackToTheVersionImported(t *testing.T) {
	const applied, readSince = "machine:\n  sysctls:\n    net.core.somaxconn: \"2048\"\n", "machine:\n  sysctls:\n    net.core.somaxconn: \"8192\"\n"
	h := newChosenHub(t, true, "10.5.0.2", "10.5.0.3")
	h.write(func(q store.Queries) error { _, err := q.NextClusterIntentVersion(h.ctx, "cl-1"); return err })
	h.s.now = func() time.Time { return h.clock }
	settings := server.IntentFormSettings
	n := 0
	read := func(text string) string {
		n++
		id := "ci-" + strconv.Itoa(n)
		full := "version: v1alpha1\nmachine:\n  type: !kept\n"
		h.putReadImport(id, []view.ImportMachine{
			{ID: h.ids[0], Role: "controlplane", Text: full, Settings: text, Contract: "1.14"},
			{ID: h.ids[1], Role: "worker", Text: full, Settings: text, Contract: "1.14"},
		})
		return id
	}
	save := func(id string) {
		t.Helper()
		version := h.intentRow().Version
		resp, err := h.s.SaveConfigImport(h.ctx, server.SaveConfigImportRequestObject{ClusterId: "cl-1", Id: id,
			Body: &server.ConfigImportSave{Form: &settings, IntentVersion: &version}, Params: server.SaveConfigImportParams{IdempotencyKey: &id}})
		if err != nil {
			t.Fatal(err)
		}
		if _, ok := resp.(server.SaveConfigImport201JSONResponse); !ok {
			t.Fatalf("the save of %s: %#v", id, resp)
		}
	}
	edit := func(text string) {
		t.Helper()
		resp, err := h.s.ReplaceClusterIntent(h.ctx, server.ReplaceClusterIntentRequestObject{ClusterId: "cl-1",
			Params: server.ReplaceClusterIntentParams{IfMatch: h.etag()}, Body: &server.ClusterIntentReplace{Patches: &text}})
		if err != nil {
			t.Fatal(err)
		}
		if _, ok := resp.(server.ReplaceClusterIntent200JSONResponse); !ok {
			t.Fatalf("the edit: %#v", resp)
		}
	}
	// apply is an apply of the current version that ended with both
	// machines confirmed.
	apply := func(id string) string {
		t.Helper()
		h.clock = h.clock.Add(time.Minute)
		at := store.Micros(h.clock)
		row := h.intentRow()
		h.write(func(q store.Queries) error {
			return q.InsertApplyRequest(h.ctx, store.ApplyRequest{ID: id, ClusterID: "cl-1", IntentVersion: row.Version, IntentDigest: row.Digest, State: string(server.ApplyDone), RequestedByKind: "anonymous",
				CreatedAt: at, UpdatedAt: at, SentAt: sql.NullInt64{Int64: at, Valid: true}, EndedAt: sql.NullInt64{Int64: at, Valid: true},
				Machines: `[{"machine":"10.5.0.2","state":"confirmed"},{"machine":"10.5.0.3","state":"confirmed"}]`})
		})
		h.clock = h.clock.Add(time.Minute)
		return id
	}
	goesBack := func(what, id string, want int64) {
		t.Helper()
		resp := h.revert(id, true)
		if ok, is := resp.(server.RevertClusterIntent200JSONResponse); !is || ok.Body.EarlierVersion != want {
			t.Errorf("%s: %#v, want a revert to version %d", what, resp, want)
		}
	}

	save(read(settingsText)) // version 2
	edit(applied)            // version 3
	goesBack("the first apply after an import", apply("ar-3"), 2)

	save(read(readSince)) // version 4
	edit(applied)         // version 5
	goesBack("an apply after a second import", apply("ar-5"), 4)

	late := read(settingsText)
	apply("ar-5-again")
	save(late)      // version 6
	edit(readSince) // version 7
	goesBack("an import read before an apply ended", apply("ar-7"), 5)
}

// The settings before are not saved where they would mean something else, or
// something nobody knows, on a machine: each is refused by name, on a dry
// run too, and nothing is written.
func TestARevertOfSettingsIsRefusedByName(t *testing.T) {
	for name, c := range map[string]struct {
		change func(h *chosenHub, before *store.ClusterIntent)
		want   server.IntentRevertRefusal
	}{
		"patches before": {func(_ *chosenHub, b *store.ClusterIntent) {
			b.Form, b.Contract, b.MachineIds, b.CoversBy = string(server.IntentFormPatches), "", store.NullString(nil), ""
		}, server.IntentRevertRefusedOtherForm},
		"another contract": {func(_ *chosenHub, b *store.ClusterIntent) { b.Contract = "1.13" }, server.IntentRevertRefusedOtherContract},
		"a machine it did not cover": {func(h *chosenHub, b *store.ClusterIntent) {
			b.MachineIds = store.NullString(ptr(`["` + h.ids[0] + `"]`))
		}, server.IntentRevertRefusedOtherMachines},
		"covered by a description": {func(_ *chosenHub, b *store.ClusterIntent) {
			b.MachineIds, b.CoversBy, b.Members = store.NullString(nil), store.CoversMatch, `[]`
		}, server.IntentRevertRefusedOtherMachines},
		"a text refused now": {func(_ *chosenHub, b *store.ClusterIntent) { b.Patches = "machine:\n  token: abc\n" }, server.IntentRevertRefusedUnreadable},
	} {
		t.Run(name, func(t *testing.T) {
			h, id := settingsRevertHub(t, c.change)
			for _, dry := range []bool{true, false} {
				p, ok := h.revert(id, dry).(server.RevertClusterIntent409ApplicationProblemPlusJSONResponse)
				if !ok || p.RevertRefusal == nil || *p.RevertRefusal != c.want {
					t.Errorf("dry run %v: %#v, want 409 %s", dry, h.revert(id, dry), c.want)
				}
			}
			if row, layers := h.intentRow(), h.layersNow(); row.Version != 3 || len(layers) != 1 || layers[0].ID != "ly-new" {
				t.Errorf("a refused revert wrote: version %d, layers %+v", row.Version, layers)
			}
		})
	}
	// The layer kept, but for other machines since.
	h, id := settingsRevertHubOf(t, nil, "ly-new", `{"kind":"role","role":"controlplane"}`)
	for _, dry := range []bool{true, false} {
		p, ok := h.revert(id, dry).(server.RevertClusterIntent409ApplicationProblemPlusJSONResponse)
		if !ok || p.RevertRefusal == nil || *p.RevertRefusal != server.IntentRevertRefusedTargetChanged || p.LayerId == nil || *p.LayerId != "ly-new" {
			t.Errorf("a layer for other machines, dry run %v: %#v", dry, h.revert(id, dry))
		}
	}
	if row := h.intentRow(); row.Version != 3 {
		t.Errorf("a refused revert wrote version %d", row.Version)
	}
	h, id = settingsRevertHub(t, nil)
	p, ok := h.revert(id, true, server.IntentRevertChoice{Document: "v1alpha1", Path: `machine.sysctls."vm.added"`, Action: server.IntentRevertLeave}).(server.RevertClusterIntent422ApplicationProblemPlusJSONResponse)
	if !ok || *p.RevertRefusal != server.IntentRevertRefusedChoiceNotAsked {
		t.Errorf("a choice: %#v", p)
	}
}

// A machine that left the cluster's coverage since is no reason to refuse:
// the new version covers what the current one does.
func TestARevertOfSettingsKeepsTheCoverage(t *testing.T) {
	h, id := settingsRevertHub(t, func(h *chosenHub, b *store.ClusterIntent) {
		b.MachineIds = store.NullString(ptr(`["m-gone","` + h.ids[0] + `","` + h.ids[1] + `"]`))
	})
	if _, ok := h.revert(id, false).(server.RevertClusterIntent200JSONResponse); !ok {
		t.Fatalf("refused: %#v", h.revert(id, false))
	}
	if ids, err := coveredIDs(h.intentRow().MachineIds.String); err != nil || slices.Contains(ids, "m-gone") || len(ids) != 2 {
		t.Errorf("the new version covers %v (%v)", ids, err)
	}
}
