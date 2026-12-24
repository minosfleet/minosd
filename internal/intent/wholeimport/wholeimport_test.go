package wholeimport

import (
	"errors"
	"maps"
	"strings"
	"testing"

	"github.com/minosfleet/minosd/internal/intent"
)

func cfg(hostname, servers, role string, extra string) string {
	return `version: v1alpha1
machine:
  type: !kept
  token: !kept
  network:
    hostname: ` + hostname + `
  certSANs: [` + role + `]
cluster:
  clusterName: !kept
---
apiVersion: v1alpha1
kind: TimeSyncConfig
ntp:
  servers: [` + servers + `]
` + extra
}

func machines() []SettingsMachine {
	return []SettingsMachine{
		{ID: "w-1", Role: Worker, Contract: "1.14", Settings: cfg("w-1", "a, b", "w", "---\napiVersion: v1alpha1\nkind: ExtensionServiceConfig\nname: nut\nenvironment: [X=1]\n")},
		{ID: "cp-1", Role: ControlPlane, Contract: "1.14", Settings: cfg("cp-1", "a, b", "cp", "")},
		{ID: "cp-2", Role: ControlPlane, Contract: "1.14", Settings: cfg("cp-2", "a, b", "cp", "")},
		{ID: "w-2", Role: Worker, Contract: "1.14", Settings: cfg("w-2", "a, c", "w", ""),
			OwnedByUpgrades: []intent.Path{{Document: "v1alpha1", Path: "machine.kubelet.image"}}},
	}
}

func find(t *testing.T, p Proposal, k TargetKind, who string) Part {
	t.Helper()
	for _, part := range p.Parts {
		if part.Target.Kind == k && (k == All || string(part.Target.Role) == who || part.Target.MachineID == who) {
			return part
		}
	}
	t.Fatalf("no part %v %q in %+v", k, who, p.Parts)
	return Part{}
}

func TestEachValueGoesToOnePlace(t *testing.T) {
	p, err := ProposeSettings(machines())
	if err != nil {
		t.Fatal(err)
	}
	base := find(t, p.Proposal, All, "")
	for _, want := range []string{"token: !kept", "type: !kept", "clusterName: !kept", "version: v1alpha1"} {
		if !strings.Contains(base.Text, want) {
			t.Errorf("base lacks %q:\n%s", want, base.Text)
		}
	}
	if strings.Contains(base.Text, "hostname") || strings.Contains(base.Text, "servers") || strings.Contains(base.Text, "certSANs") {
		t.Errorf("base holds a value that differs between machines:\n%s", base.Text)
	}
	cp := find(t, p.Proposal, OfRole, "controlplane")
	if !strings.Contains(cp.Text, "- cp") || !strings.Contains(cp.Text, "servers") {
		t.Errorf("controlplane layer:\n%s", cp.Text)
	}
	// Workers differ on the servers: no worker layer holds them; each worker's own does.
	w := find(t, p.Proposal, OfRole, "worker")
	if strings.Contains(w.Text, "servers") || !strings.Contains(w.Text, "- w") {
		t.Errorf("worker layer:\n%s", w.Text)
	}
	w2 := find(t, p.Proposal, OneMachine, "w-2")
	if !strings.Contains(w2.Text, "- c") || !strings.Contains(w2.Text, "- a") {
		t.Errorf("a list is placed whole: w-2:\n%s", w2.Text)
	}
	w1 := find(t, p.Proposal, OneMachine, "w-1")
	if !strings.Contains(w1.Text, "name: nut") || !strings.Contains(w1.Text, "X=1") {
		t.Errorf("a document of one machine goes to its layer:\n%s", w1.Text)
	}
	if got := strings.Join(p.MachineIDs, ","); got != "cp-1,cp-2,w-1,w-2" {
		t.Errorf("machines %s", got)
	}
}

