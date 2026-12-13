package observe

import (
	"context"
	"net/netip"
	"strings"
	"testing"

	"github.com/siderolabs/talos/pkg/machinery/config/machine"

	"github.com/minosfleet/minosd/internal/agent/allowlist"
	"github.com/minosfleet/minosd/internal/link/content"
	"github.com/minosfleet/minosd/internal/link/linkv1alpha1"
)

// wire puts the objects of a snapshot into the form of the link, as
// internal/agent/report does for the agent. That package imports this one
// and cannot be imported here; its own test holds its chunks against the
// hub's rule too.
func wire(t *testing.T, s Snapshot) ([]*linkv1alpha1.ObservedObject, []*linkv1alpha1.Problem) {
	t.Helper()
	value := func(v Value) *linkv1alpha1.ObservedValue {
		switch v.Kind {
		case KindClear:
			return &linkv1alpha1.ObservedValue{Form: &linkv1alpha1.ObservedValue_Clear{Clear: v.Clear}}
		case KindDigest:
			return &linkv1alpha1.ObservedValue{Form: &linkv1alpha1.ObservedValue_Digest{Digest: v.Digest[:]}}
		case KindWithheld:
			w := linkv1alpha1.Withheld_WITHHELD_UNREADABLE
			if v.Withheld == WithheldSecret {
				w = linkv1alpha1.Withheld_WITHHELD_SECRET
			}
			return &linkv1alpha1.ObservedValue{Form: &linkv1alpha1.ObservedValue_Withheld{Withheld: w}}
		}
		t.Fatalf("a value of the kind %d", v.Kind)
		return nil
	}
	var objects []*linkv1alpha1.ObservedObject
	for _, o := range s.Objects {
		w := &linkv1alpha1.ObservedObject{Machine: o.Machine, Kind: o.Kind}
		if !o.Name.IsZero() {
			w.Name = value(o.Name)
		}
		for _, f := range o.Fields {
			w.Fields = append(w.Fields, &linkv1alpha1.ObservedField{Path: f.Path, Value: value(f.Value), Setting: f.Setting})
		}
		objects = append(objects, w)
	}
	var problems []*linkv1alpha1.Problem
	for _, p := range s.Problems {
		problems = append(problems, &linkv1alpha1.Problem{Machine: p.Machine, What: p.What, Code: p.Code})
	}
	return objects, problems
}

// checked holds a snapshot against the hub's rule of what a chunk may
// carry, object by object, so that a refusal names the object.
func checked(t *testing.T, s Snapshot) {
	t.Helper()
	objects, problems := wire(t, s)
	refused := 0
	for i, o := range objects {
		if err := content.Check([]*linkv1alpha1.ObservedObject{o}, nil); err != nil {
			if refused++; refused <= 5 {
				t.Errorf("object %d (%s) of what the agent sends is refused by the hub: %v", i, o.GetKind(), err)
			}
		}
	}
	if refused > 5 {
		t.Errorf("and %d more objects", refused-5)
	}
	if err := content.Check(nil, problems); err != nil {
		t.Errorf("the problems the agent sends are refused by the hub: %v", err)
	}
}

