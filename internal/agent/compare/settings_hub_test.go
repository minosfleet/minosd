package compare

import (
	"context"
	"slices"
	"testing"

	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/intent"
	"github.com/minosfleet/minosd/internal/intent/intentview"
	"github.com/minosfleet/minosd/internal/intent/settingsmerge"
	"github.com/minosfleet/minosd/internal/intent/wholeimport"
	"github.com/minosfleet/minosd/internal/link/linkclient"
)

// hubHolds is the hub's check of a report of the settings form
// (intentview.CheckSettingsReport) run on what this agent reported, with
// the intent's parts as the hub holds them.
func hubHolds(t *testing.T, in linkclient.Intent, r linkclient.IntentReport) ([]server.IntentPathResult, error) {
	t.Helper()
	parts := []intentview.WholePart{{Text: in.Patches}}
	for _, l := range in.Layers {
		parts = append(parts, intentview.WholePart{ID: l.ID, Text: l.Patches, Machine: l.Machine, ForMachine: l.Machine != ""})
	}
	entries := make([]server.IntentPathResult, 0, len(r.Paths))
	for _, x := range r.Paths {
		e := server.IntentPathResult{Document: x.Document, Path: x.Path, State: server.IntentPathState(x.State.String())}
		if x.Message != "" {
			e.Message = &x.Message
		}
		if x.Layer != "" {
			layer := x.Layer
			e.LayerId = &layer
		}
		entries = append(entries, e)
	}
	return intentview.CheckSettingsReport(parts, r.Machine, r.Reached, entries, true)
}

// What a part takes away from a machine (a !remove of a value the machine
// holds, a document the settings delete) is an extra path the agent names
// under that part; the hub keeps such a report, under the same part, and
// does not mark it Talos's default. Before, the hub refused the whole
// report, and the machine could never be compared.
func TestSettingsRemovalTakenIsHeldByTheHub(t *testing.T) {
	sysctl := "machine:\n  sysctls:\n    net.core.somaxconn: \"1024\"\n"
	kmsg := "apiVersion: v1alpha1\nkind: KmsgLogConfig\nname: remote\nurl: udp://10.0.0.9:514/\n"
	machines := lineCluster(t, "1.14", "", sysctl, kmsg)
	p := settingsPass(machines, "v1.14.5")
	in := settingsIntent("1.14", "", []string{"",
		"machine:\n  sysctls:\n    net.core.somaxconn: !remove\n",
		"apiVersion: v1alpha1\nkind: KmsgLogConfig\nname: remote\n$patch: delete\n"})
	in.Layers = in.Layers[1:]
	got := p.Compare(context.Background(), in, settingsAddrs)
	if len(got) != 3 {
		t.Fatalf("reports: %+v", got)
	}
	for i, want := range []intent.Path{
		{Document: "v1alpha1", Path: `machine.sysctls."net.core.somaxconn"`},
		{Document: "KmsgLogConfig/remote"},
	} {
		r := got[i+1]
		if r.NotCompared {
			t.Fatalf("machine %s not compared: %+v", r.Machine, r)
		}
		layer := "m" + settingsAddrs[i+1]
		named := false
		for _, x := range r.Paths {
			if x.Document == want.Document && x.Path == want.Path {
				named = true
				if x.State != linkclient.Extra || x.Layer != layer {
					t.Errorf("machine %s: %+v, want extra under %s", r.Machine, x, layer)
				}
			}
		}
		if !named {
			t.Errorf("machine %s: %+v names no %+v", r.Machine, r.Paths, want)
		}
		kept, err := hubHolds(t, in, r)
		if err != nil {
			t.Fatalf("machine %s: the hub refuses the report: %v", r.Machine, err)
		}
		for _, e := range kept {
			if e.Document == want.Document && e.Path == want.Path && (e.LayerId == nil || *e.LayerId != layer || e.TalosDefault != nil) {
				t.Errorf("machine %s: kept as %+v", r.Machine, e)
			}
		}
	}
}

