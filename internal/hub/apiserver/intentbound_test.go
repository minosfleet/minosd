package apiserver

import (
	"context"
	"math"
	"strings"
	"testing"

	"google.golang.org/protobuf/proto"

	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/auth"
	core "github.com/minosfleet/minosd/internal/intent"
	view "github.com/minosfleet/minosd/internal/intent/intentview"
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
		out, err := set.linkSet(nil)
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
		in, _, err = LinkIntent(context.Background(), q, clusterID)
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
	return p.Type != nil && *p.Type == intentTooLargeType && p.Detail != nil && strings.Contains(*p.Detail, "Deleting a patch is always allowed")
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

// hubIntentOf is the version a chosen hub's cluster intent is at.
func hubIntentOf(t *testing.T, h *chosenHub) store.ClusterIntent {
	t.Helper()
	var row store.ClusterIntent
	h.write(func(q store.Queries) (err error) { row, err = q.GetClusterIntent(h.ctx, "cl-1"); return err })
	return row
}

// The import's proposal is held to the agent's read as its save counts it,
// with a part of each kind; what the link then gives the agent, a machine's
// address resolved, is within it.
func TestAnImportIsHeldToTheAgentsReadAsItsSaveCountsIt(t *testing.T) {
	h := newChosenHub(t, true, "10.5.0.2", "10.5.0.3", "10.5.0.4")
	common := "machine:\n  sysctls:\n    vm.common: \"" + strings.Repeat("x", 100<<10) + "\"\n"
	h.putReadImport("ci-1", []view.ImportMachine{
		{ID: h.ids[0], Role: "controlplane", Text: addHead, Settings: common + "    vm.cp: \"1\"\n", Contract: "1.14"},
		{ID: h.ids[1], Role: "worker", Text: addHead, Settings: common + "    vm.worker: \"1\"\n", Contract: "1.14"},
		{ID: h.ids[2], Role: "worker", Text: addHead, Settings: common + "    vm.own: \"1\"\n    vm.worker: \"1\"\n", Contract: "1.14"},
	})
	var prop importProposal
	h.write(func(q store.Queries) error {
		row, err := q.GetConfigImport(h.ctx, "cl-1", "ci-1")
		if err != nil {
			return err
		}
		prop, err = proposeFrom(row)
		return err
	})
	kinds := map[wholeimport.TargetKind]int{}
	for _, p := range prop.parts {
		kinds[p.Target.Kind]++
	}
	if kinds[wholeimport.OfRole] == 0 || kinds[wholeimport.OneMachine] != 1 {
		t.Fatalf("the proposal's parts by kind: %v, want a role's and one machine's", kinds)
	}
	bound := intentanswer.Bound(proposalAnswer("1.14", prop.parts))
	if _, ok := h.saveImport("ci-1", "k-save").(server.SaveConfigImport201JSONResponse); !ok {
		t.Fatalf("the save: %#v", h.saveImport("ci-1", "k-save"))
	}
	if saved := boundNow(t, h.db, "cl-1"); saved != bound {
		t.Errorf("the proposal counts %d bytes, its save %d", bound, saved)
	}
	in := linkAnswer(t, h.db, "cl-1")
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

// saveImport saves an import over the intent's version now.
func (h *chosenHub) saveImport(id, key string) server.SaveConfigImportResponseObject {
	h.t.Helper()
	v := h.intentRow().Version
	op := auth.WithPrincipal(h.ctx, &auth.Principal{Kind: auth.KindUser, UserID: "us-1", Grants: []auth.Grant{{Role: auth.Operator, Clusters: []string{"cl-1"}}}})
	resp, err := h.s.SaveConfigImport(op, server.SaveConfigImportRequestObject{ClusterId: "cl-1", Id: id,
		Params: server.SaveConfigImportParams{IdempotencyKey: &key}, Body: &server.ConfigImportSave{IntentVersion: &v}})
	if err != nil {
		h.t.Fatal(err)
	}
	return resp
}

// A machine whose own values pass the bound is not added: 409, and the
// intent stays.
func TestAMachineAddedPastTheBoundIsRefused(t *testing.T) {
	h, add := addHub(t, nil, view.ImportMachine{Rendered: addRendered, RenderedVersion: 1,
		Text: addRendered + "    vm.mine: \"" + strings.Repeat("y", intentanswer.MaxBytes) + "\"\n"})
	p, ok := add(h.ids[2]).(server.ResolveConfigImport409ApplicationProblemPlusJSONResponse)
	if !ok || p.Conflict != server.ConfigImportConflictNotResolved || p.Type == nil || *p.Type != intentTooLargeType {
		t.Fatalf("a machine added past the bound: %#v", p)
	}
	if v := h.intentRow().Version; v != 1 || len(h.layersOf()) != 1 {
		t.Errorf("a refusal left version %d, %d layers", v, len(h.layersOf()))
	}
}

// A revert to a version past the bound (kept by a hub that did not hold
// it) is refused with 409, and the intent stays.
func TestARevertPastTheBoundIsRefused(t *testing.T) {
	h, id := settingsRevertHub(t, func(_ *chosenHub, before *store.ClusterIntent) {
		before.Patches = settingsBefore + "    vm.big: \"" + strings.Repeat("x", intentanswer.MaxBytes) + "\"\n"
		before.Digest = core.Digest(before.Patches)
	})
	p, refused := h.revert(id, false).(server.RevertClusterIntent409ApplicationProblemPlusJSONResponse)
	if !refused || p.Type == nil || *p.Type != intentTooLargeType {
		t.Fatalf("a revert past the bound: %#v", p)
	}
	if row := h.intentRow(); row.Version != 3 || row.Patches != settingsAfter {
		t.Errorf("a refused revert left version %d", row.Version)
	}
}
