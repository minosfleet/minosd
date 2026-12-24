package conformance_test

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/api/client"
	"github.com/minosfleet/minosd/internal/api/memory"
)

func roleTarget(t *testing.T, role client.MachineRole) client.IntentLayerTarget {
	t.Helper()
	var tg client.IntentLayerTarget
	if err := tg.FromIntentLayerRoleTarget(client.IntentLayerRoleTarget{Kind: client.IntentLayerTargetRole, Role: role}); err != nil {
		t.Fatal(err)
	}
	return tg
}

func labelsTarget(t *testing.T, labels map[string]string) client.IntentLayerTarget {
	t.Helper()
	var tg client.IntentLayerTarget
	if err := tg.FromIntentLayerLabelsTarget(client.IntentLayerLabelsTarget{Kind: client.IntentLayerTargetLabels, Labels: labels}); err != nil {
		t.Fatal(err)
	}
	return tg
}

func machineTarget(t *testing.T, id string) client.IntentLayerTarget {
	t.Helper()
	var tg client.IntentLayerTarget
	if err := tg.FromIntentLayerMachineTarget(client.IntentLayerMachineTarget{Kind: client.IntentLayerTargetMachine, MachineId: id}); err != nil {
		t.Fatal(err)
	}
	return tg
}

// layerText is a layer's text that names its own sysctl.
func layerText(name string) string {
	return "machine:\n  sysctls:\n    layer." + name + ": \"1\"\n"
}

func newLayer(t *testing.T, h *harness, clusterID string, w client.IntentLayerWrite) client.IntentLayer {
	t.Helper()
	resp, err := h.c.CreateIntentLayerWithResponse(context.Background(), clusterID, nil, w)
	if err != nil {
		t.Fatal(err)
	}
	wantStatus(t, "create layer", resp.StatusCode(), http.StatusCreated, resp.Body)
	return *resp.JSON201
}

// intentNow reads a cluster's intent, which must be there.
func intentNow(t *testing.T, h *harness, clusterID string) client.ClusterIntent {
	t.Helper()
	r, err := h.c.GetClusterIntentWithResponse(context.Background(), clusterID)
	if err != nil {
		t.Fatal(err)
	}
	wantStatus(t, "read intent", r.StatusCode(), http.StatusOK, r.Body)
	return *r.JSON200
}

// emptyIntent starts a cluster's intent with neither a text nor a layer, for
// the layers of a test.
func emptyIntent(t *testing.T, h *harness, clusterID string) {
	t.Helper()
	r, err := h.c.CreateClusterIntentWithResponse(context.Background(), clusterID, nil, client.ClusterIntentCreate{Contract: ptr("1.14")})
	if err != nil {
		t.Fatal(err)
	}
	wantStatus(t, "an empty intent", r.StatusCode(), http.StatusCreated, r.Body)
}

// coverObserved makes the cluster's intent cover the machines of
// observation().
func coverObserved(t *testing.T, h *harness, clusterID string) {
	t.Helper()
	if err := h.srv.CoverMachines(clusterID, "uuid-cp-1", "uuid-cp-2", "uuid-w-1"); err != nil {
		t.Fatal(err)
	}
}

