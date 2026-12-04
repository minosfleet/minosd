package attach

import (
	"bytes"
	"context"
	"reflect"
	"strings"
	"testing"
)

// The manage mode's Deployment tolerates a cordoned node, and nothing
// else: the agent's own machine goes last in an upgrade with its node
// cordoned, and the next agent pod must come back to it to finish the
// request. The observe Deployment, whatever writes it, tolerates nothing.
func TestOnlyTheManageDeploymentToleratesACordon(t *testing.T) {
	const manageImage = "registry.example/minosd/minosd-agent-manage:v1@sha256:" +
		"bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	want := []any{map[string]any{"key": "node.kubernetes.io/unschedulable", "operator": "Exists", "effect": "NoSchedule"}}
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
		if got := tolerations("agent.yaml", m.file(FileAgent)); got != nil {
			t.Errorf("%s: the observe Deployment of agent.yaml tolerates %v", line, got)
		}
		if got := tolerations("manage.yaml", m.file(FileManage)); !reflect.DeepEqual(got, want) {
			t.Errorf("%s: the Deployment of manage.yaml tolerates %v, want %v", line, got, want)
		}
	}
	_, observe, err := renderMode("cl-1", "https://hub.example:8443", manageImage, false)
	if err != nil {
		t.Fatal(err)
	}
	if got := tolerations("manage off", observe); got != nil {
		t.Errorf("manage off writes a Deployment that tolerates %v", got)
	}
	_, manage, err := renderMode("cl-1", "https://hub.example:8443", manageImage, true)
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
	if got := tolerations("the served manifest", served); got != nil {
		t.Errorf("the manifest the hub serves tolerates %v", got)
	}
}

// The switch reads the pod's tolerations back: manage off fails when the
// toleration of the manage mode stays on the Deployment (another field
// manager holds it), and manage on when it is missing.
func TestTheSwitchReadsTheTolerationBack(t *testing.T) {
	manageImage := strings.Replace(testImage, "minosd-agent@", "minosd-agent-manage@", 1)
	keep := func(on bool) func(string, map[string]any) {
		return func(key string, doc map[string]any) {
			if key != "Deployment/"+AgentName {
				return
			}
			spec := doc["spec"].(map[string]any)["template"].(map[string]any)["spec"].(map[string]any)
			if on {
				spec["tolerations"] = []any{map[string]any{"key": "node.kubernetes.io/unschedulable", "operator": "Exists", "effect": "NoSchedule"}}
			} else {
				delete(spec, "tolerations")
			}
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
	f.beforeStore = keep(true)
	if err := a.SwitchMode(context.Background(), false, "c-7f3a9d2e", testImage, &out); err == nil || !strings.Contains(err.Error(), "tolerations") {
		t.Errorf("off with the toleration left: %v", err)
	}
	f.beforeStore = keep(false)
	if err := a.SwitchMode(context.Background(), true, "c-7f3a9d2e", manageImage, &out); err == nil || !strings.Contains(err.Error(), "tolerations") {
		t.Errorf("on without the toleration: %v", err)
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
			spec["tolerations"] = []any{map[string]any{"key": "node.kubernetes.io/unschedulable", "operator": "Exists", "effect": "NoSchedule"}}
		}
	}
	err := a.SwitchMode(context.Background(), false, "c-7f3a9d2e", testImage, &bytes.Buffer{})
	if err == nil || !strings.Contains(err.Error(), "tolerations") || !strings.Contains(err.Error(), "a right of the manage mode only") {
		t.Errorf("off with a toleration left and a grant: %v", err)
	}
}
