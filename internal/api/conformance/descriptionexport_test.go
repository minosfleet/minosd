package conformance_test

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/api/client"
	"github.com/minosfleet/minosd/internal/api/memory"
)

// The export of a cluster's intent: nothing before the machines report
// their versions; then the machines and versions alone; then the intent's
// text and layers as description files, a labels layer left out and
// said. The export, pushed as it is, gives the cluster the same layers.
// Reading it changes nothing.
func testDescriptionExport(t *testing.T, h *harness) {
	ctx := context.Background()
	cl := attach(t, h, "exported")
	export := func(t *testing.T) client.DescriptionExport {
		t.Helper()
		r, err := h.c.GetClusterDescriptionExportWithResponse(ctx, cl.Id)
		if err != nil || r.JSON200 == nil {
			t.Fatalf("export: %v %d %s", err, r.StatusCode(), r.Body)
		}
		return *r.JSON200
	}
	if r, err := h.c.GetClusterDescriptionExportWithResponse(ctx, cl.Id); err != nil || r.StatusCode() != http.StatusConflict {
		t.Fatalf("before any machine reports: %v %d", err, r.StatusCode())
	}
	if r, err := h.c.GetClusterDescriptionExportWithResponse(ctx, "cl-none"); err != nil || r.StatusCode() != http.StatusNotFound {
		t.Fatalf("no such cluster: %v %d", err, r.StatusCode())
	}
	if err := h.srv.Observe(cl.Id, observation(cl.Id, time.Date(2026, 12, 18, 0, 0, 0, 0, time.UTC))); err != nil {
		t.Fatal(err)
	}

	t.Run("without an intent", func(t *testing.T) {
		ex := export(t)
		text := *ex.Files[0].Text
		if ex.IntentVersion != nil || ex.Partial || len(ex.Omitted) != 0 || len(ex.Files) != 1 || ex.File != "cluster.yaml" {
			t.Errorf("%+v", ex)
		}
		for _, s := range []string{"name: exported", "talos: v1.14.5", "kubernetes: v1.35.1", "contract: v1.14", "{hostname: cp-1}", "{hostname: w-1}"} {
			if !strings.Contains(text, s) {
				t.Errorf("no %q in\n%s", s, text)
			}
		}
	})

	sysctl := func(v string) string { return "machine:\n  sysctls:\n    net.core.somaxconn: \"" + v + "\"\n" }
	if r, err := h.c.CreateClusterIntentWithResponse(ctx, cl.Id, nil, client.ClusterIntentCreate{Contract: ptr("1.14"), Patches: ptr(sysctl("1"))}); err != nil || r.StatusCode() != http.StatusCreated {
		t.Fatalf("create intent: %v", err)
	}
	coverObserved(t, h, cl.Id)
	labels := ""
	for _, w := range []client.IntentLayerWrite{
		{Target: machineTarget(t, memory.MachineID(cl.Id, "uuid-w-1")), Patches: sysctl("4")},
		{Target: roleTarget(t, client.Worker), Patches: sysctl("2")},
		{Target: labelsTarget(t, map[string]string{"tier": "web"}), Patches: sysctl("3")},
	} {
		r, err := h.c.CreateIntentLayerWithResponse(ctx, cl.Id, nil, w)
		if err != nil || r.JSON201 == nil {
			t.Fatalf("create layer: %v %d %s", err, r.StatusCode(), r.Body)
		}
		if k, _ := w.Target.Discriminator(); k == "labels" {
			labels = r.JSON201.Id
		}
	}
	in, err := h.c.GetClusterIntentWithResponse(ctx, cl.Id)
	if err != nil || in.JSON200 == nil {
		t.Fatal(err)
	}
	version := in.JSON200.Version

	t.Run("the intent as files", func(t *testing.T) {
		ex := export(t)
		if ex.IntentVersion == nil || *ex.IntentVersion != version || !ex.Partial || len(ex.Omitted) != 1 ||
			ex.Omitted[0].Omission != client.ExportOmittedLabelsLayer || ex.Omitted[0].LayerId == nil || *ex.Omitted[0].LayerId != labels {
			t.Errorf("%+v", ex)
		}
		var paths []string
		for _, f := range ex.Files {
			paths = append(paths, f.Path)
		}
		if want := []string{"cluster.yaml", "patches/all.yaml", "patches/role-worker.yaml", "patches/machines/w-1.yaml"}; !slices.Equal(paths, want) {
			t.Errorf("files %v, want %v", paths, want)
		}
		// Reading the export twice gives the same, and saves nothing.
		if again := export(t); *again.Files[0].Text != *ex.Files[0].Text {
			t.Error("a second export differs")
		}
		if d, _ := h.c.GetClusterDescriptionWithResponse(ctx, cl.Id); d.StatusCode() != http.StatusNotFound {
			t.Errorf("a description was kept: %d", d.StatusCode())
		}
		if in, _ := h.c.GetClusterIntentWithResponse(ctx, cl.Id); in.JSON200 == nil || in.JSON200.Version != version {
			t.Error("the export changed the intent")
		}

		// Pushed as it is, the export gives the layers the intent gave,
		// the labels layer aside.
		w := client.ClusterDescriptionWrite{File: ex.File, Files: ex.Files}
		r, err := h.c.CreateClusterDescriptionWithResponse(ctx, cl.Id, nil, w)
		if err != nil || r.StatusCode() != http.StatusCreated {
			t.Fatalf("push the export: %v %d %s", err, r.StatusCode(), r.Body)
		}
		want := `role controlplane "1"|role worker "1"|role worker "2"|match hostname=w-1 "4"`
		if got := layerLines(t, h, cl.Id); got != want {
			t.Errorf("layers after the push:\n%s\nwant\n%s", got, want)
		}
		// A described cluster exports its rendering: `all` comes back as
		// its pair of role layers, and the machine's layer, now one by
		// keys no agent has matched here, is left out and said.
		after := export(t)
		paths = nil
		for _, f := range after.Files {
			paths = append(paths, f.Path)
		}
		// The hub covers a described machine once the agent matched it, and
		// says so until then; the in-memory one matches at the push.
		omitted := slices.DeleteFunc(slices.Clone(after.Omitted), func(o client.DescriptionExportOmitted) bool {
			return o.Omission == client.ExportOmittedNoMachineCovered
		})
		if want := []string{"cluster.yaml", "patches/role-controlplane.yaml", "patches/role-worker.yaml", "patches/role-worker-2.yaml"}; !slices.Equal(paths, want) ||
			len(omitted) != 1 || omitted[0].Omission != client.ExportOmittedMatchUnresolved {
			t.Errorf("the export of the rendering: %v %+v", paths, after.Omitted)
		}
	})
}

