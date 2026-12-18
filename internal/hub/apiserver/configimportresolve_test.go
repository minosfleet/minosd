package apiserver

import (
	"context"
	"database/sql"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/auth"
	core "github.com/minosfleet/minosd/internal/intent"
	intent "github.com/minosfleet/minosd/internal/intent/intentview"
	"github.com/minosfleet/minosd/internal/intent/wholeimport"
	"github.com/minosfleet/minosd/internal/store"
)

// resolveStand is a cluster of four machines whose intent of the whole
// form covers the first three, an import that read all four, and a
// current comparison of each.
type resolveStand struct {
	*chosenHub
	set   intentSet
	reads [4]string
}

const resolveHead = "version: v1alpha1\nmachine:\n  type: !kept\n  token: !kept\n"

func newResolveStand(t *testing.T, text string, reads [4]string, reported ...int) *resolveStand {
	h := newChosenHub(t, true, "10.5.0.2", "10.5.0.3", "10.5.0.4", "10.5.0.5")
	st := &resolveStand{chosenHub: h}
	covers, err := json.Marshal(h.ids[:3])
	if err != nil {
		t.Fatal(err)
	}
	h.write(func(q store.Queries) (err error) {
		// Numbered as the hub numbers a save, so the next version is 2.
		if _, err := q.NextClusterIntentVersion(h.ctx, "cl-1"); err != nil {
			return err
		}
		if err := q.PutClusterIntent(h.ctx, store.ClusterIntent{ClusterID: "cl-1", ID: "in-1", Patches: text, Version: 1, Digest: core.Digest(text), Form: "whole",
			SavedByKind: "anonymous", Etag: "e2", MachineIds: sql.NullString{String: string(covers), Valid: true}}); err != nil {
			return err
		}
		var ms []intent.ImportMachine
		for i, r := range reads {
			ms = append(ms, intent.ImportMachine{ID: h.ids[i], Role: "worker", Text: r})
		}
		reading, err := json.Marshal(intent.ImportReading{Machines: ms})
		if err != nil {
			return err
		}
		if err := q.InsertConfigImport(h.ctx, store.ConfigImport{ID: "ci-1", ClusterID: "cl-1", State: string(server.ConfigImportStateReady), Machines: "[]",
			RequestedByKind: "anonymous", CreatedAt: store.Micros(h.clock), ReadAt: sql.NullInt64{Int64: store.Micros(h.clock), Valid: true},
			ExpiresAt: sql.NullInt64{Int64: store.Micros(h.clock.Add(time.Hour)), Valid: true}, Reading: sql.NullString{String: string(reading), Valid: true}}); err != nil {
			return err
		}
		st.set, _, err = readIntentSet(h.ctx, q, "cl-1")
		return err
	})
	if reported == nil {
		reported = []int{0, 1, 2, 3}
	}
	st.reads = reads
	st.compare(reported...)
	return st
}

// compare writes the comparison of each machine named, as its agent would
// make it: the parts that reach it (the text, then its own layer) rendered
// and compared with its read.
func (st *resolveStand) compare(machines ...int) {
	st.t.Helper()
	st.write(func(q store.Queries) (err error) { st.set, _, err = readIntentSet(st.ctx, q, "cl-1"); return err })
	for _, i := range machines {
		id := st.ids[i]
		layers := []wholeimport.Layer{{Name: "", Text: st.set.Patches}}
		for _, l := range st.set.layers {
			if m, _, err := st.set.machineOf(l); err == nil && m == id {
				layers = append(layers, wholeimport.Layer{Name: l.ID, Text: l.Patches})
			}
		}
		rd, err := wholeimport.Render(layers)
		if err != nil {
			st.t.Fatal(err)
		}
		diffs, err := wholeimport.Compare(rd, st.reads[i])
		if err != nil {
			st.t.Fatal(err)
		}
		entries := []server.IntentPathResult{}
		for _, d := range diffs {
			e := server.IntentPathResult{Document: d.Path.Document, Path: d.Path.Path, State: server.IntentPathState(d.State)}
			if d.Layer != "" {
				e.LayerId = ptr(d.Layer)
			}
			entries = append(entries, e)
		}
		paths, err := json.Marshal(entries)
		if err != nil {
			st.t.Fatal(err)
		}
		st.write(func(q store.Queries) error {
			in := reportIn{clusterID: "cl-1", machineID: id, version: st.set.Version, digest: st.set.digest, talos: "v1.14.5", whole: true}
			_, _, err := writeReport(st.ctx, q, in, string(paths), st.clock)
			return err
		})
	}
}