// A zero the settings give over a value the machine holds: Talos leaves the
// zero out of what it writes, the agent names the machine's value extra, and
// the hub keeps the report, marked as going back to Talos's default. Before,
// the hub refused the whole report, and the machine could never be compared.
func TestSettingsAZeroTalosLeavesOutIsHeldByTheHub(t *testing.T) {
	link := func(mtu string) string {
		return "apiVersion: v1alpha1\nkind: DummyLinkConfig\nname: d0\nmtu: " + mtu + "\n"
	}
	hung := func(d string) string { return "machine:\n  time:\n    disabled: true\n    bootTimeout: " + d + "\n" }
	for name, c := range map[string]struct {
		line, held, given string
		at                intent.Path
	}{
		"mtu, 1.13":           {"1.13", link("1350"), link("0"), intent.Path{Document: "DummyLinkConfig/d0", Path: "mtu"}},
		"mtu, 1.14":           {"1.14", link("1350"), link("0"), intent.Path{Document: "DummyLinkConfig/d0", Path: "mtu"}},
		"a time, 1.13":        {"1.13", hung("2m0s"), hung("0s"), intent.Path{Document: "v1alpha1", Path: "machine.time.bootTimeout"}},
		"a switch, 1.13":      {"1.13", "machine:\n  time:\n    disabled: true\n", "machine:\n  time:\n    disabled: false\n", intent.Path{Document: "v1alpha1", Path: "machine.time.disabled"}},
		"an empty list, 1.13": {"1.13", "machine:\n  time:\n    disabled: true\n    servers: [a.example]\n", "machine:\n  time:\n    disabled: true\n    servers: []\n", intent.Path{Document: "v1alpha1", Path: "machine.time.servers"}},
	} {
		t.Run(name, func(t *testing.T) {
			machines := lineCluster(t, c.line, "", c.held, "")
			p := settingsPass(machines, lineTags[c.line])
			in := settingsIntent(c.line, "", []string{"", c.given, ""})
			in.Layers = in.Layers[1:2]
			got := p.Compare(context.Background(), in, settingsAddrs)
			if len(got) != 3 || got[1].NotCompared {
				t.Fatalf("reports: %+v", got)
			}
			kept, err := hubHolds(t, in, got[1])
			if err != nil {
				t.Fatalf("the hub refuses the report: %v", err)
			}
			for _, e := range kept {
				if e.Document != c.at.Document || e.Path != c.at.Path {
					continue
				}
				if e.State == server.IntentExtra && (e.TalosDefault == nil || !*e.TalosDefault) || e.State != server.IntentExtra && e.State != server.IntentDiffers {
					t.Errorf("kept as %+v", e)
				}
				t.Logf("%s, talosDefault %v", e.State, e.TalosDefault != nil)
				return
			}
			t.Errorf("%+v is not named: %+v", c.at, kept)
		})
	}
}

