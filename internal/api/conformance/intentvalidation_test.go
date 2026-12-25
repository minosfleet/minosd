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

// validationLines are the lines of an answer, with whether each was
// validated.
func validationLines(v *client.IntentValidation) []string {
	var out []string
	for _, l := range v.Lines {
		s := l.Line
		if !l.Validated {
			s += " (not validated)"
		}
		out = append(out, s)
	}
	return out
}

func testIntentValidation(t *testing.T, h *harness) {
	ctx := context.Background()
	empty := attach(t, h, "validated-empty")
	cl := attach(t, h, "validated")
	if err := h.srv.Observe(cl.Id, observation(cl.Id, time.Date(2026, 11, 21, 0, 0, 0, 0, time.UTC))); err != nil {
		t.Fatal(err)
	}
	const text = "machine:\n  nodeLabels:\n    tier: web\n"
	validate := func(t *testing.T, clusterID string, req client.IntentValidationRequest) *client.ValidateIntentTextResponse {
		t.Helper()
		resp, err := h.c.ValidateIntentTextWithResponse(ctx, clusterID, req)
		if err != nil {
			t.Fatal(err)
		}
		return resp
	}

	t.Run("the lines are those of the machines the text reaches", func(t *testing.T) {
		for _, c := range []struct {
			name   string
			target *client.IntentLayerTarget
			want   []string
		}{
			{"the intent's text", nil, []string{"1.13", "1.14"}},
			{"a worker layer", ptr(roleTarget(t, client.Worker)), []string{"1.13"}},
			{"a control plane layer", ptr(roleTarget(t, client.Controlplane)), []string{"1.14"}},
			{"a machine layer", ptr(machineTarget(t, memory.MachineID(cl.Id, "uuid-w-1"))), []string{"1.13"}},
			{"a labels layer", ptr(labelsTarget(t, map[string]string{"tier": "web"})), []string{"1.13", "1.14"}},
		} {
			resp := validate(t, cl.Id, client.IntentValidationRequest{Patches: text, Target: c.target})
			wantStatus(t, c.name, resp.StatusCode(), http.StatusOK, resp.Body)
			if got := validationLines(resp.JSON200); !slices.Equal(got, c.want) {
				t.Errorf("%s: lines %q, want %q", c.name, got, c.want)
			}
		}
	})

	t.Run("a text is read as settings", func(t *testing.T) {
		const removes = "machine:\n  sysctls:\n    a.b: !remove\n  install:\n    wipe: !remove\n  nodeLabels:\n    tier: web\n"
		resp := validate(t, cl.Id, client.IntentValidationRequest{Patches: removes})
		wantStatus(t, "removals", resp.StatusCode(), http.StatusOK, resp.Body)
		for _, l := range resp.JSON200.Lines {
			for _, p := range l.Problems {
				if p.Severity == client.IntentValidationError {
					t.Errorf("%s: %s", l.Line, p.Message)
				}
			}
			if l.Apply == nil || !l.Apply.Managed {
				t.Errorf("%s: what an apply of settings means is not said: %+v", l.Line, l.Apply)
			}
		}
		for what, text := range map[string]string{"a secret": "machine:\n  token: abc\n", "a value the machine keeps": "machine:\n  token: !kept\n"} {
			resp = validate(t, cl.Id, client.IntentValidationRequest{Patches: text})
			wantStatus(t, what, resp.StatusCode(), http.StatusUnprocessableEntity, resp.Body)
		}
	})

	t.Run("machine.nodeLabels is advice on 1.14 and nothing on 1.13", func(t *testing.T) {
		resp := validate(t, cl.Id, client.IntentValidationRequest{Patches: text})
		wantStatus(t, "validate", resp.StatusCode(), http.StatusOK, resp.Body)
		for _, l := range resp.JSON200.Lines {
			switch l.Line {
			case "1.13":
				if len(l.Problems) != 0 {
					t.Errorf("1.13: %s", resp.Body)
				}
			case "1.14":
				moved := false
				for _, p := range l.Problems {
					if p.Severity == client.IntentValidationError {
						t.Errorf("1.14: an error for a field Talos 1.14 takes: %s", resp.Body)
					}
					if p.Kind == client.IntentProblemMoved && p.Path != nil && *p.Path == "machine.nodeLabels" &&
						p.Line != nil && *p.Line == 2 && p.Hint != nil && strings.Contains(*p.Hint, "KubeNodeConfig") {
						moved = true
					}
				}
				if !moved {
					t.Errorf("1.14: no moved warning for machine.nodeLabels at line 2: %s", resp.Body)
				}
			}
		}
	})

	t.Run("lines named by the client replace the machines' lines", func(t *testing.T) {
		resp := validate(t, empty.Id, client.IntentValidationRequest{Patches: text, TalosLines: &[]string{"1.14", "1.12", "1.14"}})
		wantStatus(t, "validate", resp.StatusCode(), http.StatusOK, resp.Body)
		if got, want := validationLines(resp.JSON200), []string{"1.12 (not validated)", "1.14"}; !slices.Equal(got, want) {
			t.Errorf("lines %q, want %q", got, want)
		}
	})

	t.Run("refused without a line to validate for", func(t *testing.T) {
		resp := validate(t, empty.Id, client.IntentValidationRequest{Patches: text})
		wantStatus(t, "no machines", resp.StatusCode(), http.StatusUnprocessableEntity, resp.Body)
		if resp.ApplicationproblemJSON422.Refused != nil || resp.ApplicationproblemJSON422.Detail == nil || !strings.Contains(*resp.ApplicationproblemJSON422.Detail, "talosLines") {
			t.Errorf("no machines: %s", resp.Body)
		}
		resp = validate(t, cl.Id, client.IntentValidationRequest{Patches: text, Target: ptr(machineTarget(t, "m-nowhere"))})
		wantStatus(t, "a machine of no cluster", resp.StatusCode(), http.StatusUnprocessableEntity, resp.Body)
		resp = validate(t, "cl-nowhere", client.IntentValidationRequest{Patches: text})
		wantStatus(t, "no cluster", resp.StatusCode(), http.StatusNotFound, resp.Body)
	})

	t.Run("a text a save refuses is refused the same way and not validated", func(t *testing.T) {
		resp := validate(t, cl.Id, client.IntentValidationRequest{Patches: "cluster:\n  secret: c2VjcmV0LXZhbHVl\n", TalosLines: &[]string{"1.14"}})
		wantStatus(t, "refused", resp.StatusCode(), http.StatusUnprocessableEntity, resp.Body)
		r := resp.ApplicationproblemJSON422.Refused
		if r == nil || len(*r) != 1 || (*r)[0].Reason != client.RedactedPath || (*r)[0].Path == nil || *(*r)[0].Path != "cluster.secret" {
			t.Errorf("refused: %s", resp.Body)
		}
		if strings.Contains(string(resp.Body), "c2VjcmV0") {
			t.Errorf("the refusal repeats the value: %s", resp.Body)
		}
	})

	t.Run("nothing is kept", func(t *testing.T) {
		got, err := h.c.GetClusterIntentWithResponse(ctx, cl.Id)
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "the intent after validations", got.StatusCode(), http.StatusNotFound, got.Body)
		versions, err := h.c.ListClusterIntentVersionsWithResponse(ctx, cl.Id, nil)
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "versions", versions.StatusCode(), http.StatusOK, versions.Body)
		if len(versions.JSON200.Items) != 0 {
			t.Errorf("a validation kept a version: %s", versions.Body)
		}
	})
}

