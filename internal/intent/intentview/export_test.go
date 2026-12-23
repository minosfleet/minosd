package intentview

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/describe"
	"github.com/minosfleet/minosd/internal/machinekeys"
)

func aMachine(id, host, addr string, role server.MachineRole, talos, kube string) server.Machine {
	m := server.Machine{Id: id, Hostname: host, Role: role, Addresses: []string{addr}}
	m.Versions.Talos = talos
	if kube != "" {
		m.Versions.Kubelet = &kube
	}
	return m
}

func aLayer(t *testing.T, id, target, text string, position int32) server.IntentLayer {
	t.Helper()
	tg, _, err := StoredTarget(target)
	if err != nil {
		t.Fatal(err)
	}
	l := server.IntentLayer{Id: id, Target: tg, Position: position}
	if text != "" {
		l.Patches = &text
	}
	return l
}

func sysctl(v string) string { return "machine:\n  sysctls:\n    net.core.somaxconn: \"" + v + "\"\n" }

// An exported intent, pushed as it is, gives every machine it lists the
// same layers in the same order as the intent did, but for what it says
// it left out.
func TestAnExportRendersBackToTheIntent(t *testing.T) {
	machines := []server.Machine{
		aMachine("m-w1", "w-1", "10.0.0.11", server.Worker, "v1.14.5", "v1.36.3"),
		aMachine("m-cp", "cp-1", "10.0.0.1", server.Controlplane, "v1.14.7", "v1.36.3"),
		// The hub shows a machine whose host name did not leave the
		// cluster by its address.
		aMachine("m-w2", "10.0.0.12", "10.0.0.12", server.Worker, "v1.14.7", "v1.35.9"),
		aMachine("m-w3", "w-3", "10.0.0.13", server.Worker, "v1.14.7", ""),
	}
	text := sysctl("1")
	in := &server.ClusterIntent{Version: 7, Patches: &text}
	matched := aLayer(t, "ly-match", `{"kind":"match","match":{"mac":"aa:bb:cc:dd:ee:ff"}}`, sysctl("6"), 0)
	matched.Matched = &server.IntentLayerMatched{State: server.IntentMatchMatched, MachineIds: []string{"m-w2"}}
	unresolved := aLayer(t, "ly-unres", `{"kind":"match","match":{"serial":"SN-9"}}`, sysctl("7"), 1)
	unresolved.Matched = &server.IntentLayerMatched{State: server.IntentMatchNone, MachineIds: []string{}}
	removing := aLayer(t, "ly-rm", `{"kind":"role","role":"worker"}`, "", 9)
	removing.Removals = &[]server.IntentRemoval{{Document: "v1alpha1", Path: "machine.sysctls"}}
	layers := []server.IntentLayer{
		aLayer(t, "ly-m1", `{"kind":"machine","machineId":"m-w1"}`, sysctl("5"), 0),
		aLayer(t, "ly-w2", `{"kind":"role","role":"worker"}`, sysctl("3"), 2),
		aLayer(t, "ly-w1", `{"kind":"role","role":"worker"}`, sysctl("2"), 1),
		aLayer(t, "ly-cp", `{"kind":"role","role":"controlplane"}`, sysctl("4"), 0),
		aLayer(t, "ly-lab", `{"kind":"labels","labels":{"tier":"web"}}`, sysctl("8"), 0),
		aLayer(t, "ly-gone", `{"kind":"machine","machineId":"m-gone"}`, sysctl("9"), 1),
		matched, unresolved, removing,
	}
	ex, err := ExportOf("Prod EU", in, layers, machines)
	if err != nil {
		t.Fatal(err)
	}
	if ex.IntentVersion != 7 || ex.Files[0].Path != ExportFile {
		t.Fatalf("export: %d %s", ex.IntentVersion, ex.Files[0].Path)
	}
	omitted := map[string]server.DescriptionExportOmission{}
	for _, o := range ex.Omitted {
		if o.LayerId != nil {
			omitted[*o.LayerId] = o.Omission
		}
	}
	want := map[string]server.DescriptionExportOmission{
		"ly-lab": server.ExportOmittedLabelsLayer, "ly-gone": server.ExportOmittedMachineGone,
		"ly-unres": server.ExportOmittedMatchUnresolved, "ly-rm": server.ExportOmittedRemovals,
	}
	if len(omitted) != len(want) || len(ex.Omitted) != len(want) {
		t.Errorf("omitted: %v", ex.Omitted)
	}
	for id, o := range want {
		if omitted[id] != o {
			t.Errorf("%s: omitted as %q, want %q", id, omitted[id], o)
		}
	}
	head := *ex.Files[0].Text
	for _, s := range []string{"version 7", "Partial", "name: prod-eu", "talos: v1.14.7", "kubernetes: v1.36.3", "contract: v1.14", "base: imported", "{address: 10.0.0.12}", "{hostname: cp-1}"} {
		if !strings.Contains(head, s) {
			t.Errorf("the description file has no %q:\n%s", s, head)
		}
	}

	u := describe.Upload{File: ExportFile}
	for _, f := range ex.Files {
		u.Files = append(u.Files, describe.UploadFile{Path: f.Path, Text: *f.Text})
	}
	d, ps, err := describe.CheckUpload(context.Background(), u)
	if err != nil || d == nil {
		t.Fatalf("the export is not a description the hub keeps: %v %v\n%s", ps, err, head)
	}
	if _, ps := d.IntentLayers(); ps != nil {
		t.Fatalf("the export does not render: %v", ps)
	}

	// What the intent gives each machine, the omitted layers aside.
	byName := map[string]string{"w-1": "m-w1", "cp-1": "m-cp", "10.0.0.12": "m-w2", "w-3": "m-w3"}
	roleOf := map[string]server.MachineRole{"m-w1": server.Worker, "m-cp": server.Controlplane, "m-w2": server.Worker, "m-w3": server.Worker}
	intentGives := func(id string) []string {
		out := []string{text}
		ordered := []string{"ly-cp", "ly-w1", "ly-w2", "ly-m1", "ly-match"}
		reach := map[string]func(string) bool{
			"ly-cp":    func(id string) bool { return roleOf[id] == server.Controlplane },
			"ly-w1":    func(id string) bool { return roleOf[id] == server.Worker },
			"ly-w2":    func(id string) bool { return roleOf[id] == server.Worker },
			"ly-m1":    func(id string) bool { return id == "m-w1" },
			"ly-match": func(id string) bool { return id == "m-w2" },
		}
		for _, l := range ordered {
			if reach[l](id) {
				for _, x := range layers {
					if x.Id == l {
						out = append(out, *x.Patches)
					}
				}
			}
		}
		return out
	}
	if len(d.Machines) != len(machines) {
		t.Fatalf("machines listed: %d", len(d.Machines))
	}
	for _, m := range d.Machines {
		id, ok := byName[m.Name]
		if !ok {
			t.Fatalf("an exported machine named %q", m.Name)
		}
		var got []string
		for _, s := range d.Steps(m) {
			got = append(got, string(s.Patch))
		}
		if w := intentGives(id); !slices.Equal(got, w) {
			t.Errorf("%s: the export gives\n%q\nthe intent gave\n%q", m.Name, got, w)
		}
	}
}

