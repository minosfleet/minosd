package compare

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"strings"
	"testing"

	"github.com/siderolabs/talos/pkg/machinery/config"
	"github.com/siderolabs/talos/pkg/machinery/config/configpatcher"
	"github.com/siderolabs/talos/pkg/machinery/config/machine"
	"github.com/siderolabs/talos/pkg/machinery/constants"

	"github.com/minosfleet/minosd/internal/agent/observe"
	"github.com/minosfleet/minosd/internal/intent"
	"github.com/minosfleet/minosd/internal/intent/wholeimport"
	"github.com/minosfleet/minosd/internal/link/linkclient"
	"github.com/minosfleet/minosd/internal/machinekeys"
	"github.com/minosfleet/minosd/internal/talosbase"
	"github.com/minosfleet/minosd/internal/talostest"
)

// lineCluster is a control plane and two workers of one cluster made with
// the contract of the line, each with its own patch ("" for none).
func lineCluster(t *testing.T, line string, patches ...string) [][]byte {
	t.Helper()
	in, err := talostest.NewInput("minosd-settings", "https://10.255.0.1:6443", constants.DefaultKubernetesVersion, talosbase.ContractNamed(line))
	if err != nil {
		t.Fatal(err)
	}
	var out [][]byte
	for i, patch := range patches {
		mt := machine.TypeWorker
		if i == 0 {
			mt = machine.TypeControlPlane
		}
		p, err := in.Config(mt)
		if err != nil {
			t.Fatal(err)
		}
		raw, err := p.EncodeBytes()
		if err != nil {
			t.Fatal(err)
		}
		if patch != "" {
			pt, err := configpatcher.LoadPatch([]byte(patch))
			if err != nil {
				t.Fatal(err)
			}
			o, err := configpatcher.Apply(configpatcher.WithBytes(raw), []configpatcher.Patch{pt})
			if err != nil {
				t.Fatal(err)
			}
			if raw, err = o.Bytes(); err != nil {
				t.Fatal(err)
			}
		}
		out = append(out, raw)
	}
	return out
}

var settingsAddrs = []string{"10.0.0.1", "10.0.0.2", "10.0.0.3"}