func (st *resolveStand) op() context.Context {
	return auth.WithPrincipal(st.ctx, &auth.Principal{Kind: auth.KindUser, UserID: "us-1", Grants: []auth.Grant{{Role: auth.Operator, Clusters: []string{"cl-1"}}}})
}

func (st *resolveStand) resolve(ctx context.Context, body server.ConfigImportResolution) server.ResolveConfigImportResponseObject {
	st.t.Helper()
	key := "k-" + time.Now().Format("150405.000000000")
	resp, err := st.s.ResolveConfigImport(ctx, server.ResolveConfigImportRequestObject{ClusterId: "cl-1", Id: "ci-1", Body: &body,
		Params: server.ResolveConfigImportParams{IdempotencyKey: &key}})
	if err != nil {
		st.t.Fatal(err)
	}
	return resp
}

// parts are the intent's text and its layers' texts by the machine they
// are for ("" for the text), after a resolution.
func (st *resolveStand) parts() (map[string]string, []string) {
	st.t.Helper()
	out := map[string]string{}
	var covers []string
	st.write(func(q store.Queries) error {
		set, _, err := readIntentSet(st.ctx, q, "cl-1")
		if err != nil {
			return err
		}
		out[""] = set.Patches
		for _, l := range set.layers {
			m, _, err := set.machineOf(l)
			if err != nil {
				return err
			}
			out[m] = l.Patches
		}
		covers = coveredMachines(set.MachineIds)
		return nil
	})
	return out, covers
}

func take(doc, path string, ids ...string) server.ConfigImportTake {
	return server.ConfigImportTake{Document: doc, Path: path, MachineIds: ids}
}

func refusedAs(t *testing.T, resp server.ResolveConfigImportResponseObject, want server.ConfigImportConflict) {
	t.Helper()
	p, ok := resp.(server.ResolveConfigImport409ApplicationProblemPlusJSONResponse)
	if !ok || p.Conflict != want {
		t.Errorf("want 409 %s, got %#v", want, resp)
	}
}

func TestAResolutionTakesAValueIntoThePartThatSetIt(t *testing.T) {
	text := resolveHead + "  sysctls:\n    a: \"2\"\n    gone: \"5\"\n"
	same := resolveHead + "  sysctls:\n    a: \"1\"\n"
	st := newResolveStand(t, text, [4]string{same, same, same, same})
	a, b, c := st.ids[0], st.ids[1], st.ids[2]
	if _, ok := st.resolve(auth.WithPrincipal(st.ctx, &auth.Principal{Kind: auth.KindUser, UserID: "us-1", Grants: []auth.Grant{{Role: auth.Viewer, Clusters: []string{"cl-1"}}}}),
		server.ConfigImportResolution{IntentVersion: 1, Take: &[]server.ConfigImportTake{take("v1alpha1", "machine.sysctls.a", a)}}).(server.ResolveConfigImport403ApplicationProblemPlusJSONResponse); !ok {
		t.Error("a viewer resolves")
	}
	refusedAs(t, st.resolve(st.op(), server.ConfigImportResolution{IntentVersion: 7, Take: &[]server.ConfigImportTake{take("v1alpha1", "machine.sysctls.a", a)}}), server.ConfigImportConflictIntentChanged)
	refusedAs(t, st.resolve(st.op(), server.ConfigImportResolution{IntentVersion: 1, Take: &[]server.ConfigImportTake{take("v1alpha1", "machine.sysctls.nope", a)}}), server.ConfigImportConflictNotADifference)
	// The value every covered machine holds goes into the text that set
	// it; a field none holds goes from it.
	resp := st.resolve(st.op(), server.ConfigImportResolution{IntentVersion: 1, Take: &[]server.ConfigImportTake{
		take("v1alpha1", "machine.sysctls.a", a, b, c), take("v1alpha1", "machine.sysctls.gone", a, b, c)}})
	if _, ok := resp.(server.ResolveConfigImport201JSONResponse); !ok {
		t.Fatalf("not resolved: %#v", resp)
	}
	parts, covers := st.parts()
	if parts[""] != same || len(parts) != 1 || len(covers) != 3 {
		t.Errorf("the text after: %q, parts %v, covers %v", parts[""], parts, covers)
	}
}

