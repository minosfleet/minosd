package intentview

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/api/server"
)

func TestAtLeast1140(t *testing.T) {
	for tag, want := range map[string]bool{
		"v1.14.0": true, "v1.14.5": true, "1.14.0": false, "v1.15.0-alpha.0": true, "v2.0.0": true,
		"v1.14.0-beta.1": false, "v1.14.0-alpha.0": false, "v1.13.12": false, "v1.9.5": false, "": false, "latest": false,
		"v1.14.1-beta.0": true, "v1.14.0+build": true,
	} {
		if got := atLeast1140(tag); got != want {
			t.Errorf("atLeast1140(%q) = %v, want %v", tag, got, want)
		}
	}
}

func TestCarriersReadTheSettingsReport(t *testing.T) {
	setting := func(doc, path string, machines int32) server.Setting {
		return server.Setting{Document: doc, Path: path, Machines: machines}
	}
	report := func(ss ...server.Setting) *server.ClusterSettings {
		return &server.ClusterSettings{Read: server.SettingsReadReported, Machines: 3, NotRead: []string{}, Sections: []server.SettingsSection{{Name: "s", Settings: ss}}}
	}
	for _, c := range []struct {
		name  string
		s     *server.ClusterSettings
		want  []string
		known bool
	}{
		{"none reported", nil, nil, false},
		{"not reported", &server.ClusterSettings{Read: server.SettingsReadNotReported, Machines: 3}, nil, false},
		{"a machine not read", func() *server.ClusterSettings { s := report(); s.NotRead = []string{"m-1"}; return s }(), nil, false},
		{"too many", func() *server.ClusterSettings { s := report(); s.TooMany = true; return s }(), nil, false},
		{"fewer machines read than the cluster has", func() *server.ClusterSettings { s := report(); s.Machines = 2; return s }(), nil, false},
		{"nothing of the old fields", report(setting("v1alpha1", "machine.kubelet.extraArgs{=max-pods}", 3), setting("KubeNodeConfig", "labels{=a}", 3)), nil, true},
		{"a label by its map key", report(setting("v1alpha1", "machine.nodeLabels{=node.kubernetes.io/exclude-from-external-load-balancers}", 1)), []string{"machine.nodeLabels"}, true},
		{"a field under nodeIP", report(setting("v1alpha1", "machine.kubelet.nodeIP.validSubnets", 2)), []string{"machine.kubelet.nodeIP"}, true},
		{"a field whose name only starts like one", report(setting("v1alpha1", "machine.nodeLabelsExtra", 2), setting("v1alpha1", "machine.kubelet.nodeIPs", 2)), nil, true},
		{"two fields", report(setting("v1alpha1", "machine.nodeTaints{=a}", 1), setting("v1alpha1", "machine.kubelet.registerWithFQDN", 3)), []string{"machine.kubelet.registerWithFQDN", "machine.nodeTaints"}, true},
	} {
		got, known := carriers(c.s, 3)
		if known != c.known || !slices.Equal(got, c.want) {
			t.Errorf("%s: %q %v, want %q %v", c.name, got, known, c.want, c.known)
		}
	}
}

func TestRewriteLine(t *testing.T) {
	m := func(talos string) server.Machine {
		return server.Machine{Hostname: "m", Versions: server.MachineVersions{Talos: talos}}
	}
	for _, c := range []struct {
		name     string
		machines []server.Machine
		line     string
		reason   server.IntentFormatRefusalReason
	}{
		{"one line of 1.14", []server.Machine{m("v1.14.5"), m("v1.14.0")}, "1.14", ""},
		{"no machines", nil, "", server.IntentFormatNoMachines},
		{"mixed", []server.Machine{m("v1.14.5"), m("v1.13.12")}, "", server.IntentFormatMixedLines},
		{"1.13", []server.Machine{m("v1.13.12")}, "", server.IntentFormatLineTooOld},
		{"a pre-release of 1.14.0", []server.Machine{m("v1.14.0-beta.1")}, "", server.IntentFormatLineTooOld},
		{"a version the hub cannot read", []server.Machine{m("v1.14.5"), m("")}, "", server.IntentFormatLineUnknown},
		{"a line the hub does not validate for", []server.Machine{m("v1.15.0")}, "", server.IntentFormatLineUnknown},
	} {
		line, reason, _ := rewriteLine(c.machines)
		if line != c.line || reason != c.reason {
			t.Errorf("%s: %q %q, want %q %q", c.name, line, reason, c.line, c.reason)
		}
	}
}

