package apiserver

import (
	"context"
	"strings"
	"testing"

	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/auth"
	"github.com/minosfleet/minosd/internal/intent"
	view "github.com/minosfleet/minosd/internal/intent/intentview"
	"github.com/minosfleet/minosd/internal/store"
)

// A rendering of an intent of the settings form gives the settings that
// reach the machine, merged narrower over broader as the agent merges
// them, each value with the part that set it: a worker gets the workers'
// layer over the text, a control plane the text alone. A machine that is
// not the cluster's gets 404, and parts that do not merge get 409.
func TestASettingsIntentRendersTheSettingsThatReachTheMachine(t *testing.T) {
	h := newChosenHub(t, true, "10.5.0.2", "10.5.0.3")
	h.putSettings("machine:\n  sysctls:\n    net.core.somaxconn: \"1024\"\n    vm.swappiness: \"10\"\n  certSANs: !replace\n    - a.example\n", "1.14")
	h.write(func(q store.Queries) error {
		return q.PutIntentLayer(h.ctx, store.IntentLayer{ID: "ly-w", ClusterID: "cl-1", Target: `{"kind":"role","role":"worker"}`,
			Patches: "machine:\n  sysctls:\n    net.core.somaxconn: \"4096\"\n  features:\n    diskQuotaSupport: !remove\n", SavedByKind: "anonymous", Etag: "e"})
	})
	as := func(role auth.Role) context.Context {
		return auth.WithPrincipal(h.ctx, &auth.Principal{Kind: auth.KindUser, UserID: "us-1", Grants: []auth.Grant{{Role: role, Clusters: []string{"cl-1"}}}})
	}
	if resp, err := h.s.RenderClusterIntent(as(auth.Viewer), server.RenderClusterIntentRequestObject{ClusterId: "cl-1", MachineId: h.ids[0]}); err != nil {
		t.Fatal(err)
	} else if _, ok := resp.(server.RenderClusterIntent403ApplicationProblemPlusJSONResponse); !ok {
		t.Errorf("a viewer read the settings: %#v", resp)
	}
	render := func(id string) server.RenderClusterIntentResponseObject {
		t.Helper()
		resp, err := h.s.RenderClusterIntent(as(auth.Operator), server.RenderClusterIntentRequestObject{ClusterId: "cl-1", MachineId: id})
		if err != nil {
			t.Fatal(err)
		}
		return resp
	}
	fields := func(r server.IntentRendering) map[string]string {
		lines := strings.Split(r.Text, "\n")
		out := map[string]string{}
		for _, f := range r.Fields {
			layer := ""
			if f.LayerId != nil {
				layer = *f.LayerId
			}
			at := "?"
			if f.Line != nil && int(*f.Line) <= len(lines) {
				at = strings.TrimSpace(lines[*f.Line-1])
			}
			out[f.Document+" "+f.Path] = layer + " | " + at
		}
		return out
	}

	cp, ok := render(h.ids[0]).(server.RenderClusterIntent200JSONResponse)
	if !ok {
		t.Fatalf("the control plane's rendering: %#v", render(h.ids[0]))
	}
	want := map[string]string{
		"v1alpha1 machine.sysctls.\"net.core.somaxconn\"": ` | net.core.somaxconn: "1024"`,
		"v1alpha1 machine.sysctls.\"vm.swappiness\"":      ` | vm.swappiness: "10"`,
		"v1alpha1 machine.certSANs":                       ` | certSANs: !replace`,
	}
	if got := fields(server.IntentRendering(cp)); !equalMaps(got, want) {
		t.Errorf("the control plane's fields:\n got %v\nwant %v\n%s", got, want, cp.Text)
	}
	if strings.Contains(cp.Text, "4096") || strings.Contains(cp.Text, "diskQuotaSupport") {
		t.Errorf("the workers' layer reached the control plane:\n%s", cp.Text)
	}

	w, ok := render(h.ids[1]).(server.RenderClusterIntent200JSONResponse)
	if !ok {
		t.Fatalf("the worker's rendering: %#v", render(h.ids[1]))
	}
	want = map[string]string{
		"v1alpha1 machine.sysctls.\"net.core.somaxconn\"": `ly-w | net.core.somaxconn: "4096"`,
		"v1alpha1 machine.sysctls.\"vm.swappiness\"":      ` | vm.swappiness: "10"`,
		"v1alpha1 machine.certSANs":                       ` | certSANs: !replace`,
		"v1alpha1 machine.features.diskQuotaSupport":      `ly-w | diskQuotaSupport: !remove`,
	}
	if got := fields(server.IntentRendering(w)); !equalMaps(got, want) {
		t.Errorf("the worker's fields:\n got %v\nwant %v\n%s", got, want, w.Text)
	}
	if w.Version != 1 || w.MachineId != h.ids[1] || len(w.LabelLayerIds) != 0 {
		t.Errorf("the worker's rendering: version %d, machine %s, label layers %v", w.Version, w.MachineId, w.LabelLayerIds)
	}

	if _, ok := render("m-nowhere").(server.RenderClusterIntent404ApplicationProblemPlusJSONResponse); !ok {
		t.Errorf("a machine that is not the cluster's: %#v", render("m-nowhere"))
	}

	// A narrower value in a document a broader part removes whole does not
	// merge, though each text passes its check: the agent refuses the
	// machine, and the rendering says so.
	h.putSettings("apiVersion: v1alpha1\nkind: KmsgLogConfig\nname: remote\n$patch: delete\n", "1.14")
	h.write(func(q store.Queries) error {
		return q.PutIntentLayer(h.ctx, store.IntentLayer{ID: "ly-w", ClusterID: "cl-1", Target: `{"kind":"role","role":"worker"}`,
			Patches: "apiVersion: v1alpha1\nkind: KmsgLogConfig\nname: remote\nurl: udp://10.0.0.1:514\n", SavedByKind: "anonymous", Etag: "e2"})
	})
	if _, ok := render(h.ids[0]).(server.RenderClusterIntent200JSONResponse); !ok {
		t.Errorf("the control plane, which the layer does not reach: %#v", render(h.ids[0]))
	}
	if r, ok := render(h.ids[1]).(server.RenderClusterIntent409ApplicationProblemPlusJSONResponse); !ok || r.Detail == nil || !strings.Contains(*r.Detail, "do not merge") {
		t.Errorf("parts that do not merge: %#v", render(h.ids[1]))
	}

	// A text the settings' checks refuse is not rendered.
	h.putSettings("machine:\n  token: abc\n", "1.14")
	if _, ok := render(h.ids[0]).(server.RenderClusterIntent409ApplicationProblemPlusJSONResponse); !ok {
		t.Errorf("a refused text: %#v", render(h.ids[0]))
	}
}