func TestAResolutionForSomeMachinesUsesTheirOwnLayers(t *testing.T) {
	text := resolveHead + "  sysctls:\n    a: \"2\"\n"
	changed := resolveHead + "  sysctls:\n    a: \"1\"\n"
	doc := "---\napiVersion: v1alpha1\nkind: TimeSyncConfig\nenabled: false\n"
	st := newResolveStand(t, text, [4]string{changed, text, changed + doc, text})
	a, c := st.ids[0], st.ids[2]
	resp := st.resolve(st.op(), server.ConfigImportResolution{IntentVersion: 1, Take: &[]server.ConfigImportTake{
		take("v1alpha1", "machine.sysctls.a", a), take("TimeSyncConfig", "", c)}})
	if _, ok := resp.(server.ResolveConfigImport201JSONResponse); !ok {
		t.Fatalf("not resolved: %#v", resp)
	}
	parts, _ := st.parts()
	if parts[""] != text {
		t.Errorf("the text changed: %q", parts[""])
	}
	if parts[a] != "version: v1alpha1\nmachine:\n  sysctls:\n    a: \"1\"\n" {
		t.Errorf("machine a's layer: %q", parts[a])
	}
	if parts[c] != strings.TrimPrefix(doc, "---\n") {
		t.Errorf("machine c's layer: %q", parts[c])
	}
}

// A machine's own layer whose last field the machine no longer holds is
// left with nothing by the resolution: the layer goes, so the version
// holds no part the hub refuses.
func TestAResolutionThatEmptiesALayerDeletesIt(t *testing.T) {
	text := resolveHead + "  sysctls:\n    a: \"1\"\n"
	st := newResolveStand(t, text, [4]string{text, text, text, text})
	a := st.ids[0]
	st.write(func(q store.Queries) error {
		target, bad := intent.ReadTarget(machineTarget(a))
		if bad != "" {
			t.Fatal(bad)
		}
		return q.PutIntentLayer(st.ctx, store.IntentLayer{ID: "ly-own", ClusterID: "cl-1", Target: target.JSON,
			Patches: "version: v1alpha1\nmachine:\n  sysctls:\n    x: \"9\"\n", SavedByKind: "anonymous", Etag: "e-own"})
	})
	st.compare(0, 1, 2, 3)
	if parts, _ := st.parts(); parts[a] == "" {
		t.Fatalf("the stand has no layer for the machine: %v", parts)
	}
	resp := st.resolve(st.op(), server.ConfigImportResolution{IntentVersion: 1, Take: &[]server.ConfigImportTake{take("v1alpha1", "machine.sysctls.x", a)}})
	if _, ok := resp.(server.ResolveConfigImport201JSONResponse); !ok {
		t.Fatalf("not resolved: %#v", resp)
	}
	parts, _ := st.parts()
	if _, kept := parts[a]; kept || len(parts) != 1 || parts[""] != text {
		t.Errorf("parts after the layer was emptied: %q", parts)
	}
}

func TestAResolutionLeavesBroadPartsWhenAMachineIsNotCompared(t *testing.T) {
	text := resolveHead + "  sysctls:\n    a: \"2\"\n"
	changed := resolveHead + "  sysctls:\n    a: \"1\"\n"
	// The third covered machine has no comparison: the text may reach it
	// as the hub cannot see, so it is not edited for the others.
	st := newResolveStand(t, text, [4]string{changed, changed, changed, text}, 0, 1, 3)
	a, b, c := st.ids[0], st.ids[1], st.ids[2]
	refusedAs(t, st.resolve(st.op(), server.ConfigImportResolution{IntentVersion: 1, Take: &[]server.ConfigImportTake{take("v1alpha1", "machine.sysctls.a", a, b, c)}}), server.ConfigImportConflictNotADifference)
	resp := st.resolve(st.op(), server.ConfigImportResolution{IntentVersion: 1, Take: &[]server.ConfigImportTake{take("v1alpha1", "machine.sysctls.a", a, b)}})
	if _, ok := resp.(server.ResolveConfigImport201JSONResponse); !ok {
		t.Fatalf("not resolved: %#v", resp)
	}
	parts, _ := st.parts()
	if parts[""] != text || parts[a] == "" || parts[b] == "" || parts[c] != "" {
		t.Errorf("parts: %v", parts)
	}
}

func TestAResolutionAddsAMachineWithItsOwnValues(t *testing.T) {
	text := resolveHead + "  sysctls:\n    a: \"2\"\n"
	own := resolveHead + "  sysctls:\n    a: \"2\"\n    mine: \"1\"\n  network:\n    hostname: w-3\n"
	st := newResolveStand(t, text, [4]string{text, text, text, own})
	joined := st.ids[3]
	refusedAs(t, st.resolve(st.op(), server.ConfigImportResolution{IntentVersion: 1, AddMachines: &[]string{st.ids[0]}}), server.ConfigImportConflictMachineCovered)
	resp := st.resolve(st.op(), server.ConfigImportResolution{IntentVersion: 1, AddMachines: &[]string{joined}})
	if _, ok := resp.(server.ResolveConfigImport201JSONResponse); !ok {
		t.Fatalf("not resolved: %#v", resp)
	}
	parts, covers := st.parts()
	if parts[""] != text || !slices.Contains(covers, joined) || len(covers) != 4 {
		t.Errorf("the text %q, covers %v", parts[""], covers)
	}
	if !strings.Contains(parts[joined], "mine: \"1\"") || !strings.Contains(parts[joined], "hostname: w-3") || strings.Contains(parts[joined], "a: \"2\"") {
		t.Errorf("the new machine's layer holds its own values only: %q", parts[joined])
	}
}

