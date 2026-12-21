package intentview

import (
	"errors"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/api/server"
	core "github.com/minosfleet/minosd/internal/intent"
)

// A report of the settings form is held to the settings of the parts that
// reach the machine: a difference is named under the part whose value
// takes effect, a path no value of the settings gives is marked as
// Talos's default, an extra path only where config imports are allowed and
// never one the settings give, and settings the agent cannot give only as
// invalid entries with a fixed message at a path the settings name.
func TestCheckSettingsReport(t *testing.T) {
	parts := []WholePart{
		{Text: "machine:\n  sysctls:\n    a: \"1\"\n    b: \"1\"\n"},
		{ID: "cp", Text: "machine:\n  sysctls:\n    a: \"2\"\n"},
		{ID: "m1", Text: "machine:\n  certSANs: [x.example]\n", Machine: "m-1", ForMachine: true},
	}
	at := func(path string, state server.IntentPathState, layer string) server.IntentPathResult {
		e := server.IntentPathResult{Document: "v1alpha1", Path: path, State: state}
		if layer != "" {
			e.LayerId = ptrTo(layer)
		}
		return e
	}
	msg := func(m string, e server.IntentPathResult) server.IntentPathResult { e.Message = &m; return e }

	got, err := CheckSettingsReport(parts, "m-1", []string{"cp"}, []server.IntentPathResult{
		at("machine.sysctls.a", server.IntentDiffers, "cp"),
		at("machine.sysctls.b", server.IntentAbsent, ""),
		at("machine.certSANs", server.IntentDiffers, "m1"),
		at("machine.kubelet.extraArgs.max-pods", server.IntentDiffers, ""),
		at("machine.network.hostname", server.IntentExtra, ""),
	}, true)
	if err != nil {
		t.Fatal(err)
	}
	for i, wantDefault := range []bool{false, false, false, true, true} {
		if (got[i].TalosDefault != nil && *got[i].TalosDefault) != wantDefault {
			t.Errorf("%s: talosDefault %v, want %v", got[i].Path, got[i].TalosDefault, wantDefault)
		}
	}
	// Settings that cannot be given: invalid entries at named places.
	if _, err := CheckSettingsReport(parts, "m-1", []string{"cp"}, []server.IntentPathResult{
		msg(core.MsgSettingsUnmerged, at("machine.sysctls.a", server.IntentInvalid, "")),
		msg(core.MsgSettingsKeptAbsent, at("machine.sysctls", server.IntentInvalid, "")),
		msg(core.MsgSettingsUnmerged, at("", server.IntentInvalid, "")),
	}, false); err != nil {
		t.Errorf("invalid entries at named places: %v", err)
	}

	for name, c := range map[string]struct {
		reached []string
		entries []server.IntentPathResult
		extra   bool
	}{
		"a path under a part that does not set it":  {[]string{"cp"}, []server.IntentPathResult{at("machine.sysctls.a", server.IntentDiffers, "")}, true},
		"a base path under a part":                  {[]string{"cp"}, []server.IntentPathResult{at("machine.kubelet.extraArgs.max-pods", server.IntentDiffers, "cp")}, true},
		"a layer not said to reach":                 {nil, []server.IntentPathResult{at("machine.sysctls.a", server.IntentDiffers, "cp")}, true},
		"an extra path where imports are forbidden": {[]string{"cp"}, []server.IntentPathResult{at("machine.network.hostname", server.IntentExtra, "")}, false},
		"an extra path the settings give":           {[]string{"cp"}, []server.IntentPathResult{at("machine.sysctls.b", server.IntentExtra, "")}, true},
		"a path twice":                              {[]string{"cp"}, []server.IntentPathResult{at("machine.sysctls.b", server.IntentAbsent, ""), at("machine.sysctls.b", server.IntentDiffers, "")}, true},
		"a difference with a message":               {[]string{"cp"}, []server.IntentPathResult{msg(core.MsgSettingsUnmerged, at("machine.sysctls.b", server.IntentDiffers, ""))}, true},
		"a difference the agent marked": {[]string{"cp"}, []server.IntentPathResult{func() server.IntentPathResult {
			e := at("machine.kubelet.extraArgs.max-pods", server.IntentDiffers, "")
			e.TalosDefault = ptrTo(true)
			return e
		}()}, true},
		"an invalid entry beside a difference":         {[]string{"cp"}, []server.IntentPathResult{msg(core.MsgSettingsUnmerged, at("machine.sysctls.a", server.IntentInvalid, "")), msg(core.MsgSettingsUnmerged, at("machine.sysctls.b", server.IntentAbsent, ""))}, true},
		"an invalid entry with another message":        {[]string{"cp"}, []server.IntentPathResult{msg(core.MsgNotApplied, at("machine.sysctls.a", server.IntentInvalid, ""))}, true},
		"an invalid entry at a path not named":         {[]string{"cp"}, []server.IntentPathResult{msg(core.MsgSettingsUnmerged, at("machine.kubelet", server.IntentInvalid, ""))}, true},
		"an invalid entry under a named value":         {[]string{"cp"}, []server.IntentPathResult{msg(core.MsgSettingsUnmerged, at("machine.sysctls.a.b", server.IntentInvalid, ""))}, true},
		"an invalid entry under a layer":               {[]string{"cp"}, []server.IntentPathResult{msg(core.MsgSettingsUnmerged, at("machine.sysctls.a", server.IntentInvalid, "cp"))}, true},
		"an invalid entry of a document no part names": {[]string{"cp"}, []server.IntentPathResult{msg(core.MsgSettingsUnmerged, server.IntentPathResult{Document: "EthernetConfig/eth0", State: server.IntentInvalid})}, true},
	} {
		if _, err := CheckSettingsReport(parts, "m-1", c.reached, c.entries, c.extra); !errors.Is(err, ErrReport) {
			t.Errorf("%s: taken (%v)", name, err)
		}
	}
}