func TestKeptSaysWhy(t *testing.T) {
	p, err := ProposeSettings(machines())
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]Kept{}
	for _, k := range p.Kept {
		got[k.Path.Document+" "+k.Path.Path] = k
	}
	for path, want := range map[string]KeptReason{
		"v1alpha1 machine.token":         Secret,
		"v1alpha1 machine.type":          Secret,
		"v1alpha1 cluster.clusterName":   Secret,
		"v1alpha1 machine.kubelet.image": OwnedByUpgrades,
	} {
		k, ok := got[path]
		if !ok || k.Reason != want {
			t.Errorf("%s: %+v, want %s", path, k, want)
		}
	}
	if got["v1alpha1 machine.token"].Machines != 4 || got["v1alpha1 machine.kubelet.image"].Machines != 1 {
		t.Errorf("counts: %+v", p.Kept)
	}
}

func TestEveryMachineGetsItsConfigurationBack(t *testing.T) {
	ms := machines()
	p, err := ProposeSettings(ms)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range ms {
		var reach []string
		for _, part := range p.Parts {
			if part.Target.Kind == All || part.Target.Role == m.Role || part.Target.MachineID == m.ID {
				reach = append(reach, part.Text)
			}
		}
		got, _, err := leavesOf(reach)
		if err != nil {
			t.Fatal(err)
		}
		want, _, err := leavesOf([]string{m.Settings})
		if err != nil {
			t.Fatal(err)
		}
		if !maps.Equal(got, want) {
			t.Errorf("%s: got %v\nwant %v", m.ID, got, want)
		}
	}
}

func TestOneMachineIsAllBase(t *testing.T) {
	p, err := ProposeSettings(machines()[:1])
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Parts) != 1 || p.Parts[0].Target.Kind != All {
		t.Fatalf("parts %+v", p.Parts)
	}
}

func TestRefusals(t *testing.T) {
	if _, err := ProposeSettings(nil); !errors.Is(err, ErrNoMachine) {
		t.Errorf("no machine: %v", err)
	}
	two := []SettingsMachine{{ID: "a", Role: Worker, Contract: "1.14", Settings: "version: v1alpha1\n"}, {ID: "a", Role: Worker, Contract: "1.14", Settings: "version: v1alpha1\n"}}
	if _, err := ProposeSettings(two); err == nil {
		t.Error("a machine twice was taken")
	}
	for name, text := range map[string]string{
		"alias":     "version: v1alpha1\nmachine: &a {x: 1}\ncluster: *a\n",
		"twice":     "version: v1alpha1\n---\nversion: v1alpha1\n",
		"not a map": "- 1\n",
	} {
		if _, err := ProposeSettings([]SettingsMachine{{ID: "m", Role: Worker, Contract: "1.14", Settings: text}}); err == nil {
			t.Errorf("%s was taken", name)
		}
	}
	var many []SettingsMachine
	for i := 0; i < MaxLayers+1; i++ {
		id := string(rune('A'+i/26)) + string(rune('a'+i%26))
		many = append(many, SettingsMachine{ID: id, Role: Worker, Contract: "1.14", Settings: "version: v1alpha1\nmachine:\n  network:\n    hostname: " + id + "\n"})
	}
	if _, err := ProposeSettings(many); !errors.Is(err, ErrTooManyLayers) {
		t.Errorf("101 machine layers: %v", err)
	}
}