// testIntentValidationWhole: a text is judged in its place in the cluster's
// configuration. A layer that turns KubeSpan off by the old field does
// nothing beside a KubeSpanConfig of the intent's own text: Talos reads the
// document. The layer named by its id is the one the text replaces.
func testIntentValidationWhole(t *testing.T, h *harness) {
	ctx := context.Background()
	const (
		span = "apiVersion: v1alpha1\nkind: KubeSpanConfig\nenabled: true\n"
		off  = "machine:\n  network:\n    kubespan: !remove\n"
	)
	cl := attach(t, h, "validated-whole")
	if err := h.srv.Observe(cl.Id, observation(cl.Id, time.Date(2026, 11, 21, 0, 0, 0, 0, time.UTC))); err != nil {
		t.Fatal(err)
	}
	in, err := h.c.CreateClusterIntentWithResponse(ctx, cl.Id, nil, client.ClusterIntentCreate{Contract: ptr("1.13"), Patches: ptr(span)})
	if err != nil {
		t.Fatal(err)
	}
	wantStatus(t, "create", in.StatusCode(), http.StatusCreated, in.Body)
	layer, err := h.c.CreateIntentLayerWithResponse(ctx, cl.Id, nil, client.IntentLayerWrite{Target: roleTarget(t, client.Worker), Patches: span})
	if err != nil {
		t.Fatal(err)
	}
	wantStatus(t, "layer", layer.StatusCode(), http.StatusCreated, layer.Body)
	errorsOf := func(t *testing.T, req client.IntentValidationRequest) (out []string) {
		t.Helper()
		resp, err := h.c.ValidateIntentTextWithResponse(ctx, cl.Id, req)
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "validate", resp.StatusCode(), http.StatusOK, resp.Body)
		for _, l := range resp.JSON200.Lines {
			for _, p := range l.Problems {
				if p.Severity == client.IntentValidationError {
					out = append(out, p.Message)
				}
			}
		}
		return out
	}
	if got := errorsOf(t, client.IntentValidationRequest{Patches: off, LayerId: &layer.JSON201.Id}); len(got) != 1 || !strings.Contains(got[0], "changes nothing") {
		t.Errorf("the layer turned off beside the intent's document: %q", got)
	}
	if got := errorsOf(t, client.IntentValidationRequest{Patches: "machine:\n  sysctls:\n    a.b: \"1\"\n", LayerId: &layer.JSON201.Id}); len(got) != 0 {
		t.Errorf("a layer with nothing wrong: %q", got)
	}
	no := "ly-nowhere"
	resp, err := h.c.ValidateIntentTextWithResponse(ctx, cl.Id, client.IntentValidationRequest{Patches: off, LayerId: &no})
	if err != nil {
		t.Fatal(err)
	}
	wantStatus(t, "a layer of no such id", resp.StatusCode(), http.StatusUnprocessableEntity, resp.Body)
}
