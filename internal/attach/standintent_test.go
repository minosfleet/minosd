//go:build stand

package attach

import (
	"fmt"
	"maps"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/api/client"
)

// e2eIntentFor is an intent every machine of a stand of the line ("v1.13"
// or "v1.14" and a patch) meets in two paths and misses in two, with the
// states each machine must report: Talos sets diskQuotaSupport on every
// machine of both lines, and no machine has the certSAN the intent names.
// The service and pod subnets are lists Talos's merge replaces, judged
// whole: the stand's own service subnet matches, and the pod subnets
// differ. On 1.13 the pod subnet is named twice: the machine holds every
// element, and only the whole-list rule says it differs (applying it would
// change the machine's list). Talos 1.14 refuses a subnet named twice and
// more pod subnets than service subnets, so there another subnet is named.
// The stands keep Talos's default subnets, in the machine configuration on
// 1.13 and in KubeNetworkConfig on 1.14.
func e2eIntentFor(t *testing.T, talos string) (string, map[string]client.IntentPathState) {
	t.Helper()
	text := "machine:\n  features:\n    diskQuotaSupport: true\n  certSANs:\n    - minosd-e2e.invalid\n"
	subnets := "serviceSubnets:\n  - 10.96.0.0/12\npodSubnets:\n%s"
	wants := map[string]client.IntentPathState{
		"v1alpha1 machine.features.diskQuotaSupport": client.IntentMatches,
		"v1alpha1 machine.certSANs":                  client.IntentDiffers,
	}
	doc, prefix := "", ""
	switch {
	case strings.HasPrefix(talos, "v1.13."):
		text += "cluster:\n  network:\n" + indent(fmt.Sprintf(subnets, "  - 10.244.0.0/16\n  - 10.244.0.0/16\n"), "    ")
		doc, prefix = "v1alpha1", "cluster.network."
	case strings.HasPrefix(talos, "v1.14."):
		text += "---\napiVersion: v1alpha1\nkind: KubeNetworkConfig\n" + fmt.Sprintf(subnets, "  - 10.245.0.0/16\n")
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

// e2eIntent sets an intent through the API and waits until the agent has
// compared every machine with it: each report is current, each path in
// the state e2eIntentFor gives, and the paths count every machine. Then
// the hub's store and log are scanned for the cluster's keys and for the
// run's tokens: the comparison sends states, never a value.
func e2eIntent(t *testing.T, hub *e2eHub, clusterID string, machines []client.Machine, within time.Duration) {
	t.Helper()
	if len(machines) == 0 {
		t.Fatal("no machine to compare with the intent")
	}
	text, wants := e2eIntentFor(t, machines[0].Versions.Talos)
	var in client.ClusterIntent
	if code := hub.call(http.MethodPost, "/api/v1alpha1/clusters/"+clusterID+"/intent", nil, client.ClusterIntentCreate{Patches: ptrTo(text)}, &in); code != http.StatusCreated {
		t.Fatalf("setting the intent: %d", code)
	}
	started := time.Now()
	var reports struct{ Items []client.IntentReport }
	for deadline := started.Add(within); ; time.Sleep(5 * time.Second) {
		if code := hub.call(http.MethodGet, "/api/v1alpha1/clusters/"+clusterID+"/intent/reports", nil, nil, &reports); code != http.StatusOK {
			t.Fatalf("reading the reports: %d", code)
		}
		current := 0
		for _, r := range reports.Items {
			if r.Comparison == client.Current {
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
	for _, r := range reports.Items {
		got := map[string]client.IntentPathState{}
		for _, p := range r.Paths {
			got[p.Document+" "+p.Path] = p.State
		}
		if !maps.Equal(got, wants) {
			t.Errorf("machine %s (Talos %s): %v; want %v", r.Hostname, deref(r.TalosVersion), got, wants)
		}
		if r.IntentVersion == nil || *r.IntentVersion != in.Version || r.IntentDigest == nil || in.Digest == nil || *r.IntentDigest != *in.Digest {
			t.Errorf("machine %s was compared against another intent", r.Hostname)
		}
	}
	var paths struct{ Items []client.IntentPathSummary }
	if code := hub.call(http.MethodGet, "/api/v1alpha1/clusters/"+clusterID+"/intent/paths", nil, nil, &paths); code != http.StatusOK {
		t.Fatalf("reading the paths: %d", code)
	}
	if len(paths.Items) != len(wants) {
		t.Errorf("the hub lists %d paths of the intent, want %d: %+v", len(paths.Items), len(wants), paths.Items)
	}
	n := int32(len(machines))
	for _, p := range paths.Items {
		switch want, ok := wants[p.Document+" "+p.Path]; {
		case !ok:
			t.Errorf("path %s %s is not one of the intent", p.Document, p.Path)
		case want == client.IntentMatches && p.Matches != n:
			t.Errorf("path %s: %+v; want %d matching", p.Path, p, n)
		case want == client.IntentDiffers && p.Differs != n:
			t.Errorf("path %s: %+v; want %d differing", p.Path, p, n)
		}
	}
	hub.scanFiles("after the comparison with the intent")
}
