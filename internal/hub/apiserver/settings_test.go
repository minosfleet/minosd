package apiserver

import (
	"bytes"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/link/linkv1alpha1"
)

func settingField(path, setting string, v *linkv1alpha1.ObservedValue) *linkv1alpha1.ObservedField {
	return &linkv1alpha1.ObservedField{Path: path, Setting: setting, Value: v}
}

func digestOf(b byte) *linkv1alpha1.ObservedValue {
	return &linkv1alpha1.ObservedValue{Form: &linkv1alpha1.ObservedValue_Digest{Digest: bytes.Repeat([]byte{b}, 32)}}
}

func clearValue(s string) *linkv1alpha1.ObservedValue {
	return &linkv1alpha1.ObservedValue{Form: &linkv1alpha1.ObservedValue_Clear{Clear: s}}
}

// TestSettingsSameAndDiffers: machines with one digest are one variant, a
// machine with another is counted as differing and named; a clear value is
// shown, a digest never.
func TestSettingsSameAndDiffers(t *testing.T) {
	machine := func(addr string, arg byte, team string) *linkv1alpha1.ObservedObject {
		return &linkv1alpha1.ObservedObject{Machine: addr, Kind: "settings/v1alpha1", Fields: []*linkv1alpha1.ObservedField{
			settingField("machine.kubelet.extraArgs{=max-pods}", "text", digestOf(arg)),
			settingField("machine.nodeLabels{=team}", "label", clearValue(team)),
		}}
	}
	v := View{Objects: []*linkv1alpha1.ObservedObject{
		machine("10.0.0.1", 1, "payments"), machine("10.0.0.2", 1, "payments"), machine("10.0.0.3", 2, "payments"),
		{Machine: "10.0.0.4", Kind: "settings/v1alpha1"},
	}, Problems: []*linkv1alpha1.Problem{{Machine: "10.0.0.5", What: "settings", Code: "read-failed"}}}
	got := SettingsOf("c1", v, nil)
	if got.Read != server.SettingsReadReported || got.Machines != 4 || len(got.NotRead) != 1 || got.NotRead[0] != MachineID("c1", "10.0.0.5") {
		t.Fatalf("read %s, %d machines, not read %v", got.Read, got.Machines, got.NotRead)
	}
	if len(got.Sections) != 2 || got.Sections[0].Name != "v1alpha1 machine.kubelet" || got.Sections[1].Name != "v1alpha1 machine.nodeLabels" {
		t.Fatalf("sections %+v", got.Sections)
	}
	arg := got.Sections[0].Settings[0]
	if arg.Kind != server.SettingKindText || arg.Machines != 3 || arg.Differs != 1 || len(arg.Variants) != 2 {
		t.Fatalf("max-pods: %+v", arg)
	}
	if arg.Variants[0].Value != nil || arg.Variants[1].Value != nil || arg.Variants[0].Machines != 2 ||
		!slices.Equal(arg.Variants[0].MachineIds, slices.Sorted(slices.Values([]string{MachineID("c1", "10.0.0.1"), MachineID("c1", "10.0.0.2")}))) {
		t.Fatalf("max-pods variants: %+v", arg.Variants)
	}
	if ids := arg.Variants[1].MachineIds; len(ids) != 1 || ids[0] != MachineID("c1", "10.0.0.3") {
		t.Fatalf("the machine that differs: %v", ids)
	}
	team := got.Sections[1].Settings[0]
	if team.Differs != 0 || len(team.Variants) != 1 || team.Variants[0].Value == nil || *team.Variants[0].Value != "payments" {
		t.Fatalf("team: %+v", team)
	}
	b, _ := json.Marshal(got)
	if bytes.Contains(b, bytes.Repeat([]byte{1}, 32)) || bytes.Contains(b, []byte("0101010101")) {
		t.Fatal("a digest is in the settings the API serves")
	}
}

