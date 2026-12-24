package conformance_test

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/api/client"
	"github.com/minosfleet/minosd/internal/api/memory"
	"github.com/minosfleet/minosd/internal/api/server"
)

// textReads reads every object that can carry an intent's text, a layer's
// text, a version's texts or a history value, as one caller, and returns
// what each read gave: whether a text, a digest or a value is in it, and
// the paths, which every reader gets. The digests include those the
// machines' reports name.
type textReads struct {
	texts, digests, values int
	paths                  []string
	bodies                 []string
}

func readTexts(t *testing.T, c *client.ClientWithResponses, clusterID, layerID string) textReads {
	t.Helper()
	ctx := context.Background()
	var r textReads
	text := func(s *string) {
		if s != nil {
			r.texts++
		}
	}
	digest := func(s *string) {
		if s != nil {
			r.digests++
		}
	}

	in, err := c.GetClusterIntentWithResponse(ctx, clusterID)
	if err != nil || in.JSON200 == nil {
		t.Fatalf("the intent: %v %s", err, in.Body)
	}
	text(in.JSON200.Patches)
	digest(in.JSON200.Digest)
	r.bodies = append(r.bodies, string(in.Body))

	layers, err := c.ListIntentLayersWithResponse(ctx, clusterID, nil)
	if err != nil || layers.JSON200 == nil || len(layers.JSON200.Items) != 1 {
		t.Fatalf("the layers: %v %s", err, layers.Body)
	}
	text(layers.JSON200.Items[0].Patches)
	r.bodies = append(r.bodies, string(layers.Body))

	layer, err := c.GetIntentLayerWithResponse(ctx, clusterID, layerID)
	if err != nil || layer.JSON200 == nil {
		t.Fatalf("the layer: %v %s", err, layer.Body)
	}
	text(layer.JSON200.Patches)
	r.bodies = append(r.bodies, string(layer.Body))

	versions, err := c.ListClusterIntentVersionsWithResponse(ctx, clusterID, nil)
	if err != nil || versions.JSON200 == nil || len(versions.JSON200.Items) == 0 {
		t.Fatalf("the versions: %v %s", err, versions.Body)
	}
	for _, v := range versions.JSON200.Items {
		text(v.Patches)
		digest(v.Digest)
	}
	r.bodies = append(r.bodies, string(versions.Body))

	for _, n := range []int64{1, versions.JSON200.Items[0].Version} {
		v, err := c.GetClusterIntentVersionWithResponse(ctx, clusterID, n)
		if err != nil || v.JSON200 == nil {
			t.Fatalf("version %d: %v %s", n, err, v.Body)
		}
		text(v.JSON200.Patches)
		digest(v.JSON200.Digest)
		if v.JSON200.Layers != nil {
			for _, l := range *v.JSON200.Layers {
				text(l.Patches)
			}
		}
		r.bodies = append(r.bodies, string(v.Body))
	}

	history, err := c.ListClusterHistoryWithResponse(ctx, clusterID, nil)
	if err != nil || history.JSON200 == nil {
		t.Fatalf("the history: %v %s", err, history.Body)
	}
	for _, e := range history.JSON200.Items {
		v, err := e.AsHistoryVersionEntry()
		if err != nil || v.Kind != client.HistoryEntryVersion {
			continue
		}
		for _, p := range v.Paths {
			if p.Value != nil {
				r.values++
			}
		}
	}
	r.bodies = append(r.bodies, string(history.Body))

	reports, err := c.ListIntentReportsWithResponse(ctx, clusterID, nil)
	if err != nil || reports.JSON200 == nil || len(reports.JSON200.Items) == 0 {
		t.Fatalf("the reports: %v %s", err, reports.Body)
	}
	for _, rp := range reports.JSON200.Items {
		digest(rp.IntentDigest)
		one, err := c.GetMachineIntentReportWithResponse(ctx, rp.MachineId)
		if err != nil || one.JSON200 == nil {
			t.Fatalf("the report of %s: %v %s", rp.MachineId, err, one.Body)
		}
		digest(one.JSON200.IntentDigest)
	}
	r.bodies = append(r.bodies, string(reports.Body))

	paths, err := c.ListIntentPathsWithResponse(ctx, clusterID, nil)
	if err != nil || paths.JSON200 == nil {
		t.Fatalf("the paths: %v %s", err, paths.Body)
	}
	for _, p := range paths.JSON200.Items {
		r.paths = append(r.paths, p.Document+" "+p.Path)
	}
	return r
}