// An empty map or a null in a part gives no value: a path at or under one
// is Talos's base, under the text or under a layer, while a value a part
// gives, or a document a part states, is not.
func TestAnEmptyMapInAPartLeavesTalossDefault(t *testing.T) {
	parts := []WholePart{
		{Text: "machine:\n  sysctls: {}\n  kubelet:\n    extraArgs:\n      max-pods: \"50\"\n---\napiVersion: v1alpha1\nkind: ExtensionServiceConfig\nname: foo\nenvironment: [A=b]\n"},
		{ID: "cp", Text: "machine:\n  time: {}\n"},
	}
	at := func(doc, path string, state server.IntentPathState, layer string) server.IntentPathResult {
		e := server.IntentPathResult{Document: doc, Path: path, State: state}
		if layer != "" {
			e.LayerId = ptrTo(layer)
		}
		return e
	}
	got, err := CheckSettingsReport(parts, "m-1", []string{"cp"}, []server.IntentPathResult{
		at("v1alpha1", "machine.sysctls.x", server.IntentDiffers, ""),
		at("v1alpha1", "machine.time.servers", server.IntentDiffers, "cp"),
		at("v1alpha1", "machine.kubelet.extraArgs.max-pods", server.IntentDiffers, ""),
		at("ExtensionServiceConfig/foo", "", server.IntentAbsent, ""),
	}, true)
	if err != nil {
		t.Fatal(err)
	}
	for i, want := range []bool{true, true, false, false} {
		if (got[i].TalosDefault != nil && *got[i].TalosDefault) != want {
			t.Errorf("%s %s: talosDefault %v, want %v", got[i].Document, got[i].Path, got[i].TalosDefault, want)
		}
	}
}

