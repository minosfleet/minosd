package attach

import (
	"reflect"
	"testing"

	"go.yaml.in/yaml/v3"
)

// The agent runs as two pods on one Lease, in both modes and whatever
// writes the Deployment (attach's agent.yaml and manage.yaml, the switch of
// the mode, the manifest the hub serves): a rolling update that starts the
// new pod before an old one goes, the two placed apart and on control
// planes first when the scheduler can, a control plane's taint tolerated.
// Nothing of a PodDisruptionBudget: nothing of the agent holds a drain.
func TestTheAgentRunsAsTwoPodsPlacedApart(t *testing.T) {
	const manageImage = "registry.example/minosd/minosd-agent-manage:v1@sha256:" +
		"bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	var want map[string]any
	if err := yaml.Unmarshal([]byte(`
replicas: 2
minReadySeconds: 30
strategy:
  type: RollingUpdate
  rollingUpdate:
    maxUnavailable: 0
    maxSurge: 1
affinity:
  podAntiAffinity:
    preferredDuringSchedulingIgnoredDuringExecution:
      - weight: 100
        podAffinityTerm:
          topologyKey: kubernetes.io/hostname
          labelSelector:
            matchLabels:
              app.kubernetes.io/name: minosd-agent
  nodeAffinity:
    preferredDuringSchedulingIgnoredDuringExecution:
      - weight: 50
        preference:
          matchExpressions:
            - key: node-role.kubernetes.io/control-plane
              operator: Exists
controlPlaneToleration:
  key: node-role.kubernetes.io/control-plane
  operator: Exists
  effect: NoSchedule
`), &want); err != nil {
		t.Fatal(err)
	}
	check := func(what string, file []byte) {
		t.Helper()
		deployments := 0
		for _, d := range documents(t, file) {
			if d["kind"] == "PodDisruptionBudget" {
				t.Errorf("%s holds a PodDisruptionBudget", what)
			}
			if d["kind"] != "Deployment" {
				continue
			}
			deployments++
			spec := d["spec"].(map[string]any)
			if !reflect.DeepEqual(spec["replicas"], want["replicas"]) {
				t.Errorf("%s: replicas %v, want %v", what, spec["replicas"], want["replicas"])
			}
			// A new pod counts as available after it has run for 30
			// seconds: an image that ends soon after its start stops the
			// rollout with the old pods running.
			if !reflect.DeepEqual(spec["minReadySeconds"], want["minReadySeconds"]) {
				t.Errorf("%s: minReadySeconds %v, want %v", what, spec["minReadySeconds"], want["minReadySeconds"])
			}
			if !reflect.DeepEqual(spec["strategy"], want["strategy"]) {
				t.Errorf("%s: strategy %v, want %v", what, spec["strategy"], want["strategy"])
			}
			pod := at(t, d, "spec", "template", "spec").(map[string]any)
			if !reflect.DeepEqual(pod["affinity"], want["affinity"]) {
				t.Errorf("%s: affinity %v, want %v", what, pod["affinity"], want["affinity"])
			}
			// The selector of the anti-affinity is the Deployment's own:
			// it counts the agent's pods and nothing else.
			if sel := at(t, d, "spec", "selector", "matchLabels"); !reflect.DeepEqual(sel, map[string]any{"app.kubernetes.io/name": AgentName}) {
				t.Errorf("%s: the Deployment selects %v", what, sel)
			}
			tols, _ := pod["tolerations"].([]any)
			if len(tols) == 0 || !reflect.DeepEqual(tols[0], want["controlPlaneToleration"]) {
				t.Errorf("%s: the pod's first toleration is not a control plane's taint: %v", what, tols)
			}
			if _, ok := pod["topologySpreadConstraints"]; ok {
				t.Errorf("%s: the pod has spread constraints", what)
			}
		}
		if deployments != 1 {
			t.Fatalf("%s holds %d Deployments", what, deployments)
		}
	}
	for _, line := range Lines {
		p := testParams(t, line)
		p.AgentManageImage = manageImage
		m, err := render(p, testNow)
		if err != nil {
			t.Fatal(err)
		}
		check(string(line)+" agent.yaml", m.file(FileAgent))
		check(string(line)+" manage.yaml", m.file(FileManage))
	}
	for _, manage := range []bool{false, true} {
		_, dep, err := renderMode("cl-1", "https://hub.example:8443", manageImage, manage, "")
		if err != nil {
			t.Fatal(err)
		}
		what := "manage off"
		if manage {
			what = "manage on"
		}
		check(what, dep)
	}
	served, err := renderServed(servedParams(t), testNow)
	if err != nil {
		t.Fatal(err)
	}
	check("the served manifest", served)
}