func testIntentLayers(t *testing.T, h *harness) {
	ctx := context.Background()
	cl := attach(t, h, "layered")
	other := attach(t, h, "layered-other")
	booted := time.Date(2026, 11, 21, 0, 0, 0, 0, time.UTC)
	for _, c := range []client.Cluster{cl, other} {
		if err := h.srv.Observe(c.Id, observation(c.Id, booted)); err != nil {
			t.Fatal(err)
		}
	}
	worker := memory.MachineID(cl.Id, "uuid-w-1")
	emptyIntent(t, h, cl.Id)

	var first client.IntentLayer
	t.Run("a layer of an intent with no text gives it its next version", func(t *testing.T) {
		sent := client.IntentLayerWrite{Target: roleTarget(t, client.Worker), Patches: layerText("workers"), Position: ptr(int32(3))}
		resp, err := h.c.CreateIntentLayerWithResponse(ctx, cl.Id, &client.CreateIntentLayerParams{IdempotencyKey: ptr("layer-1")}, sent)
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "create", resp.StatusCode(), http.StatusCreated, resp.Body)
		first = *resp.JSON201
		wantSubset(t, "created", sent, resp.Body)
		if first.ClusterId != cl.Id || first.Id == "" || first.Etag == "" || first.Refused != nil || first.SavedAt.IsZero() {
			t.Errorf("created: %s", resp.Body)
		}
		if got := resp.HTTPResponse.Header.Get("Location"); got != "/api/v1alpha1/clusters/"+cl.Id+"/intent/layers/"+first.Id {
			t.Errorf("Location = %q", got)
		}
		if got := resp.HTTPResponse.Header.Get("ETag"); got != quoted(first.Etag) {
			t.Errorf("ETag = %q", got)
		}
		read, err := h.c.GetIntentLayerWithResponse(ctx, cl.Id, first.Id)
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "read", read.StatusCode(), http.StatusOK, read.Body)
		wantSame(t, "read after create", read.Body, asJSON(t, resp.Body))

		in := intentNow(t, h, cl.Id)
		if in.Patches != nil || in.Digest != nil || in.Refused != nil || in.Version != 2 {
			t.Errorf("the intent of a layer only: %+v", in)
		}
		paths, err := h.c.ListIntentPathsWithResponse(ctx, cl.Id, nil)
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "paths", paths.StatusCode(), http.StatusOK, paths.Body)
		// An intent of a layer only lists the layer's paths, named by it.
		if len(paths.JSON200.Items) == 0 {
			t.Errorf("the paths of an intent of a layer only: %s", paths.Body)
		}
		for _, p := range paths.JSON200.Items {
			if p.LayerId == nil || *p.LayerId != first.Id {
				t.Errorf("a path of an intent of a layer only not named by its layer: %+v", p)
			}
		}
		reports, err := h.c.ListIntentReportsWithResponse(ctx, cl.Id, nil)
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range reports.JSON200.Items {
			if r.Comparison != client.None {
				t.Errorf("a report against an intent without a text: %+v", r)
			}
		}

		again, err := h.c.CreateIntentLayerWithResponse(ctx, cl.Id, &client.CreateIntentLayerParams{IdempotencyKey: ptr("layer-1")}, sent)
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "the same create again", again.StatusCode(), http.StatusCreated, again.Body)
		wantSame(t, "replay", again.Body, asJSON(t, resp.Body))
		changed := sent
		changed.Position = ptr(int32(4))
		mismatch, err := h.c.CreateIntentLayerWithResponse(ctx, cl.Id, &client.CreateIntentLayerParams{IdempotencyKey: ptr("layer-1")}, changed)
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "the key with another body", mismatch.StatusCode(), http.StatusUnprocessableEntity, mismatch.Body)
		if intentNow(t, h, cl.Id).Version != 2 {
			t.Error("a replayed create gave the intent another version")
		}
	})

	t.Run("each write of a layer gives the intent its next version; the same update twice changes nothing", func(t *testing.T) {
		before := intentNow(t, h, cl.Id)
		sent := client.IntentLayerWrite{Target: labelsTarget(t, map[string]string{"example.com/pool": "edge", "zone": "a"}), Patches: layerText("edge")}
		second := newLayer(t, h, cl.Id, sent)
		wantSubset(t, "created", client.IntentLayerWrite{Target: sent.Target, Patches: sent.Patches}, second)
		if second.Position != 0 {
			t.Errorf("a layer sent without a position: %d", second.Position)
		}
		created := intentNow(t, h, cl.Id)
		if created.Version != before.Version+1 || created.Etag == before.Etag {
			t.Errorf("after a create: version %d etag %s, before %d %s", created.Version, created.Etag, before.Version, before.Etag)
		}

		replace := client.IntentLayerWrite{Target: machineTarget(t, worker), Patches: layerText("w-1"), Position: ptr(int32(-2))}
		stale, err := h.c.ReplaceIntentLayerWithResponse(ctx, cl.Id, second.Id, &client.ReplaceIntentLayerParams{IfMatch: `"stale"`}, replace)
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "a replace with a stale etag", stale.StatusCode(), http.StatusPreconditionFailed, stale.Body)
		done, err := h.c.ReplaceIntentLayerWithResponse(ctx, cl.Id, second.Id, &client.ReplaceIntentLayerParams{IfMatch: quoted(second.Etag)}, replace)
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "replace", done.StatusCode(), http.StatusOK, done.Body)
		wantSubset(t, "replaced", replace, done.Body)
		if done.JSON200.Id != second.Id || done.JSON200.Etag == second.Etag {
			t.Errorf("replaced: %s", done.Body)
		}
		replaced := intentNow(t, h, cl.Id)
		if replaced.Version != created.Version+1 || replaced.Etag == created.Etag {
			t.Errorf("after a replace: version %d, before %d", replaced.Version, created.Version)
		}

		// The same body again, with the etag it had before: nothing changes.
		same, err := h.c.ReplaceIntentLayerWithResponse(ctx, cl.Id, second.Id, &client.ReplaceIntentLayerParams{IfMatch: quoted(second.Etag)}, replace)
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "the same replace again", same.StatusCode(), http.StatusOK, same.Body)
		wantSame(t, "the same replace again", same.Body, asJSON(t, done.Body))
		if got := intentNow(t, h, cl.Id); got.Version != replaced.Version || got.Etag != replaced.Etag {
			t.Errorf("the same replace changed the intent: version %d etag %s", got.Version, got.Etag)
		}

		// A delete bound to the layer as it was before the replace deletes nothing.
		old := client.IfMatchOptionalHeader(quoted(second.Etag))
		kept, err := h.c.DeleteIntentLayerWithResponse(ctx, cl.Id, second.Id, &client.DeleteIntentLayerParams{IfMatch: &old})
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "a delete with a stale tag", kept.StatusCode(), http.StatusPreconditionFailed, kept.Body)
		if got := intentNow(t, h, cl.Id); got.Version != replaced.Version {
			t.Errorf("a refused delete changed the intent: version %d, want %d", got.Version, replaced.Version)
		}
		if r, err := h.c.GetIntentLayerWithResponse(ctx, cl.Id, second.Id); err != nil || r.StatusCode() != http.StatusOK {
			t.Errorf("the layer after a refused delete: %v %s", err, r.Body)
		}

		now := client.IfMatchOptionalHeader(quoted(done.JSON200.Etag))
		del, err := h.c.DeleteIntentLayerWithResponse(ctx, cl.Id, second.Id, &client.DeleteIntentLayerParams{IfMatch: &now})
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "delete", del.StatusCode(), http.StatusNoContent, del.Body)
		if got := intentNow(t, h, cl.Id); got.Version != replaced.Version+1 {
			t.Errorf("after a delete: version %d, want %d", got.Version, replaced.Version+1)
		}
		for what, call := range map[string]func() (int, []byte, error){
			"deleted then read": func() (int, []byte, error) {
				r, err := h.c.GetIntentLayerWithResponse(ctx, cl.Id, second.Id)
				return code(r, err)
			},
			"deleted again": func() (int, []byte, error) {
				r, err := h.c.DeleteIntentLayerWithResponse(ctx, cl.Id, second.Id, nil)
				return code(r, err)
			},
			"replaced after its delete": func() (int, []byte, error) {
				r, err := h.c.ReplaceIntentLayerWithResponse(ctx, cl.Id, second.Id, &client.ReplaceIntentLayerParams{IfMatch: quoted(done.JSON200.Etag)}, replace)
				return code(r, err)
			},
			"read as another cluster's": func() (int, []byte, error) {
				r, err := h.c.GetIntentLayerWithResponse(ctx, other.Id, first.Id)
				return code(r, err)
			},
			"a layer of no cluster": func() (int, []byte, error) {
				r, err := h.c.CreateIntentLayerWithResponse(ctx, "cl-none", nil, sent)
				return code(r, err)
			},
			"the layers of no cluster": func() (int, []byte, error) {
				r, err := h.c.ListIntentLayersWithResponse(ctx, "cl-none", nil)
				return code(r, err)
			},
		} {
			status, body, err := call()
			if err != nil {
				t.Fatal(err)
			}
			wantStatus(t, what, status, http.StatusNotFound, body)
		}
	})

	t.Run("refused: a text the intent refuses, a machine of another cluster, a label key", func(t *testing.T) {
		before := intentNow(t, h, cl.Id)
		secret := client.IntentLayerWrite{Target: roleTarget(t, client.Controlplane), Patches: "machine:\n  token: abcdef0123456789\n"}
		r, err := h.c.CreateIntentLayerWithResponse(ctx, cl.Id, nil, secret)
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "a text with a credential", r.StatusCode(), http.StatusUnprocessableEntity, r.Body)
		if r.ApplicationproblemJSON422 == nil || r.ApplicationproblemJSON422.Refused == nil || len(*r.ApplicationproblemJSON422.Refused) == 0 {
			t.Errorf("the refused parts are not named: %s", r.Body)
		}
		if strings.Contains(string(r.Body), "abcdef0123456789") {
			t.Errorf("the refusal repeats the value: %s", r.Body)
		}
		for what, w := range map[string]client.IntentLayerWrite{
			"a machine of another cluster": {Target: machineTarget(t, memory.MachineID(other.Id, "uuid-w-1")), Patches: layerText("x")},
			"a machine that is not there":  {Target: machineTarget(t, "mc-none"), Patches: layerText("x")},
			"a label key the rule refuses": {Target: labelsTarget(t, map[string]string{"-pool": "edge"}), Patches: layerText("x")},
		} {
			r, err := h.c.CreateIntentLayerWithResponse(ctx, cl.Id, nil, w)
			if err != nil {
				t.Fatal(err)
			}
			wantStatus(t, what, r.StatusCode(), http.StatusUnprocessableEntity, r.Body)
			if r.ApplicationproblemJSON422 != nil && r.ApplicationproblemJSON422.Refused != nil {
				t.Errorf("%s: refused parts listed: %s", what, r.Body)
			}
			// The same on a replace.
			rr, err := h.c.ReplaceIntentLayerWithResponse(ctx, cl.Id, first.Id, &client.ReplaceIntentLayerParams{IfMatch: quoted(first.Etag)}, w)
			if err != nil {
				t.Fatal(err)
			}
			wantStatus(t, what+", replaced", rr.StatusCode(), http.StatusUnprocessableEntity, rr.Body)
		}
		if got := intentNow(t, h, cl.Id); got.Version != before.Version || got.Etag != before.Etag {
			t.Errorf("a refused write changed the intent: version %d, before %d", got.Version, before.Version)
		}
	})

	t.Run("listed in the order they take effect: roles, labels, a machine; position, then id", func(t *testing.T) {
		made := map[string]string{first.Id: "role 3"}
		for name, w := range map[string]client.IntentLayerWrite{
			"machine 0":  {Target: machineTarget(t, worker), Patches: layerText("m0")},
			"labels 5":   {Target: labelsTarget(t, map[string]string{"zone": "a"}), Patches: layerText("l5"), Position: ptr(int32(5))},
			"labels -1":  {Target: labelsTarget(t, map[string]string{"zone": "b"}), Patches: layerText("l-1"), Position: ptr(int32(-1))},
			"role 3 cp":  {Target: roleTarget(t, client.Controlplane), Patches: layerText("r3"), Position: ptr(int32(3))},
			"role -9 cp": {Target: roleTarget(t, client.Controlplane), Patches: layerText("r-9"), Position: ptr(int32(-9))},
		} {
			made[newLayer(t, h, cl.Id, w).Id] = name
		}
		var got []string
		var cursor *string
		for {
			page, err := h.c.ListIntentLayersWithResponse(ctx, cl.Id, &client.ListIntentLayersParams{PageSize: ptr(int32(2)), Cursor: cursor})
			if err != nil {
				t.Fatal(err)
			}
			wantStatus(t, "list", page.StatusCode(), http.StatusOK, page.Body)
			for _, l := range page.JSON200.Items {
				got = append(got, made[l.Id])
			}
			if cursor = page.JSON200.NextCursor; cursor == nil {
				break
			}
		}
		// The two layers of role 3 are ordered by id.
		var role3 []string
		for id, name := range made {
			if strings.HasPrefix(name, "role 3") {
				role3 = append(role3, id)
			}
		}
		slices.Sort(role3)
		want := []string{"role -9 cp", made[role3[0]], made[role3[1]], "labels -1", "labels 5", "machine 0"}
		if !slices.Equal(got, want) {
			t.Errorf("order:\n got %v\nwant %v", got, want)
		}
	})

	t.Run("a kept version holds its layers, in their order, read with their texts", func(t *testing.T) {
		in := intentNow(t, h, cl.Id)
		layers, err := h.c.ListIntentLayersWithResponse(ctx, cl.Id, nil)
		if err != nil {
			t.Fatal(err)
		}
		one, err := h.c.GetClusterIntentVersionWithResponse(ctx, cl.Id, in.Version)
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "version", one.StatusCode(), http.StatusOK, one.Body)
		if one.JSON200.Layers == nil || len(*one.JSON200.Layers) != len(layers.JSON200.Items) {
			t.Fatalf("the layers of version %d: %s", in.Version, one.Body)
		}
		for i, l := range *one.JSON200.Layers {
			cur := layers.JSON200.Items[i]
			if l.Id != cur.Id || l.Patches == nil || *l.Patches != *cur.Patches || l.Position != cur.Position || !l.SavedAt.Equal(cur.SavedAt) || l.Refused != nil {
				t.Errorf("kept layer %d: %+v, the layer %+v", i, l, cur)
			}
			wantSame(t, "kept target", l.Target, cur.Target)
		}
		v1, err := h.c.GetClusterIntentVersionWithResponse(ctx, cl.Id, 2)
		if err != nil {
			t.Fatal(err)
		}
		if v1.JSON200.Layers == nil || len(*v1.JSON200.Layers) != 1 || (*v1.JSON200.Layers)[0].Id != first.Id || v1.JSON200.Patches != nil || v1.JSON200.Digest != nil {
			t.Errorf("version 2: %s", v1.Body)
		}
		list, err := h.c.ListClusterIntentVersionsWithResponse(ctx, cl.Id, nil)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(list.Body), `"layers"`) || strings.Contains(string(list.Body), `"patches":`) {
			t.Errorf("the list of versions carries layers or texts: %s", list.Body)
		}
	})

	t.Run("replacing the intent's text keeps the layers; deleting the intent deletes them", func(t *testing.T) {
		in := intentNow(t, h, cl.Id)
		layers, err := h.c.ListIntentLayersWithResponse(ctx, cl.Id, nil)
		if err != nil {
			t.Fatal(err)
		}
		r, err := h.c.ReplaceClusterIntentWithResponse(ctx, cl.Id, &client.ReplaceClusterIntentParams{IfMatch: quoted(in.Etag)}, client.ClusterIntentReplace{Patches: ptr(intentV1)})
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "replace the text", r.StatusCode(), http.StatusOK, r.Body)
		after, err := h.c.ListIntentLayersWithResponse(ctx, cl.Id, nil)
		if err != nil {
			t.Fatal(err)
		}
		wantSame(t, "the layers after the text's replace", after.Body, asJSON(t, layers.Body))
		// Without a text again: the intent keeps its layers only.
		none, err := h.c.ReplaceClusterIntentWithResponse(ctx, cl.Id, &client.ReplaceClusterIntentParams{IfMatch: quoted(r.JSON200.Etag)}, client.ClusterIntentReplace{})
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "replace without a text", none.StatusCode(), http.StatusOK, none.Body)
		if none.JSON200.Patches != nil || none.JSON200.Digest != nil || none.JSON200.Version != r.JSON200.Version+1 {
			t.Errorf("the intent without its text: %s", none.Body)
		}

		del, err := h.c.DeleteClusterIntentWithResponse(ctx, cl.Id, nil)
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "delete the intent", del.StatusCode(), http.StatusNoContent, del.Body)
		gone, err := h.c.ListIntentLayersWithResponse(ctx, cl.Id, nil)
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "list", gone.StatusCode(), http.StatusOK, gone.Body)
		if len(gone.JSON200.Items) != 0 {
			t.Errorf("layers after the intent's delete: %s", gone.Body)
		}
		read, err := h.c.GetIntentLayerWithResponse(ctx, cl.Id, first.Id)
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "a layer of a deleted intent", read.StatusCode(), http.StatusNotFound, read.Body)
		kept, err := h.c.GetClusterIntentVersionWithResponse(ctx, cl.Id, in.Version)
		if err != nil {
			t.Fatal(err)
		}
		if kept.JSON200.Layers == nil || len(*kept.JSON200.Layers) != len(layers.JSON200.Items) {
			t.Errorf("a kept version lost its layers with the intent: %s", kept.Body)
		}

		// A new intent's version goes on, and a layer of it has an id of its
		// own.
		emptyIntent(t, h, cl.Id)
		again := newLayer(t, h, cl.Id, client.IntentLayerWrite{Target: roleTarget(t, client.Worker), Patches: layerText("again")})
		if again.Id == first.Id {
			t.Error("a layer id was given twice")
		}
		if got := intentNow(t, h, cl.Id); got.Version != none.JSON200.Version+2 || got.Id == in.Id {
			t.Errorf("the intent made after a delete: %+v", got)
		}
	})
}