// A field a machine no longer holds, set by its own layer over the text:
// taking it out of the layer would show the text's value, so the layer
// writes the removal instead. Every edit is judged by rendering.
func TestAResolutionJudgesAnEditByRendering(t *testing.T) {
	text := resolveHead + "  sysctls:\n    x: \"1\"\n"
	without := resolveHead + "  sysctls: {}\n"
	st := newResolveStand(t, text, [4]string{without, text, text, text})
	a := st.ids[0]
	st.write(func(q store.Queries) error {
		return q.PutIntentLayer(st.ctx, store.IntentLayer{ID: "ly-a", ClusterID: "cl-1", Target: `{"kind":"machine","machineId":"` + a + `"}`,
			Patches: "version: v1alpha1\nmachine:\n  sysctls:\n    x: \"2\"\n", SavedByKind: "anonymous", Etag: "e"})
	})
	// The layer is part of the version now: compared again.
	st.compare(0, 1, 2, 3)
	resp := st.resolve(st.op(), server.ConfigImportResolution{IntentVersion: 1, Take: &[]server.ConfigImportTake{take("v1alpha1", "machine.sysctls.x", a)}})
	if _, ok := resp.(server.ResolveConfigImport201JSONResponse); !ok {
		t.Fatalf("not resolved: %#v", resp)
	}
	parts, _ := st.parts()
	if parts[""] != text || parts[a] != "version: v1alpha1\nmachine:\n  sysctls:\n    x:\n      $patch: delete\n" {
		t.Errorf("parts: %v", parts)
	}
}

// A machine whose comparison no longer names the read's differences
// changed since the read: a value taken from the read would not be its
// own, so naming it is refused, and an added one likewise.
func TestAResolutionRefusesAMachineThatChangedSinceTheRead(t *testing.T) {
	text := resolveHead + "  sysctls:\n    a: \"2\"\n"
	other := resolveHead + "  sysctls:\n    a: \"1\"\n"
	st := newResolveStand(t, text, [4]string{other, text, text, other})
	a, d := st.ids[0], st.ids[3]
	// The machines now hold the text's value: their agents said so.
	st.reads[0], st.reads[3] = text, text
	st.compare(0, 3)
	st.reads[0], st.reads[3] = other, other
	refusedAs(t, st.resolve(st.op(), server.ConfigImportResolution{IntentVersion: 1, Take: &[]server.ConfigImportTake{take("v1alpha1", "machine.sysctls.a", a)}}), server.ConfigImportConflictMachineChanged)
	refusedAs(t, st.resolve(st.op(), server.ConfigImportResolution{IntentVersion: 1, AddMachines: &[]string{d}}), server.ConfigImportConflictMachineChanged)
}

