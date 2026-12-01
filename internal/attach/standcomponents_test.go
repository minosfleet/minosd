//go:build stand

package attach

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/api/client"
)

// e2eComponents checks the system components the API shows against the
// cluster, and that no pod template reaches the hub.
//
// A Deployment of no replicas is created in kube-system for the run, with
// an environment value that is a marker of this run. The agent must show
// the Deployment by its name, and the marker must be in no file and no log
// line of the hub: the agent asks for Tables without objects, so the
// template never reaches it. The marker joins the run's secrets, which the
// hub's files and log are scanned for at the end as well. The Deployment is
// deleted at once, and the comparison of the stand before and after the
// test covers that it is gone.
func e2eComponents(t *testing.T, a *Access, hub *e2eHub, clusterID string, kubernetesVersion string, within time.Duration) {
	t.Helper()
	b := make([]byte, 6)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	run := hex.EncodeToString(b)
	name, marker := "minosd-e2e-template-"+run, "MINOSD-E2E-TEMPLATE-MARKER-"+run
	hub.secrets = append(hub.secrets, marker)
	manifest := `apiVersion: apps/v1
kind: Deployment
metadata:
  name: ` + name + `
  namespace: kube-system
spec:
  replicas: 0
  selector:
    matchLabels:
      app: ` + name + `
  template:
    metadata:
      labels:
        app: ` + name + `
    spec:
      containers:
        - name: marker
          image: registry.k8s.io/pause:3.10
          env:
            - name: MARKER
              value: ` + marker + `
`
	mustKubectl(t, a, []byte(manifest), "create", "-f", "-")
	defer func() {
		if _, err := a.kubectl(t.Context(), nil, "delete", "deployments.v1.apps", name, "--namespace", "kube-system", "--ignore-not-found", "--cascade=foreground", "--wait=true", "--timeout=120s"); err != nil {
			t.Errorf("THE DEPLOYMENT %s OF THIS TEST MAY STILL BE IN kube-system: %v", name, err)
		}
	}()

	// What kube-system holds, by the owner's kubectl.
	var want []string
	for _, kind := range []string{"deployments.v1.apps", "daemonsets.v1.apps"} {
		var list struct {
			Items []struct {
				Metadata struct {
					Name string `json:"name"`
				} `json:"metadata"`
			} `json:"items"`
		}
		if err := json.Unmarshal(mustKubectl(t, a, nil, "get", kind, "--namespace", "kube-system", "-o", "json"), &list); err != nil {
			t.Fatalf("the %s of kube-system cannot be read", kind)
		}
		for _, i := range list.Items {
			want = append(want, i.Metadata.Name)
		}
	}
	slices.Sort(want)

	started := time.Now()
	var got client.ClusterComponents
	for deadline := started.Add(within); ; time.Sleep(5 * time.Second) {
		if code := hub.call(http.MethodGet, "/api/v1alpha1/clusters/"+clusterID+"/components", nil, nil, &got); code != http.StatusOK {
			t.Fatalf("reading the components: %d", code)
		}
		names := map[string]bool{}
		for _, c := range got.Components {
			names[c.Name] = true
		}
		if got.Kubernetes == client.KubernetesComponentsReadRead && names[name] {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("after %s the components do not show the Deployment of the run: kube-system %s, %d components", within, got.Kubernetes, len(got.Components))
		}
	}
	shown, _ := json.MarshalIndent(got, "", "  ")
	t.Logf("the components %s after the run's Deployment was created:\n%s", time.Since(started).Round(time.Second), shown)

	var workloads []string
	byName := map[string]client.Component{}
	for _, c := range got.Components {
		byName[c.Name] = c
		if c.Source == client.Kubernetes {
			workloads = append(workloads, c.Name)
		}
	}
	slices.Sort(workloads)
	if strings.Join(workloads, " ") != strings.Join(want, " ") {
		t.Errorf("the workloads of kube-system shown: %v; kubectl lists %v", workloads, want)
	}
	for _, n := range []string{"kube-apiserver", "kube-controller-manager", "kube-scheduler", "etcd", "kubelet"} {
		c, ok := byName[n]
		switch {
		case !ok:
			t.Errorf("%s is not among the components", n)
		case c.State != client.HealthStatusHealthy || c.Ready != c.Desired || c.Desired == 0:
			t.Errorf("%s: %d/%d, %s; the cluster is healthy by talosctl", n, c.Ready, c.Desired, c.State)
		case len(c.Versions) == 0:
			t.Errorf("%s has no version", n)
		}
	}
	if v := byName["kube-apiserver"].Versions; len(v) != 1 || bare(v[0]) != bare(kubernetesVersion) {
		t.Errorf("the API server's version: %v; the cluster runs Kubernetes %s", v, kubernetesVersion)
	}
	if c := byName[name]; c.Desired != 0 || c.Kind != client.Deployment || len(c.Images) != 1 || c.Images[0] != "registry.k8s.io/pause:3.10" {
		t.Errorf("the run's Deployment: %+v", c)
	}
	if strings.Contains(string(shown), marker) {
		t.Error("THE API'S ANSWER HOLDS THE MARKER OF THE POD TEMPLATE")
	}
	hub.scanFiles("after the system components were read")
}