// An intent of the settings form is exported as a description over a
// generated base: its contract, the machines it covers and no other, its
// texts with their tags, which a hub takes as they are.
func TestAnExportOfSettingsIsOverAGeneratedBase(t *testing.T) {
	machines := []server.Machine{
		aMachine("m-cp", "cp-1", "10.0.0.1", server.Controlplane, "v1.14.7", "v1.36.3"),
		aMachine("m-w1", "w-1", "10.0.0.11", server.Worker, "v1.14.7", "v1.36.3"),
		// Covered, and of one name with a machine that is not: the agent
		// matches among all, so its name is no key.
		aMachine("m-w2", "same", "10.0.0.12", server.Worker, "v1.14.7", "v1.36.3"),
		aMachine("m-w3", "same", "10.0.0.13", server.Worker, "v1.14.7", "v1.36.3"),
	}
	const (
		all    = "machine:\n  sysctls: !replace\n    net.core.somaxconn: \"1\"\n  registries:\n    config:\n      r.example:\n        auth:\n          password: !kept\n"
		worker = "machine:\n  network:\n    nameservers: !remove\n"
		one    = "machine:\n  sysctls:\n    net.core.somaxconn: \"5\"\n"
	)
	text, contract, covered := all, server.TalosLine("1.13"), []string{"m-cp", "m-w1", "m-w2"}
	in := &server.ClusterIntent{Version: 4, Form: server.IntentFormSettings, Contract: &contract, MachineIds: &covered, Patches: &text}
	ex, err := ExportOf("Prod EU", in, []server.IntentLayer{
		aLayer(t, "ly-w1", `{"kind":"machine","machineId":"m-w1"}`, one, 0),
		aLayer(t, "ly-w", `{"kind":"role","role":"worker"}`, worker, 0),
		// Its machine is not covered.
		aLayer(t, "ly-w3", `{"kind":"machine","machineId":"m-w3"}`, one, 1),
	}, machines)
	if err != nil {
		t.Fatal(err)
	}
	if len(ex.Omitted) != 1 || ex.Omitted[0].Omission != server.ExportOmittedMachineGone || *ex.Omitted[0].LayerId != "ly-w3" || !strings.Contains(ex.Omitted[0].Detail, "cover") {
		t.Errorf("omitted: %+v", ex.Omitted)
	}
	head := *ex.Files[0].Text
	u := describe.Upload{File: ExportFile}
	for _, f := range ex.Files {
		u.Files = append(u.Files, describe.UploadFile{Path: f.Path, Text: *f.Text})
	}
	d, ps, err := describe.CheckUpload(context.Background(), u)
	if err != nil || d == nil {
		t.Fatalf("the export is not a description the hub keeps: %v %v\n%s", ps, err, head)
	}
	if d.Base != describe.BaseGenerated || d.Versions.Contract != "v1.13" || d.Versions.Talos != "v1.14.7" || d.Endpoint != "" || !strings.Contains(head, "spec.endpoint") {
		t.Errorf("the description file:\n%s", head)
	}
	var keys []string
	for _, m := range d.Machines {
		keys = append(keys, m.Match.Key+" "+m.Match.Value+" "+m.Role)
	}
	if want := []string{"hostname cp-1 controlplane", "address 10.0.0.12 worker", "hostname w-1 worker"}; !slices.Equal(keys, want) {
		t.Errorf("machines %q, want %q", keys, want)
	}
	layers, ps := d.IntentLayers()
	if ps != nil {
		t.Fatal(ps)
	}
	var got []string
	for _, l := range layers {
		got = append(got, l.Role+l.Match.Value+"\n"+l.Text)
	}
	if want := []string{"controlplane\n" + all, "worker\n" + all, "worker\n" + worker, "w-1\n" + one}; !slices.Equal(got, want) {
		t.Errorf("the export gives the layers\n%q\nwant\n%q", got, want)
	}

	// Settings no machine was read for, and a text the hub now refuses.
	secret := "machine:\n  token: abcdef.0123456789abcdef\n"
	in.MachineIds, in.Patches = &[]string{}, &secret
	ex, err = ExportOf("c", in, nil, machines)
	if err != nil || len(ex.Omitted) != 2 || ex.Omitted[0].Omission != server.ExportOmittedNoMachineCovered || ex.Omitted[1].Omission != server.ExportOmittedRefusedText {
		t.Errorf("settings that cover no machine: %v %+v", err, ex.Omitted)
	}
}