func TestADocumentOfItsHeaderAloneIsKept(t *testing.T) {
	head := "apiVersion: v1alpha1\nkind: KubeAPIServerConfig\n"
	ms := []SettingsMachine{
		{ID: "a", Role: ControlPlane, Contract: "1.14", Settings: "version: v1alpha1\nmachine:\n  type: controlplane\n---\n" + head},
		{ID: "b", Role: ControlPlane, Contract: "1.14", Settings: "version: v1alpha1\nmachine:\n  type: controlplane\n---\n" + head},
		{ID: "c", Role: Worker, Contract: "1.14", Settings: "version: v1alpha1\nmachine:\n  type: worker\n---\napiVersion: v1alpha1\nkind: TimeSyncConfig\n"},
		{ID: "d", Role: Worker, Contract: "1.14", Settings: "version: v1alpha1\nmachine:\n  type: worker\n"},
	}
	p, err := ProposeSettings(ms)
	if err != nil {
		t.Fatal(err)
	}
	type at struct {
		Target
		found bool
	}
	where := map[string]at{}
	for _, part := range p.Parts {
		for _, kind := range []string{"KubeAPIServerConfig", "TimeSyncConfig"} {
			if strings.Contains(part.Text, "kind: "+kind+"\n") {
				if _, twice := where[kind]; twice {
					t.Errorf("%s written twice", kind)
				}
				where[kind] = at{part.Target, true}
			}
		}
	}
	if got := where["KubeAPIServerConfig"]; got != (at{Target{Kind: OfRole, Role: ControlPlane}, true}) {
		t.Errorf("the control planes' document of its header alone is in %+v, want their role's part", got)
	}
	if got := where["TimeSyncConfig"]; got != (at{Target{Kind: OneMachine, MachineID: "c"}, true}) {
		t.Errorf("one worker's document of its header alone is in %+v, want that machine's part", got)
	}
}

// A document with an empty name is the kind's document.
func TestAnEmptyNameIsTheKindsDocument(t *testing.T) {
	ms := []SettingsMachine{
		{ID: "a", Role: Worker, Contract: "1.14", Settings: "version: v1alpha1\nmachine:\n  type: worker\n---\napiVersion: v1alpha1\nkind: LinkConfig\nname: \"\"\nmtu: 1500\n"},
	}
	p, err := ProposeSettings(ms)
	if err != nil {
		t.Fatal(err)
	}
	r, err := Render([]Layer{{Text: p.Parts[0].Text}})
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range r.Sources {
		if s.Path.Document != "v1alpha1" && s.Path.Document != "LinkConfig" {
			t.Errorf("a path of document %q, want LinkConfig", s.Path.Document)
		}
	}
}

// One document written with another header on another machine (another
// apiVersion, or a name spelled empty on one and left out on the other):
// the import refuses it, whichever machine comes first.
func TestADocumentWithAnotherHeaderIsRefused(t *testing.T) {
	one := "version: v1alpha1\nmachine:\n  type: worker\n---\n"
	for _, pair := range [][2]string{
		{"apiVersion: v1alpha1\nkind: LinkConfig\nmtu: 1500\n", "apiVersion: v1alpha1\nkind: LinkConfig\nname: \"\"\nmtu: 1500\n"},
		{"apiVersion: v1alpha1\nkind: LinkConfig\nname: \"\"\nmtu: 1500\n", "apiVersion: v1alpha1\nkind: LinkConfig\nmtu: 1500\n"},
		{"apiVersion: v1alpha1\nkind: TimeSyncConfig\n", "apiVersion: v1beta1\nkind: TimeSyncConfig\n"},
	} {
		ms := []SettingsMachine{{ID: "a", Role: Worker, Contract: "1.14", Settings: one + pair[0]}, {ID: "b", Role: Worker, Contract: "1.14", Settings: one + pair[1]}}
		if _, err := ProposeSettings(ms); err == nil || !strings.Contains(err.Error(), "another header") {
			t.Errorf("%q beside %q: %v", pair[0], pair[1], err)
		}
	}
	// The machine configuration's own header, its version.
	for _, pair := range [][2]string{
		{"version: v1alpha1\nmachine:\n  type: worker\n", "version: \"\"\nmachine:\n  type: worker\n"},
	} {
		ms := []SettingsMachine{{ID: "a", Role: Worker, Contract: "1.14", Settings: pair[0]}, {ID: "b", Role: Worker, Contract: "1.14", Settings: pair[1]}}
		if _, err := ProposeSettings(ms); err == nil || !strings.Contains(err.Error(), "another header") {
			t.Errorf("%q beside %q: %v", pair[0], pair[1], err)
		}
	}
}
