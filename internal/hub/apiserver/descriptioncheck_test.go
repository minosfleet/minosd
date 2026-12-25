package apiserver

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/link/content"
	"github.com/minosfleet/minosd/internal/link/linkv1alpha1"
)

// TestADescriptionIsCheckedOverItsContract: node labels in the
// machine configuration are an error on every worker under the 1.14
// contract, where the agent builds a KubeNodeConfig for each, whether the
// machine holds one yet or not, with the layer's file and line; a machine
// described by an address the cluster does not have is unseen, and checked;
// one of a line the hub does not check, unchecked. Under the 1.13 contract
// the same labels are no error, and the KubeNodeConfig of one worker, which
// a change of these files may have brought, is no news.
func TestADescriptionIsCheckedOverItsContract(t *testing.T) {
	s, c := quietCluster(t, time.Minute, 2*time.Minute)
	ctx := context.Background()
	worker := func(uid, name, talos string) ObservedMachine {
		return ObservedMachine{UID: uid, Machine: server.Machine{Hostname: name, Role: server.Worker, Addresses: []string{uid}, Versions: server.MachineVersions{Talos: talos}, LastSeenAt: c.t}}
	}
	var objs []*linkv1alpha1.ObservedObject
	for ip, kinds := range map[string][]string{"10.0.0.1": {"v1alpha1", "HostnameConfig", "KubeNodeConfig"}, "10.0.0.2": {"v1alpha1", "HostnameConfig"}} {
		for _, k := range kinds {
			objs = append(objs, &linkv1alpha1.ObservedObject{Machine: ip, Kind: content.ConfigKindPrefix + k})
		}
	}
	facts := RewriteFactsOf("cl-1", View{Objects: objs})
	set := server.ClusterSettings{Read: server.SettingsReadReported, Machines: 3}
	if err := s.Observe(ctx, "cl-1", Observation{
		Machines: []ObservedMachine{worker("10.0.0.1", "w-1", "v1.14.7"), worker("10.0.0.2", "w-2", "v1.14.7"), worker("10.0.0.3", "w-3", "v1.12.9")},
		Settings: &set, Rewrite: &facts, Health: server.ClusterHealth{Status: server.HealthStatusUnknown},
	}); err != nil {
		t.Fatal(err)
	}
	const file = `apiVersion: minosd.io/v1alpha1
kind: Cluster
metadata: {name: c}
spec:
  endpoint: https://10.9.0.10:6443
  versions: {talos: v1.14.7, kubernetes: v1.36.3, contract: v1.14}
  base: generated
  machines:
    - {name: one, match: {hostname: w-1}, role: worker}
    - {name: two, match: {address: 10.0.0.2}, role: worker}
    - {name: three, match: {hostname: w-3}, role: worker}
    - {name: new, match: {address: 10.0.0.9}, role: worker}
  layers:
    - {to: all, file: all.yaml}
    - {to: {role: worker}, file: patches/workers.yaml}
`
	text := func(s string) *string { return &s }
	for contract, want := range map[string][]string{"v1.14": {"one", "two", "new"}, "v1.13": nil} {
		r, err := s.CheckClusterDescription(ctx, server.CheckClusterDescriptionRequestObject{ClusterId: "cl-1", Body: &server.ClusterDescriptionWrite{
			File: "cluster.yaml", Files: []server.DescriptionFile{{Path: "cluster.yaml", Text: text(strings.Replace(file, "contract: v1.14", "contract: "+contract, 1))},
				{Path: "all.yaml", Text: text("machine:\n  sysctls:\n    a.b: \"1\"\n")},
				{Path: "patches/workers.yaml", Text: text("# labels\nmachine:\n  nodeLabels:\n    tier: gold\n")}},
		}})
		if err != nil {
			t.Fatal(err)
		}
		got, ok := r.(server.CheckClusterDescription200JSONResponse)
		if !ok {
			t.Fatalf("%s: %T %+v", contract, r, r)
		}
		var errs []server.DescriptionCheckProblem
		for _, p := range got.Problems {
			if p.Severity == server.IntentValidationError {
				errs = append(errs, p)
			}
		}
		switch {
		case want == nil:
			if len(errs) != 0 {
				t.Errorf("%s: errors: %+v", contract, errs)
			}
		case len(errs) != 1 || errs[0].File != "patches/workers.yaml" || errs[0].Line == nil || *errs[0].Line != 3 ||
			errs[0].Path == nil || *errs[0].Path != "machine.nodeLabels" || !slices.Equal(errs[0].Machines, want) ||
			errs[0].Hint == nil || !strings.Contains(*errs[0].Hint, "KubeNodeConfig") ||
			// The machines are named: no count of them, and no other machines, in the sentence.
			strings.Contains(errs[0].Message, "of this cluster") || strings.Contains(errs[0].Message, "only on"):
			t.Errorf("%s: errors: %+v", contract, errs)
		}
		if !slices.Equal(got.Unseen, []string{"three", "new"}) || !slices.Equal(got.Unchecked, []string{"three"}) {
			t.Errorf("%s: unseen %v, unchecked %v", contract, got.Unseen, got.Unchecked)
		}
	}
}