// Summaries of a set of the settings form list each part's paths; a path a
// current report does not name matches on that machine, unless its report
// says the settings cannot be given there.
func TestSettingsSetSummariesCountUnnamedAsMatching(t *testing.T) {
	text := "machine:\n  sysctls:\n    a: \"1\"\n"
	sums := SettingsSetSummaries(text, nil, func(int) int { return 3 })
	if len(sums) != 1 || sums[0].Path != "machine.sysctls.a" || sums[0].Refused != nil {
		t.Fatalf("summaries: %+v", sums)
	}
	m := core.MsgSettingsKeptAbsent
	reports := []server.IntentReport{
		{MachineId: "m-1", Comparison: server.Current, Paths: []server.IntentPathResult{}},
		{MachineId: "m-2", Comparison: server.Current, Paths: []server.IntentPathResult{{Document: "v1alpha1", Path: "machine.sysctls.a", State: server.IntentDiffers}}},
		{MachineId: "m-3", Comparison: server.Current, Paths: []server.IntentPathResult{{Document: "v1alpha1", Path: "machine", State: server.IntentInvalid, Message: &m}}},
	}
	CountSettingsSet(sums, reports, nil)
	if s := sums[0]; s.Matches != 1 || s.Differs != 1 || s.NotCompared != 1 {
		t.Errorf("counts: %+v, want 1 matching, 1 differing, 1 not compared", s)
	}
	refused := SettingsSetSummaries("machine:\n  token: abc\n", nil, func(int) int { return 0 })
	if len(refused) != 1 || refused[0].Refused == nil {
		t.Errorf("a text the checks refuse: %+v", refused)
	}
}

// An import proposed in the settings form: every machine with settings of
// one contract gives the parts, the contract and the check; a machine
// without settings gives none and says which, as do settings of different
// contracts.
func TestProposeSettingsImport(t *testing.T) {
	at := time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)
	m := func(id, role, settings, contract, reason string) ImportMachine {
		return ImportMachine{ID: id, Role: role, Text: "version: v1alpha1\n", Settings: settings, Contract: contract, SettingsReason: reason}
	}
	text := "machine:\n  sysctls:\n    a: \"1\"\n"
	view, parts, err := ProposeSettingsImport("ci-1", "cl-1", at, ImportReading{Machines: []ImportMachine{
		m("m-1", "controlplane", text, "1.14", ""), m("m-2", "worker", text, "1.14", ""),
	}})
	if err != nil {
		t.Fatal(err)
	}
	if view.Form != server.IntentFormSettings || view.Contract == nil || *view.Contract != "1.14" || view.Settings == nil || view.Settings.State != server.ConfigImportSettingsReady {
		t.Fatalf("a ready proposal: %+v", view)
	}
	if len(parts) != 1 || parts[0].Text != text || view.Check.Unchanged != 2 || len(view.RefusedParts) != 0 {
		t.Errorf("the parts %+v, the check %+v", parts, view.Check)
	}
	view, parts, err = ProposeSettingsImport("ci-1", "cl-1", at, ImportReading{Machines: []ImportMachine{
		m("m-1", "controlplane", text, "1.14", ""), m("m-2", "worker", "", "", "secretInSettings"),
	}})
	if err != nil {
		t.Fatal(err)
	}
	if parts != nil || len(view.Parts) != 0 || view.Contract != nil || view.Settings.State != server.ConfigImportSettingsMissing ||
		view.Settings.Without == nil || len(*view.Settings.Without) != 1 || (*view.Settings.Without)[0].MachineId != "m-2" {
		t.Errorf("a machine without settings: %+v", view)
	}
	view, _, err = ProposeSettingsImport("ci-1", "cl-1", at, ImportReading{Machines: []ImportMachine{
		m("m-1", "controlplane", text, "1.14", ""), m("m-2", "worker", text, "1.13", ""),
	}})
	if err != nil {
		t.Fatal(err)
	}
	if view.Settings.State != server.ConfigImportSettingsMixedContracts || view.Settings.Contracts == nil || len(*view.Settings.Contracts) != 2 {
		t.Errorf("mixed contracts: %+v", view.Settings)
	}
	// The sizes the agent measured, from the first machine that carries
	// them, sorted by their numbers; none when no machine carries them.
	sized := m("m-2", "worker", text, "1.14", "")
	sized.Contracts = []ContractSize{{Contract: "1.14", Lines: 3}, {Contract: "1.9", Lines: 400, Secret: true}, {Contract: "1.13", Lines: 40}}
	view, _, err = ProposeSettingsImport("ci-1", "cl-1", at, ImportReading{Machines: []ImportMachine{m("m-1", "controlplane", text, "1.14", ""), sized}})
	if err != nil {
		t.Fatal(err)
	}
	if view.Contracts == nil || len(*view.Contracts) != 3 {
		t.Fatalf("the sizes: %+v", view.Contracts)
	}
	if got := *view.Contracts; got[0].Contract != "1.9" || !got[0].Refused || got[1].Contract != "1.13" || got[1].Lines != 40 || got[2].Contract != "1.14" || got[2].Lines != 3 {
		t.Errorf("the sizes: %+v", got)
	}
	if view.Contracts = nil; contractSizes(ImportReading{Machines: []ImportMachine{m("m-1", "controlplane", text, "1.14", "")}}) != nil {
		t.Error("sizes with no machine that carries them")
	}
	// The whole form's proposal says its form.
	whole, _, err := ProposeImport("ci-1", "cl-1", at, ImportReading{Machines: []ImportMachine{m("m-1", "controlplane", "", "", "")}})
	if err != nil || whole.Form != server.IntentFormWhole {
		t.Errorf("the whole form's proposal: %v %v", whole.Form, err)
	}
}

