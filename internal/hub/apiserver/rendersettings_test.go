package apiserver

import (
	"context"
	"strings"
	"testing"

	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/auth"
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