func TestRoleCoveredDecidesOnIdentities(t *testing.T) {
	machines := []server.Machine{{Id: "cp-1", Role: server.Controlplane}, {Id: "cp-2", Role: server.Controlplane}, {Id: "w-1", Role: server.Worker}}
	facts := func(holders ...string) *RewriteFacts {
		return &RewriteFacts{RoleHolders: holders, HoldersKnown: true, MembersRead: true}
	}
	for _, c := range []struct {
		name string
		f    *RewriteFacts
		ms   []server.Machine
		ok   bool
	}{
		{"every control plane", facts("cp-1", "cp-2"), machines, true},
		{"every control plane, and a worker too", facts("cp-1", "cp-2", "w-1"), machines, true},
		// Two holders for two control planes, but one is the worker: the
		// bare cp-2 must not hide behind it.
		{"a worker holding the label in place of a bare control plane", facts("cp-1", "w-1"), machines, false},
		{"one of two", facts("cp-2"), machines, false},
		{"none", facts(), machines, false},
		{"no facts", nil, machines, false},
		{"holders not all known", &RewriteFacts{RoleHolders: []string{"cp-1", "cp-2"}, MembersRead: true}, machines, false},
		{"the member list not read whole", &RewriteFacts{RoleHolders: []string{"cp-1", "cp-2"}, HoldersKnown: true}, machines, false},
		{"machines but no control plane known", facts("w-1"), machines[2:], false},
	} {
		if why := roleCovered(c.f, c.ms); (why == "") != c.ok {
			t.Errorf("%s: %q, want ok %v", c.name, why, c.ok)
		}
	}
}

func TestARewriteNeedsAConnectedAgent(t *testing.T) {
	ms := []server.Machine{{Id: "cp-1", Hostname: "cp-1", Role: server.Controlplane, Versions: server.MachineVersions{Talos: "v1.14.5"}}}
	for _, state := range []server.AttachmentState{server.AttachmentStateStale, server.AttachmentStateDisconnected, server.AttachmentStateDetached} {
		out, detail, err := Format(context.Background(), server.IntentFormatRequest{Action: server.IntentFormatRewrite, Patches: "machine:\n  nodeLabels:\n    a: b\n"}, ms, nil, nil, state)
		if err != nil || detail != "" || len(out.Refusals) != 1 || out.Refusals[0].Reason != server.IntentFormatAgentNotConnected || out.Patches != nil {
			t.Errorf("%s: %+v %q %v", state, out, detail, err)
		}
	}
	out, _, _ := Format(context.Background(), server.IntentFormatRequest{Action: server.IntentFormatLayout, Patches: "machine:\n    sysctls:\n        a: '1'\n"}, ms, nil, nil, server.AttachmentStateDisconnected)
	if out.Patches == nil || len(out.Refusals) != 0 {
		t.Errorf("a layout does not depend on the agent: %+v", out)
	}
}

func TestTheNoteOfARewriteIsNeverCut(t *testing.T) {
	// A rewrite of 230 labels validates its result on both bases: under the
	// race detector, with other jobs on the same machine, that took 13-14 s,
	// past the 10 s the hub gives a validation. The bound is not what this
	// test is about. No test of this package runs in parallel, so the
	// package variable is changed for this test alone.
	was := ValidationTimeout
	ValidationTimeout = time.Minute
	t.Cleanup(func() { ValidationTimeout = was })
	var old, knc strings.Builder
	for i := range 230 {
		fmt.Fprintf(&old, "    l%d: v\n", i)
		fmt.Fprintf(&knc, "  l%d: v\n", i)
	}
	text := "machine:\n  nodeLabels:\n" + old.String() + "---\napiVersion: v1alpha1\nkind: KubeNodeConfig\nlabels:\n" + knc.String()
	ms := []server.Machine{{Id: "cp-1", Hostname: "cp-1", Role: server.Controlplane, Versions: server.MachineVersions{Talos: "v1.14.5"}}}
	settings := &server.ClusterSettings{Read: server.SettingsReadReported, Machines: 1, NotRead: []string{}, Sections: []server.SettingsSection{{Settings: []server.Setting{
		{Document: "KubeNodeConfig", Path: "labels{=node-role.kubernetes.io/control-plane}", Machines: 1, Variants: []server.SettingVariant{{Value: new(""), Machines: 1, MachineIds: []string{}}}}}}}}
	facts := &RewriteFacts{RoleHolders: []string{"cp-1"}, HoldersKnown: true, MembersRead: true}
	out, detail, err := Format(context.Background(), server.IntentFormatRequest{Action: server.IntentFormatRewrite, Patches: text}, ms, settings, facts, server.AttachmentStateConnected)
	if err != nil || detail != "" || len(out.Refusals) != 0 {
		t.Fatalf("%+v %q %v", out.Refusals, detail, err)
	}
	if n := len(out.Changes); n != maxFormatChanges || out.Changes[n-1].Kind != server.IntentFormatChangeNote {
		t.Errorf("%d changes, the last %+v", n, out.Changes[n-1])
	}
}