// The whole form is not exported, and said; a text the hub refuses is
// not exported; a cluster with no versions to name gets none.
func TestAnExportSaysWhatItCannotExport(t *testing.T) {
	machines := []server.Machine{aMachine("m-1", "n-1", "10.0.0.1", server.Controlplane, "v1.14.7", "v1.36.3")}
	text := sysctl("1")
	whole := &server.ClusterIntent{Version: 3, Patches: &text, Form: server.IntentFormWhole}
	ex, err := ExportOf("c", whole, []server.IntentLayer{aLayer(t, "ly-1", `{"kind":"role","role":"worker"}`, sysctl("2"), 0)}, machines)
	if err != nil || len(ex.Omitted) != 1 || ex.Omitted[0].Omission != server.ExportOmittedWholeForm || len(ex.Files) != 1 {
		t.Errorf("whole form: %v %v %d", err, ex.Omitted, len(ex.Files))
	}
	secret := "machine:\n  token: abcdef.0123456789abcdef\n"
	ex, err = ExportOf("c", &server.ClusterIntent{Version: 1, Patches: &secret}, nil, machines)
	if err != nil || len(ex.Omitted) != 1 || ex.Omitted[0].Omission != server.ExportOmittedRefusedText || len(ex.Files) != 1 {
		t.Errorf("a refused text: %v %v %d", err, ex.Omitted, len(ex.Files))
	}
	for _, f := range ex.Files {
		if strings.Contains(*f.Text, "0123456789") {
			t.Error("the export repeats a refused text")
		}
	}
	for _, o := range ex.Omitted {
		if strings.Contains(o.Detail, "0123456789") {
			t.Error("an omission repeats a refused text")
		}
	}
	noKube := []server.Machine{aMachine("m-1", "n-1", "10.0.0.1", server.Controlplane, "v1.14.7", "")}
	// A layer this hub now refuses, by its mark or by its text; a
	// layer whose keys match several machines; the intent's own text with
	// removals: each left out and said.
	refusedLayer := aLayer(t, "ly-ref", `{"kind":"role","role":"worker"}`, sysctl("2"), 0)
	refusedLayer.Refused = &[]server.IntentRefusedPart{}
	secretLayer := aLayer(t, "ly-sec", `{"kind":"role","role":"worker"}`, secret, 1)
	several := aLayer(t, "ly-sev", `{"kind":"match","match":{"serial":"SN-1"}}`, sysctl("3"), 0)
	several.Matched = &server.IntentLayerMatched{State: server.IntentMatchSeveral, MachineIds: []string{"m-1", "m-2"}}
	// Each half of "matched to one machine" alone.
	severalOne := aLayer(t, "ly-sev1", `{"kind":"match","match":{"serial":"SN-2"}}`, sysctl("3"), 1)
	severalOne.Matched = &server.IntentLayerMatched{State: server.IntentMatchSeveral, MachineIds: []string{"m-1"}}
	matchedTwo := aLayer(t, "ly-sev2", `{"kind":"match","match":{"serial":"SN-3"}}`, sysctl("3"), 2)
	matchedTwo.Matched = &server.IntentLayerMatched{State: server.IntentMatchMatched, MachineIds: []string{"m-1", "m-2"}}
	ok := sysctl("1")
	removing := &server.ClusterIntent{Version: 2, Patches: &ok, Removals: &[]server.IntentRemoval{{Document: "v1alpha1", Path: "machine.sysctls"}}}
	ex, err = ExportOf("c", removing, []server.IntentLayer{refusedLayer, secretLayer, several, severalOne, matchedTwo}, machines)
	got := map[server.DescriptionExportOmission]int{}
	for _, o := range ex.Omitted {
		got[o.Omission]++
	}
	if err != nil || len(ex.Files) != 1 || got[server.ExportOmittedRefusedText] != 2 || got[server.ExportOmittedMatchUnresolved] != 3 || got[server.ExportOmittedRemovals] != 1 {
		t.Errorf("left out: %v %v %d", err, ex.Omitted, len(ex.Files))
	}
	for _, f := range ex.Files {
		if strings.Contains(*f.Text, "0123456789") {
			t.Error("the export repeats a refused layer")
		}
	}
	if _, err := ExportOf("c", nil, nil, noKube); !errors.Is(err, ErrNoVersions) {
		t.Errorf("no Kubernetes version: %v", err)
	}
	// No intent: the machines and versions alone, nothing left out.
	ex, err = ExportOf("c", nil, nil, machines)
	if err != nil || ex.IntentVersion != 0 || len(ex.Omitted) != 0 || len(ex.Files) != 1 || strings.Contains(*ex.Files[0].Text, "Partial") {
		t.Errorf("no intent: %v %+v", err, ex)
	}
}