// What a report says of documents and of what the settings take away: a
// document the settings name by its header alone, reported absent, is the
// settings' (not Talos's default), one they do not name is; an extra path
// a part removes is kept under that part and under no other, and is not
// Talos's default; a removal Talos keeps is said with its own message.
func TestCheckSettingsReportDocumentsAndRemovals(t *testing.T) {
	parts := []WholePart{
		{Text: "apiVersion: v1alpha1\nkind: KmsgLogConfig\nname: remote\n"},
		{ID: "cp", Text: "machine:\n  sysctls:\n    a: !remove\n"},
	}
	doc := func(id string, state server.IntentPathState) server.IntentPathResult {
		return server.IntentPathResult{Document: id, State: state}
	}
	extra := func(layer string) server.IntentPathResult {
		e := server.IntentPathResult{Document: "v1alpha1", Path: "machine.sysctls.a", State: server.IntentExtra}
		if layer != "" {
			e.LayerId = ptrTo(layer)
		}
		return e
	}
	got, err := CheckSettingsReport(parts, "m-1", []string{"cp"}, []server.IntentPathResult{
		doc("KmsgLogConfig/remote", server.IntentAbsent),
		doc("EthernetConfig/eth0", server.IntentAbsent),
		extra("cp"),
	}, true)
	if err != nil {
		t.Fatal(err)
	}
	if got[0].TalosDefault != nil || got[1].TalosDefault == nil || got[2].TalosDefault != nil || deref(got[2].LayerId) != "cp" {
		t.Errorf("kept %+v", got)
	}
	for name, e := range map[string]server.IntentPathResult{"under no part": extra(""), "under another part": extra("m1")} {
		if _, err := CheckSettingsReport(parts, "m-1", []string{"cp"}, []server.IntentPathResult{e}, true); !errors.Is(err, ErrReport) {
			t.Errorf("an extra path a part removes, named %s: %v", name, err)
		}
	}
	keeps := core.MsgSettingsTalosKeeps
	if _, err := CheckSettingsReport(parts, "m-1", []string{"cp"}, []server.IntentPathResult{
		{Document: "v1alpha1", Path: "machine.sysctls.a", State: server.IntentInvalid, Message: &keeps},
	}, true); err != nil {
		t.Errorf("a removal Talos keeps: %v", err)
	}
}

// A set of the whole or the settings form reaches only the machines its
// version covers; one of the patches form, or no set, reaches every one.
func TestCurrentCovered(t *testing.T) {
	for _, c := range []struct {
		cur  *Current
		want bool
	}{
		{nil, true},
		{&Current{}, true},
		{&Current{Whole: true, Covers: []string{"m-1"}}, false},
		{&Current{Settings: true, Covers: []string{"m-1"}}, false},
		{&Current{Settings: true, Covers: []string{"m-2"}}, true},
	} {
		if got := c.cur.Covered("m-2"); got != c.want {
			t.Errorf("%+v covers m-2: %v, want %v", c.cur, got, c.want)
		}
	}
}
