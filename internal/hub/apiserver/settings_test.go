package apiserver

import (
	"bytes"
	"encoding/json"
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
	got := SettingsOf("c1", v)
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
	if arg.Variants[0].Value != nil || arg.Variants[1].Value != nil || arg.Variants[0].Machines != 2 || len(arg.Variants[0].MachineIds) != 0 {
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

// TestSettingsNotReported: a snapshot of an agent that sends no settings.
func TestSettingsNotReported(t *testing.T) {
	got := SettingsOf("c1", View{Objects: []*linkv1alpha1.ObservedObject{{Machine: "10.0.0.1", Kind: "talos/version"}}})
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
	s := SettingsOf("c1", v).Sections[0].Settings[0]
	if len(s.Variants) != maxSettingVariants || !s.MoreVariants || s.Machines != 40 || s.Differs != 36 {
		t.Fatalf("%d variants, more %v, %d machines, %d differ", len(s.Variants), s.MoreVariants, s.Machines, s.Differs)
	}
	for _, va := range s.Variants[1:] {
		if len(va.MachineIds) > maxVariantMachineIDs {
			t.Fatalf("%d ids", len(va.MachineIds))
		}
	}
}