// Machine names are unique and of the description's form, also for host
// names that are long, shared, or not names at all.
func TestAnExportNamesEveryMachineOnce(t *testing.T) {
	long := strings.Repeat("a", 70)
	machines := []server.Machine{
		aMachine("m-1", long, "10.0.0.1", server.Worker, "v1.14.7", "v1.36.3"),
		aMachine("m-2", long+"b", "10.0.0.2", server.Worker, "v1.14.7", "v1.36.3"),
		aMachine("m-3", "Same", "10.0.0.3", server.Worker, "v1.14.7", "v1.36.3"),
		aMachine("m-4", "same", "10.0.0.4", server.Worker, "v1.14.7", "v1.36.3"),
		aMachine("m-5", "", "", server.Worker, "v1.14.7", "v1.36.3"),
	}
	machines[4].Addresses = nil
	ex, err := ExportOf("c", nil, nil, machines)
	if err != nil {
		t.Fatal(err)
	}
	if len(ex.Omitted) != 1 || ex.Omitted[0].Omission != server.ExportOmittedMachineWithoutKey || *ex.Omitted[0].MachineId != "m-5" {
		t.Errorf("omitted: %v", ex.Omitted)
	}
	u := describe.Upload{File: ExportFile, Files: []describe.UploadFile{{Path: ExportFile, Text: *ex.Files[0].Text}}}
	d, ps, err := describe.CheckUpload(context.Background(), u)
	if err != nil || d == nil || len(d.Machines) != 4 {
		t.Fatalf("%v %v\n%s", ps, err, *ex.Files[0].Text)
	}
}