// TestSettingsSayWhoHoldsAValue: a value of every machine read names none; any
// other names its machines, the first one's too, and the role when they are
// all the machines read of it and no other.
func TestSettingsSayWhoHoldsAValue(t *testing.T) {
	cp, worker := server.MachineRole("controlplane"), server.MachineRole("worker")
	roles := map[string]server.MachineRole{"10.0.0.1": cp, "10.0.0.2": cp, "10.0.0.3": worker, "10.0.0.4": worker, "10.0.0.9": worker}
	holds := map[string][]string{
		"all": {"10.0.0.1", "10.0.0.2", "10.0.0.3", "10.0.0.4"}, "cps": {"10.0.0.1", "10.0.0.2"}, "workers": {"10.0.0.3", "10.0.0.4"},
		"one": {"10.0.0.3"}, "mixed": {"10.0.0.2", "10.0.0.3"},
	}
	var machines []ObservedMachine
	var v View
	for addr, role := range roles {
		machines = append(machines, ObservedMachine{UID: addr, Machine: server.Machine{Role: role}})
		if addr == "10.0.0.9" { // a worker whose settings were not read
			v.Problems = append(v.Problems, &linkv1alpha1.Problem{Machine: addr, What: "settings", Code: "read-failed"})
			continue
		}
		o := &linkv1alpha1.ObservedObject{Machine: addr, Kind: "settings/v1alpha1"}
		for key, who := range holds {
			if slices.Contains(who, addr) {
				o.Fields = append(o.Fields, settingField("machine.nodeLabels{="+key+"}", "label", clearValue("x")))
			}
		}
		v.Objects = append(v.Objects, o)
	}
	want := map[string]struct {
		role *server.MachineRole
		ids  int
	}{"all": {nil, 0}, "cps": {&cp, 2}, "workers": {&worker, 2}, "one": {nil, 1}, "mixed": {nil, 2}}
	got := SettingsOf("c1", v, machines).Sections[0].Settings
	if len(got) != len(want) {
		t.Fatalf("%d settings", len(got))
	}
	for _, s := range got {
		key := strings.TrimSuffix(strings.TrimPrefix(s.Path, "machine.nodeLabels{="), "}")
		w, va := want[key], s.Variants[0]
		if len(va.MachineIds) != w.ids || (va.Role == nil) != (w.role == nil) || (w.role != nil && *va.Role != *w.role) {
			t.Errorf("%s: %d ids, role %v; want %d, %v", key, len(va.MachineIds), va.Role, w.ids, w.role)
		}
	}
}

// TestSettingsNotReported: a snapshot of an agent that sends no settings.
func TestSettingsNotReported(t *testing.T) {
	got := SettingsOf("c1", View{Objects: []*linkv1alpha1.ObservedObject{{Machine: "10.0.0.1", Kind: "talos/version"}}}, nil)
	if got.Read != server.SettingsReadNotReported || got.Machines != 0 || len(got.Sections) != 0 {
		t.Fatalf("%+v", got)
	}
}

// TestSettingsBounds: at most maxSettingVariants variants and
// maxVariantMachineIDs ids are kept.
func TestSettingsBounds(t *testing.T) {
	var v View
	for i := range 40 {
		v.Objects = append(v.Objects, &linkv1alpha1.ObservedObject{Machine: "10.0.1." + string(rune('0'+i%10)) + string(rune('0'+i/10)), Kind: "settings/v1alpha1",
			Fields: []*linkv1alpha1.ObservedField{settingField("machine.time.servers", "list", digestOf(byte(i%10)))}})
	}
	s := SettingsOf("c1", v, nil).Sections[0].Settings[0]
	if len(s.Variants) != maxSettingVariants || !s.MoreVariants || s.Machines != 40 || s.Differs != 36 {
		t.Fatalf("%d variants, more %v, %d machines, %d differ", len(s.Variants), s.MoreVariants, s.Machines, s.Differs)
	}
	for _, va := range s.Variants {
		if len(va.MachineIds) > maxVariantMachineIDs {
			t.Fatalf("%d ids", len(va.MachineIds))
		}
	}
}