// settingsPass is a pass over the machines, at settingsAddrs in order.
func settingsPass(machines [][]byte, tag string) *Pass {
	r := &reader{tags: map[string]string{}, configs: map[string][]byte{}}
	for i, m := range machines {
		r.tags[settingsAddrs[i]] = tag
		r.configs[settingsAddrs[i]] = m
	}
	return &Pass{Open: func(context.Context) (observe.TalosReader, error) { return r, nil }, NamesExtra: true,
		Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
}

// settingsIntent is an intent of the settings form with a text and one
// machine layer per machine (the text of index i for settingsAddrs[i]).
func settingsIntent(line, common string, perMachine []string) linkclient.Intent {
	in := linkclient.Intent{Settings: true, Contract: line, Patches: common, Version: 7, Digest: intent.Digest(common)}
	for i, text := range perMachine {
		in.Layers = append(in.Layers, linkclient.Layer{ID: "m" + settingsAddrs[i], Rank: linkclient.RankMachine, Machine: settingsAddrs[i], Patches: text})
	}
	if len(in.Layers) > 0 {
		in.Digest = intent.Digest("set")
	}
	return in
}

var lineTags = map[string]string{"1.13": "v1.13.12", "1.14": "v1.14.5"}

// lineOwner are the owner's patches of the machines of a line.
var lineOwner = map[string][]string{
	"1.13": {"machine:\n  certSANs: [owner.example]\n", "", "machine:\n  sysctls:\n    net.core.somaxconn: \"4096\"\n"},
	"1.14": {"machine:\n  certSANs: [owner.example]\n", "", "machine:\n  sysctls:\n    net.core.somaxconn: \"4096\"\n---\napiVersion: v1alpha1\nkind: KubeNodeConfig\nlabels:\n  minosd.io/own: x\n"},
}

// importOf is each machine's settings as the import sends them.
func importOf(t *testing.T, p *Pass, line string) []string {
	t.Helper()
	got, tooLarge := p.ReadImport(context.Background(), settingsAddrs, line, nil)
	if tooLarge || len(got) != len(settingsAddrs) {
		t.Fatalf("too large %v, %d machines", tooLarge, len(got))
	}
	var out []string
	for _, m := range got {
		if m.SettingsReason != "" {
			t.Fatalf("%s: no settings: %s", m.Machine, m.SettingsReason)
		}
		out = append(out, m.Settings)
	}
	return out
}

// An intent of the settings form made of each machine's import compares
// equal on every machine, both lines and both roles: the base with the
// settings is the machine. Nothing of a secret is in a report.
func TestCompareSettingsOfTheImportMatches(t *testing.T) {
	for _, line := range []string{"1.13", "1.14"} {
		machines := lineCluster(t, line, lineOwner[line]...)
		p := settingsPass(machines, lineTags[line])
		in := settingsIntent(line, "", importOf(t, p, line))
		got := p.Compare(context.Background(), in, settingsAddrs)
		if len(got) != len(settingsAddrs) {
			t.Fatalf("%s: %d reports", line, len(got))
		}
		for _, rep := range got {
			if rep.NotCompared || !rep.Whole || len(rep.Paths) != 0 || rep.Unnamed != 0 || rep.IntentVersion != 7 {
				t.Errorf("%s %s: %+v", line, rep.Machine, rep)
			}
		}
		wire := encoded(t, nil)
		for _, rep := range got {
			wire = append(wire, encoded(t, rep.Paths)...)
		}
		for _, m := range machines {
			for _, s := range secretValues(t, m) {
				if bytes.Contains(wire, []byte(s.value)) {
					t.Errorf("%s: the value at %s left in a report", line, s.path)
				}
			}
		}
	}
}

// A setting taken out of the settings is a difference: the machine holds
// a path the rendering (the base) does not, named extra; a value the
// common text changes differs, with the part that set it.
func TestCompareSettingsNamesWhatGoesBackToTheBase(t *testing.T) {
	machines := lineCluster(t, "1.14", lineOwner["1.14"]...)
	p := settingsPass(machines, "v1.14.5")
	texts := importOf(t, p, "1.14")
	if !strings.Contains(texts[2], "somaxconn") {
		t.Fatalf("the worker's import lacks the sysctl:\n%s", texts[2])
	}
	texts[2] = strings.Replace(texts[2], "machine:\n    sysctls:\n        net.core.somaxconn: \"4096\"\n---\n", "", 1)
	if strings.Contains(texts[2], "somaxconn") {
		t.Fatalf("the sysctl is still in the text:\n%s", texts[2])
	}
	texts[0] = strings.Replace(texts[0], "owner.example", "changed.example", 1)
	common := "machine:\n  kubelet:\n    extraArgs:\n      max-pods: \"99\"\n"
	got := p.Compare(context.Background(), settingsIntent("1.14", common, texts), settingsAddrs)
	if len(got) != len(settingsAddrs) {
		t.Fatalf("%d reports", len(got))
	}
	var paths []string
	for _, rep := range got {
		if rep.NotCompared {
			t.Fatalf("%s not compared", rep.Machine)
		}
		for _, pr := range rep.Paths {
			paths = append(paths, rep.Machine+" "+pr.Document+" "+pr.Path+" "+pr.State.String()+" "+pr.Layer)
		}
	}
	want := map[string]bool{
		"10.0.0.3 v1alpha1 machine.sysctls.\"net.core.somaxconn\" extra ": false,
	}
	certSANs := false
	for _, s := range paths {
		if _, ok := want[s]; ok {
			want[s] = true
			continue
		}
		if strings.HasPrefix(s, "10.0.0.1 v1alpha1 machine.certSANs") {
			// The machine layer's list differs, and the report says so.
			if !strings.HasSuffix(s, " differs m10.0.0.1") {
				t.Errorf("the control plane's certSANs: %s", s)
			}
			certSANs = true
			continue
		}
		if !strings.Contains(s, "max-pods") {
			t.Errorf("an unexpected difference: %s", s)
		}
	}
	if !certSANs {
		t.Errorf("the control plane's certSANs are not reported: %q", paths)
	}
	for s, seen := range want {
		if !seen {
			t.Errorf("not reported: %q; reported %q", s, paths)
		}
	}
	if n := strings.Count(strings.Join(paths, "\n"), "max-pods"); n != 3 {
		t.Errorf("max-pods differs on %d machines, want 3: %q", n, paths)
	}
}

// Without a control plane among the machines there is no bundle: no
// machine is compared, and each is said not compared.
func TestCompareSettingsWithoutAControlPlane(t *testing.T) {
	machines := lineCluster(t, "1.14", "", "", "")
	p := settingsPass(machines[1:], "v1.14.5")
	got := p.Compare(context.Background(), settingsIntent("1.14", "", nil), settingsAddrs[:2])
	if len(got) != 2 {
		t.Fatalf("%d reports", len(got))
	}
	for _, rep := range got {
		if !rep.NotCompared || rep.Why != linkclient.NotRead {
			t.Errorf("%s compared without a bundle: %+v", rep.Machine, rep)
		}
	}
}

// What SettingsParts refuses: another form, a contract this agent makes
// no base for, a removal, a part the settings check refuses (a secret, an
// identity, an image upgrades own).
func TestSettingsPartsRefusals(t *testing.T) {
	ok := linkclient.Intent{Settings: true, Contract: "1.14", Patches: "machine:\n  sysctls:\n    a: \"1\"\n"}
	if _, err := SettingsParts(ok); err != nil {
		t.Fatalf("a good intent is refused: %v", err)
	}
	for name, in := range map[string]linkclient.Intent{
		"not settings":    {Contract: "1.14", Patches: ok.Patches},
		"no contract":     {Settings: true, Patches: ok.Patches},
		"unknown":         {Settings: true, Contract: "1.99", Patches: ok.Patches},
		"removal":         {Settings: true, Contract: "1.14", Patches: ok.Patches, Removals: []linkclient.Removal{{Names: []string{"machine", "x"}}}},
		"layer removal":   {Settings: true, Contract: "1.14", Layers: []linkclient.Layer{{ID: "l", Rank: linkclient.RankMachine, Machine: "x", Patches: ok.Patches, Removals: []linkclient.Removal{{Names: []string{"machine", "x"}}}}}},
		"secret":          {Settings: true, Contract: "1.14", Patches: "cluster:\n  token: abcdef.0123456789abcdef\n"},
		"identity":        {Settings: true, Contract: "1.14", Patches: "cluster:\n  clusterName: other\n"},
		"owned image":     {Settings: true, Contract: "1.14", Patches: "machine:\n  kubelet:\n    image: ghcr.io/siderolabs/kubelet:v1.0.0\n"},
		"kept elsewhere":  {Settings: true, Contract: "1.14", Patches: "machine:\n  nodeLabels:\n    a: !kept\n"},
		"secret in layer": {Settings: true, Contract: "1.14", Layers: []linkclient.Layer{{ID: "l", Rank: linkclient.RankMachine, Machine: "x", Patches: "machine:\n  token: abcdef.0123456789abcdef\n"}}},
	} {
		if _, err := SettingsParts(in); !errors.Is(err, ErrParts) {
			t.Errorf("%s: %v, want ErrParts", name, err)
		}
	}
}

// A kept value where Talos does not redact (a part the agent's check would
// refuse, given here as a part) is not rendered: Talos's marker would be
// written to the machine as a value.
func TestRenderSettingsRefusesAMarkerLeftInTheText(t *testing.T) {
	// The machines hold the value, so that only the marker refuses.
	held := "machine:\n  sysctls:\n    a: \"1\"\n"
	machines := lineCluster(t, "1.14", held, held)
	parts := []Part{{Settings: true, contract: "1.14", Text: "machine:\n  sysctls:\n    a: !kept\n"}}
	c, err := ClusterOf(parts, machines[0])
	if err != nil {
		t.Fatal(err)
	}
	for _, raw := range machines {
		cp, _ := Role(raw)
		if _, _, err := RenderSettings(parts, Facts{ControlPlane: cp, RoleKnown: true}, c, raw); !errors.Is(err, ErrSettingsRender) {
			t.Errorf("a marker left in the text: %v, want ErrSettingsRender", err)
		}
	}
	// A role other than the machine's is refused; the machine's own is
	// rendered.
	clean := []Part{{Settings: true, contract: "1.14", Text: "machine:\n  sysctls:\n    a: \"1\"\n"}}
	if _, _, err := RenderSettings(clean, Facts{ControlPlane: true, RoleKnown: true}, c, machines[0]); err != nil {
		t.Errorf("the machine's own role: %v", err)
	}
	if _, _, err := RenderSettings(clean, Facts{ControlPlane: false, RoleKnown: true}, c, machines[0]); !errors.Is(err, ErrSettingsRender) {
		t.Errorf("another role: %v", err)
	}
}

// settingsPart is a part of the settings form: the text ("" layer) or a
// layer of the rank, aimed at target (a role or a machine's address).
func settingsPart(layer string, rank int, target, text string) Part {
	p := Part{Layer: layer, Settings: true, Text: text, contract: "1.14"}
	if layer != "" {
		p.target = linkclient.Layer{ID: layer, Rank: rank, Machine: target, Role: target}
	}
	return p
}

// The merge of settings texts, narrower over broader: a narrower value
// replaces the broader one at its path and under it, is set inside a
// broader map replaced whole, maps merge key by key, a document removed
// whole drops the broader values of it, a part that does not reach the
// machine adds nothing, and an empty map or a null changes nothing.
func TestMergeSettings(t *testing.T) {
	part := settingsPart
	f := Facts{Address: "10.0.0.1", ControlPlane: true, RoleKnown: true}
	parts := []Part{
		part("", 0, "", "machine:\n  sysctls:\n    a: \"1\"\n    b: \"1\"\n  certSANs: [x]\n  kubelet:\n    extraArgs:\n      max-pods: \"10\"\n---\napiVersion: v1alpha1\nkind: EtcFileConfig\nname: f\ncontents: x\n"),
		part("cp", linkclient.RankRole, "controlplane", "machine:\n  sysctls:\n    a: \"2\"\n  certSANs: [y]\n  kubelet: !remove\n"),
		part("w", linkclient.RankRole, "worker", "machine:\n  sysctls:\n    c: \"9\"\n"),
		part("m", linkclient.RankMachine, "10.0.0.1", "machine:\n  sysctls: !replace\n    d: \"4\"\n---\napiVersion: v1alpha1\nkind: EtcFileConfig\nname: f\n$patch: delete\n"),
	}
	merged, leaves, reached, err := MergeSettings(parts, f)
	if err != nil {
		t.Fatal(err)
	}
	if len(reached) != 1 || reached[0] != "cp" {
		t.Errorf("reached %q, want the control planes' role layer", reached)
	}
	got := map[string]string{}
	for _, l := range leaves {
		got[l.Document+" "+strings.Join(l.Names, ".")] = l.Layer
	}
	want := map[string]string{
		"v1alpha1 machine.sysctls":  "m",
		"v1alpha1 machine.certSANs": "cp",
		"v1alpha1 machine.kubelet":  "cp",
		"EtcFileConfig/f $patch":    "m",
	}
	if len(got) != len(want) {
		t.Errorf("merged values %v, want %v\n%s", got, want, merged)
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s: from %q, want %q\n%s", k, got[k], v, merged)
		}
	}
	s, err := talosbase.Compile([]byte(merged))
	if err != nil {
		t.Fatalf("the merged text does not compile: %v\n%s", err, merged)
	}
	if !strings.Contains(string(s.Sets), "d: \"4\"") || strings.Contains(string(s.Sets), "a: \"2\"") || strings.Contains(merged, "c: \"9\"") {
		t.Errorf("the merged text:\n%s", merged)
	}

	// A narrower value under a broader map replaced whole is set inside
	// it: the map keeps its other keys and stays replaced.
	merged, leaves, _, err = MergeSettings([]Part{
		part("", 0, "", "machine:\n  sysctls: !replace\n    z: \"1\"\n"),
		part("cp", linkclient.RankRole, "controlplane", "machine:\n  sysctls:\n    y: \"2\"\n"),
	}, f)
	if err != nil || !strings.Contains(merged, "z: \"1\"") || !strings.Contains(merged, "y: \"2\"") || !strings.Contains(merged, "sysctls: !replace") {
		t.Errorf("a broader map replaced whole above the narrower value: %v\n%s", err, merged)
	}
	if got := sourceOf(leaves, intent.Path{Document: "v1alpha1", Path: "machine.sysctls.y"}); got != "cp" {
		t.Errorf("the value set inside comes from %q, want cp", got)
	}
	if got := sourceOf(leaves, intent.Path{Document: "v1alpha1", Path: "machine.sysctls.z"}); got != "" {
		t.Errorf("the broader value comes from %q, want the text", got)
	}

	// An empty map and a null change nothing: the broader values stay.
	for _, narrow := range []string{"machine:\n  sysctls: {}\n", "machine:\n  sysctls:\n", "machine: {}\n", "machine:\n  sysctls: ~\n"} {
		merged, _, _, err = MergeSettings([]Part{
			part("", 0, "", "machine:\n  sysctls:\n    a: \"1\"\n"),
			part("cp", linkclient.RankRole, "controlplane", narrow),
		}, f)
		if err != nil || !strings.Contains(merged, "a: \"1\"") {
			t.Errorf("%q wiped the broader settings: %v\n%s", narrow, err, merged)
		}
	}

	// Under a broader value that cannot hold it, the parts are refused.
	for name, texts := range map[string][2]string{
		"a scalar":              {"machine:\n  install:\n    disk: /dev/sda\n", "machine:\n  install:\n    disk:\n      x: \"1\"\n"},
		"a list":                {"machine:\n  certSANs: [a]\n", "machine:\n  certSANs:\n    x: \"1\"\n"},
		"a kept value":          {"machine:\n  registries:\n    config:\n      r:\n        auth:\n          password: !kept\n", "machine:\n  registries:\n    config:\n      r:\n        auth:\n          password:\n            x: \"1\"\n"},
		"a document removed":    {"apiVersion: v1alpha1\nkind: EtcFileConfig\nname: f\n$patch: delete\n", "apiVersion: v1alpha1\nkind: EtcFileConfig\nname: f\ncontents: x\n"},
		"a map holding a patch": {"machine:\n  sysctls:\n    $patch: replace\n    a: \"1\"\n", "machine:\n  sysctls:\n    b: \"2\"\n"},
	} {
		_, _, _, err = MergeSettings([]Part{part("", 0, "", texts[0]), part("cp", linkclient.RankRole, "controlplane", texts[1])}, f)
		if !errors.Is(err, ErrParts) {
			t.Errorf("under %s: %v, want ErrParts", name, err)
		}
	}

	// Maps merge key by key across parts that do not overlap.
	merged, _, _, err = MergeSettings([]Part{
		part("", 0, "", "machine:\n  sysctls:\n    a: \"1\"\n"),
		part("cp", linkclient.RankRole, "controlplane", "machine:\n  sysctls:\n    b: \"2\"\n"),
	}, f)
	if err != nil || !strings.Contains(merged, "a: \"1\"") || !strings.Contains(merged, "b: \"2\"") {
		t.Errorf("maps do not merge: %v\n%s", err, merged)
	}
}