// A host name that is another machine's first label matches both machines
// as a key, and the layer reaches none: the export gives that machine's
// address. A full name matches its machine alone and stays.
func TestAnExportsKeyNamesItsMachineAlone(t *testing.T) {
	machines := []server.Machine{
		aMachine("m-1", "n1", "10.0.0.1", server.Worker, "v1.14.7", "v1.36.3"),
		aMachine("m-2", "n1.example.com", "10.0.0.2", server.Worker, "v1.14.7", "v1.36.3"),
		aMachine("m-3", "n2.example.com", "10.0.0.3", server.Worker, "v1.14.7", "v1.36.3"),
	}
	seen := []machinekeys.Seen{
		{Name: "10.0.0.1", Hostnames: []string{"n1"}},
		{Name: "10.0.0.2", Hostnames: []string{"n1", "n1.example.com"}},
		{Name: "10.0.0.3", Hostnames: []string{"n2", "n2.example.com"}},
	}
	for i := range seen {
		seen[i].HostnameKnown, seen[i].MACsKnown, seen[i].SerialKnown, seen[i].Role = true, true, true, machinekeys.RoleWorker
	}
	out, _ := exportMachines(machines, func(string) bool { return true }, func(o server.DescriptionExportOmission, _, id, _ string) { t.Errorf("left out: %s %s", o, id) })
	want := map[string]map[string]string{"10.0.0.1": {"address": "10.0.0.1"}, "10.0.0.2": {"hostname": "n1.example.com"}, "10.0.0.3": {"hostname": "n2.example.com"}}
	for _, m := range out {
		state, names := machinekeys.Match(machinekeys.Keys{Hostname: m.Match["hostname"], Address: m.Match["address"]}, seen)
		if state != machinekeys.Matched || len(names) != 1 || !maps.Equal(want[names[0]], m.Match) {
			t.Errorf("machine %s by %v: state %d, machines %v", m.Name, m.Match, state, names)
		}
	}
	if len(out) != len(machines) {
		t.Errorf("%d machines", len(out))
	}
}
