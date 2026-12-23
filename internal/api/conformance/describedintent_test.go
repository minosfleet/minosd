package conformance_test

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/minosfleet/minosd/internal/api/client"
)

// describedText names two workers, one in a group, and four layers in an
// order the ranks undo: machine, all, role, group.
const describedText = `apiVersion: minosd.io/v1alpha1
kind: Cluster
metadata:
  name: rendered
spec:
  endpoint: https://10.9.0.10:6443
  versions: {talos: v1.14.7, kubernetes: v1.36.3, contract: v1.14}
  base: imported
  machines:
    - {name: w-1, match: {hostname: w-1}, role: worker, groups: [gpu]}
    - {name: w-2, match: {serial: CZJ1234X}, role: worker}
  layers:
    - {to: {machine: w-1}, file: m.yaml}
    - {to: all, file: a.yaml}
    - {to: {role: worker}, file: r.yaml}
    - {to: {group: gpu}, file: g.yaml}
`

func describedWrite() client.ClusterDescriptionWrite {
	f := func(p, v string) client.DescriptionFile {
		return client.DescriptionFile{Path: p, Text: ptr("machine:\n  sysctls:\n    net.core.somaxconn: \"" + v + "\"\n")}
	}
	return client.ClusterDescriptionWrite{File: "cluster.yaml", Files: []client.DescriptionFile{
		{Path: "cluster.yaml", Text: ptr(describedText)}, f("m.yaml", "4"), f("a.yaml", "1"), f("r.yaml", "2"), f("g.yaml", "3"),
	}}
}

// layerLine is a layer as the test compares it: its target and its text's
// value.
func layerLine(t *testing.T, l client.IntentLayer) string {
	t.Helper()
	kind, err := l.Target.Discriminator()
	if err != nil {
		t.Fatal(err)
	}
	who := ""
	switch kind {
	case "role":
		r, _ := l.Target.AsIntentLayerRoleTarget()
		who = string(r.Role)
	case "match":
		m, _ := l.Target.AsIntentLayerMatchTarget()
		switch {
		case m.Match.Hostname != nil:
			who = "hostname=" + *m.Match.Hostname
		case m.Match.Serial != nil:
			who = "serial=" + *m.Match.Serial
		}
	}
	v := ""
	if l.Patches != nil {
		v = strings.TrimSpace((*l.Patches)[strings.LastIndex(*l.Patches, ":")+1:])
	}
	return kind + " " + who + " " + v
}

// layerLines are the cluster's layers in the order they take effect.
func layerLines(t *testing.T, h *harness, clusterID string) string {
	t.Helper()
	ls, err := h.c.ListIntentLayersWithResponse(context.Background(), clusterID, nil)
	if err != nil || ls.JSON200 == nil {
		t.Fatalf("%v", err)
	}
	var got []string
	for _, l := range ls.JSON200.Items {
		got = append(got, layerLine(t, l))
	}
	return strings.Join(got, "|")
}

