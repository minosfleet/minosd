package intentview

import (
	"strings"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/api/server"
)

func importMachines(roles ...server.MachineRole) ([]server.Machine, []string) {
	var ms []server.Machine
	var ids []string
	for i, r := range roles {
		id := "mc-" + string(rune('a'+i))
		ms = append(ms, server.Machine{Id: id, Role: r})
		ids = append(ids, id)
	}
	return ms, ids
}

func clearValue(kind, v string, machines ...int) ImportValue {
	return ImportValue{Kind: kind, Clear: &v, Machines: machines}
}

func targetKind(t *testing.T, p server.IntentImportPart) string {
	t.Helper()
	if p.Target == nil {
		return "text"
	}
	k, err := p.Target.Discriminator()
	if err != nil {
		t.Fatal(err)
	}
	switch k {
	case string(server.IntentLayerTargetRole):
		r, _ := p.Target.AsIntentLayerRoleTarget()
		return "role " + string(r.Role)
	case string(server.IntentLayerTargetMachine):
		m, _ := p.Target.AsIntentLayerMachineTarget()
		return "machine " + m.MachineId
	}
	return k
}

// TestTheProposalSplitsByWhoHasTheValue: a value every machine has goes to
// the text, one every machine of a role has to that role's layer, any other
// value in clear to its machine's layer; digests, images and the machine's
// type are left out, and a part a save would refuse is left out with why.
func TestTheProposalSplitsByWhoHasTheValue(t *testing.T) {
	machines, ids := importMachines(server.Controlplane, server.Controlplane, server.Worker, server.Worker)
	facts := &ImportFacts{Machines: ids, NotRead: []string{}, MembersRead: true, Settings: []ImportSetting{
		{Document: "v1alpha1", Path: "machine.features.hostDNS.enabled", Names: []string{"machine", "features", "hostDNS", "enabled"},
			Values: []ImportValue{clearValue("bool", "true", 0, 1, 2, 3)}},
		{Document: "v1alpha1", Path: "machine.features.kubePrism.port", Names: []string{"machine", "features", "kubePrism", "port"},
			Values: []ImportValue{clearValue("number", "7445", 0, 1), clearValue("number", "7446", 2, 3)}},
		{Document: "v1alpha1", Path: "machine.nodeLabels{=zone}", Names: []string{"machine", "nodeLabels", "zone"},
			Values: []ImportValue{clearValue("label", "a", 0, 2), clearValue("label", "b", 1, 3)}},
		{Document: "KubeNodeConfig", Path: "labels{=node-role.kubernetes.io/control-plane}", Names: []string{"labels", "node-role.kubernetes.io/control-plane"},
			Values: []ImportValue{clearValue("label", "", 0, 1)}},
		{Document: "v1alpha1", Path: "machine.kubelet.extraArgs{=max-pods}", Names: []string{"machine", "kubelet", "extraArgs", "max-pods"},
			Values: []ImportValue{{Kind: "text", Machines: []int{0, 1, 2, 3}}}},
		{Document: "v1alpha1", Path: "machine.nodeLabels{#0123456789abcdef0123456789abcdef}",
			Values: []ImportValue{clearValue("label", "x", 3)}},
		{Document: "v1alpha1", Path: "machine.kubelet.image", Names: []string{"machine", "kubelet", "image"},
			Values: []ImportValue{clearValue("enum", "ghcr.io/siderolabs/kubelet:v1.35.1", 0, 1, 2, 3)}},
		{Document: "v1alpha1", Path: "machine.install.image", Names: []string{"machine", "install", "image"},
			Values: []ImportValue{clearValue("enum", "ghcr.io/siderolabs/installer:v1.14.5", 0, 1, 2, 3)}},
		{Document: "v1alpha1", Path: "machine.type", Names: []string{"machine", "type"},
			Values: []ImportValue{clearValue("enum", "controlplane", 0, 1), clearValue("enum", "worker", 2, 3)}},
		// A value a save refuses: the base64 of a PEM header.
		{Document: "v1alpha1", Path: "machine.features.nodeAddressSortAlgorithm", Names: []string{"machine", "features", "nodeAddressSortAlgorithm"},
			Values: []ImportValue{clearValue("enum", "LS0tLS1CRUdJTiBQUklWQVRF", 3)}},
	}}
	at := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
	got, why := Proposal("cl-1", facts, machines, at)
	if why != "" {
		t.Fatalf("no proposal: %s", why)
	}
	if got.Machines != 4 || got.ControlPlanes != 2 || got.Workers != 2 || !got.ObservedAt.Equal(at) {
		t.Fatalf("counts %d/%d/%d at %v", got.Machines, got.ControlPlanes, got.Workers, got.ObservedAt)
	}
	parts := map[string]server.IntentImportPart{}
	var order []string
	for _, p := range got.Parts {
		k := targetKind(t, p)
		parts[k] = p
		order = append(order, k)
	}
	want := []string{"text", "role controlplane", "role worker", "machine mc-a", "machine mc-b", "machine mc-c"}
	if strings.Join(order, "|") != strings.Join(want, "|") {
		t.Fatalf("parts %q, want %q", order, want)
	}
	if p := parts["text"]; p.Patches != "machine:\n  features:\n    hostDNS:\n      enabled: true\n" || p.Paths != 1 || p.Machines != 4 {
		t.Errorf("the text:\n%s(%d paths, %d machines)", p.Patches, p.Paths, p.Machines)
	}
	if p := parts["role controlplane"]; p.Patches != "machine:\n  features:\n    kubePrism:\n      port: 7445\n---\napiVersion: v1alpha1\nkind: KubeNodeConfig\nlabels:\n  node-role.kubernetes.io/control-plane: \"\"\n" || p.Paths != 2 || p.Machines != 2 {
		t.Errorf("the control planes:\n%s(%d paths, %d machines)", p.Patches, p.Paths, p.Machines)
	}
	if p := parts["role worker"]; p.Patches != "machine:\n  features:\n    kubePrism:\n      port: 7446\n" {
		t.Errorf("the workers:\n%s", p.Patches)
	}
	if p := parts["machine mc-b"]; p.Patches != "machine:\n  nodeLabels:\n    zone: b\n" || p.Machines != 1 {
		t.Errorf("mc-b:\n%s", p.Patches)
	}
	// mc-d's own part holds its zone and the refused value: refused whole.
	if p := parts["machine mc-d"]; strings.Contains(p.Patches, "LS0t") {
		t.Errorf("a refused value is proposed:\n%s", p.Patches)
	}
	if len(got.RefusedParts) != 1 || targetKind(t, server.IntentImportPart{Target: got.RefusedParts[0].Target}) != "machine mc-d" ||
		got.RefusedParts[0].Refused[0].Reason != server.KeyMaterial {
		t.Errorf("refused parts %+v", got.RefusedParts)
	}
	left := map[string]string{}
	for _, l := range got.LeftOut {
		left[l.Path] = string(l.Reason) + "/" + string(rune('0'+l.Machines))
	}
	wantLeft := map[string]string{
		"machine.kubelet.extraArgs{=max-pods}": "digest/4", "machine.nodeLabels{#0123456789abcdef0123456789abcdef}": "digest/1",
		"machine.kubelet.image": "image/4", "machine.install.image": "image/4", "machine.type": "machineType/4",
	}
	if len(left) != len(wantLeft) {
		t.Errorf("left out %v, want %v", left, wantLeft)
	}
	for p, w := range wantLeft {
		if left[p] != w {
			t.Errorf("left out %s: %q, want %q", p, left[p], w)
		}
	}
	for _, p := range got.Parts {
		if strings.Contains(p.Patches, "ghcr.io") || strings.Contains(p.Patches, "type:") {
			t.Errorf("an image or the machine's type is proposed:\n%s", p.Patches)
		}
	}
}