// The plan computes what a resolution would save and saves nothing; the
// resolution is bound to the version it names, and a retry with its key
// gives the version it made once.
func TestAResolutionIsPlannedBoundAndReplayed(t *testing.T) {
	text := resolveHead + "  sysctls:\n    a: \"2\"\n"
	same := resolveHead + "  sysctls:\n    a: \"1\"\n"
	st := newResolveStand(t, text, [4]string{same, same, same, same})
	body := server.ConfigImportResolution{IntentVersion: 1, Take: &[]server.ConfigImportTake{take("v1alpha1", "machine.sysctls.a", st.ids[:3]...)}}
	plan, err := st.s.PlanConfigImportResolution(st.op(), server.PlanConfigImportResolutionRequestObject{ClusterId: "cl-1", Id: "ci-1", Body: &body})
	if err != nil {
		t.Fatal(err)
	}
	p, ok := plan.(server.PlanConfigImportResolution200JSONResponse)
	if !ok || len(p.Parts) != 1 || p.Parts[0].Text != same || p.IntentVersion != 1 {
		t.Fatalf("plan: %#v", plan)
	}
	if parts, _ := st.parts(); parts[""] != text {
		t.Errorf("the plan saved: %q", parts[""])
	}
	stale := body
	stale.IntentVersion = 2
	refusedAs(t, st.resolve(st.op(), stale), server.ConfigImportConflictIntentChanged)
	key := "k-replay"
	send := func() server.ResolveConfigImportResponseObject {
		resp, err := st.s.ResolveConfigImport(st.op(), server.ResolveConfigImportRequestObject{ClusterId: "cl-1", Id: "ci-1", Body: &body, Params: server.ResolveConfigImportParams{IdempotencyKey: &key}})
		if err != nil {
			t.Fatal(err)
		}
		return resp
	}
	first, ok := send().(server.ResolveConfigImport201JSONResponse)
	if !ok || first.Body.Version != 2 {
		t.Fatalf("not resolved to a new version: %#v", first)
	}
	again, ok := send().(server.ResolveConfigImport201JSONResponse)
	if !ok || again.Body.Version != first.Body.Version {
		t.Errorf("a retry gave %#v, want version %d", again, first.Body.Version)
	}
	// The record keeps no text; the retry reads it from the version saved.
	st.write(func(q store.Queries) error {
		rec, err := q.GetIdempotencyKey(st.ctx, idemScope(st.op(), "resolveConfigImport/cl-1/ci-1"), key)
		if err == nil && strings.Contains(rec.Response, "sysctls") {
			t.Errorf("the idempotency record keeps the text: %s", rec.Response)
		}
		return err
	})
	if first.Body.Patches == nil || again.Body.Patches == nil || *again.Body.Patches != same || *first.Body.Patches != same {
		t.Errorf("the text answered: first %v, retry %v", first.Body.Patches, again.Body.Patches)
	}
	if parts, _ := st.parts(); parts[""] != same {
		t.Errorf("the text after the resolution: %q", parts[""])
	}
}

// A take for every covered machine and an added machine in one request:
// the added machine is held to its read against the text as saved, not
// the text the take edited.
func TestAResolutionTakesAndAddsInOneRequest(t *testing.T) {
	text := resolveHead + "  sysctls:\n    a: \"2\"\n"
	same := resolveHead + "  sysctls:\n    a: \"1\"\n"
	st := newResolveStand(t, text, [4]string{same, same, same, same})
	resp := st.resolve(st.op(), server.ConfigImportResolution{IntentVersion: 1,
		Take: &[]server.ConfigImportTake{take("v1alpha1", "machine.sysctls.a", st.ids[:3]...)}, AddMachines: &[]string{st.ids[3]}})
	if _, ok := resp.(server.ResolveConfigImport201JSONResponse); !ok {
		t.Fatalf("not resolved: %#v", resp)
	}
	parts, covers := st.parts()
	if parts[""] != same || len(covers) != 4 {
		t.Errorf("text %q, covers %v", parts[""], covers)
	}
}

// A saved import's idempotency record keeps no text: a retry reads it
// from the version saved.
func TestASavedImportIsReplayedWithoutAKeptText(t *testing.T) {
	text := resolveHead + "  sysctls:\n    a: \"2\"\n"
	same := resolveHead + "  sysctls:\n    a: \"1\"\n"
	st := newResolveStand(t, text, [4]string{same, same, same, same})
	key, v := "k-save", int64(1)
	send := func() server.SaveConfigImport201JSONResponse {
		t.Helper()
		resp, err := st.s.SaveConfigImport(st.op(), server.SaveConfigImportRequestObject{ClusterId: "cl-1", Id: "ci-1", Body: &server.ConfigImportSave{IntentVersion: &v},
			Params: server.SaveConfigImportParams{IdempotencyKey: &key}})
		if err != nil {
			t.Fatal(err)
		}
		got, ok := resp.(server.SaveConfigImport201JSONResponse)
		if !ok {
			t.Fatalf("not saved: %#v", resp)
		}
		return got
	}
	first := send()
	if first.Body.Patches == nil || !strings.Contains(*first.Body.Patches, "sysctls") {
		t.Fatalf("the text saved: %v", first.Body.Patches)
	}
	st.write(func(q store.Queries) error {
		rec, err := q.GetIdempotencyKey(st.ctx, idemScope(st.op(), "saveConfigImport/cl-1/ci-1"), key)
		if err == nil && strings.Contains(rec.Response, "sysctls") {
			t.Errorf("the idempotency record keeps the text: %s", rec.Response)
		}
		return err
	})
	if again := send(); again.Body.Version != first.Body.Version || again.Body.Patches == nil || *again.Body.Patches != *first.Body.Patches {
		t.Errorf("a retry gave %#v, want %#v", again.Body, first.Body)
	}
}
