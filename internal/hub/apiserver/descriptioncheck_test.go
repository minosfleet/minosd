package apiserver

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/link/content"
	"github.com/minosfleet/minosd/internal/link/linkv1alpha1"
)

// TestADescriptionIsCheckedAgainstTheMachinesDocuments: node labels in the
// machine configuration are an error on the worker whose configuration
// holds a KubeNodeConfig, with the layer's file and line, and no error on
// the one that holds none; a machine described by an address the cluster
// does not have is unseen; one of a line the hub does not check, unchecked.
func TestADescriptionIsCheckedAgainstTheMachinesDocuments(t *testing.T) {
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
	r, err := s.CheckClusterDescription(ctx, server.CheckClusterDescriptionRequestObject{ClusterId: "cl-1", Body: &server.ClusterDescriptionWrite{
		File: "cluster.yaml", Files: []server.DescriptionFile{{Path: "cluster.yaml", Text: text(file)},
			{Path: "all.yaml", Text: text("machine:\n  sysctls:\n    a.b: \"1\"\n")},
			{Path: "patches/workers.yaml", Text: text("# labels\nmachine:\n  nodeLabels:\n    tier: gold\n")}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	got, ok := r.(server.CheckClusterDescription200JSONResponse)
	if !ok {
		t.Fatalf("%T %+v", r, r)
	}
	var errs []server.DescriptionCheckProblem
	for _, p := range got.Problems {
		if p.Severity == server.IntentValidationError {
			errs = append(errs, p)
		}
	}
	if len(errs) != 1 || errs[0].File != "patches/workers.yaml" || errs[0].Line == nil || *errs[0].Line != 3 ||
		errs[0].Path == nil || *errs[0].Path != "machine.nodeLabels" || !slices.Equal(errs[0].Machines, []string{"one"}) ||
		errs[0].Hint == nil || !strings.Contains(*errs[0].Hint, "KubeNodeConfig") ||
		// The machines are named: no count of them in the sentence.
		!strings.Contains(errs[0].Message, "(the machine already holds a KubeNodeConfig document)") || strings.Contains(errs[0].Message, "of this cluster") {
		t.Errorf("errors: %+v", errs)
	}
	if !slices.Equal(got.Unseen, []string{"three", "new"}) || !slices.Equal(got.Unchecked, []string{"three"}) {
		t.Errorf("unseen %v, unchecked %v", got.Unseen, got.Unchecked)
	}
}

// Of a machine whose documents the hub knows, a check says what that
// machine meets and nothing it cannot: the worker first configured on Talos
// 1.14 keeps a kubelet setting the old field removes (an error, since its
// agent would refuse the text), and a KubeNodeConfig is no news to it; the
// one brought from 1.13 is told neither of a KubeletConfig it does not hold.
// What only the machine's fields would tell is still a warning there.
func TestADescriptionIsHeldToWhatEachMachineCanMeet(t *testing.T) {
	s, c := quietCluster(t, time.Minute, 2*time.Minute)
	ctx := context.Background()
	var objs []*linkv1alpha1.ObservedObject
	for ip, kinds := range map[string][]string{"10.0.0.1": {"v1alpha1", "HostnameConfig", "KubeNodeConfig", "KubeletConfig"}, "10.0.0.2": {"v1alpha1", "HostnameConfig"}} {
		for _, k := range kinds {
			objs = append(objs, &linkv1alpha1.ObservedObject{Machine: ip, Kind: content.ConfigKindPrefix + k})
		}
	}
	facts := RewriteFactsOf("cl-1", View{Objects: objs})
	set := server.ClusterSettings{Read: server.SettingsReadReported, Machines: 2}
	var machines []ObservedMachine
	for ip, name := range map[string]string{"10.0.0.1": "w-1", "10.0.0.2": "w-2"} {
		machines = append(machines, ObservedMachine{UID: ip, Machine: server.Machine{Hostname: name, Role: server.Worker, Addresses: []string{ip}, Versions: server.MachineVersions{Talos: "v1.14.7"}, LastSeenAt: c.t}})
	}
	if err := s.Observe(ctx, "cl-1", Observation{Machines: machines, Settings: &set, Rewrite: &facts, Health: server.ClusterHealth{Status: server.HealthStatusUnknown}}); err != nil {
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
    - {name: born14, match: {hostname: w-1}, role: worker}
    - {name: from13, match: {hostname: w-2}, role: worker}
  layers:
    - {to: all, file: all.yaml}
`
	for what, c := range map[string]struct {
		text string
		// want is each problem of a document against the machine: its
		// severity, path and machine.
		want []string
	}{
		"a kubelet setting removed": {"machine:\n  kubelet:\n    defaultRuntimeSeccompProfileEnabled: !remove\n",
			[]string{"error machine.kubelet.defaultRuntimeSeccompProfileEnabled born14 all.yaml:3"}},
		"a KubeNodeConfig": {"apiVersion: v1alpha1\nkind: KubeNodeConfig\nlabels:\n  tier: gold\n", nil},
	} {
		text := c.text
		whole := file
		r, err := s.CheckClusterDescription(ctx, server.CheckClusterDescriptionRequestObject{ClusterId: "cl-1", Body: &server.ClusterDescriptionWrite{
			File: "cluster.yaml", Files: []server.DescriptionFile{{Path: "cluster.yaml", Text: &whole}, {Path: "all.yaml", Text: &text}},
		}})
		if err != nil {
			t.Fatal(err)
		}
		got, ok := r.(server.CheckClusterDescription200JSONResponse)
		if !ok {
			t.Fatalf("%s: %T %+v", what, r, r)
		}
		if len(got.Unseen)+len(got.Unchecked) != 0 {
			t.Fatalf("%s: unseen %v, unchecked %v: the table says nothing", what, got.Unseen, got.Unchecked)
		}
		var said []string
		for _, p := range got.Problems {
			path, line := "", int32(0)
			if p.Path != nil {
				path = *p.Path
			}
			if p.Line != nil {
				line = *p.Line
			}
			said = append(said, fmt.Sprintf("%s %s %s %s:%d", p.Severity, path, strings.Join(p.Machines, ","), p.File, line))
		}
		if !slices.Equal(said, c.want) {
			t.Errorf("%s: %q, want %q\n%+v", what, said, c.want, got.Problems)
		}
	}
}
