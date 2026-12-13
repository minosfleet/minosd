package conformance_test

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/api/client"
	"github.com/minosfleet/minosd/internal/api/memory"
	"github.com/minosfleet/minosd/internal/intent/intentview"
)

// importFacts are the import facts of the machines of observation(): two
// control planes and a worker.
func importFacts(clusterID string) *intentview.ImportFacts {
	cp1, cp2, w1 := memory.MachineID(clusterID, "uuid-cp-1"), memory.MachineID(clusterID, "uuid-cp-2"), memory.MachineID(clusterID, "uuid-w-1")
	ids := []string{cp1, cp2, w1}
	// The facts name machines by their position in the sorted ids.
	at := func(id string) int {
		n := 0
		for _, o := range ids {
			if o < id {
				n++
			}
		}
		return n
	}
	sorted := make([]string, 3)
	for _, id := range ids {
		sorted[at(id)] = id
	}
	c := func(kind, v string, machines ...string) intentview.ImportValue {
		ms := []int{}
		for _, m := range machines {
			ms = append(ms, at(m))
		}
		return intentview.ImportValue{Kind: kind, Clear: &v, Machines: ms}
	}
	return &intentview.ImportFacts{Machines: sorted, NotRead: []string{}, MembersRead: true, Settings: []intentview.ImportSetting{
		{Document: "v1alpha1", Path: "machine.features.hostDNS.enabled", Names: []string{"machine", "features", "hostDNS", "enabled"},
			Values: []intentview.ImportValue{c("bool", "true", cp1, cp2, w1)}},
		{Document: "v1alpha1", Path: "machine.nodeLabels{=team}", Names: []string{"machine", "nodeLabels", "team"},
			Values: []intentview.ImportValue{c("label", "payments", cp1, cp2), c("label", "billing", w1)}},
		{Document: "v1alpha1", Path: "machine.kubelet.extraArgs{=max-pods}", Names: []string{"machine", "kubelet", "extraArgs", "max-pods"},
			Values: []intentview.ImportValue{{Kind: "text", Machines: []int{at(cp1), at(cp2), at(w1)}}}},
		{Document: "v1alpha1", Path: "machine.kubelet.image", Names: []string{"machine", "kubelet", "image"},
			Values: []intentview.ImportValue{c("enum", "ghcr.io/siderolabs/kubelet:v1.35.1", cp1, cp2, w1)}},
	}}
}

