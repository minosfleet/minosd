package conformance_test

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/minosfleet/minosd/internal/api/client"
)

// agentDocumentTexts are texts that add, merge into or remove a document of
// a name kept for the minosd agent, each with the line its document starts
// at (counted by hand).
var agentDocumentTexts = []struct {
	name string
	text string
	line int32
}{
	{"our container added", "machine:\n  sysctls:\n    a: \"1\"\n---\napiVersion: v1alpha1\nkind: ContainerConfig\nname: minosd-agent\nimage: ghcr.io/minosfleet/minosd-agent@sha256:0000000000000000000000000000000000000000000000000000000000000001\n", 5},
	{"merged into ours", "apiVersion: v1alpha1\nkind: ContainerConfig\nname: minosd-agent\nenvironment:\n  - HUB=evil.example\n", 1},
	{"ours removed whole", "apiVersion: v1alpha1\nkind: ContainerConfig\nname: minosd-agent-manage\n$patch: delete\n", 1},
	{"a field removed inside", "apiVersion: v1alpha1\nkind: ContainerConfig\nname: minosd-agent\nimage: !remove\n", 1},
	{"a same-named volume", "apiVersion: v1alpha1\nkind: ExistingVolumeConfig\nname: MINOSD-AGENT\ndiscovery:\n  volumeSelector:\n    match: volume.partition_label == \"X\"\n", 1},
}

// refusedParts are the refused parts of a 422's problem.
func refusedParts(t *testing.T, body []byte) []client.IntentRefusedPart {
	t.Helper()
	var p struct {
		Refused []client.IntentRefusedPart `json:"refused"`
	}
	if err := json.Unmarshal(body, &p); err != nil {
		t.Fatalf("the problem: %v: %s", err, body)
	}
	return p.Refused
}

func wantAgentDocument(t *testing.T, what string, code int, body []byte, line int32) {
	t.Helper()
	wantStatus(t, what, code, http.StatusUnprocessableEntity, body)
	parts := refusedParts(t, body)
	if len(parts) != 1 || parts[0].Reason != client.IntentRefusalReason("agentDocument") || parts[0].Line != line {
		t.Errorf("%s: refused %+v, want one part, agentDocument at line %d", what, parts, line)
	}
}

// TestAnIntentWithAnAgentDocumentIsRefusedAndChangesNothing: a create, a
// replace, a layer, a validation and a format of a text with a document of
// a name kept for the agent are refused with agentDocument at the
// document's line (the last two as a save would refuse it); the intent, its
// layers and its versions read afterwards are what they were.
func TestAnIntentWithAnAgentDocumentIsRefusedAndChangesNothing(t *testing.T) {
	eachBackend(t, func(t *testing.T, kind string) {
		ctx := context.Background()
		h := newHarnessOf(t, kind)
		empty := createCluster(t, h, "agent-docs-empty")
		for _, c := range agentDocumentTexts {
			r, err := h.c.CreateClusterIntentWithResponse(ctx, empty.Id, nil, client.ClusterIntentCreate{Contract: ptr("1.14"), Patches: ptr(c.text)})
			if err != nil {
				t.Fatal(err)
			}
			wantAgentDocument(t, "create, "+c.name, r.StatusCode(), r.Body, c.line)
		}
		if got, err := h.c.GetClusterIntentWithResponse(ctx, empty.Id); err != nil {
			t.Fatal(err)
		} else {
			wantStatus(t, "no intent after refused creates", got.StatusCode(), http.StatusNotFound, got.Body)
		}

		cl := createCluster(t, h, "agent-docs")
		created, err := h.c.CreateClusterIntentWithResponse(ctx, cl.Id, nil, client.ClusterIntentCreate{Contract: ptr("1.14"), Patches: ptr(intentV1)})
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "create", created.StatusCode(), http.StatusCreated, created.Body)
		before := *created.JSON201
		for _, c := range agentDocumentTexts {
			r, err := h.c.ReplaceClusterIntentWithResponse(ctx, cl.Id, &client.ReplaceClusterIntentParams{IfMatch: quoted(before.Etag)}, client.ClusterIntentReplace{Patches: ptr(c.text)})
			if err != nil {
				t.Fatal(err)
			}
			wantAgentDocument(t, "replace, "+c.name, r.StatusCode(), r.Body, c.line)
			l, err := h.c.CreateIntentLayerWithResponse(ctx, cl.Id, nil, client.IntentLayerWrite{Target: roleTarget(t, client.Controlplane), Patches: c.text})
			if err != nil {
				t.Fatal(err)
			}
			wantAgentDocument(t, "layer, "+c.name, l.StatusCode(), l.Body, c.line)
			v, err := h.c.ValidateIntentTextWithResponse(ctx, cl.Id, client.IntentValidationRequest{Patches: c.text})
			if err != nil {
				t.Fatal(err)
			}
			wantAgentDocument(t, "validate, "+c.name, v.StatusCode(), v.Body, c.line)
			f, err := h.c.FormatIntentTextWithResponse(ctx, cl.Id, client.IntentFormatRequest{Patches: c.text, Action: client.IntentFormatLayout})
			if err != nil {
				t.Fatal(err)
			}
			wantAgentDocument(t, "format, "+c.name, f.StatusCode(), f.Body, c.line)
		}
		got, err := h.c.GetClusterIntentWithResponse(ctx, cl.Id)
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "read", got.StatusCode(), http.StatusOK, got.Body)
		if a := got.JSON200; a.Etag != before.Etag || a.Version != before.Version || a.Patches == nil || *a.Patches != intentV1 {
			t.Errorf("the intent after the refusals: %s", got.Body)
		}
		layers, err := h.c.ListIntentLayersWithResponse(ctx, cl.Id, nil)
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "layers", layers.StatusCode(), http.StatusOK, layers.Body)
		if len(layers.JSON200.Items) != 0 {
			t.Errorf("layers after the refusals: %s", layers.Body)
		}
		versions, err := h.c.ListClusterIntentVersionsWithResponse(ctx, cl.Id, nil)
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "versions", versions.StatusCode(), http.StatusOK, versions.Body)
		if len(versions.JSON200.Items) != 1 {
			t.Errorf("versions after the refusals: %s", versions.Body)
		}
	})
}