// The cluster's bundle is read only from a control plane's configuration.
func TestClusterOfReadsAControlPlane(t *testing.T) {
	machines := lineCluster(t, "1.14", "", "")
	parts, err := SettingsParts(linkclient.Intent{Settings: true, Contract: "1.14"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ClusterOf(parts, machines[1]); !errors.Is(err, ErrNoCluster) {
		t.Errorf("a worker's configuration: %v, want ErrNoCluster", err)
	}
	if c, err := ClusterOf(parts, machines[0]); err != nil || c == nil || c.contract != config.TalosVersion1_14 {
		t.Errorf("a control plane's: %v", err)
	}
}

// The merged settings render what Talos's patcher gives when the parts
// are applied one after another, broader first: a narrower key under a
// broader map replaced whole, under a broader removal, an empty map, a
// null, and three parts on one map.
func TestMergeSettingsIsThePartsAppliedInTurn(t *testing.T) {
	raw := lineCluster(t, "1.14", "machine:\n  sysctls:\n    a: \"1\"\n")[0]
	base, err := talosbase.Load(raw)
	if err != nil {
		t.Fatal(err)
	}
	f := Facts{Address: "10.0.0.1", ControlPlane: true, RoleKnown: true}
	for name, texts := range map[string][]string{
		"inside a replaced map":        {"machine:\n  sysctls: !replace\n    z: \"1\"\n", "machine:\n  sysctls:\n    y: \"2\"\n"},
		"after a removal":              {"machine:\n  sysctls: !remove\n", "machine:\n  sysctls:\n    y: \"2\"\n"},
		"an empty map":                 {"machine:\n  sysctls:\n    b: \"2\"\n", "machine:\n  sysctls: {}\n"},
		"a null":                       {"machine:\n  sysctls:\n    b: \"2\"\n", "machine:\n  sysctls:\n"},
		"a value after an empty map":   {"machine:\n  sysctls: {}\n", "machine:\n  sysctls:\n    y: \"2\"\n"},
		"an empty string":              {"machine:\n  install:\n    disk: /dev/sdz\n", "machine:\n  install:\n    disk: \"\"\n"},
		"an empty list Talos replaces": {"cluster:\n  network:\n    podSubnets: [10.9.0.0/16]\n", "cluster:\n  network:\n    podSubnets: []\n"},
		"false over true":              {"machine:\n  install:\n    wipe: true\n", "machine:\n  install:\n    wipe: false\n"},
		"a removal in a replaced map":  {"machine:\n  sysctls: !replace\n    z: \"1\"\n    q: \"2\"\n", "machine:\n  sysctls:\n    z: !remove\n"},
		"a replace in a replaced map":  {"machine:\n  kubelet: !replace\n    extraArgs:\n      a: \"1\"\n", "machine:\n  kubelet:\n    extraArgs: !replace\n      b: \"2\"\n"},
		"remove, remove, set":          {"machine:\n  sysctls: !remove\n", "machine:\n  sysctls:\n    z: !remove\n", "machine:\n  sysctls:\n    y: \"2\"\n"},
		"replace, replace, set":        {"machine:\n  kubelet: !replace\n    extraArgs:\n      a: \"1\"\n", "machine:\n  kubelet:\n    extraArgs: !replace\n      b: \"2\"\n      d: \"4\"\n", "machine:\n  kubelet:\n    extraArgs:\n      c: \"3\"\n"},
		"replace, replace, remove":     {"machine:\n  kubelet: !replace\n    extraArgs:\n      a: \"1\"\n", "machine:\n  kubelet:\n    extraArgs: !replace\n      b: \"2\"\n      d: \"4\"\n", "machine:\n  kubelet:\n    extraArgs:\n      b: !remove\n"},
		"replace, replace, replace":    {"machine:\n  kubelet: !replace\n    extraArgs:\n      a: \"1\"\n", "machine:\n  kubelet:\n    nodeIP: !replace\n      validSubnets: [10.0.0.0/8]\n", "machine:\n  kubelet:\n    nodeIP:\n      validSubnets: !replace [10.1.0.0/16]\n"},
		"an empty machine":             {"machine:\n  sysctls:\n    b: \"2\"\n", "machine: {}\n"},
		"three on one map":             {"machine:\n  sysctls: !replace\n    z: \"1\"\n", "machine:\n  sysctls:\n    y: \"2\"\n", "machine:\n  sysctls:\n    z: \"3\"\n"},
		"replaced again":               {"machine:\n  sysctls: !replace\n    z: \"1\"\n", "machine:\n  sysctls:\n    y: \"2\"\n", "machine:\n  sysctls: !replace\n    w: \"4\"\n"},
	} {
		var parts []Part
		inTurn := base
		for i, text := range texts {
			switch i {
			case 0:
				parts = append(parts, settingsPart("", 0, "", text))
			case 1:
				parts = append(parts, settingsPart("cp", linkclient.RankRole, "controlplane", text))
			default:
				parts = append(parts, settingsPart("m", linkclient.RankMachine, f.Address, text))
			}
			s, err := talosbase.Compile([]byte(text))
			if err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			if inTurn, err = talosbase.Render(inTurn, s); err != nil {
				t.Fatalf("%s: in turn: %v", name, err)
			}
		}
		merged, _, _, err := MergeSettings(parts, f)
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		s, err := talosbase.Compile([]byte(merged))
		if err != nil {
			t.Errorf("%s: the merged text: %v\n%s", name, err, merged)
			continue
		}
		once, err := talosbase.Render(base, s)
		if err != nil {
			t.Errorf("%s: merged: %v", name, err)
			continue
		}
		if d, err := talosbase.Equal(inTurn, once); err != nil || len(d) != 0 {
			t.Errorf("%s: the merge differs from the parts in turn at %q (%v)\n%s", name, d, err, merged)
		}
	}

	// A list is where the merge and talosctl part: in turn Talos appends
	// the narrower list, the merge takes it whole.
	broad, narrow := "machine:\n  certSANs: [a.example]\n", "machine:\n  certSANs: [b.example]\n"
	inTurn := base
	for _, text := range []string{broad, narrow} {
		s, err := talosbase.Compile([]byte(text))
		if err != nil {
			t.Fatal(err)
		}
		if inTurn, err = talosbase.Render(inTurn, s); err != nil {
			t.Fatal(err)
		}
	}
	merged, _, _, err := MergeSettings([]Part{settingsPart("", 0, "", broad), settingsPart("cp", linkclient.RankRole, "controlplane", narrow)}, f)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(merged, "b.example") || strings.Contains(merged, "a.example") {
		t.Errorf("the narrower list is not taken whole:\n%s", merged)
	}
	s, err := talosbase.Compile([]byte(merged))
	if err != nil {
		t.Fatal(err)
	}
	once, err := talosbase.Render(base, s)
	if err != nil {
		t.Fatal(err)
	}
	d, err := talosbase.Equal(inTurn, once)
	if err != nil || len(d) == 0 {
		t.Errorf("a list: the merge is the parts in turn (%v); it takes the narrower list whole", err)
	}
	for _, p := range d {
		if !strings.HasPrefix(p, "v1alpha1 .machine.certSANs") {
			t.Errorf("a list: the merge also differs at %q", p)
		}
	}
}

// A value kept inside a list element must be the machine's: a machine
// without the element, or with another one, is refused; one that holds
// it renders.
func TestRenderSettingsRefusesAKeptValueInAListTheMachineLacks(t *testing.T) {
	link := "machine:\n  network:\n    interfaces: !replace\n      - interface: wg0\n        wireguard:\n          privateKey: !kept\n          listenPort: 51820\n"
	key := strings.Repeat("C", 43) + "="
	held := "machine:\n  network:\n    interfaces:\n      - interface: wg0\n        wireguard:\n          privateKey: " + key + "\n          listenPort: 51820\n"
	another := "machine:\n  network:\n    interfaces:\n      - interface: eth9\n        mtu: 1400\n"
	machines := lineCluster(t, "1.14", "", "", another)
	withLink := lineCluster(t, "1.14", "", held)[1]
	parts, err := SettingsParts(linkclient.Intent{Settings: true, Contract: "1.14", Patches: link})
	if err != nil {
		t.Fatalf("the settings are refused: %v", err)
	}
	c, err := ClusterOf(parts, machines[0])
	if err != nil {
		t.Fatal(err)
	}
	worker := Facts{RoleKnown: true}
	for name, raw := range map[string][]byte{"no link": machines[1], "another link": machines[2]} {
		_, _, err := RenderSettings(parts, worker, c, raw)
		if !errors.Is(err, ErrKeptAbsent) {
			t.Errorf("%s: %v, want ErrKeptAbsent", name, err)
		}
		// The place is the settings' value that keeps it, by path.
		var k *KeptAbsentError
		if !errors.As(err, &k) || len(k.At) != 1 || k.At[0] != (intent.Path{Document: "v1alpha1", Path: "machine.network.interfaces"}) {
			t.Errorf("%s: the places named: %+v", name, k)
		}
	}
	// The machine's element is the one at the same index, as the apply
	// takes it: the link second in the settings is not the machine's
	// first.
	second := strings.Replace(link, "      - interface: wg0", "      - interface: eth9\n        mtu: 1400\n      - interface: wg0", 1)
	moved, err := SettingsParts(linkclient.Intent{Settings: true, Contract: "1.14", Patches: second})
	if err != nil {
		t.Fatalf("the settings are refused: %v", err)
	}
	if _, _, err := RenderSettings(moved, worker, c, withLink); !errors.Is(err, ErrKeptAbsent) {
		t.Errorf("the link at another index: %v, want ErrKeptAbsent", err)
	}
	if _, _, err := RenderSettings(parts, worker, c, withLink); err != nil {
		t.Errorf("the machine that holds the link: %v", err)
	}
}

// compareSettings holds a layer that names its machine by keys to the
// machine while the keys give it alone: when they move, the machine is not
// compared as the layer's.
func TestCompareSettingsHoldsAMatchLayerToItsMachine(t *testing.T) {
	owner := "machine:\n  sysctls:\n    net.core.somaxconn: \"4096\"\n"
	machines := lineCluster(t, "1.14", "", owner, "")
	p := settingsPass(machines, "v1.14.5")
	imported := importOf(t, p, "1.14")
	r := &keyReader{reader: &reader{tags: map[string]string{}, configs: map[string][]byte{}},
		keys: map[string]machinekeys.Seen{"10.0.0.1": seenAt("10.0.0.1", "cp-1", "SN1"), "10.0.0.2": seenAt("10.0.0.2", "w-1", "SN2"), "10.0.0.3": seenAt("10.0.0.3", "w-2", "SN3")}}
	for i, m := range machines {
		r.tags[settingsAddrs[i]], r.configs[settingsAddrs[i]] = "v1.14.5", m
	}
	p.Open = func(context.Context) (observe.TalosReader, error) { return r, nil }
	in := settingsIntent("1.14", "", nil)
	in.Layers = []linkclient.Layer{
		{ID: "m1", Rank: linkclient.RankMachine, Machine: "10.0.0.1", Patches: imported[0]},
		matchLayer("ly-k", machinekeys.Keys{Hostname: "w-1"}, "10.0.0.2", imported[1]),
		{ID: "m3", Rank: linkclient.RankMachine, Machine: "10.0.0.3", Patches: imported[2]},
	}
	in.Digest = intent.Digest("set")
	got := p.Compare(context.Background(), in, settingsAddrs)
	if len(got) != 3 || got[1].NotCompared || len(got[1].Paths) != 0 {
		t.Fatalf("held to its machine: %+v", got)
	}
	if m := p.Match(context.Background(), in, settingsAddrs); len(m) != 1 || m[0].State != linkclient.MatchMatched || strings.Join(m[0].Machines, ",") != "10.0.0.2" {
		t.Errorf("Match of a settings intent = %+v", m)
	}
	r.keys["10.0.0.2"], r.keys["10.0.0.3"] = seenAt("10.0.0.2", "w-9", "SN2"), seenAt("10.0.0.3", "w-1", "SN3")
	got = p.Compare(context.Background(), in, settingsAddrs)
	if len(got) != 3 || !(got[1].NotCompared || len(got[1].Paths) > 0) {
		t.Errorf("the keys moved, and the machine is compared as the layer's: %+v", got[1])
	}
}

// Settings that cannot be given to a machine are reported, not left
// uncompared: a value kept (!kept) that the machine does not hold is an
// invalid entry at the settings' path with its fixed message, and the
// machines that hold it are compared as usual.
func TestCompareSettingsReportsAKeptValueTheMachineLacks(t *testing.T) {
	key := strings.Repeat("C", 43) + "="
	held := "machine:\n  network:\n    interfaces:\n      - interface: wg0\n        wireguard:\n          privateKey: " + key + "\n          listenPort: 51820\n"
	machines := lineCluster(t, "1.14", "", held, "")
	p := settingsPass(machines, "v1.14.5")
	text := "machine:\n  network:\n    interfaces: !replace\n      - interface: wg0\n        wireguard:\n          privateKey: !kept\n          listenPort: 51820\n"
	in := settingsIntent("1.14", "", nil)
	in.Layers = []linkclient.Layer{{ID: "wg", Rank: linkclient.RankMachine, Machine: "10.0.0.2", Patches: text}, {ID: "wg3", Rank: linkclient.RankMachine, Machine: "10.0.0.3", Patches: text}}
	in.Digest = intent.Digest("set")
	got := p.Compare(context.Background(), in, settingsAddrs)
	if len(got) != 3 {
		t.Fatalf("reports: %+v", got)
	}
	if got[1].NotCompared || len(got[1].Paths) > 0 && got[1].Paths[0].State == linkclient.Invalid {
		t.Errorf("the machine that holds the key: %+v", got[1])
	}
	want := linkclient.PathResult{Document: "v1alpha1", Path: "machine.network.interfaces", State: linkclient.Invalid, Message: intent.MsgSettingsKeptAbsent}
	if r := got[2]; r.NotCompared || !r.Whole || len(r.Paths) != 1 || r.Paths[0] != want {
		t.Errorf("the machine without the key: %+v", r)
	}
	for _, r := range got {
		for _, x := range r.Paths {
			if strings.Contains(x.Path+x.Message, key) {
				t.Errorf("a value in a report: %+v", x)
			}
		}
	}
}

// A settings intent without layers whose digest is not that of its text
// is compared on no machine.
func TestCompareSettingsRefusesAWrongDigest(t *testing.T) {
	machines := lineCluster(t, "1.14", "", "", "")
	p := settingsPass(machines, "v1.14.5")
	in := settingsIntent("1.14", "machine:\n  sysctls:\n    a: \"1\"\n", nil)
	if got := p.Compare(context.Background(), in, settingsAddrs); len(got) != 3 {
		t.Fatalf("the right digest: %d reports", len(got))
	}
	in.Digest = intent.Digest("another text")
	if got := p.Compare(context.Background(), in, settingsAddrs); got != nil {
		t.Errorf("a wrong digest: %+v", got)
	}
}

// renderOn is RenderSettings of a text and a control planes' layer on the
// control plane of a 1.14 cluster.
func renderOn(t *testing.T, common, layer string) (wholeimport.Rendering, error) {
	t.Helper()
	return renderOnLine(t, "1.14", common, layer)
}

// renderOnLine is renderOn on a cluster of the line, made with its
// contract.
func renderOnLine(t *testing.T, line, common, layer string) (wholeimport.Rendering, error) {
	t.Helper()
	machines := lineCluster(t, line, "")
	parts := linePartsOf(line, common, layer)
	c, err := ClusterOf(parts, machines[0])
	if err != nil {
		t.Fatal(err)
	}
	r, _, err := RenderSettings(parts, Facts{Address: "10.0.0.1", ControlPlane: true, RoleKnown: true}, c, machines[0])
	return r, err
}

// linePartsOf are a common part and a control-plane role layer of the
// line's contract.
func linePartsOf(line, common, layer string) []Part {
	parts := []Part{settingsPart("", 0, "", common), settingsPart("cp", linkclient.RankRole, "controlplane", layer)}
	for i := range parts {
		parts[i].contract = line
	}
	return parts
}

// mergedAndInTurn are the control plane's base of a cluster of the line
// with the merge of the two texts patched in as renderSettings patches
// it (the merged text, then the made one), and with the texts patched in
// one after another by Talos's patcher.
func mergedAndInTurn(t *testing.T, line, common, layer string) (merged, inTurn config.Provider) {
	merged, inTurn, _ = mergedInTurnAndBase(t, line, common, layer)
	return merged, inTurn
}

// mergedInTurnAndBase is mergedAndInTurn and the base.
func mergedInTurnAndBase(t *testing.T, line, common, layer string) (merged, inTurn, base config.Provider) {
	t.Helper()
	machines := lineCluster(t, line, "")
	parts := linePartsOf(line, common, layer)
	c, err := ClusterOf(parts, machines[0])
	if err != nil {
		t.Fatal(err)
	}
	live, err := talosbase.Load(machines[0])
	if err != nil {
		t.Fatal(err)
	}
	in, err := talosbase.InputsOf(live, c.contract)
	if err != nil {
		t.Fatal(err)
	}
	base, err = talosbase.Base(in, c.bundle, machine.TypeControlPlane)
	if err != nil {
		t.Fatal(err)
	}
	if base, err = talosbase.Strip(base, intent.SettingsOwned); err != nil {
		t.Fatal(err)
	}
	m, err := mergeSettings(parts, Facts{Address: "10.0.0.1", ControlPlane: true, RoleKnown: true})
	if err != nil {
		t.Fatal(err)
	}
	patch := func(c config.Provider, texts ...string) config.Provider {
		for _, text := range texts {
			if text == "" {
				continue
			}
			s, err := talosbase.Compile([]byte(text))
			if err != nil {
				t.Fatal(err)
			}
			if c, err = talosbase.Render(c, s); err != nil {
				t.Fatal(err)
			}
		}
		return c
	}
	return patch(base, m.merged, m.made), patch(base, common, layer), base
}

// A narrower !remove that empties a map a broader part made leaves the
// map in place, empty, as Talos's patcher does in turn, whatever Talos
// then makes of it: on 1.13 an emptied CNI section is neither "none" nor
// the default CNI (Talos's validation refuses the missing name, as in
// turn); an emptied evictionHard stays `{}` (no thresholds, where a
// missing one is the kubelet's defaults); on 1.14 an emptied v1alpha1
// kubelet section beside the KubeletConfig document is refused by
// Talos's validation, the refusal talosctl would meet applying the parts
// in turn.
func TestMergeSettingsLeavesTheMapARemovalEmptied(t *testing.T) {
	for _, c := range []struct {
		name, line, common, layer, want string
		// refusal is a word of Talos's validation refusal, "" for none.
		refusal string
	}{
		{"CNI", "1.13", "cluster:\n  network:\n    cni:\n      name: none\n", "cluster:\n  network:\n    cni:\n      name: !remove\n", "cni: {}", "cni name"},
		{"evictionHard", "1.13", "machine:\n  kubelet:\n    extraConfig:\n      evictionHard:\n        memory.available: 100Mi\n", "machine:\n  kubelet:\n    extraConfig:\n      evictionHard:\n        memory.available: !remove\n", "evictionHard: {}", ""},
		{"evictionHard stated", "1.13", "machine:\n  kubelet:\n    extraConfig:\n      evictionHard: {}\n", "machine:\n  kubelet:\n    extraConfig:\n      evictionHard:\n        memory.available: !remove\n", "evictionHard: {}", ""},
		{"kubelet image", "1.14", "machine:\n  kubelet:\n    image: ghcr.io/siderolabs/kubelet:v1.0.0\n", "machine:\n  kubelet:\n    image: !remove\n", "kubelet: {}", "already set in v1alpha1 config (.machine.kubelet)"},
	} {
		out, inTurn, base := mergedInTurnAndBase(t, c.line, c.common, c.layer)
		if d, err := talosbase.Equal(inTurn, out); err != nil || len(d) > 0 {
			t.Errorf("%s: the merge differs from the parts in turn at %q (%v)", c.name, d, err)
		}
		b, err := out.EncodeBytes()
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(b), c.want) {
			t.Errorf("%s: the merge does not hold %q", c.name, c.want)
		}
		r, err := renderOnLine(t, c.line, c.common, c.layer)
		if err != nil {
			t.Errorf("%s: %v", c.name, err)
		} else if !strings.Contains(r.Text, c.want) {
			t.Errorf("%s: the rendering does not hold %q", c.name, c.want)
		}
		if c.name == "CNI" && strings.Contains(r.Text, "name: none") {
			t.Errorf("CNI: the rendering keeps the removed name")
		}
		if got, want := problems(out), problems(inTurn); !slices.Equal(got, want) {
			t.Errorf("%s: Talos's validation of the merge %q, of the parts in turn %q", c.name, got, want)
		}
		// The base lacks the images upgrades own: what the merge adds to
		// its refusals is judged.
		refusals := added(problems(base), problems(out))
		t.Logf("%s: Talos's validation adds %q", c.name, refusals)
		if got := strings.Join(refusals, "; "); c.refusal == "" && got != "" || !strings.Contains(got, c.refusal) {
			t.Errorf("%s: Talos's validation refuses %q, want a refusal of %q", c.name, got, c.refusal)
		}
	}
}

// The merged settings are taken only as Talos's patcher gives the parts
// applied one after another, but at a list a narrower one replaced whole:
// a field Talos merges by its type otherwise (a number's zero, which
// Talos does not merge) refuses the machine and names the path, never a
// value; an empty list replaces as any list does; a `$patch` inside a
// replaced map is refused.
func TestRenderSettingsHoldsTheMergeToTalosInTurn(t *testing.T) {
	r, err := renderOn(t, "cluster:\n  network:\n    podSubnets: [10.9.0.0/16]\n", "cluster:\n  network:\n    podSubnets: []\n")
	if err != nil || strings.Contains(r.Text, "10.9.0.0/16") {
		t.Errorf("an empty list of a field Talos replaces: %v; holds the broader list: %v", err, strings.Contains(r.Text, "10.9.0.0/16"))
	}
	r, err = renderOn(t, "machine:\n  certSANs: [a.example]\n", "machine:\n  certSANs: []\n")
	if err != nil || strings.Contains(r.Text, "a.example") {
		t.Errorf("an empty list of a field talosctl appends to: %v; holds the broader list: %v", err, strings.Contains(r.Text, "a.example"))
	}
	r, err = renderOn(t, "machine:\n  certSANs: [a.example]\n", "machine:\n  certSANs: [b.example]\n")
	if err != nil || strings.Contains(r.Text, "a.example") || !strings.Contains(r.Text, "b.example") {
		t.Errorf("a list replaced whole: %v\n%s", err, r.Text)
	}
	_, err = renderOn(t, "cluster:\n  controlPlane:\n    localAPIServerPort: 7443\n", "cluster:\n  controlPlane:\n    localAPIServerPort: 0\n")
	var u *UnmergedError
	if !errors.As(err, &u) || !errors.Is(err, ErrSettingsUnmerged) || !errors.Is(err, ErrParts) {
		t.Fatalf("a number's zero over a value: %v, want an UnmergedError", err)
	}
	if len(u.Paths) != 1 || u.Paths[0] != "v1alpha1 cluster.controlPlane.localAPIServerPort" {
		t.Errorf("the paths named: %q", u.Paths)
	}
	if len(u.At) != 1 || u.At[0] != (intent.Path{Document: "v1alpha1", Path: "cluster.controlPlane.localAPIServerPort"}) {
		t.Errorf("the places as a report names them: %+v", u.At)
	}
	if strings.Contains(err.Error(), "7443") || !strings.Contains(err.Error(), "!replace") {
		t.Errorf("the refusal: %q", err.Error())
	}
	_, err = renderOn(t, "machine:\n  kubelet: !replace\n    extraArgs:\n      a: \"1\"\n", "machine:\n  kubelet:\n    extraArgs:\n      $patch: delete\n")
	if !errors.Is(err, ErrSettingsUnmerged) {
		t.Errorf("a $patch inside a replaced map: %v, want ErrSettingsUnmerged", err)
	}
}

// A path is named as the agent may name it: the document's kind and the
// field names, a dot in a name kept, a name that may hold a key left out;
// a document's own name (a space, a slash in it) never.
func TestSafePath(t *testing.T) {
	for _, c := range []struct {
		d    talosbase.Diff
		want string
	}{
		{talosbase.Diff{ID: "v1alpha1", Kind: "v1alpha1", Names: []string{"machine", "sysctls", "net.core.somaxconn"}}, `v1alpha1 machine.sysctls."net.core.somaxconn"`},
		{talosbase.Diff{ID: "v1alpha1/UserVolumeConfig/b c", Kind: "UserVolumeConfig", Names: []string{"provisioning"}}, "UserVolumeConfig provisioning"},
		{talosbase.Diff{ID: "v1alpha1/EtcFileConfig/cr/et", Kind: "EtcFileConfig", Only: "+"}, "EtcFileConfig"},
	} {
		if got := safePath(c.d); got != c.want {
			t.Errorf("safePath(%+v) = %q, want %q", c.d, got, c.want)
		}
	}
}

// Only a difference exactly at a path where a narrower list replaced a
// broader one is taken: not one above it, under it, beside it, nor a
// document only one side holds.
func TestAcceptedPathIsExact(t *testing.T) {
	lists := []string{listKey("v1alpha1", []string{"machine", "certSANs"})}
	at := func(names ...string) talosbase.Diff {
		return talosbase.Diff{ID: "v1alpha1", Kind: "v1alpha1", Names: names}
	}
	if !acceptedPath(lists, at("machine", "certSANs")) {
		t.Error("the list's own path is not taken")
	}
	for name, d := range map[string]talosbase.Diff{
		"above":    at("machine"),
		"under":    at("machine", "certSANs", "x"),
		"beside":   at("machine", "certSANsX"),
		"document": {ID: "v1alpha1", Kind: "v1alpha1", Only: "+"},
		"another":  {ID: "v1alpha1/KubeNodeConfig/<nil>", Kind: "KubeNodeConfig", Names: []string{"machine", "certSANs"}},
	} {
		if acceptedPath(lists, d) {
			t.Errorf("%s is taken", name)
		}
	}
}

// What the cross-check takes and refuses besides: a removal of a value a
// broader part set (the parent Talos leaves empty is the parent missing),
// a list set inside a replaced map, a text Talos refuses in turn, and a
// list over a broader removal of a list the base holds (talosctl gives
// the list alone, the merge the base's with it: refused).
func TestRenderSettingsCrossCheckCases(t *testing.T) {
	for name, texts := range map[string][2]string{
		"install disk":     {"machine:\n  install:\n    disk: /dev/sdz\n", "machine:\n  install:\n    disk: !remove\n"},
		"kubelet argument": {"machine:\n  kubelet:\n    extraArgs:\n      a: \"1\"\n", "machine:\n  kubelet:\n    extraArgs:\n      a: !remove\n"},
		"API server port":  {"cluster:\n  controlPlane:\n    localAPIServerPort: 7443\n", "cluster:\n  controlPlane:\n    localAPIServerPort: !remove\n"},
		"a removal twice":  {"cluster:\n  controlPlane:\n    localAPIServerPort: !remove\n", "cluster:\n  controlPlane:\n    localAPIServerPort: !remove\n"},
	} {
		// On the 1.13 contract: from 1.14 Talos takes the kubelet's and
		// the API server's settings from documents of their own, and keeps
		// what a removal of the old fields names (keeps.go).
		if _, err := renderOnLine(t, "1.13", texts[0], texts[1]); err != nil {
			t.Errorf("a removal of a value a broader part set (%s): %v", name, err)
		}
		out, inTurn := mergedAndInTurn(t, "1.13", texts[0], texts[1])
		if d, err := talosbase.Equal(inTurn, out); err != nil || len(d) > 0 {
			t.Errorf("%s: the merge differs from the parts in turn at %q (%v)", name, d, err)
		}
	}
	r, err := renderOn(t, "machine:\n  network: !replace\n    nameservers: [1.1.1.1]\n", "machine:\n  network:\n    nameservers: [8.8.8.8]\n")
	if err != nil || strings.Contains(r.Text, "1.1.1.1") || !strings.Contains(r.Text, "8.8.8.8") {
		t.Errorf("a list set inside a replaced map: %v\n%s", err, r.Text)
	}
	if _, err := renderOn(t, "machine:\n  certSANs: [a.example]\n", "machine:\n  certSANs: {}\n"); !errors.Is(err, ErrSettingsUnmerged) {
		t.Errorf("a text Talos refuses in turn: %v, want ErrSettingsUnmerged", err)
	}
}

// A list is marked replaced whole only while a narrower list replaced a
// broader list at its path and is the value there: a removal between
// clears the mark, and the list after it replaces no list.
func TestMergeSettingsMarksAListReplacedWhole(t *testing.T) {
	f := Facts{Address: "10.0.0.1", ControlPlane: true, RoleKnown: true}
	texts := []string{"machine:\n  certSANs: [a.example]\n", "machine:\n  certSANs: [b.example]\n", "machine:\n  certSANs: !remove\n", "machine:\n  certSANs: [c.example]\n"}
	var parts []Part
	for i, text := range texts {
		parts = append(parts, settingsPart("m"+string(rune('a'+i)), linkclient.RankMachine, f.Address, text))
	}
	want := listKey("v1alpha1", []string{"machine", "certSANs"})
	for n, wantMarked := range map[int]bool{2: true, 3: false, 4: false} {
		m, err := mergeSettings(parts[:n], f)
		if err != nil {
			t.Fatal(err)
		}
		if slices.Contains(m.lists, want) != wantMarked {
			t.Errorf("after %d parts: marked %q, want marked %v", n, m.lists, wantMarked)
		}
	}
}

// A machine the merge refuses is said in the log once, not on every
// pass, and again when the intent's digest or the paths change, when the
// machine rendered in between (not when it was refused otherwise), or
// when it left the pass's members and came back. The log names field
// names, never a value.
func TestCompareSaysAnUnmergedMachineOnce(t *testing.T) {
	machines := lineCluster(t, "1.14", "", "", "")
	p := settingsPass(machines, "v1.14.5")
	var log bytes.Buffer
	p.Log = slog.New(slog.NewTextHandler(&log, nil))
	common := "machine:\n  certSANs: [a.example]\ncluster:\n  controlPlane:\n    localAPIServerPort: 7443\n"
	const (
		zero    = "cluster:\n  controlPlane:\n    localAPIServerPort: 0\n"
		renders = "machine:\n  certSANs: [b.example]\n"
	)
	said := 0
	pass := func(step, layer, digest string, all []string, want int) {
		t.Helper()
		in := settingsIntent("1.14", common, []string{layer})
		in.Digest = digest
		p.CompareAmong(context.Background(), in, settingsAddrs, all)
		got := strings.Count(log.String(), "merge otherwise than Talos")
		if got-said != want {
			t.Errorf("%s: said %d times, want %d\n%s", step, got-said, want, log.String())
		}
		said = got
	}
	pass("first", zero, "d1", settingsAddrs, 1)
	pass("the same again", zero, "d1", settingsAddrs, 0)
	pass("another digest", zero, "d2", settingsAddrs, 1)
	pass("rendered", renders, "d2", settingsAddrs, 0)
	pass("refused after it rendered", zero, "d2", settingsAddrs, 1)
	p.CompareAmong(context.Background(), settingsIntent("1.14", common, []string{zero}), nil, settingsAddrs[1:])
	pass("back among the members", zero, "d2", settingsAddrs, 1)
	// A machine refused otherwise in between did not render: the same
	// refusal is not said again.
	pass("refused otherwise", "machine:\n  network:\n    interfaces: !replace\n      - interface: wg0\n        wireguard:\n          privateKey: !kept\n", "d2", settingsAddrs, 0)
	pass("the same after", zero, "d2", settingsAddrs, 0)
	// Other paths of the same digest are said again.
	p.sayUnmerged("10.0.0.1", "d2", []string{"v1alpha1 machine.install.wipe"})
	p.sayUnmerged("10.0.0.1", "d2", []string{"v1alpha1 machine.install.wipe"})
	if got := strings.Count(log.String(), "merge otherwise than Talos"); got-said != 1 {
		t.Errorf("other paths: said %d times, want 1", got-said)
	}
	if strings.Contains(log.String(), "a.example") || strings.Contains(log.String(), "7443") {
		t.Errorf("the log holds a value:\n%s", log.String())
	}
}

// The map a removal emptied gives way as an empty map does: a later
// narrower value under it is set on its own, and a broader removal
// twice makes no map.
func TestMergeSettingsMadeGivesWay(t *testing.T) {
	f := Facts{Address: "10.0.0.1", ControlPlane: true, RoleKnown: true}
	common := settingsPart("", 0, "", "machine:\n  install:\n    disk: /dev/sdz\n")
	role := settingsPart("cp", linkclient.RankRole, "controlplane", "machine:\n  install:\n    disk: !remove\n")
	m, err := mergeSettings([]Part{common, role}, f)
	if err != nil || m.made != "machine:\n  install: {}\n" {
		t.Errorf("a removal of a value a broader part set: made %q (%v)", m.made, err)
	}
	image := settingsPart("m", linkclient.RankMachine, f.Address, "machine:\n  install:\n    image: example.org/installer:v1\n")
	m, err = mergeSettings([]Part{common, role, image}, f)
	if err != nil || m.made != "" || !strings.Contains(m.merged, "image: example.org/installer:v1") {
		t.Errorf("a value under the emptied map: made %q, merged %q (%v)", m.made, m.merged, err)
	}
	twice := settingsPart("", 0, "", "machine:\n  install:\n    disk: !remove\n")
	m, err = mergeSettings([]Part{twice, role}, f)
	if err != nil || m.made != "" {
		t.Errorf("a removal under a removal: made %q (%v)", m.made, err)
	}
}

// A removal under a broader null makes no map: Talos's patcher leaves
// nothing there applying the parts in turn.
func TestMergeSettingsMakesNoMapOfANull(t *testing.T) {
	for _, c := range []struct{ name, line, common, layer string }{
		{"CNI", "1.13", "cluster:\n  network:\n    cni: null\n", "cluster:\n  network:\n    cni:\n      name: !remove\n"},
		{"time", "1.13", "machine:\n  time: null\n", "machine:\n  time:\n    disabled: !remove\n"},
		{"time servers", "1.14", "machine:\n  time: null\n", "machine:\n  time:\n    servers: !remove\n"},
	} {
		if _, err := renderOnLine(t, c.line, c.common, c.layer); err != nil {
			t.Errorf("%s: %v", c.name, err)
		}
		m, err := mergeSettings(linePartsOf(c.line, c.common, c.layer), Facts{Address: "10.0.0.1", ControlPlane: true, RoleKnown: true})
		if err != nil || m.made != "" {
			t.Errorf("%s: made %q (%v)", c.name, m.made, err)
		}
		out, inTurn := mergedAndInTurn(t, c.line, c.common, c.layer)
		if d, err := talosbase.Equal(inTurn, out); err != nil || len(d) > 0 {
			t.Errorf("%s: the merge differs from the parts in turn at %q (%v)", c.name, d, err)
		}
	}
}

// A map a removal emptied is the source of itself only: the base's
// values under it keep no part as their source.
func TestSourceOfAMadeMap(t *testing.T) {
	for _, c := range []struct{ common, layer, under string }{
		{"cluster:\n  controlPlane:\n    localAPIServerPort: 7443\n", "cluster:\n  controlPlane:\n    localAPIServerPort: !remove\n", "cluster.controlPlane."},
		{"machine:\n  install:\n    disk: /dev/sdz\n", "machine:\n  install:\n    disk: !remove\n", "machine.install."},
	} {
		r, err := renderOnLine(t, "1.13", c.common, c.layer)
		if err != nil {
			t.Fatal(err)
		}
		seen := 0
		for _, s := range r.Sources {
			if s.Path.Document == "v1alpha1" && strings.HasPrefix(s.Path.Path, c.under) {
				seen++
				if s.Layer != "" {
					t.Errorf("%s: source %q, want the base's", s.Path.Path, s.Layer)
				}
			}
		}
		if seen == 0 {
			t.Errorf("no path under %s in the rendering", c.under)
		}
	}
}

// A removal that empties a whole document of a broader part is refused:
// Talos keeps the document with its header alone, which the settings
// cannot write (a document that holds only removals gives no value).
// The owner removes the document whole instead.
func TestRenderSettingsRefusesADocumentARemovalEmptied(t *testing.T) {
	head := "apiVersion: v1alpha1\nkind: StaticHostConfig\nname: 10.5.0.9\n"
	_, err := renderOn(t, head+"hostnames: [a.example]\n", head+"hostnames: !remove\n")
	if !errors.Is(err, ErrSettingsUnmerged) {
		t.Errorf("a document a removal emptied: %v, want ErrSettingsUnmerged", err)
	}
}

// The cross-check tells an empty map from a missing one: a merge that
// gave an empty evictionHard where the parts in turn give none (no
// thresholds against the kubelet's defaults) is refused at that path.
func TestCrossCheckTellsAnEmptyMapFromAMissingOne(t *testing.T) {
	_, _, base := mergedInTurnAndBase(t, "1.13", "", "")
	s, err := talosbase.Compile([]byte("machine:\n  kubelet:\n    extraConfig:\n      evictionHard: {}\n"))
	if err != nil {
		t.Fatal(err)
	}
	out, err := talosbase.Render(base, s)
	if err != nil {
		t.Fatal(err)
	}
	err = crossCheck(base, out, nil, nil)
	var u *UnmergedError
	if !errors.As(err, &u) || !slices.Equal(u.Paths, []string{"v1alpha1 machine.kubelet.extraConfig"}) {
		t.Errorf("an empty map against a missing one: %v", err)
	}
	if err := crossCheck(base, base, nil, nil); err != nil {
		t.Errorf("the same configuration: %v", err)
	}
}

// The settings read from a machine with a SideroLink address compare equal
// on it: of the address Talos redacts the token alone, and the settings keep
// it whole. Another setting that differs is named, and the token is in
// nothing that leaves and in no log line: with another token on the machines
// every report and every import, digests included, is the same.
func TestCompareSettingsKeepsTheLinksAddress(t *testing.T) {
	const token, other = "join-token-of-a-test-one", "join-token-of-a-test-two"
	doc := "apiVersion: v1alpha1\nkind: SideroLinkConfig\napiUrl: https://link.example/?jointoken=" + token + "\n"
	key, err := observe.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	var log bytes.Buffer
	pass := func(machines [][]byte) *Pass {
		p := settingsPass(machines, "v1.14.5")
		p.Log = slog.New(slog.NewTextHandler(&log, &slog.HandlerOptions{Level: slog.LevelDebug}))
		p.Key = func(context.Context) (*observe.Key, error) { return key, nil }
		return p
	}
	machines := lineCluster(t, "1.14", doc, doc, "")
	texts := importOf(t, pass(machines), "1.14")
	if !strings.Contains(texts[0], "apiUrl: !kept") {
		t.Fatalf("the import does not keep the address:\n%s", texts[0])
	}
	left := func(machines [][]byte) string {
		p := pass(machines)
		same := settingsIntent("1.14", "", texts)
		for _, r := range p.Compare(context.Background(), same, settingsAddrs) {
			if r.NotCompared || !r.Whole || len(r.Paths) > 0 {
				t.Errorf("the machine's own settings: %+v", r)
			}
		}
		changed := p.Compare(context.Background(), settingsIntent("1.14", "machine:\n  sysctls:\n    a: \"1\"\n", texts), settingsAddrs)
		for _, r := range changed {
			if r.NotCompared || len(r.Paths) != 1 || r.Paths[0].Path != "machine.sysctls.a" {
				t.Errorf("a sysctl the machines lack: %+v", r)
			}
		}
		read, _ := p.ReadImport(context.Background(), settingsAddrs, "1.14", &same)
		for _, m := range read {
			if m.Rendered == "" || m.Read == "" {
				t.Errorf("%s: not rendered: %q", m.Machine, m.RenderedReason)
			}
		}
		return fmt.Sprintf("%+v\n%+v", changed, read)
	}
	one := left(machines)
	for i := range machines {
		machines[i] = bytes.ReplaceAll(machines[i], []byte(token), []byte(other))
	}
	if two := left(machines); one != two {
		t.Error("what leaves says which token the machine holds")
	}
	for _, s := range []string{token, other} {
		if strings.Contains(one, s) || strings.Contains(log.String(), s) {
			t.Error("the token is in what leaves or in the log")
		}
	}
}

// What the hub writes in a free field tells it nothing of a value the
// machine keeps: a text that holds such a value, whole, in part or in
// base64, gives the same reports, imports, digests and log as one that holds
// another value in its place. Otherwise the hub could try guesses, in the
// observe mode too.
func TestCompareSettingsAnswersNoGuessOfAKeptValue(t *testing.T) {
	const wgRight, wgWrong = "yAnz5TF+lXXJte14tji3zlMNq+hd2rYUIgJBgB3fBmk=", "zBoa6UG+mYYKuf25ukj4amNOr+ie3sZVJhKChC4gCnl="
	const token, wrong = "correct-horse.battery-staple-0001", "mistake-camel.capacitor-pencil-02"
	for name, c := range map[string]struct{ doc, right, wrong string }{
		"a registry's password":    {"machine:\n  registries:\n    config:\n      r.example:\n        auth:\n          username: u\n          password: %s\n", token, wrong},
		"a registry's identity":    {"machine:\n  registries:\n    config:\n      r.example:\n        auth:\n          identityToken: %s\n", token, wrong},
		"a registry's auth":        {"machine:\n  registries:\n    config:\n      r.example:\n        auth:\n          auth: %s\n", "dXNlcjpodW50ZXIyLXJlZ2lzdHJ5", "dXNlcjphbm90aGVyLW9uZS1oZXJl"},
		"a WireGuard key":          {"machine:\n  network:\n    interfaces:\n      - interface: wg0\n        wireguard:\n          privateKey: %s\n", wgRight, wgWrong},
		"a disk's passphrase":      {"machine:\n  systemDiskEncryption:\n    state:\n      provider: luks2\n      keys:\n        - slot: 0\n          static:\n            passphrase: %s\n", token, wrong},
		"a volume's passphrase":    {"apiVersion: v1alpha1\nkind: VolumeConfig\nname: STATE\nencryption:\n  provider: luks2\n  keys:\n    - slot: 0\n      static:\n        passphrase: %s\n", token, wrong},
		"the link's join token":    {"apiVersion: v1alpha1\nkind: SideroLinkConfig\napiUrl: https://link.example/?jointoken=%s&user=x\n", token, wrong},
		"the link's address":       {"apiVersion: v1alpha1\nkind: SideroLinkConfig\napiUrl: https://%s.example/?jointoken=another-token-here\n", "right-host-of-the-link", "wrong-host-of-the-link"},
		"the link's unique token":  {"apiVersion: v1alpha1\nkind: SideroLinkConfig\napiUrl: https://link.example/?jointoken=another-token-here\nuniqueToken: %s\n", token, wrong},
		"a document's private key": {"apiVersion: v1alpha1\nkind: WireguardConfig\nname: wg1\nprivateKey: %s\nup: true\n", wgRight, wgWrong},
	} {
		t.Run(name, func(t *testing.T) {
			doc := fmt.Sprintf(c.doc, c.right)
			machines := lineCluster(t, "1.14", doc, doc, "")
			key, err := observe.NewKey()
			if err != nil {
				t.Fatal(err)
			}
			texts := importOf(t, settingsPass(machines, "v1.14.5"), "1.14")
			if !strings.Contains(texts[1], "!kept") {
				t.Fatalf("nothing is kept:\n%s", texts[1])
			}
			left := func(guess string) string {
				var log bytes.Buffer
				p := settingsPass(machines, "v1.14.5")
				p.Log = slog.New(slog.NewTextHandler(&log, &slog.HandlerOptions{Level: slog.LevelDebug, ReplaceAttr: func(_ []string, a slog.Attr) slog.Attr {
					if a.Key == slog.TimeKey {
						return slog.Attr{}
					}
					return a
				}}))
				p.Key = func(context.Context) (*observe.Key, error) { return key, nil }
				half := len(guess) / 2
				forms := []string{guess, "x" + guess + "y", guess[:half], guess[half:], guess[2:], strings.ToUpper(guess), base64.StdEncoding.EncodeToString([]byte(guess)), "https://" + guess + ".example/?jointoken=" + guess}
				common := "machine:\n  env:\n"
				for i, f := range forms {
					common += fmt.Sprintf("    V%d: %q\n", i, f)
				}
				in := settingsIntent("1.14", common, texts)
				reports := p.Compare(context.Background(), in, settingsAddrs)
				for _, r := range reports {
					if r.NotCompared || len(r.Paths) != len(forms) {
						t.Errorf("a text with a guess in it is not compared as any other: %+v", r)
					}
				}
				read, _ := p.ReadImport(context.Background(), settingsAddrs, "1.14", &in)
				out := fmt.Sprintf("%+v\n%+v\n%s", reports, read, log.String())
				for i, f := range forms {
					out = strings.ReplaceAll(out, fmt.Sprintf("V%d: %s\n", i, f), "")
					out = strings.ReplaceAll(out, fmt.Sprintf("V%d: %q\n", i, f), "")
				}
				return out
			}
			if right, wrong := left(c.right), left(c.wrong); right != wrong {
				t.Error("what leaves says that the guess is right")
			}
		})
	}
}