// TestTheLayersOfAnIntentAreBounded: a cluster's intent holds at most 100
// layers, and its text and layers no more than its agent reads of one
// answer (256 KiB of text and 4 KiB more): a write past it is refused
// with 409, so that no intent is kept that the agent would take nothing
// of.
func TestTheLayersOfAnIntentAreBounded(t *testing.T) {
	eachBackend(t, func(t *testing.T, kind string) {
		ctx := context.Background()
		h := newHarnessOf(t, kind)
		cl := createCluster(t, h, "bounded")
		emptyIntent(t, h, cl.Id)
		// Texts of 60 KiB: four fit, the fifth would pass the bound.
		big := func(n int) string {
			return fmt.Sprintf("# %d\n%s", n, strings.Repeat("#\n", 30*1024)) + layerText(fmt.Sprint("big", n))
		}
		var last client.IntentLayer
		for n := range 4 {
			last = newLayer(t, h, cl.Id, client.IntentLayerWrite{Target: roleTarget(t, client.Worker), Patches: big(n)})
		}
		before := intentNow(t, h, cl.Id)
		r, err := h.c.CreateIntentLayerWithResponse(ctx, cl.Id, nil, client.IntentLayerWrite{Target: roleTarget(t, client.Worker), Patches: big(4)})
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "a fifth layer of 60 KiB", r.StatusCode(), http.StatusConflict, r.Body)
		if now := intentNow(t, h, cl.Id); now.Version != before.Version {
			t.Errorf("a refused layer gave the intent version %d, was %d", now.Version, before.Version)
		}
		// A replace counts the layer it replaces once.
		rr, err := h.c.ReplaceIntentLayerWithResponse(ctx, cl.Id, last.Id, &client.ReplaceIntentLayerParams{IfMatch: quoted(last.Etag)}, client.IntentLayerWrite{Target: roleTarget(t, client.Worker), Patches: big(5)})
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "a replace of the same size", rr.StatusCode(), http.StatusOK, rr.Body)

		// The intent's own text counts with the layers.
		texted := createCluster(t, h, "texted")
		text := strings.Repeat("#\n", 105*1024) + layerText("text")
		cr, err := h.c.CreateClusterIntentWithResponse(ctx, texted.Id, nil, client.ClusterIntentCreate{Contract: ptr("1.14"), Patches: &text})
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "an intent of 210 KiB", cr.StatusCode(), http.StatusCreated, cr.Body)
		r, err = h.c.CreateIntentLayerWithResponse(ctx, texted.Id, nil, client.IntentLayerWrite{Target: roleTarget(t, client.Worker), Patches: big(0)})
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "a layer of 60 KiB beside a text of 210 KiB", r.StatusCode(), http.StatusConflict, r.Body)

		small := createCluster(t, h, "many")
		emptyIntent(t, h, small.Id)
		for n := range 100 {
			newLayer(t, h, small.Id, client.IntentLayerWrite{Target: roleTarget(t, client.Worker), Patches: layerText(fmt.Sprint("n", n))})
		}
		r, err = h.c.CreateIntentLayerWithResponse(ctx, small.Id, nil, client.IntentLayerWrite{Target: roleTarget(t, client.Worker), Patches: layerText("n100")})
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "the 101st layer", r.StatusCode(), http.StatusConflict, r.Body)
	})
}