// TestOnlyOperatorsReadTheText: the text of an intent, of its layers and of
// its kept versions, the digests and the values of the history are read by
// operators and admins of the cluster; a viewer reads the same objects
// without them, and the same paths. The in-memory implementation checks no
// credential, so every caller of it reads the text.
func TestOnlyOperatorsReadTheText(t *testing.T) {
	const planted = "PLANTEDownerTEXT"
	setUp := func(t *testing.T, h *harness) (string, string) {
		ctx := context.Background()
		cl := attach(t, h, "text-readers")
		if err := h.srv.Observe(cl.Id, observation(cl.Id, time.Date(2026, 11, 21, 0, 0, 0, 0, time.UTC))); err != nil {
			t.Fatal(err)
		}
		resp, err := h.c.CreateClusterIntentWithResponse(ctx, cl.Id, nil, client.ClusterIntentCreate{Contract: ptr("1.14"), Patches: ptr("machine:\n  env:\n    DB_PASSWORD: " + planted + "\n")})
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "create", resp.StatusCode(), http.StatusCreated, resp.Body)
		layer, err := h.c.CreateIntentLayerWithResponse(ctx, cl.Id, nil, client.IntentLayerWrite{Target: roleTarget(t, client.Worker),
			Patches: "machine:\n  files:\n    - content: token=" + planted + "\n      path: /var/x\n      op: create\n"})
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "layer", layer.StatusCode(), http.StatusCreated, layer.Body)
		// A worker's comparison, against the version with the layer: its
		// report names the intent's digest.
		paths, err := h.c.ListIntentPathsWithResponse(ctx, cl.Id, nil)
		if err != nil || paths.JSON200 == nil {
			t.Fatal(err)
		}
		var entries []server.IntentPathResult
		for _, p := range paths.JSON200.Items {
			entries = append(entries, server.IntentPathResult{Document: p.Document, Path: p.Path, LayerId: p.LayerId, State: server.IntentMatches})
		}
		if err := h.srv.ReportIntent(memory.MachineID(cl.Id, "uuid-w-1"), server.IntentReport{Comparison: server.Current, IntentVersion: ptr(int64(2)),
			TalosVersion: ptr("v1.14.5"), ReportedAt: ptr(time.Now()), Paths: entries}); err != nil {
			t.Fatalf("a report: %v", err)
		}
		return cl.Id, layer.JSON201.Id
	}
	wantPaths := []string{"v1alpha1 machine.env.DB_PASSWORD", "v1alpha1 machine.files"}

	t.Run(inMemory, func(t *testing.T) {
		h := newHarnessOf(t, inMemory)
		clusterID, layerID := setUp(t, h)
		got := readTexts(t, h.c, clusterID, layerID)
		if got.texts == 0 || got.digests == 0 || got.values == 0 {
			t.Errorf("the in-memory implementation hid the text: %+v", got)
		}
	})

	t.Run(stored, func(t *testing.T) {
		h := newHarnessOf(t, stored)
		clusterID, layerID := setUp(t, h)
		callers := map[string]client.Role{"text-viewer": client.Viewer, "text-operator": client.Operator, "text-admin": client.Admin}
		for subject, role := range callers {
			user := h.hub.user(t, subject)
			if role == client.Admin {
				bind(t, h, client.SubjectKindUser, user, role) // admin is granted on the fleet only
			} else {
				bind(t, h, client.SubjectKindUser, user, role, clusterID)
			}
			got := readTexts(t, as(t, h, h.hub.session(t, user)), clusterID, layerID)
			joined := strings.Join(got.bodies, "\n")
			if role == client.Viewer {
				if got.texts != 0 || got.digests != 0 || got.values != 0 || strings.Contains(joined, planted) || strings.Contains(joined, `"patches":`) {
					t.Errorf("a viewer read %d texts, %d digests, %d values:\n%s", got.texts, got.digests, got.values, joined)
				}
			} else {
				// The intent, the list and the read of the layer, the
				// versions' digests (two in the list and two reads), the
				// texts of the reads of two versions and their layer.
				if got.texts < 5 || got.digests < 5 || got.values == 0 || !strings.Contains(joined, planted) {
					t.Errorf("%s read %d texts, %d digests, %d values", role, got.texts, got.digests, got.values)
				}
			}
			if strings.Join(got.paths, "|") != strings.Join(wantPaths, "|") {
				t.Errorf("%s reads the paths %q, want %q", role, got.paths, wantPaths)
			}
		}
	})
}