// Settings no machine was read for yet are exported over a generated base,
// with their contract, and what is missing is said: a description names the
// machines it covers.
func testDescriptionExportOfSettings(t *testing.T, h *harness) {
	ctx := context.Background()
	cl := attach(t, h, "exported-settings")
	if err := h.srv.Observe(cl.Id, observation(cl.Id, time.Date(2026, 12, 18, 0, 0, 0, 0, time.UTC))); err != nil {
		t.Fatal(err)
	}
	const text = "machine:\n  sysctls: !replace\n    net.core.somaxconn: \"1\"\n"
	if r, err := h.c.CreateClusterIntentWithResponse(ctx, cl.Id, nil, client.ClusterIntentCreate{Patches: ptr(text), Contract: ptr("1.13")}); err != nil || r.StatusCode() != http.StatusCreated {
		t.Fatalf("create settings: %v %s", err, r.Body)
	}
	r, err := h.c.GetClusterDescriptionExportWithResponse(ctx, cl.Id)
	if err != nil || r.JSON200 == nil {
		t.Fatalf("export: %v %s", err, r.Body)
	}
	ex := *r.JSON200
	if len(ex.Omitted) != 1 || ex.Omitted[0].Omission != client.ExportOmittedNoMachineCovered || !ex.Partial {
		t.Errorf("omitted: %+v", ex.Omitted)
	}
	if len(ex.Files) != 2 || *ex.Files[1].Text != text || !strings.Contains(*ex.Files[0].Text, "base: generated") || !strings.Contains(*ex.Files[0].Text, "contract: v1.13") || strings.Contains(*ex.Files[0].Text, "hostname") {
		t.Errorf("files: %+v\n%s", ex.Files, *ex.Files[0].Text)
	}
}

// A viewer reads the export's paths, never a file's text; an operator
// reads the text.
func TestOnlyOperatorsReadTheExportsText(t *testing.T) {
	ctx := context.Background()
	h := newHarnessOf(t, stored)
	cl := attach(t, h, "export-readers")
	if err := h.srv.Observe(cl.Id, observation(cl.Id, time.Date(2026, 12, 18, 0, 0, 0, 0, time.UTC))); err != nil {
		t.Fatal(err)
	}
	const planted = "PLANTEDexportTEXT"
	if r, err := h.c.CreateClusterIntentWithResponse(ctx, cl.Id, nil, client.ClusterIntentCreate{Contract: ptr("1.14"), Patches: ptr("machine:\n  sysctls:\n    net.core.somaxconn: \"" + planted + "\"\n")}); err != nil || r.StatusCode() != http.StatusCreated {
		t.Fatalf("create intent: %v", err)
	}
	for subject, role := range map[string]client.Role{"x-viewer": client.Viewer, "x-operator": client.Operator} {
		user := h.hub.user(t, subject)
		bind(t, h, client.SubjectKindUser, user, role, cl.Id)
		got, err := as(t, h, h.hub.session(t, user)).GetClusterDescriptionExportWithResponse(ctx, cl.Id)
		if err != nil || got.JSON200 == nil || len(got.JSON200.Files) != 2 || got.JSON200.Files[1].Path != "patches/all.yaml" {
			t.Fatalf("%s: %v %s", role, err, got.Body)
		}
		hidden := got.JSON200.Files[0].Text == nil && got.JSON200.Files[1].Text == nil && !strings.Contains(string(got.Body), planted)
		if (role == client.Viewer) != hidden {
			t.Errorf("%s read %s", role, got.Body)
		}
	}
}