// TestNoProposalWithoutEveryMachine: no report, a machine not read, a
// member list not read whole, too many settings and machines other than
// the report's give no proposal.
func TestNoProposalWithoutEveryMachine(t *testing.T) {
	machines, ids := importMachines(server.Controlplane, server.Worker)
	ok := func() *ImportFacts {
		return &ImportFacts{Machines: ids, NotRead: []string{}, MembersRead: true, Settings: []ImportSetting{
			{Document: "v1alpha1", Path: "machine.features.hostDNS.enabled", Names: []string{"machine", "features", "hostDNS", "enabled"},
				Values: []ImportValue{clearValue("bool", "true", 0, 1)}},
		}}
	}
	if _, why := Proposal("c", ok(), machines, time.Time{}); why != "" {
		t.Fatalf("the good facts give no proposal: %s", why)
	}
	for name, f := range map[string]func() (*ImportFacts, []server.Machine){
		"no report":          func() (*ImportFacts, []server.Machine) { return nil, machines },
		"no machine read":    func() (*ImportFacts, []server.Machine) { f := ok(); f.Machines = nil; return f, machines },
		"a machine not read": func() (*ImportFacts, []server.Machine) { f := ok(); f.NotRead = []string{"mc-z"}; return f, machines },
		"members not read":   func() (*ImportFacts, []server.Machine) { f := ok(); f.MembersRead = false; return f, machines },
		"too many":           func() (*ImportFacts, []server.Machine) { f := ok(); f.TooMany = true; return f, machines },
		"a machine more":     func() (*ImportFacts, []server.Machine) { return ok(), append(machines, server.Machine{Id: "mc-z"}) },
		"another machine": func() (*ImportFacts, []server.Machine) {
			return ok(), []server.Machine{machines[0], {Id: "mc-z", Role: server.Worker}}
		},
	} {
		facts, ms := f()
		if _, why := Proposal("c", facts, ms, time.Time{}); why == "" {
			t.Errorf("%s: a proposal", name)
		}
	}
}