// A removal Talos keeps: from the 1.14 contract the kubelet's settings are
// a KubeletConfig document, beside which Talos refuses `.machine.kubelet`,
// so removing a field there removes nothing and the kubelet keeps it.
// Every machine reports the removal invalid, with the message that says
// so, and the hub keeps such a report; on a cluster of the 1.13 contract
// the same removal takes the field away (an extra path under the text).
func TestSettingsRemovalTalosKeepsIsSaid(t *testing.T) {
	const seccomp = "machine:\n  kubelet:\n    defaultRuntimeSeccompProfileEnabled: !remove\n"
	at := intent.Path{Document: "v1alpha1", Path: "machine.kubelet.defaultRuntimeSeccompProfileEnabled"}
	for _, c := range []struct {
		line, text string
		at         intent.Path
		kept       bool
	}{
		{"1.14", seccomp, at, true},
		{"1.13", seccomp, at, false},
	} {
		machines := lineCluster(t, c.line, "", "")
		p := settingsPass(machines, lineTags[c.line])
		in := settingsIntent(c.line, c.text, nil)
		got := p.Compare(context.Background(), in, settingsAddrs[:2])
		if len(got) != 2 {
			t.Fatalf("%s %s: reports %+v", c.line, c.at.Path, got)
		}
		for _, r := range got {
			if r.NotCompared {
				t.Fatalf("%s %s: machine %s not compared", c.line, c.at.Path, r.Machine)
			}
			want := linkclient.PathResult{Document: c.at.Document, Path: c.at.Path, State: linkclient.Invalid, Message: intent.MsgSettingsTalosKeeps}
			if !c.kept {
				want = linkclient.PathResult{Document: c.at.Document, Path: c.at.Path, State: linkclient.Extra}
			}
			if len(r.Paths) != 1 || r.Paths[0] != want {
				t.Errorf("%s %s: machine %s reports %+v, want %+v", c.line, c.at.Path, r.Machine, r.Paths, want)
				continue
			}
			kept, err := hubHolds(t, in, r)
			if err != nil {
				t.Errorf("%s %s: the hub refuses the report: %v", c.line, c.at.Path, err)
				continue
			}
			if !c.kept && (kept[0].LayerId != nil || kept[0].TalosDefault != nil) {
				t.Errorf("%s %s: kept as %+v", c.line, c.at.Path, kept[0])
			}
		}
	}
}

// A removal whose path, or document, the rendering still holds is kept by
// Talos; one the rendering does not hold is not.
func TestKeptInRendering(t *testing.T) {
	m, err := settingsmerge.Merge([]settingsmerge.Part{{Text: "machine:\n  sysctls:\n    a: !remove\n    b: !remove\n---\napiVersion: v1alpha1\nkind: KmsgLogConfig\nname: remote\n$patch: delete\n---\napiVersion: v1alpha1\nkind: KmsgLogConfig\nname: other\n$patch: delete\n"}})
	if err != nil {
		t.Fatal(err)
	}
	r, err := wholeimport.Render([]wholeimport.Layer{{Text: "version: v1alpha1\nmachine:\n  sysctls:\n    a:\n      x: \"1\"\n---\napiVersion: v1alpha1\nkind: KmsgLogConfig\nname: remote\nurl: udp://10.0.0.9:514/\n"}})
	if err != nil {
		t.Fatal(err)
	}
	got := wholeimport.KeptInRendering(m.Leaves, r)
	want := []intent.Path{{Document: "v1alpha1", Path: "machine.sysctls.a"}, {Document: "KmsgLogConfig/remote"}}
	if !slices.Equal(got, want) {
		t.Errorf("kept %+v, want %+v", got, want)
	}
}

// A removal whose path the rendering still holds is said through Compare:
// on the 1.13 contract `machine.install.wipe` has no omitempty in Talos's
// types (InstallConfig.InstallWipe), so Talos writes it back however it
// is removed. Every machine reports the removal invalid, with the
// message that Talos keeps it, and the hub keeps that report.
func TestSettingsRemovalTheRenderingHoldsIsSaid(t *testing.T) {
	machines := lineCluster(t, "1.13", "", "")
	p := settingsPass(machines, lineTags["1.13"])
	in := settingsIntent("1.13", "machine:\n  install:\n    wipe: !remove\n", nil)
	got := p.Compare(context.Background(), in, settingsAddrs[:2])
	if len(got) != 2 {
		t.Fatalf("reports %+v", got)
	}
	want := linkclient.PathResult{Document: "v1alpha1", Path: "machine.install.wipe", State: linkclient.Invalid, Message: intent.MsgSettingsTalosKeeps}
	for _, r := range got {
		if r.NotCompared || len(r.Paths) != 1 || r.Paths[0] != want {
			t.Errorf("machine %s reports %+v, want %+v", r.Machine, r, want)
			continue
		}
		if _, err := hubHolds(t, in, r); err != nil {
			t.Errorf("machine %s: the hub refuses the report: %v", r.Machine, err)
		}
	}
}