func equalMaps(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if w, ok := b[k]; !ok || w != v {
			return false
		}
	}
	return true
}

// With a config import, a rendering of an intent of the settings form is
// the machine's whole configuration as the agent rendered it in that
// read, each field with what gives it: a setting (its part) or Talos's
// base, the cluster's secrets kept. An import that rendered another
// version, a machine the agent did not render, an import that is not the
// cluster's, and an intent of another form get no rendering.
func TestASettingsIntentRendersTheWholeConfigurationFromAnImport(t *testing.T) {
	h := newChosenHub(t, true, "10.5.0.2", "10.5.0.3")
	h.putSettings("machine:\n  sysctls:\n    net.core.somaxconn: \"1024\"\n", "1.14")
	h.write(func(q store.Queries) error {
		if err := q.PutIntentLayer(h.ctx, store.IntentLayer{ID: "ly-w", ClusterID: "cl-1", Target: `{"kind":"role","role":"worker"}`,
			Patches: "machine:\n  sysctls:\n    vm.swappiness: \"10\"\n", SavedByKind: "anonymous", Etag: "e"}); err != nil {
			return err
		}
		// An empty map only states its path: what is under it is the base's.
		return q.PutIntentLayer(h.ctx, store.IntentLayer{ID: "ly-e", ClusterID: "cl-1", Target: `{"kind":"role","role":"worker"}`,
			Patches: "machine:\n  install: {}\n", SavedByKind: "anonymous", Etag: "e"})
	})
	read := "version: v1alpha1\nmachine:\n  type: !kept\n  token: !kept\n"
	worker := "version: v1alpha1\nmachine:\n  type: !kept\n  token: !kept\n  install:\n    disk: /dev/vda\n  sysctls:\n    net.core.somaxconn: \"1024\"\n    vm.swappiness: \"10\"\n"
	h.putReadImport("ci-1", []view.ImportMachine{
		{ID: h.ids[0], Role: "controlplane", Text: read, RenderedReason: "noCluster"},
		{ID: h.ids[1], Role: "worker", Text: read, Rendered: worker, RenderedVersion: 1},
	})
	h.putReadImport("ci-bad", []view.ImportMachine{{ID: h.ids[1], Role: "worker", Text: read, Rendered: "machine: [\n", RenderedVersion: 1}})
	h.putReadImport("ci-old", []view.ImportMachine{{ID: h.ids[1], Role: "worker", Text: read, Rendered: worker, RenderedVersion: 9}})
	op := auth.WithPrincipal(h.ctx, &auth.Principal{Kind: auth.KindUser, UserID: "us-1", Grants: []auth.Grant{{Role: auth.Operator, Clusters: []string{"cl-1"}}}})
	render := func(machine, imp string) server.RenderClusterIntentResponseObject {
		t.Helper()
		resp, err := h.s.RenderClusterIntent(op, server.RenderClusterIntentRequestObject{ClusterId: "cl-1", MachineId: machine, Params: server.RenderClusterIntentParams{ConfigImport: &imp}})
		if err != nil {
			t.Fatal(err)
		}
		return resp
	}
	w, ok := render(h.ids[1], "ci-1").(server.RenderClusterIntent200JSONResponse)
	if !ok {
		t.Fatalf("the worker's whole configuration: %#v", render(h.ids[1], "ci-1"))
	}
	got := map[string]string{}
	for _, f := range w.Fields {
		what := "text"
		switch {
		case f.TalosDefault != nil && *f.TalosDefault:
			what = "base"
		case f.LayerId != nil:
			what = *f.LayerId
		}
		if f.Kept {
			what += ",kept"
		}
		got[f.Path] = what
	}
	want := map[string]string{
		"machine.type": "base,kept", "machine.token": "base,kept", "machine.install.disk": "base",
		`machine.sysctls."net.core.somaxconn"`: "text", `machine.sysctls."vm.swappiness"`: "ly-w",
	}
	if !equalMaps(got, want) {
		t.Errorf("the fields' origins:\n got %v\nwant %v", got, want)
	}
	if !strings.Contains(w.Text, "disk: /dev/vda") || w.Version != 1 {
		t.Errorf("the text or the version: %d\n%s", w.Version, w.Text)
	}
	conflict := func(name string, resp server.RenderClusterIntentResponseObject, says string) {
		t.Helper()
		c, ok := resp.(server.RenderClusterIntent409ApplicationProblemPlusJSONResponse)
		if !ok || c.Detail == nil || !strings.Contains(*c.Detail, says) {
			t.Errorf("%s: %#v", name, resp)
		}
	}
	if _, ok := render("ma-nowhere", "ci-1").(server.RenderClusterIntent404ApplicationProblemPlusJSONResponse); !ok {
		t.Errorf("a machine that is not the cluster's: %#v", render("ma-nowhere", "ci-1"))
	}
	conflict("a machine the agent did not render", render(h.ids[0], "ci-1"), "noCluster")
	conflict("a rendering that cannot be read", render(h.ids[1], "ci-bad"), "cannot be read")
	conflict("an import of another version", render(h.ids[1], "ci-old"), "version 9")
	if _, ok := render(h.ids[1], "ci-nowhere").(server.RenderClusterIntent404ApplicationProblemPlusJSONResponse); !ok {
		t.Errorf("an import that is not the cluster's: %#v", render(h.ids[1], "ci-nowhere"))
	}
	// An intent of the whole form reads no whole configuration of an import.
	h.write(func(q store.Queries) error {
		row, err := q.GetClusterIntent(h.ctx, "cl-1")
		if err != nil {
			return err
		}
		row.Form, row.Contract, row.Patches, row.Version, row.Digest = string(server.IntentFormWhole), "", read, 2, intent.Digest(read)
		return q.PutClusterIntent(h.ctx, row)
	})
	conflict("an intent of the whole form", render(h.ids[1], "ci-1"), "settings form only")
}
