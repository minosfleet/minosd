package attach

import (
	"bytes"
	"context"
	"reflect"
	"strings"
	"testing"
)

// The agent's pods tolerate a control plane's taint in both modes, so that
// they may run there. The manage mode's Deployment tolerates a cordoned
// node too, and nothing else: the agent's own machine goes last in an
// upgrade with its node cordoned, and the next agent pod must be able to
// come back to it to finish the request. The observe Deployment, whatever
// writes it, tolerates no cordon.
func TestOnlyTheManageDeploymentToleratesACordon(t *testing.T) {
	const manageImage = "registry.example/minosd/minosd-agent-manage:v1@sha256:" +
		"bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	controlPlane := map[string]any{"key": "node-role.kubernetes.io/control-plane", "operator": "Exists", "effect": "NoSchedule"}
	observeWant := []any{controlPlane}
	want := []any{controlPlane, map[string]any{"key": "node.kubernetes.io/unschedulable", "operator": "Exists", "effect": "NoSchedule"}}
	tolerations := func(what string, file []byte) any {
		t.Helper()
		found := 0
		var out any
		for _, d := range documents(t, file) {
			if d["kind"] != "Deployment" {
				continue
			}
			found++
			spec := d["spec"].(map[string]any)["template"].(map[string]any)["spec"].(map[string]any)
			out = spec["tolerations"]
		}
		if found != 1 {
			t.Fatalf("%s holds %d Deployments", what, found)
		}
		return out
	}
	for _, line := range Lines {
		p := testParams(t, line)
		p.AgentManageImage = manageImage
		m, err := render(p, testNow)
		if err != nil {
			t.Fatal(err)
		}
		if got := tolerations("agent.yaml", m.file(FileAgent)); !reflect.DeepEqual(got, observeWant) {
			t.Errorf("%s: the observe Deployment of agent.yaml tolerates %v, want %v", line, got, observeWant)
		}
		if got := tolerations("manage.yaml", m.file(FileManage)); !reflect.DeepEqual(got, want) {
			t.Errorf("%s: the Deployment of manage.yaml tolerates %v, want %v", line, got, want)
		}
	}
	_, observe, err := renderMode("cl-1", "https://hub.example:8443", manageImage, false, "")
	if err != nil {
		t.Fatal(err)
	}
	if got := tolerations("manage off", observe); !reflect.DeepEqual(got, observeWant) {
		t.Errorf("manage off writes a Deployment that tolerates %v, want %v", got, observeWant)
	}
	_, manage, err := renderMode("cl-1", "https://hub.example:8443", manageImage, true, "")
	if err != nil {
		t.Fatal(err)
	}
	if got := tolerations("manage on", manage); !reflect.DeepEqual(got, want) {
		t.Errorf("manage on writes a Deployment that tolerates %v, want %v", got, want)
	}
	served, err := renderServed(servedParams(t), testNow)
	if err != nil {
		t.Fatal(err)
	}
	if got := tolerations("the served manifest", served); !reflect.DeepEqual(got, observeWant) {
		t.Errorf("the manifest the hub serves tolerates %v, want %v", got, observeWant)
	}
}