// testIntentImport: an import proposal is made from the last report's
// facts with the hub's code on both implementations; images and digests are
// left out; a cluster with an intent, or without facts, gets 409.
func testIntentImport(t *testing.T, h *harness) {
	ctx := context.Background()
	booted := time.Date(2026, 12, 4, 0, 0, 0, 0, time.UTC)
	observed := func(t *testing.T, name string, withFacts bool) client.Cluster {
		t.Helper()
		cl := attach(t, h, name)
		o := observation(cl.Id, booted)
		if withFacts {
			o.Import = importFacts(cl.Id)
			// The kinds of each machine's documents: a mirror on the control
			// planes, a KubeNodeConfig (which the import reads) on one.
			cp1, cp2, w1 := memory.MachineID(cl.Id, "uuid-cp-1"), memory.MachineID(cl.Id, "uuid-cp-2"), memory.MachineID(cl.Id, "uuid-w-1")
			o.Rewrite = &intentview.RewriteFacts{RoleHolders: []string{}, HoldersKnown: true, MembersRead: true, Documents: map[string][]string{
				cp1: {"KubeNodeConfig", "RegistryMirrorConfig", "v1alpha1"}, cp2: {"RegistryMirrorConfig", "v1alpha1"}, w1: {"v1alpha1"},
			}}
		}
		if err := h.srv.Observe(cl.Id, o); err != nil {
			t.Fatal(err)
		}
		return cl
	}

	t.Run("a proposal by part, images and digests left out", func(t *testing.T) {
		cl := observed(t, "import-ok", true)
		resp, err := h.c.GetIntentImportProposalWithResponse(ctx, cl.Id)
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "proposal", resp.StatusCode(), http.StatusOK, resp.Body)
		p := resp.JSON200
		if p.ClusterId != cl.Id || p.Machines != 3 || p.ControlPlanes != 2 || p.Workers != 1 || len(p.RefusedParts) != 0 {
			t.Fatalf("proposal %+v", p)
		}
		var kinds []string
		for _, part := range p.Parts {
			kind := "text"
			if part.Target != nil {
				kind, _ = part.Target.Discriminator()
			}
			kinds = append(kinds, kind)
		}
		if strings.Join(kinds, " ") != "text role role" {
			t.Fatalf("parts %q", kinds)
		}
		if p.Parts[0].Patches != "machine:\n  features:\n    hostDNS:\n      enabled: true\n" {
			t.Errorf("the text:\n%s", p.Parts[0].Patches)
		}
		if !strings.Contains(p.Parts[1].Patches, "team: payments") || !strings.Contains(p.Parts[2].Patches, "team: billing") {
			t.Errorf("the role layers:\n%s\n%s", p.Parts[1].Patches, p.Parts[2].Patches)
		}
		for _, part := range p.Parts {
			if strings.Contains(part.Patches, "image") || strings.Contains(part.Patches, "max-pods") {
				t.Errorf("an image or a digest's field is proposed:\n%s", part.Patches)
			}
		}
		left := map[string]client.IntentImportLeftOutReason{}
		for _, l := range p.LeftOut {
			left[l.Path] = l.Reason
			if l.Machines != 3 {
				t.Errorf("%s left out on %d machines, want 3", l.Path, l.Machines)
			}
		}
		if len(left) != 2 || left["machine.kubelet.extraArgs{=max-pods}"] != client.IntentImportLeftOutReasonDigest ||
			left["machine.kubelet.image"] != client.IntentImportLeftOutReasonImage {
			t.Errorf("left out %v", left)
		}
		// The documents the import does not read are named by kind, with
		// the machines that hold them; those it reads are not.
		if p.DocumentsRead == nil || *p.DocumentsRead != 3 || p.UnreadDocuments == nil || len(*p.UnreadDocuments) != 1 ||
			(*p.UnreadDocuments)[0].Kind != "RegistryMirrorConfig" || (*p.UnreadDocuments)[0].Machines != 2 {
			t.Errorf("documents not read %+v of %v machines", p.UnreadDocuments, p.DocumentsRead)
		}

		// The proposal's parts are saved with the existing operations; the
		// cluster then has an intent, and the import is refused.
		in, err := h.c.CreateClusterIntentWithResponse(ctx, cl.Id, nil, client.ClusterIntentCreate{Patches: &p.Parts[0].Patches})
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "save the text", in.StatusCode(), http.StatusCreated, in.Body)
		layer, err := h.c.CreateIntentLayerWithResponse(ctx, cl.Id, nil, client.IntentLayerWrite{Target: *p.Parts[1].Target, Patches: p.Parts[1].Patches})
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "save a layer", layer.StatusCode(), http.StatusCreated, layer.Body)
		again, err := h.c.GetIntentImportProposalWithResponse(ctx, cl.Id)
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "with an intent", again.StatusCode(), http.StatusConflict, again.Body)
		if again.ApplicationproblemJSON409 == nil || again.ApplicationproblemJSON409.Conflict != client.IntentImportConflictHasIntent {
			t.Errorf("the conflict with an intent: %s", again.Body)
		}
	})

	t.Run("no facts, no proposal", func(t *testing.T) {
		cl := observed(t, "import-none", false)
		resp, err := h.c.GetIntentImportProposalWithResponse(ctx, cl.Id)
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "without facts", resp.StatusCode(), http.StatusConflict, resp.Body)
		if resp.ApplicationproblemJSON409 == nil || resp.ApplicationproblemJSON409.Conflict != client.IntentImportConflictNotReported {
			t.Errorf("the conflict without facts: %s", resp.Body)
		}
		missing, err := h.c.GetIntentImportProposalWithResponse(ctx, "cl-nosuchcluster")
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "no such cluster", missing.StatusCode(), http.StatusNotFound, missing.Body)
	})

	t.Run("only those who read the text read a proposal", func(t *testing.T) {
		if h.kind != stored {
			t.Skip("the in-memory implementation checks no credential")
		}
		cl := observed(t, "import-readers", true)
		for subject, role := range map[string]client.Role{"import-viewer": client.Viewer, "import-operator": client.Operator} {
			user := h.hub.user(t, subject)
			bind(t, h, client.SubjectKindUser, user, role, cl.Id)
			resp, err := as(t, h, h.hub.session(t, user)).GetIntentImportProposalWithResponse(ctx, cl.Id)
			if err != nil {
				t.Fatal(err)
			}
			want := http.StatusOK
			if role == client.Viewer {
				want = http.StatusForbidden
			}
			wantStatus(t, string(role), resp.StatusCode(), want, resp.Body)
			if role == client.Viewer && strings.Contains(string(resp.Body), "payments") {
				t.Errorf("a viewer read a value: %s", resp.Body)
			}
		}
	})
}