// testDescribedIntent: saving a description makes the cluster's intent its
// rendering, and from then on only the description writes the intent.
func testDescribedIntent(t *testing.T, h *harness) {
	ctx := context.Background()
	cl := attach(t, h, "rendered")
	if r, err := h.c.CreateClusterIntentWithResponse(ctx, cl.Id, nil, client.ClusterIntentCreate{Patches: ptr(intentV1)}); err != nil || r.StatusCode() != http.StatusCreated {
		t.Fatalf("create intent: %v", err)
	}
	// A layer written by hand, which the rendering replaces with the rest.
	if r, err := h.c.CreateIntentLayerWithResponse(ctx, cl.Id, nil, client.IntentLayerWrite{Target: roleTarget(t, client.Controlplane), Patches: "machine:\n  sysctls:\n    net.core.somaxconn: \"7\"\n"}); err != nil || r.StatusCode() != http.StatusCreated {
		t.Fatalf("create layer: %v", err)
	}
	r, err := h.c.CreateClusterDescriptionWithResponse(ctx, cl.Id, nil, describedWrite())
	if err != nil || r.StatusCode() != http.StatusCreated {
		t.Fatalf("create description: %v %d %s", err, r.StatusCode(), r.Body)
	}

	t.Run("the intent is the description's rendering", func(t *testing.T) {
		in, err := h.c.GetClusterIntentWithResponse(ctx, cl.Id)
		if err != nil || in.JSON200 == nil {
			t.Fatalf("%v %d", err, in.StatusCode())
		}
		if in.JSON200.Version != 3 || in.JSON200.Patches != nil || in.JSON200.Form != client.IntentFormPatches {
			t.Errorf("intent: version %d, text %v, form %s", in.JSON200.Version, in.JSON200.Patches, in.JSON200.Form)
		}
		// It names the description that wrote it.
		if dv := in.JSON200.DescriptionVersion; dv == nil || *dv != 1 {
			t.Errorf("descriptionVersion %v, want 1", dv)
		}
		// all, as a pair; the role; the group's one member; the machine.
		// The layer written by hand is gone.
		want := `role controlplane "1"|role worker "1"|role worker "2"|match hostname=w-1 "3"|match hostname=w-1 "4"`
		if got := layerLines(t, h, cl.Id); got != want {
			t.Errorf("layers\n%s\nwant\n%s", got, want)
		}
	})

	t.Run("every other write of the intent gets 409", func(t *testing.T) {
		in, _ := h.c.GetClusterIntentWithResponse(ctx, cl.Id)
		ls, _ := h.c.ListIntentLayersWithResponse(ctx, cl.Id, nil)
		layer := ls.JSON200.Items[0]
		etag, letag := quoted(in.JSON200.Etag), quoted(layer.Etag)
		text := "machine:\n  sysctls:\n    a.b: \"1\"\n"
		labels := []client.IntentFieldEdit{edit("v1alpha1", "machine.nodeLabels{=team}", "payments", client.IntentFieldTypeString)}
		dry := true
		writes := map[string]func() (int, []byte, error){
			"create intent": func() (int, []byte, error) {
				return code(h.c.CreateClusterIntentWithResponse(ctx, cl.Id, nil, client.ClusterIntentCreate{Patches: ptr(text)}))
			},
			"replace intent": func() (int, []byte, error) {
				return code(h.c.ReplaceClusterIntentWithResponse(ctx, cl.Id, &client.ReplaceClusterIntentParams{IfMatch: etag}, client.ClusterIntentReplace{Patches: ptr(text)}))
			},
			"edit intent": func() (int, []byte, error) {
				return code(h.c.EditClusterIntentWithResponse(ctx, cl.Id, &client.EditClusterIntentParams{IfMatch: etag}, client.IntentFieldEdits{Edits: labels}))
			},
			"delete intent": func() (int, []byte, error) {
				return code(h.c.DeleteClusterIntentWithResponse(ctx, cl.Id, nil))
			},
			"create layer": func() (int, []byte, error) {
				return code(h.c.CreateIntentLayerWithResponse(ctx, cl.Id, nil, client.IntentLayerWrite{Target: layer.Target, Patches: text}))
			},
			"replace layer": func() (int, []byte, error) {
				return code(h.c.ReplaceIntentLayerWithResponse(ctx, cl.Id, layer.Id, &client.ReplaceIntentLayerParams{IfMatch: letag}, client.IntentLayerWrite{Target: layer.Target, Patches: text}))
			},
			"edit layer": func() (int, []byte, error) {
				return code(h.c.EditIntentLayerWithResponse(ctx, cl.Id, layer.Id, &client.EditIntentLayerParams{IfMatch: letag}, client.IntentFieldEdits{Edits: labels}))
			},
			"delete layer": func() (int, []byte, error) {
				return code(h.c.DeleteIntentLayerWithResponse(ctx, cl.Id, layer.Id, nil))
			},
			"revert": func() (int, []byte, error) {
				return code(h.c.RevertClusterIntentWithResponse(ctx, cl.Id, &client.RevertClusterIntentParams{IfMatch: etag}, client.IntentRevertRequest{ApplyRequestId: "apl-none", DryRun: &dry}))
			},
			"resolve a config import": func() (int, []byte, error) {
				return code(h.c.ResolveConfigImportWithResponse(ctx, cl.Id, "ci-none", nil, client.ConfigImportResolution{IntentVersion: in.JSON200.Version}))
			},
			"save a config import": func() (int, []byte, error) {
				return code(h.c.SaveConfigImportWithResponse(ctx, cl.Id, "ci-none", nil, client.ConfigImportSave{}))
			},
		}
		for name, write := range writes {
			status, body, err := write()
			if err != nil {
				t.Fatal(err)
			}
			if status != http.StatusConflict || !strings.Contains(string(body), `"type":"https://minosd.io/problems/described-cluster"`) {
				t.Errorf("%s: %d %s", name, status, body)
			}
		}
		if after, _ := h.c.GetClusterIntentWithResponse(ctx, cl.Id); after.JSON200 == nil || after.JSON200.Version != in.JSON200.Version {
			t.Error("a refused write changed the intent")
		}
	})

	t.Run("a new version of the description renders again; the same files change nothing", func(t *testing.T) {
		d, _ := h.c.GetClusterDescriptionWithResponse(ctx, cl.Id)
		w := describedWrite()
		w.Files[2].Text = ptr("machine:\n  sysctls:\n    net.core.somaxconn: \"9\"\n")
		r, err := h.c.ReplaceClusterDescriptionWithResponse(ctx, cl.Id, &client.ReplaceClusterDescriptionParams{IfMatch: quoted(d.JSON200.Etag)}, w)
		if err != nil || r.JSON200 == nil {
			t.Fatalf("%v %d %s", err, r.StatusCode(), r.Body)
		}
		in, _ := h.c.GetClusterIntentWithResponse(ctx, cl.Id)
		if in.JSON200.Version != 4 {
			t.Errorf("version %d, want 4", in.JSON200.Version)
		}
		if dv := in.JSON200.DescriptionVersion; dv == nil || *dv != 2 {
			t.Errorf("descriptionVersion %v, want 2", dv)
		}
		// Every layer of the earlier rendering is gone.
		want := `role controlplane "9"|role worker "9"|role worker "2"|match hostname=w-1 "3"|match hostname=w-1 "4"`
		if got := layerLines(t, h, cl.Id); got != want {
			t.Errorf("layers\n%s\nwant\n%s", got, want)
		}
		if _, err := h.c.ReplaceClusterDescriptionWithResponse(ctx, cl.Id, &client.ReplaceClusterDescriptionParams{IfMatch: `"stale"`}, w); err != nil {
			t.Fatal(err)
		}
		if again, _ := h.c.GetClusterIntentWithResponse(ctx, cl.Id); again.JSON200.Version != 4 {
			t.Errorf("the same files gave version %d", again.JSON200.Version)
		}
	})

	t.Run("deleted, the description leaves the intent as rendered and writable", func(t *testing.T) {
		if r, err := h.c.DeleteClusterDescriptionWithResponse(ctx, cl.Id, nil); err != nil || r.StatusCode() != http.StatusNoContent {
			t.Fatalf("%v %d", err, r.StatusCode())
		}
		in, _ := h.c.GetClusterIntentWithResponse(ctx, cl.Id)
		if in.JSON200 == nil || in.JSON200.Version != 4 {
			t.Fatalf("the intent after the delete: %+v", in.JSON200)
		}
		if in.JSON200.DescriptionVersion != nil {
			t.Errorf("descriptionVersion %d after the delete", *in.JSON200.DescriptionVersion)
		}
		r, err := h.c.CreateIntentLayerWithResponse(ctx, cl.Id, nil, client.IntentLayerWrite{Target: roleTarget(t, client.Worker), Patches: "machine:\n  sysctls:\n    a.b: \"1\"\n"})
		if err != nil || r.StatusCode() != http.StatusCreated {
			t.Errorf("a layer after the delete: %v %d %s", err, r.StatusCode(), r.Body)
		}
	})

	t.Run("an intent of the whole form is not replaced", func(t *testing.T) {
		ci := newConfigImport(t, h, "rendered-whole")
		if r, err := h.c.SaveConfigImportWithResponse(ctx, ci.ClusterId, ci.Id, nil, client.ConfigImportSave{Form: ptr(client.IntentFormWhole)}); err != nil || r.StatusCode() != http.StatusCreated {
			t.Fatalf("save the import: %v %d %s", err, r.StatusCode(), r.Body)
		}
		r, err := h.c.CreateClusterDescriptionWithResponse(ctx, ci.ClusterId, nil, describedWrite())
		if err != nil || r.StatusCode() != http.StatusConflict || r.ApplicationproblemJSON409 == nil || r.ApplicationproblemJSON409.Type == nil || *r.ApplicationproblemJSON409.Type != "https://minosd.io/problems/whole-intent" {
			t.Errorf("%v %d %s", err, r.StatusCode(), r.Body)
		}
		if d, _ := h.c.GetClusterDescriptionWithResponse(ctx, ci.ClusterId); d.StatusCode() != http.StatusNotFound {
			t.Errorf("a description was kept: %d", d.StatusCode())
		}
	})
}