// The switch reads the pod's tolerations back: manage off fails when the
// toleration of the manage mode stays on the Deployment (another field
// manager holds it), manage on when it is missing, and either when the
// control plane's toleration is missing or another one was added.
func TestTheSwitchReadsTheTolerationBack(t *testing.T) {
	manageImage := strings.Replace(testImage, "minosd-agent@", "minosd-agent-manage@", 1)
	cordon := map[string]any{"key": "node.kubernetes.io/unschedulable", "operator": "Exists", "effect": "NoSchedule"}
	controlPlane := map[string]any{"key": "node-role.kubernetes.io/control-plane", "operator": "Exists", "effect": "NoSchedule"}
	other := map[string]any{"key": "example.com/dedicated", "operator": "Exists", "effect": "NoSchedule"}
	with := func(tol map[string]any, k, v string) map[string]any {
		out := map[string]any{}
		for key, val := range tol {
			out[key] = val
		}
		out[k] = v
		return out
	}
	set := func(tolerations ...any) func(string, map[string]any) {
		return func(key string, doc map[string]any) {
			if key != "Deployment/"+AgentName {
				return
			}
			spec := doc["spec"].(map[string]any)["template"].(map[string]any)["spec"].(map[string]any)
			if len(tolerations) == 0 {
				delete(spec, "tolerations")
				return
			}
			spec["tolerations"] = tolerations
		}
	}
	f, a, _, _ := attached(t, "v1.14.5")
	a.Confirm = func(*ChangePlan) error { return nil }
	var out bytes.Buffer
	if err := a.SwitchMode(context.Background(), true, "c-7f3a9d2e", manageImage, &out); err != nil {
		t.Fatalf("on: %v\n%s", err, out.String())
	}
	if err := a.SwitchMode(context.Background(), false, "c-7f3a9d2e", testImage, &out); err != nil {
		t.Fatalf("off: %v\n%s", err, out.String())
	}
	for _, tc := range []struct {
		name        string
		manage      bool
		tolerations []any
	}{
		{"off with the cordon's toleration left", false, []any{controlPlane, cordon}},
		{"off without the control plane's", false, nil},
		{"off with another toleration", false, []any{controlPlane, other}},
		{"on without the cordon's toleration", true, []any{controlPlane}},
		{"on without the control plane's", true, []any{cordon}},
		{"on with another toleration", true, []any{controlPlane, cordon, other}},
		{"on with the cordon's twice", true, []any{controlPlane, cordon, cordon}},
		{"off with the control plane's twice", false, []any{controlPlane, controlPlane}},
		// The cordon's toleration in another form than the one the
		// manage mode writes: each field of the form is read.
		{"on with the cordon's as Equal", true, []any{controlPlane, with(cordon, "operator", "Equal")}},
		{"on with the cordon's holding a value", true, []any{controlPlane, with(cordon, "value", "true")}},
		{"on with the cordon's of another effect", true, []any{controlPlane, with(cordon, "effect", "NoExecute")}},
		{"on with the cordon's of every effect", true, []any{controlPlane, with(cordon, "effect", "")}},
	} {
		f.beforeStore = set(tc.tolerations...)
		image := testImage
		if tc.manage {
			image = manageImage
		}
		if err := a.SwitchMode(context.Background(), tc.manage, "c-7f3a9d2e", image, &out); err == nil || !strings.Contains(err.Error(), "tolerations") {
			t.Errorf("%s: %v", tc.name, err)
		}
	}
}

// Manage off with a toleration left behind still asks whether the agent's
// account may drain, and says both.
func TestManageOffSaysALeftTolerationAndAGrant(t *testing.T) {
	manageImage := strings.Replace(testImage, "minosd-agent@", "minosd-agent-manage@", 1)
	f, a, _, _ := attached(t, "v1.14.5")
	a.Confirm = func(*ChangePlan) error { return nil }
	if err := a.SwitchMode(context.Background(), true, "c-7f3a9d2e", manageImage, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	f.alsoMayCreate["pods/eviction"] = true
	f.beforeStore = func(key string, doc map[string]any) {
		if key == "Deployment/"+AgentName {
			spec := doc["spec"].(map[string]any)["template"].(map[string]any)["spec"].(map[string]any)
			spec["tolerations"] = []any{
				map[string]any{"key": "node-role.kubernetes.io/control-plane", "operator": "Exists", "effect": "NoSchedule"},
				map[string]any{"key": "node.kubernetes.io/unschedulable", "operator": "Exists", "effect": "NoSchedule"},
			}
		}
	}
	err := a.SwitchMode(context.Background(), false, "c-7f3a9d2e", testImage, &bytes.Buffer{})
	if err == nil || !strings.Contains(err.Error(), "tolerations") || !strings.Contains(err.Error(), "a right of the manage mode only") {
		t.Errorf("off with a toleration left and a grant: %v", err)
	}
}