// The hub refuses what its own rule does not allow, and the agent decides
// by a rule of its own what it sends. The two must agree on everything the
// agent really sends: the configurations of both Talos lines, as generated
// and with a marker in every field that can hold text, and what the
// collector reports of Talos itself.
func TestTheHubTakesWhatTheAgentSends(t *testing.T) {
	for _, line := range allowlist.Lines {
		list, err := allowlist.Load(line)
		if err != nil {
			t.Fatal(err)
		}
		for _, src := range generated(t, line) {
			t.Run(line+"/"+src.name, func(t *testing.T) {
				key := testKey(t)
				m := &markers{form: freeText}
				raw, _ := planted(t, line, src.raw, m)
				// Markers in the forms of the named rows come out in clear
				// as map keys and as a mirror's name: the hub must take
				// the agent's real "{=...}" paths and names.
				inForm := map[string][]byte{"as generated": src.raw, "planted": raw}
				for _, form := range []string{"kernelparam", "registryhost"} {
					shapedRaw, _ := planted(t, line, src.raw, &markers{form: shaped[form]})
					inForm["planted, "+form] = shapedRaw
				}
				for what, cfg := range inForm {
					objects, err := ConfigObjects("10.0.0.2", cfg, list, key, true)
					if err != nil {
						t.Fatalf("%s: %v", what, err)
					}
					checked(t, Snapshot{KeyGen: key.Gen(), Objects: objects})
					if strings.HasPrefix(what, "planted, ") {
						// The named output really reached the hub's check.
						keys, names := 0, 0
						for _, o := range objects {
							if o.Kind == ConfigKindPrefix+"RegistryMirrorConfig" && o.Name.Kind == KindClear {
								names++
							}
							for _, f := range o.Fields {
								if strings.Contains(f.Path, "{=") {
									keys++
								}
							}
						}
						if keys == 0 {
							t.Errorf("%s: no map key in clear reached the hub's check", what)
						}
						if what == "planted, registryhost" && names == 0 {
							t.Errorf("%s: no registry mirror's name in clear reached the hub's check", what)
						}
					}
					// A machine of a line without a list: digests only.
					objects, err = ConfigObjects("10.0.0.2", cfg, nil, key, true)
					if err != nil {
						t.Fatalf("%s, no list: %v", what, err)
					}
					checked(t, Snapshot{KeyGen: key.Gen(), Objects: objects})
				}
			})
		}
	}
	t.Run("collector", func(t *testing.T) {
		cp, w := "10.0.0.2", "fd00::3"
		f := &fakeTalos{
			members: []Member{
				{ID: "LEAK-node-1", Hostname: "cp-1", MachineType: "controlplane", ControlPlane: true, Addresses: []netip.Addr{netip.MustParseAddr(cp), netip.MustParseAddr("fe80::1%eth0")}},
				{ID: "Node Name", Hostname: "A Host", MachineType: "worker", Addresses: []netip.Addr{netip.MustParseAddr(w)}},
				{ID: "nowhere", Hostname: "nowhere"},
			},
			versions: map[string]Version{cp: {Tag: "v1.14.5", OS: "linux", Arch: "arm64"}, w: {Tag: "not a tag", OS: "linux", Arch: "arm64"}},
			configs:  map[string][]byte{cp: generatedConfig(t, machine.TypeControlPlane), w: generatedConfig(t, machine.TypeWorker)},
		}
		c := collector(f, testKey(t))
		// The system components, with names and images in and out of form.
		c.Workloads = fakeWorkloads{
			deployments: []Workload{{Name: "coredns", Images: []string{"registry.k8s.io/coredns/coredns:v1.12.4", "not an image"}, Desired: 2, Ready: 1}},
			daemonSets: []Workload{{Name: "Not A Name", Images: []string{"ghcr.io/flannel-io/flannel:v0.27.4"}, Desired: 3, Ready: 3},
				// More images than are sent: the flag says so.
				{Name: "many-images", Images: strings.Split(strings.Repeat("registry.k8s.io/x:v1,", 17)+"registry.k8s.io/x:v1", ","), Desired: 1, Ready: 1}},
			more: true,
		}
		// The pods budgets hold, in and out of form, of a machine the pass
		// names and of one it does not.
		c.Holds = func(context.Context) ([]HeldNode, error) {
			out := []HeldNode{{Addresses: []string{"10.99.0.1"}, Holds: []DrainHold{{Namespace: "x", Pod: "y", UID: holdUID, Budgets: []string{"z"}}}}}
			for _, o := range []string{cp, w} {
				out = append(out, HeldNode{Addresses: []string{"10.99.0.2", o}, Holds: []DrainHold{
					{Namespace: "istio-system", Pod: "istiod-7d9f8-x2x", UID: holdUID, Budgets: []string{"istiod"}, Allowed: 0, CurrentHealthy: 1, DesiredHealthy: 1, Expected: 1, Always: true, ControllerKind: "Deployment", ControllerName: "istiod"},
					{Namespace: "db", Pod: "pg-0", UID: "0b4f3c1e-8a2d-4e55-9c1a-2f6d7e8a9b02", Budgets: []string{"pg-a", "pg-b"}, Always: true},
					{Namespace: "Not A Name", Pod: "p", UID: "0b4f3c1e-8a2d-4e55-9c1a-2f6d7e8a9b03", Budgets: []string{"b"}},
				}})
			}
			return out, nil
		}
		// The pods a drain cannot move, in and out of form.
		c.Pinned = func(context.Context) ([]PinnedNode, error) {
			return []PinnedNode{{Addresses: []string{w}, Pods: []PinnedPod{
				{Namespace: "nats", Pod: "nats-0", UID: holdUID, Claim: "js-nats-0", ControllerKind: "StatefulSet", ControllerName: "nats"},
				{Namespace: "db", Pod: "pg-1", UID: "0b4f3c1e-8a2d-4e55-9c1a-2f6d7e8a9b04", Claim: "pg-1"},
				{Namespace: "db", Pod: "pg-2", UID: "0b4f3c1e-8a2d-4e55-9c1a-2f6d7e8a9b05", Claim: "Not A Claim"},
			}}}, nil
		}
		snap, err := c.Collect(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		kinds := map[string]bool{}
		for _, o := range snap.Objects {
			kinds[o.Kind] = true
		}
		for _, o := range snap.Objects {
			if o.Kind == KindDrainHold && o.Machine == "10.99.0.1" {
				t.Errorf("a hold of a machine the pass did not name was sent")
			}
		}
		// That hold, and the one out of form, are not left out unsaid.
		said := false
		for _, p := range snap.Problems {
			said = said || (p.What == KindDrainHold && p.Machine == "" && p.Code == ProblemRead)
		}
		if !said {
			t.Errorf("holds left out with no problem: %+v", snap.Problems)
		}
		for _, k := range []string{KindStaticPod, KindKubeletStatus, KindEtcdStatus, KindDeployment, KindDaemonSet, KindDrainHold, KindDrainHoldsRead, KindPinnedPod, KindPinnedPodsRead} {
			if !kinds[k] {
				t.Errorf("the snapshot has no object of the kind %s to hold against the hub", k)
			}
		}
		if len(snap.Problems) == 0 {
			t.Fatal("the stand has a member without an address: a problem was expected")
		}
		checked(t, snap)
	})
}

const holdUID = "0b4f3c1e-8a2d-4e55-9c1a-2f6d7e8a9b01"

// The names of the kinds are written down twice, here and where the hub
// checks a chunk.
func TestTheKindsAreTheHubsKinds(t *testing.T) {
	for mine, hubs := range map[string]string{
		ConfigKindPrefix: content.ConfigKindPrefix, KindMember: content.KindMember, KindVersion: content.KindVersion,
		KindMachineStatus: content.KindMachineStatus, KindService: content.KindService, KindEtcdMember: content.KindEtcdMember,
		WhatConfig: content.WhatConfig, KindStaticPod: content.KindStaticPod, KindKubeletStatus: content.KindKubeletStatus,
		KindEtcdStatus: content.KindEtcdStatus, KindDeployment: content.KindDeployment, KindDaemonSet: content.KindDaemonSet,
		KindDrainHold: content.KindDrainHold, KindDrainHoldsRead: content.KindDrainHoldsRead,
		KindPinnedPod: content.KindPinnedPod, KindPinnedPodsRead: content.KindPinnedPodsRead,
	} {
		if mine != hubs {
			t.Errorf("the agent says %q where the hub says %q", mine, hubs)
		}
	}
}
