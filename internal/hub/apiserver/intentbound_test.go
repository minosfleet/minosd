package apiserver

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"strings"
	"testing"

	"google.golang.org/protobuf/proto"

	"github.com/minosfleet/minosd/internal/api/server"
	core "github.com/minosfleet/minosd/internal/intent"
	intent "github.com/minosfleet/minosd/internal/intent/intentview"
	"github.com/minosfleet/minosd/internal/intent/wholeimport"
	"github.com/minosfleet/minosd/internal/link/intentanswer"
	"github.com/minosfleet/minosd/internal/link/linkv1alpha1"
	"github.com/minosfleet/minosd/internal/store"
)

// boundNow is the bound of the cluster's intent as the hub keeps it now,
// counted as a save counts it.
func boundNow(t *testing.T, db store.Store, clusterID string) int {
	t.Helper()
	var b int
	if err := db.Read(context.Background(), func(q store.Queries) error {
		set, found, err := readIntentSet(context.Background(), q, clusterID)
		if err != nil || !found {
			return err
		}
		out, _, err := set.linkSet(nil)
		if err != nil {
			return err
		}
		b = intentanswer.Bound(out)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return b
}

// linkAnswer is the cluster's intent as the link would give it now.
func linkAnswer(t *testing.T, db store.Store, clusterID string) *linkv1alpha1.ClusterIntent {
	t.Helper()
	var in *linkv1alpha1.ClusterIntent
	if err := db.Read(context.Background(), func(q store.Queries) (err error) {
		in, _, _, err = LinkIntent(context.Background(), q, clusterID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return in
}

// padded is a valid layer text of n bytes of comment and one label.
func padded(n int) string {
	return strings.Repeat("#", n) + "\n" + layerLabel("example.com/pad", "1")
}

// big60 is a layer text of 60 KiB.
func big60(name string) string {
	return strings.Repeat("#\n", 30*1024) + layerLabel("example.com/"+name, "1")
}

// tooLargeProblem says whether a 409's problem is the one of a write past
// the agent's read.
func tooLargeProblem(p server.Problem) bool {
	return p.Type != nil && *p.Type == intentTooLargeType && p.Detail != nil && strings.Contains(*p.Detail, "deleting a layer")
}

// fitTo replaces the layer with a padded text until the intent's bound is
// want, and gives the padding and the layer's etag. A replace past the
// bound is refused, and a shorter one is tried.
func fitTo(t *testing.T, s *Server, db store.Store, clusterID string, l server.IntentLayer, want int) (int, string) {
	t.Helper()
	cur, etag := 1000, l.Etag
	for range 40 {
		b := boundNow(t, db, clusterID)
		if b == want {
			return cur, etag
		}
		next := cur + want - b
		for ; next != cur; next-- {
			w := server.IntentLayerWrite{Target: l.Target, Patches: padded(next)}
			resp, err := s.ReplaceIntentLayer(context.Background(), server.ReplaceIntentLayerRequestObject{ClusterId: clusterID, LayerId: l.Id,
				Params: server.ReplaceIntentLayerParams{IfMatch: quoteETag(etag)}, Body: &w})
			if err != nil {
				t.Fatal(err)
			}
			if ok, isOK := resp.(server.ReplaceIntentLayer200JSONResponse); isOK {
				cur, etag = next, ok.Body.Etag
				break
			}
			if _, refused := resp.(server.ReplaceIntentLayer409ApplicationProblemPlusJSONResponse); !refused {
				t.Fatalf("a replace of %d bytes: %#v", next, resp)
			}
		}
		if next == cur && boundNow(t, db, clusterID) != want {
			break
		}
	}
	t.Fatalf("the intent's bound is %d, not %d", boundNow(t, db, clusterID), want)
	return 0, ""
}

// At the bound an intent is kept and served whole; one byte more is
// refused, and the intent stays as it was.
func TestAnIntentAtTheBoundIsKeptAndOneByteMoreIsNot(t *testing.T) {
	s, db := layersHub(t)
	for _, n := range []string{"a", "b", "c", "d"} {
		hubLayer(t, s, "cl-1", server.IntentLayerWrite{Target: hubTarget(t, "role", "worker"), Patches: big60(n)})
	}
	last := hubLayer(t, s, "cl-1", server.IntentLayerWrite{Target: hubTarget(t, "role", "worker"), Patches: padded(1000)})
	pad, etag := fitTo(t, s, db, "cl-1", last, intentanswer.MaxBytes)
	if in := linkAnswer(t, db, "cl-1"); in == nil || intentanswer.Size(in) > intentanswer.MaxBytes {
		t.Fatalf("an intent at the bound is not served within it: %v", in == nil)
	}
	before := hubIntent(t, s, "cl-1")
	w := server.IntentLayerWrite{Target: last.Target, Patches: padded(pad + 1)}
	resp, err := s.ReplaceIntentLayer(context.Background(), server.ReplaceIntentLayerRequestObject{ClusterId: "cl-1", LayerId: last.Id,
		Params: server.ReplaceIntentLayerParams{IfMatch: quoteETag(etag)}, Body: &w})
	if err != nil {
		t.Fatal(err)
	}
	p, ok := resp.(server.ReplaceIntentLayer409ApplicationProblemPlusJSONResponse)
	if !ok || !tooLargeProblem(server.Problem(p)) {
		t.Fatalf("one byte past the bound: %#v", resp)
	}
	if now := hubIntent(t, s, "cl-1"); now.Version != before.Version || boundNow(t, db, "cl-1") != intentanswer.MaxBytes {
		t.Errorf("a refused write changed the intent: version %d, was %d", now.Version, before.Version)
	}
}

// An intent an earlier hub kept past the bound is made smaller by deleting
// its layers: each delete is taken and gives a new version, also while the
// intent is still past the bound, and the link gives it once it fits.
func TestALayersDeleteIsTakenOnAnIntentPastTheBound(t *testing.T) {
	s, db := layersHub(t)
	var ids []string
	for _, n := range []string{"a", "b", "c", "d"} {
		ids = append(ids, hubLayer(t, s, "cl-1", server.IntentLayerWrite{Target: hubTarget(t, "role", "worker"), Patches: big60(n)}).Id)
	}
	if err := db.Write(context.Background(), func(q store.Queries) error {
		for _, id := range []string{"ly-p1", "ly-p2"} {
			if err := q.PutIntentLayer(context.Background(), store.IntentLayer{ID: id, ClusterID: "cl-1", Target: `{"kind":"role","role":"worker"}`,
				Patches: big60(id), SavedByKind: "anonymous", Etag: "e"}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if b := boundNow(t, db, "cl-1"); b <= intentanswer.MaxBytes {
		t.Fatalf("the planted intent is within the bound: %d", b)
	}
	for i, id := range ids[:2] {
		before := hubIntent(t, s, "cl-1")
		resp, err := s.DeleteIntentLayer(context.Background(), server.DeleteIntentLayerRequestObject{ClusterId: "cl-1", LayerId: id})
		if err != nil {
			t.Fatalf("delete %d: %v", i, err)
		}
		if _, ok := resp.(server.DeleteIntentLayer204Response); !ok {
			t.Fatalf("delete %d: %#v", i, resp)
		}
		if now := hubIntent(t, s, "cl-1"); now.Version != before.Version+1 {
			t.Errorf("delete %d gave version %d, was %d", i, now.Version, before.Version)
		}
		past := boundNow(t, db, "cl-1") > intentanswer.MaxBytes
		if in := linkAnswer(t, db, "cl-1"); past != (intentanswer.Size(in) > intentanswer.MaxBytes) {
			t.Errorf("delete %d: past the bound %v, the link's answer %d bytes", i, past, intentanswer.Size(in))
		}
		if want := i == 0; past != want {
			t.Errorf("delete %d: past the bound %v, want %v", i, past, want)
		}
	}
}

// bigRead is a machine's read of the whole form with a value of n bytes.
func bigRead(n int, extra string) string {
	return resolveHead + "  sysctls:\n    a: \"" + strings.Repeat("x", n) + "\"\n" + extra
}

// The import's proposal is held to the agent's read as its save counts
// it, and a save of an import whose proposal passes it (read by an
// earlier hub) is refused with 409 tooLarge.
func TestAnImportIsHeldToTheAgentsReadAsItsSaveCountsIt(t *testing.T) {
	small := bigRead(100<<10, "")
	st := newResolveStand(t, small, [4]string{small, small, small, small})
	var bound int
	st.write(func(q store.Queries) error {
		row, err := q.GetConfigImport(st.ctx, "cl-1", "ci-1")
		if err != nil {
			return err
		}
		prop, err := proposeFrom(row, ptr(server.IntentFormWhole))
		if err != nil {
			return err
		}
		bound = intentanswer.Bound(proposalAnswer(prop.parts))
		return nil
	})
	key := "k-save"
	resp, err := st.s.SaveConfigImport(st.op(), server.SaveConfigImportRequestObject{ClusterId: "cl-1", Id: "ci-1",
		Params: server.SaveConfigImportParams{IdempotencyKey: &key}, Body: &server.ConfigImportSave{IntentVersion: ptr(int64(1))}})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := resp.(server.SaveConfigImport201JSONResponse); !ok {
		t.Fatalf("the save: %#v", resp)
	}
	if saved := boundNow(t, st.db, "cl-1"); saved != bound {
		t.Errorf("the proposal counts %d bytes, its save %d", bound, saved)
	}

	large := bigRead(270<<10, "")
	st = newResolveStand(t, small, [4]string{large, large, large, large})
	resp, err = st.s.SaveConfigImport(st.op(), server.SaveConfigImportRequestObject{ClusterId: "cl-1", Id: "ci-1",
		Params: server.SaveConfigImportParams{IdempotencyKey: &key}, Body: &server.ConfigImportSave{IntentVersion: ptr(int64(1))}})
	if err != nil {
		t.Fatal(err)
	}
	p, ok := resp.(server.SaveConfigImport409ApplicationProblemPlusJSONResponse)
	if !ok || p.Conflict != server.ConfigImportConflictTooLarge || p.Type == nil || *p.Type != intentTooLargeType {
		t.Fatalf("a save past the bound: %#v", resp)
	}
	if v := hubIntentOf(t, st.chosenHub).Version; v != 1 {
		t.Errorf("a refused save left version %d", v)
	}
}

// An import whose machines differ proposes a layer per role and one for a
// machine of its own values; the proposal counts its layers as their save
// counts them, and holds the answer the link gives for the saved intent
// once it resolves the machine's address.
func TestAnImportWithLayersIsHeldAsItsSaveCountsIt(t *testing.T) {
	cp := bigRead(1<<10, "    cp: \"1\"\n")
	wk := bigRead(1<<10, "    wk: \"1\"\n")
	own := bigRead(1<<10, "    wk: \"1\"\n    mine: \"1\"\n")
	st := newResolveStand(t, cp, [4]string{cp, wk, wk, own})
	var prop importProposal
	st.write(func(q store.Queries) error {
		row, err := q.GetConfigImport(st.ctx, "cl-1", "ci-1")
		if err != nil {
			return err
		}
		// The first machine is the stand's control plane.
		var reading intent.ImportReading
		if err := json.Unmarshal([]byte(row.Reading.String), &reading); err != nil {
			return err
		}
		reading.Machines[0].Role = string(server.Controlplane)
		js, err := json.Marshal(reading)
		if err != nil {
			return err
		}
		row.Reading.String = string(js)
		if ok, err := q.UpdateConfigImport(st.ctx, row); err != nil || !ok {
			return fmt.Errorf("the reading's roles: %v %v", ok, err)
		}
		prop, err = proposeFrom(row, ptr(server.IntentFormWhole))
		return err
	})
	kinds := map[wholeimport.TargetKind]int{}
	for _, p := range prop.parts {
		kinds[p.Target.Kind]++
	}
	if kinds[wholeimport.OfRole] != 2 || kinds[wholeimport.OneMachine] != 1 {
		t.Fatalf("the proposal's parts by kind: %v, want two roles and one machine", kinds)
	}
	bound := intentanswer.Bound(proposalAnswer(prop.parts))

	key := "k-save"
	resp, err := st.s.SaveConfigImport(st.op(), server.SaveConfigImportRequestObject{ClusterId: "cl-1", Id: "ci-1",
		Params: server.SaveConfigImportParams{IdempotencyKey: &key}, Body: &server.ConfigImportSave{IntentVersion: ptr(int64(1))}})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := resp.(server.SaveConfigImport201JSONResponse); !ok {
		t.Fatalf("the save: %#v", resp)
	}
	if saved := boundNow(t, st.db, "cl-1"); saved != bound {
		t.Errorf("the proposal counts %d bytes, its save %d", bound, saved)
	}

	// The answer the link builds resolves the machine layer's address
	// (LinkIntent gives it only to an agent that said it compares the
	// whole form); at the widest version it is still within what the
	// proposal counted.
	var in *linkv1alpha1.ClusterIntent
	st.write(func(q store.Queries) error {
		set, _, err := readIntentSet(st.ctx, q, "cl-1")
		if err != nil {
			return err
		}
		addrs, err := machineAddresses(st.ctx, q, "cl-1")
		if err != nil {
			return err
		}
		in, _, err = set.linkSet(addrs)
		return err
	})
	var addrs int
	for _, l := range in.GetLayers() {
		if m := l.GetMachine(); m != nil && m.GetAddress() != "" {
			addrs++
		}
	}
	if addrs != 1 {
		t.Fatalf("the link resolves %d machine layers' addresses, want 1", addrs)
	}
	widest := proto.Clone(in).(*linkv1alpha1.ClusterIntent)
	widest.Version = math.MaxUint64
	if n := intentanswer.Size(widest); n > bound {
		t.Errorf("the link's answer takes %d bytes, more than the %d the proposal counts", n, bound)
	}
}

// A resolution that adds a machine whose own values pass the bound is
// refused with 409, and the intent stays.
func TestAResolutionPastTheBoundIsRefused(t *testing.T) {
	text := bigRead(200<<10, "")
	own := bigRead(200<<10, "    mine: \""+strings.Repeat("y", 70<<10)+"\"\n")
	st := newResolveStand(t, text, [4]string{text, text, text, own})
	resp := st.resolve(st.op(), server.ConfigImportResolution{IntentVersion: 1, AddMachines: &[]string{st.ids[3]}})
	p, ok := resp.(server.ResolveConfigImport409ApplicationProblemPlusJSONResponse)
	if !ok || p.Conflict != server.ConfigImportConflictNotResolved || p.Type == nil || *p.Type != intentTooLargeType {
		t.Fatalf("a resolution past the bound: %#v", resp)
	}
	if v := hubIntentOf(t, st.chosenHub).Version; v != 1 {
		t.Errorf("a refused resolution left version %d", v)
	}
}

// hubIntentOf is the version a chosen hub's cluster intent is at.
func hubIntentOf(t *testing.T, h *chosenHub) store.ClusterIntent {
	t.Helper()
	var row store.ClusterIntent
	h.write(func(q store.Queries) (err error) { row, err = q.GetClusterIntent(h.ctx, "cl-1"); return err })
	return row
}

// A revert whose result, the version before with a removal, passes the
// bound is refused with 409, and the intent stays.
func TestARevertPastTheBoundIsRefused(t *testing.T) {
	h := newChosenHub(t, true, "10.5.0.2", "10.5.0.3")
	h.write(func(q store.Queries) error { _, err := q.NextClusterIntentVersion(h.ctx, "cl-1"); return err })
	// The earlier text is longer than the reverted one, so that the
	// reverted version fits where the earlier one with a removal does not.
	earlier := "# " + strings.Repeat("#", 60) + "\nmachine:\n  nodeLabels:\n    example.com/apply: \"1\"\n"
	resp, err := h.s.ReplaceClusterIntent(h.ctx, server.ReplaceClusterIntentRequestObject{ClusterId: "cl-1",
		Params: server.ReplaceClusterIntentParams{IfMatch: `"e"`}, Body: &server.ReplaceClusterIntentJSONRequestBody{Patches: ptr(earlier)}})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := resp.(server.ReplaceClusterIntent200JSONResponse); !ok {
		t.Fatalf("the earlier text: %#v", resp)
	}
	for _, n := range []string{"a", "b", "c", "d"} {
		hubLayer(t, h.s, "cl-1", server.IntentLayerWrite{Target: hubTarget(t, "role", "worker"), Patches: big60(n)})
	}
	last := hubLayer(t, h.s, "cl-1", server.IntentLayerWrite{Target: hubTarget(t, "role", "worker"), Patches: padded(1000)})
	fitTo(t, h.s, h.db, "cl-1", last, intentanswer.MaxBytes)
	// The earlier version was applied: a revert goes back to it.
	h.agentTakesRemovals()
	h.endConfirmed(h.made(h.createVersion(hubIntentOf(t, h).Version)).Id)
	resp, err = h.s.ReplaceClusterIntent(h.ctx, server.ReplaceClusterIntentRequestObject{ClusterId: "cl-1",
		Params: server.ReplaceClusterIntentParams{IfMatch: h.etag()}, Body: &server.ReplaceClusterIntentJSONRequestBody{Patches: ptr(revertedText)}})
	if err != nil {
		t.Fatal(err)
	}
	ok, isOK := resp.(server.ReplaceClusterIntent200JSONResponse)
	if !isOK {
		t.Fatalf("the reverted text: %#v", resp)
	}
	reverted := ok.Body.Version
	paths, refused := core.Check(revertedText)
	if refused != nil {
		t.Fatal("the reverted text is refused")
	}
	var digest string
	h.write(func(q store.Queries) error {
		set, _, err := readIntentSet(h.ctx, q, "cl-1")
		digest = set.digest
		return err
	})
	h.write(func(q store.Queries) error {
		for i, id := range h.ids {
			var entries []server.IntentPathResult
			for _, p := range paths {
				// As revertHub reports them: the added label on no
				// machine, the label "had" on the second only.
				state := server.IntentDiffers
				switch {
				case p.Path == `machine.nodeLabels."example.com/added"`:
					state = server.IntentAbsent
				case p.Path == `machine.nodeLabels."example.com/had"` && i == 0:
					state = server.IntentAbsent
				case p.Path == `machine.nodeLabels."example.com/had"`:
					state = server.IntentMatches
				}
				entries = append(entries, server.IntentPathResult{Document: p.Document, Path: p.Path, State: state})
			}
			js, err := json.Marshal(entries)
			if err != nil {
				return err
			}
			if err := q.PutIntentReport(h.ctx, store.IntentReport{MachineID: id, ClusterID: "cl-1", IntentVersion: reverted, IntentDigest: digest,
				TalosVersion: "v1.14.5", ReportedAt: store.Micros(h.clock), Paths: string(js)}); err != nil {
				return err
			}
		}
		return nil
	})
	ar := h.made(h.createVersion(reverted))
	h.endConfirmed(ar.Id)
	rv := h.revert(ar.Id, false, server.IntentRevertChoice{Document: "v1alpha1", Path: `machine.nodeLabels."example.com/had"`, Action: server.IntentRevertLeave})
	p, refusedNow := rv.(server.RevertClusterIntent409ApplicationProblemPlusJSONResponse)
	if !refusedNow || p.Type == nil || *p.Type != intentTooLargeType {
		detail, why := "", server.IntentRevertRefusal("")
		if p.Detail != nil {
			detail = *p.Detail
		}
		if p.RevertRefusal != nil {
			why = *p.RevertRefusal
		}
		t.Fatalf("a revert past the bound: %T %s %q", rv, why, detail)
	}
	if v := hubIntentOf(t, h).Version; v != reverted {
		t.Errorf("a refused revert left version %d, want %d", v, reverted)
	}
}
