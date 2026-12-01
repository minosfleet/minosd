package conformance_test

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/api/client"
	"github.com/minosfleet/minosd/internal/api/memory"
	"github.com/minosfleet/minosd/internal/intent"
)

func edit(document, path, value string, typ client.IntentFieldType) client.IntentFieldEdit {
	return client.IntentFieldEdit{Document: document, Path: path, Value: value, Type: typ}
}

// oneDocumentEach fails unless text holds at most one document of each kind
// and the intent's own check takes it.
func oneDocumentEach(t *testing.T, what, text string) {
	t.Helper()
	if _, refused := intent.Check(text); len(refused) > 0 {
		t.Fatalf("%s: the intent's check refuses the edited text: %+v\n%s", what, refused, text)
	}
	if n := strings.Count(text, "kind: KubeNodeConfig"); n > 1 {
		t.Fatalf("%s: %d KubeNodeConfig documents:\n%s", what, n, text)
	}
	docs := strings.Split(text, "\n---\n")
	machine := 0
	for _, d := range docs {
		if strings.Contains(d, "machine:") {
			machine++
		}
	}
	if machine != 1 {
		t.Fatalf("%s: %d documents of the machine configuration:\n%s", what, machine, text)
	}
}

// testIntentEdits: a structured edit sets fields of the one document of its
// kind, in the cluster's text and in a layer, twice in a row, and every
// check of a save runs on the result; the same edit sent again answers 200
// whatever If-Match says.
func testIntentEdits(t *testing.T, h *harness) {
	ctx := context.Background()
	cl := attach(t, h, "edited")
	if err := h.srv.Observe(cl.Id, observation(cl.Id, time.Date(2026, 11, 21, 0, 0, 0, 0, time.UTC))); err != nil {
		t.Fatal(err)
	}
	labels := []client.IntentFieldEdit{edit("v1alpha1", "machine.nodeLabels{=team}", "payments", client.IntentFieldTypeString)}

	t.Run("a cluster without an intent gets 404", func(t *testing.T) {
		r, err := h.c.EditClusterIntentWithResponse(ctx, cl.Id, &client.EditClusterIntentParams{IfMatch: `"x"`}, client.IntentFieldEdits{Edits: labels})
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "edit", r.StatusCode(), http.StatusNotFound, r.Body)
	})

	created, err := h.c.CreateClusterIntentWithResponse(ctx, cl.Id, nil, client.ClusterIntentCreate{Patches: ptr("# the owner's note\nmachine:\n  sysctls:\n    net.core.somaxconn: \"1024\" # kept\n")})
	if err != nil {
		t.Fatal(err)
	}
	wantStatus(t, "create", created.StatusCode(), http.StatusCreated, created.Body)
	etag := created.JSON201.Etag

	t.Run("twice into the cluster's text: one document, the owner's comments kept", func(t *testing.T) {
		for i, edits := range [][]client.IntentFieldEdit{
			labels,
			{edit("v1alpha1", "machine.sysctls{=net.core.somaxconn}", "65535", client.IntentFieldTypeString),
				edit("v1alpha1", "machine.features.kubePrism.enabled", "true", client.IntentFieldTypeBool),
				edit("v1alpha1", "machine.features.kubePrism.port", "7445", client.IntentFieldTypeNumber),
				edit("KubeNodeConfig", "labels{=zone}", "a", client.IntentFieldTypeString)},
		} {
			r, err := h.c.EditClusterIntentWithResponse(ctx, cl.Id, &client.EditClusterIntentParams{IfMatch: quoted(etag)}, client.IntentFieldEdits{Edits: edits})
			if err != nil {
				t.Fatal(err)
			}
			wantStatus(t, "edit", r.StatusCode(), http.StatusOK, r.Body)
			etag = r.JSON200.Etag
			text := *r.JSON200.Patches
			oneDocumentEach(t, "the cluster's text", text)
			if !strings.Contains(text, "# the owner's note") || !strings.Contains(text, "# kept") {
				t.Errorf("edit %d lost the owner's comments:\n%s", i+1, text)
			}
		}
		text := *intentNow(t, h, cl.Id).Patches
		for _, want := range []string{`team: "payments"`, `net.core.somaxconn: "65535"`, "enabled: true", "port: 7445", "kind: KubeNodeConfig", `zone: "a"`} {
			if !strings.Contains(text, want) {
				t.Errorf("the saved text has no %q:\n%s", want, text)
			}
		}
	})

	t.Run("the same edit with a stale etag gets 200 and the object as it is; another gets 412", func(t *testing.T) {
		now := intentNow(t, h, cl.Id)
		r, err := h.c.EditClusterIntentWithResponse(ctx, cl.Id, &client.EditClusterIntentParams{IfMatch: `"stale"`}, client.IntentFieldEdits{Edits: labels})
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "the same edit again", r.StatusCode(), http.StatusOK, r.Body)
		if r.JSON200.Version != now.Version || r.JSON200.Etag != now.Etag || *r.JSON200.Patches != *now.Patches {
			t.Errorf("the same edit again changed the intent: version %d to %d, etag %s to %s", now.Version, r.JSON200.Version, now.Etag, r.JSON200.Etag)
		}
		r, err = h.c.EditClusterIntentWithResponse(ctx, cl.Id, &client.EditClusterIntentParams{IfMatch: `"stale"`},
			client.IntentFieldEdits{Edits: []client.IntentFieldEdit{edit("v1alpha1", "machine.nodeLabels{=team}", "billing", client.IntentFieldTypeString)}})
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "another edit, stale", r.StatusCode(), http.StatusPreconditionFailed, r.Body)
	})

	t.Run("a key known by its digest gets 422, a place the intent refuses 422, and nothing is saved", func(t *testing.T) {
		before := intentNow(t, h, cl.Id).Version
		r, err := h.c.EditClusterIntentWithResponse(ctx, cl.Id, &client.EditClusterIntentParams{IfMatch: quoted(etag)},
			client.IntentFieldEdits{Edits: []client.IntentFieldEdit{edit("v1alpha1", "machine.sysctls{#0123456789abcdef0123456789abcdef}", "1", client.IntentFieldTypeString)}})
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "digest key", r.StatusCode(), http.StatusUnprocessableEntity, r.Body)
		// A field the intent refuses whatever it holds: the save's checks ran.
		r, err = h.c.EditClusterIntentWithResponse(ctx, cl.Id, &client.EditClusterIntentParams{IfMatch: quoted(etag)},
			client.IntentFieldEdits{Edits: []client.IntentFieldEdit{edit("v1alpha1", "machine.env{=TOKEN}", "x", client.IntentFieldTypeString)}})
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "refused field", r.StatusCode(), http.StatusUnprocessableEntity, r.Body)
		// Places where a secret lives, refused by the save's checks
		// whatever value the edit gives.
		for _, path := range []string{"machine.registries.config{=r}.auth.password", "cluster.secret"} {
			r, err = h.c.EditClusterIntentWithResponse(ctx, cl.Id, &client.EditClusterIntentParams{IfMatch: quoted(etag)},
				client.IntentFieldEdits{Edits: []client.IntentFieldEdit{edit("v1alpha1", path, "plain", client.IntentFieldTypeString)}})
			if err != nil {
				t.Fatal(err)
			}
			wantStatus(t, path, r.StatusCode(), http.StatusUnprocessableEntity, r.Body)
		}
		if intentNow(t, h, cl.Id).Version != before {
			t.Error("a refused edit gave the intent another version")
		}
	})

	t.Run("twice into a layer that has a machine document", func(t *testing.T) {
		l := newLayer(t, h, cl.Id, client.IntentLayerWrite{Target: machineTarget(t, memory.MachineID(cl.Id, "uuid-w-1")), Patches: layerText("one")})
		etag := l.Etag
		for _, edits := range [][]client.IntentFieldEdit{labels, {edit("v1alpha1", "machine.sysctls{=layer.one}", "2", client.IntentFieldTypeString)}} {
			r, err := h.c.EditIntentLayerWithResponse(ctx, cl.Id, l.Id, &client.EditIntentLayerParams{IfMatch: quoted(etag)}, client.IntentFieldEdits{Edits: edits})
			if err != nil {
				t.Fatal(err)
			}
			wantStatus(t, "edit layer", r.StatusCode(), http.StatusOK, r.Body)
			etag = r.JSON200.Etag
			oneDocumentEach(t, "the layer", *r.JSON200.Patches)
			if r.JSON200.Position != l.Position {
				t.Errorf("the edit moved the layer from %d to %d", l.Position, r.JSON200.Position)
			}
		}
		// The last edit again on the etag it was sent with: 200 and the
		// layer as it is.
		again, err := h.c.EditIntentLayerWithResponse(ctx, cl.Id, l.Id, &client.EditIntentLayerParams{IfMatch: `"stale"`},
			client.IntentFieldEdits{Edits: []client.IntentFieldEdit{edit("v1alpha1", "machine.sysctls{=layer.one}", "2", client.IntentFieldTypeString)}})
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "the same layer edit again", again.StatusCode(), http.StatusOK, again.Body)
		if again.JSON200.Etag != etag {
			t.Errorf("the same layer edit again changed the etag from %s to %s", etag, again.JSON200.Etag)
		}
		stale, err := h.c.EditIntentLayerWithResponse(ctx, cl.Id, l.Id, &client.EditIntentLayerParams{IfMatch: `"stale"`},
			client.IntentFieldEdits{Edits: []client.IntentFieldEdit{edit("v1alpha1", "machine.sysctls{=layer.one}", "3", client.IntentFieldTypeString)}})
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "another layer edit, stale", stale.StatusCode(), http.StatusPreconditionFailed, stale.Body)
		read, err := h.c.GetIntentLayerWithResponse(ctx, cl.Id, l.Id)
		if err != nil {
			t.Fatal(err)
		}
		if text := *read.JSON200.Patches; !strings.Contains(text, `layer.one: "2"`) || !strings.Contains(text, `team: "payments"`) {
			t.Errorf("the layer's text: %s", text)
		}
	})
}
