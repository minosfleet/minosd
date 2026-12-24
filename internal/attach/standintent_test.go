//go:build stand

package attach

import (
	"maps"
	"net/http"
	"strings"
	"testing"
	"time"

	"go.yaml.in/yaml/v3"

	"github.com/minosfleet/minosd/internal/api/client"
)

// e2eIntentFor is a change every machine of a stand of the line ("v1.13"
// or "v1.14" and a patch) meets in two paths and misses in two, with how
// each stands on every machine: Talos sets diskQuotaSupport on every
// machine of both lines, and no machine has the certSAN the intent names:
// differs where a machine lists others, absent where it lists none.
// The service and pod subnets are lists Talos's merge replaces, judged
// whole: the stand's own service subnet matches, and the pod subnets, where
// another subnet is named, differ.
// The stands keep Talos's default subnets, in the machine configuration on
// 1.13 and in KubeNetworkConfig on 1.14.
func e2eIntentFor(t *testing.T, talos string, sans client.IntentPathState) (string, map[string]client.IntentPathState) {
	t.Helper()
	text := "machine:\n  features:\n    diskQuotaSupport: true\n  certSANs:\n    - minosd-e2e.invalid\n"
	subnets := "serviceSubnets:\n  - 10.96.0.0/12\npodSubnets:\n  - 10.245.0.0/16\n"
	wants := map[string]client.IntentPathState{
		"v1alpha1 machine.features.diskQuotaSupport": client.IntentMatches,
		"v1alpha1 machine.certSANs":                  sans,
	}
	doc, prefix := "", ""
	switch {
	case strings.HasPrefix(talos, "v1.13."):
		text += "cluster:\n  network:\n" + indent(subnets, "    ")
		doc, prefix = "v1alpha1", "cluster.network."
	case strings.HasPrefix(talos, "v1.14."):
		text += "---\napiVersion: v1alpha1\nkind: KubeNetworkConfig\n" + subnets
		doc = "KubeNetworkConfig"
	default:
		t.Fatalf("no intent of the end-to-end run is written for Talos %q", talos)
	}
	wants[doc+" "+prefix+"serviceSubnets"] = client.IntentMatches
	wants[doc+" "+prefix+"podSubnets"] = client.IntentDiffers
	return text, wants
}

func indent(text, by string) string {
	lines := strings.SplitAfter(text, "\n")
	for i, l := range lines {
		if l != "" {
			lines[i] = by + l
		}
	}
	return strings.Join(lines, "")
}

// e2eIntent takes the cluster's configuration into the hub (hub.adopt),
// writes e2eIntentFor's change into it and waits until the agent has
// compared every machine with it: each report is current and names the
// paths that differ and no other, and the paths count every machine. Then
// the hub's store and log are scanned for the cluster's keys and for the
// run's tokens: the comparison sends states, never a value.
func e2eIntent(t *testing.T, hub *e2eHub, clusterID string, machines []client.Machine, within time.Duration) {
	t.Helper()
	if len(machines) == 0 {
		t.Fatal("no machine to compare with the intent")
	}
	cur, path := hub.adopt(t, clusterID), "/api/v1alpha1/clusters/"+clusterID+"/intent"
	sans := client.IntentAbsent
	var own struct {
		Machine struct {
			CertSANs yaml.Node `yaml:"certSANs"`
		} `yaml:"machine"`
	}
	for dec := yaml.NewDecoder(strings.NewReader(hub.adopted)); dec.Decode(&own) == nil; {
	}
	if len(own.Machine.CertSANs.Content) > 0 {
		sans = client.IntentDiffers
	}
	text, wants := e2eIntentFor(t, machines[0].Versions.Talos, sans)
	text = hub.overAdopted(t, text)
	var in client.ClusterIntent
	if code := hub.callWith(http.MethodPut, path, client.ClusterIntentReplace{Patches: &text}, &in, "If-Match", `"`+cur.Etag+`"`); code != http.StatusOK {
		t.Fatalf("writing a change into the settings: %d", code)
	}
	started := time.Now()
	differ := maps.Clone(wants)
	maps.DeleteFunc(differ, func(_ string, st client.IntentPathState) bool { return st == client.IntentMatches })
	var reports struct{ Items []client.IntentReport }
	for deadline := started.Add(within); ; time.Sleep(5 * time.Second) {
		if code := hub.call(http.MethodGet, "/api/v1alpha1/clusters/"+clusterID+"/intent/reports", nil, nil, &reports); code != http.StatusOK {
			t.Fatalf("reading the reports: %d", code)
		}
		current := 0
		for _, r := range reports.Items {
			if r.Comparison == client.Current && r.IntentVersion != nil && *r.IntentVersion == in.Version {
				current++
			}
		}
		if current == len(machines) && current > 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("after %s %d of %d machines are compared with the intent: %+v", within, current, len(machines), reports.Items)
		}
	}
	t.Logf("every machine was compared with the intent %s after it was set", time.Since(started).Round(time.Second))
	var layers struct{ Items []client.IntentLayer }
	if code := hub.call(http.MethodGet, path+"/layers", nil, nil, &layers); code != http.StatusOK {
		t.Fatalf("reading the layers: %d", code)
	}
	layered := len(layers.Items) > 0
	for _, r := range reports.Items {
		got := map[string]client.IntentPathState{}
		for _, p := range r.Paths {
			got[p.Document+" "+p.Path] = p.State
		}
		if !maps.Equal(got, differ) {
			t.Errorf("machine %s (Talos %s): %v; want %v", r.Hostname, deref(r.TalosVersion), got, differ)
		}
		// With layers the report's digest is of the text and its layers
		// together, one for every machine, and not the intent's.
		if r.IntentDigest == nil || in.Digest == nil || *r.IntentDigest != *reports.Items[0].IntentDigest || !layered && *r.IntentDigest != *in.Digest {
			t.Errorf("machine %s was compared against another intent", r.Hostname)
		}
	}
	var paths struct{ Items []client.IntentPathSummary }
	if code := hub.call(http.MethodGet, "/api/v1alpha1/clusters/"+clusterID+"/intent/paths", nil, nil, &paths); code != http.StatusOK {
		t.Fatalf("reading the paths: %d", code)
	}
	n, counted := int32(len(machines)), 0
	for _, p := range paths.Items {
		want, ok := wants[p.Document+" "+p.Path]
		if !ok {
			want = client.IntentMatches // the adopted text's own
		} else {
			counted++
		}
		switch {
		case p.LayerId != nil: // a layer's own, on the machines it reaches
			if p.Matches == 0 || p.Differs+p.Absent+p.Invalid+p.NotCompared != 0 {
				t.Errorf("path %s of a layer: %+v; want it matching and nothing else", p.Path, p)
			}
		case want == client.IntentMatches && p.Matches != n:
			t.Errorf("path %s: %+v; want %d matching", p.Path, p, n)
		case want == client.IntentDiffers && p.Differs != n, want == client.IntentAbsent && p.Absent != n:
			t.Errorf("path %s: %+v; want %d %s", p.Path, p, n, want)
		}
	}
	if counted != len(wants) {
		t.Errorf("the hub counts %d of the change's %d paths: %+v", counted, len(wants), paths.Items)
	}
	hub.scanFiles("after the comparison with the intent")
}
