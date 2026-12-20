package wholeimport

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/minosfleet/minosd/internal/intent"
)

// settings is a cluster of two control planes and two workers, each with
// its own settings text of contract 1.13.
func settings(cp1, cp2, w1, w2 string) []SettingsMachine {
	return []SettingsMachine{
		{ID: "w-2", Role: Worker, Settings: w2, Contract: "1.13"},
		{ID: "cp-1", Role: ControlPlane, Settings: cp1, Contract: "1.13"},
		{ID: "w-1", Role: Worker, Settings: w1, Contract: "1.13"},
		{ID: "cp-2", Role: ControlPlane, Settings: cp2, Contract: "1.13"},
	}
}

func proposeReady(t *testing.T, ms []SettingsMachine) SettingsProposal {
	t.Helper()
	p, err := ProposeSettings(ms)
	if err != nil {
		t.Fatal(err)
	}
	if p.State != SettingsReady {
		t.Fatalf("state %s, want ready: %+v", p.State, p)
	}
	return p
}

func has(p Proposal, k TargetKind, who string) bool {
	for _, part := range p.Parts {
		if part.Target.Kind == k && (k == All || string(part.Target.Role) == who || part.Target.MachineID == who) {
			return true
		}
	}
	return false
}

// Mutant seen red: the role placement taken out of propose (the role loop
// skipped): the sysctl every control plane holds goes to each one's own
// layer instead.
func TestSettingsPlacement(t *testing.T) {
	common := "machine:\n  sysctls:\n    vm.swappiness: \"10\"\n"
	cp := func(host string) string {
		return common + "  network:\n    hostname: " + host + "\ncluster:\n  apiServer:\n    extraArgs:\n      audit-log-maxage: \"30\"\n"
	}
	w := func(host string) string { return common + "  network:\n    hostname: " + host + "\n" }
	p := proposeReady(t, settings(cp("cp-1"), cp("cp-2"), w("w-1"), w("w-2")))

	if p.Contract != "1.13" {
		t.Errorf("contract %q", p.Contract)
	}
	if !slices.Equal(p.MachineIDs, []string{"cp-1", "cp-2", "w-1", "w-2"}) {
		t.Errorf("machines %v", p.MachineIDs)
	}
	base := find(t, p.Proposal, All, "")
	if !strings.Contains(base.Text, "vm.swappiness") || strings.Contains(base.Text, "hostname") || strings.Contains(base.Text, "audit") {
		t.Errorf("every machine alike goes to the common part, and only that:\n%s", base.Text)
	}
	if base.Machines != 4 || base.Paths != 1 {
		t.Errorf("common part counts: %+v", base)
	}
	cpl := find(t, p.Proposal, OfRole, "controlplane")
	if !strings.Contains(cpl.Text, "audit-log-maxage") || strings.Contains(cpl.Text, "hostname") {
		t.Errorf("the control planes alike go to their layer:\n%s", cpl.Text)
	}
	if has(p.Proposal, OfRole, "worker") {
		t.Errorf("the workers share nothing beyond the common part: %+v", p.Parts)
	}
	for _, id := range []string{"cp-1", "cp-2", "w-1", "w-2"} {
		own := find(t, p.Proposal, OneMachine, id)
		if strings.TrimSpace(own.Text) != "machine:\n  network:\n    hostname: "+id {
			t.Errorf("%s's own layer:\n%s", id, own.Text)
		}
	}
}

// Mutant seen red: walk recursing into a list by its index, as if each
// element were a value: the common part then holds the element every
// machine shares.
func TestSettingsAListIsPlacedWhole(t *testing.T) {
	ab := "machine:\n  certSANs: [a.example, b.example]\n"
	ac := "machine:\n  certSANs: [a.example, c.example]\n"
	p := proposeReady(t, settings(ab, ab, ab, ac))
	if has(p.Proposal, All, "") {
		t.Errorf("no part holds a list's shared element alone: %+v", p.Parts)
	}
	if cp := find(t, p.Proposal, OfRole, "controlplane"); !strings.Contains(cp.Text, "- a.example\n    - b.example") {
		t.Errorf("control planes:\n%s", cp.Text)
	}
	if w1 := find(t, p.Proposal, OneMachine, "w-1"); !strings.Contains(w1.Text, "- a.example\n    - b.example") {
		t.Errorf("w-1 holds its list whole:\n%s", w1.Text)
	}
	if w2 := find(t, p.Proposal, OneMachine, "w-2"); !strings.Contains(w2.Text, "- a.example\n    - c.example") {
		t.Errorf("w-2 holds its list whole:\n%s", w2.Text)
	}
}

// Mutants seen red: canonical dropping the tag (`c.Tag = ""`): the
// control planes' `!replace` and the workers' plain value are taken as
// alike; and whole() answering false: the `!replace` map is read key by
// key and its tag is lost.
func TestSettingsTagsTravelWithTheirValue(t *testing.T) {
	cp := "machine:\n  certSANs: !replace [a.example]\n  sysctls: !replace\n    vm.swappiness: \"10\"\n  install:\n    wipe: !remove\n  registries:\n    config:\n      r.example:\n        auth:\n          password: !kept\n"
	w := "machine:\n  certSANs: [a.example]\n  sysctls:\n    vm.swappiness: \"10\"\n  install:\n    wipe: !remove\n"
	p := proposeReady(t, settings(cp, cp, w, w))

	base := find(t, p.Proposal, All, "")
	if !strings.Contains(base.Text, "wipe: !remove") || strings.Contains(base.Text, "certSANs") || strings.Contains(base.Text, "swappiness") {
		t.Errorf("only the !remove every machine holds is common:\n%s", base.Text)
	}
	cpl := find(t, p.Proposal, OfRole, "controlplane")
	for _, want := range []string{"certSANs: !replace", "sysctls: !replace", "password: !kept"} {
		if !strings.Contains(cpl.Text, want) {
			t.Errorf("control planes lack %q:\n%s", want, cpl.Text)
		}
	}
	wl := find(t, p.Proposal, OfRole, "worker")
	if strings.Contains(wl.Text, "!replace") || !strings.Contains(wl.Text, "certSANs") || !strings.Contains(wl.Text, "swappiness") {
		t.Errorf("workers:\n%s", wl.Text)
	}
	want := []Kept{{Path: intent.Path{Document: "v1alpha1", Path: "machine.registries.config.r.example.auth.password"}, Reason: Secret, Machines: 2}}
	if len(p.Kept) != 1 || p.Kept[0].Reason != want[0].Reason || p.Kept[0].Machines != 2 || p.Kept[0].Path.Document != "v1alpha1" {
		t.Errorf("kept %+v", p.Kept)
	}
}

// Mutant seen red: the `$patch` of a document read as an ordinary field
// (the settings branch of read taken out): a narrower part's field of the
// document no longer replaces a broader part's removal of it, and the
// check names the machine changing.
func TestSettingsADocumentRemovedWholeIsOneValue(t *testing.T) {
	removed := "apiVersion: v1alpha1\nkind: DiscoveryServiceConfig\nname: default\n$patch: delete\n"
	set := "apiVersion: v1alpha1\nkind: DiscoveryServiceConfig\nname: default\nregistries:\n  kubernetes:\n    disabled: true\n"
	p := proposeReady(t, settings(set, set, removed, removed))
	wl := find(t, p.Proposal, OfRole, "worker")
	if wl.Text != removed {
		t.Errorf("the workers' layer is the removal, header and all:\n%s", wl.Text)
	}
	if cp := find(t, p.Proposal, OfRole, "controlplane"); strings.Contains(cp.Text, "$patch") || !strings.Contains(cp.Text, "disabled: true") {
		t.Errorf("control planes:\n%s", cp.Text)
	}
	if has(p.Proposal, All, "") {
		t.Errorf("nothing is common: %+v", p.Parts)
	}

	// A broader removal and a narrower field of the same document: the
	// agent's merge refuses a value under a document removed whole, so the
	// machines it reaches are not checked, never unchanged.
	parts := []Part{
		{Target: Target{Kind: All}, Text: removed},
		{Target: Target{Kind: OfRole, Role: ControlPlane}, Text: set},
	}
	c := CheckSettingsProposal(parts, settings(set, set, removed, removed))
	if c.Unchanged != 2 || len(c.Changing) != 0 || !slices.Equal(c.NotChecked, []string{"cp-1", "cp-2"}) {
		t.Errorf("check %+v", c)
	}
}

// Mutant seen red: base.keep(id) taken out of propose: a document every
// machine holds with no field is in no part, and the round trip refuses.
func TestSettingsADocumentOfItsHeaderAlone(t *testing.T) {
	bare := "apiVersion: v1alpha1\nkind: KubeSpanConfig\n"
	p := proposeReady(t, settings(bare, bare, bare, bare))
	if base := find(t, p.Proposal, All, ""); base.Text != bare {
		t.Errorf("common:\n%s", base.Text)
	}
}

// A machine that is its base has empty settings of the contract: it takes
// the common part only where every machine is empty.
func TestSettingsEmptyIsAMachineAtItsBase(t *testing.T) {
	p := proposeReady(t, settings("", "", "", "machine:\n  network:\n    hostname: w-2\n"))
	if len(p.Parts) != 1 || p.Parts[0].Target.MachineID != "w-2" {
		t.Errorf("parts %+v", p.Parts)
	}
}

// Mutants seen red: has() ignoring Reason (the machine with a reason is
// taken as one without settings text); and the missing case taken out of
// ProposeSettings.
func TestSettingsMissingIsTheState(t *testing.T) {
	ms := settings("", "", "", "")
	ms[0].Reason = "noCleanContract" // w-2: a reason wins over a contract
	ms[2].Contract = ""              // w-1: an agent that sent none
	p, err := ProposeSettings(ms)
	if err != nil {
		t.Fatal(err)
	}
	if p.State != SettingsMissing || len(p.Parts) != 0 || p.Contract != "" {
		t.Fatalf("proposal %+v", p)
	}
	want := []Without{{MachineID: "w-1"}, {MachineID: "w-2", Reason: "noCleanContract"}}
	if !slices.Equal(p.Without, want) {
		t.Errorf("without %+v, want %+v", p.Without, want)
	}
	if !slices.Equal(p.MachineIDs, []string{"cp-1", "cp-2", "w-1", "w-2"}) {
		t.Errorf("machines %v", p.MachineIDs)
	}
}

// Mutant seen red: the mixed-contracts case taken out of ProposeSettings:
// settings of two bases are placed as if of one.
func TestSettingsMixedContractsIsTheState(t *testing.T) {
	ms := settings("", "", "", "")
	ms[1].Contract = "1.14" // cp-1
	p, err := ProposeSettings(ms)
	if err != nil {
		t.Fatal(err)
	}
	if p.State != SettingsMixedContracts || len(p.Parts) != 0 || p.Contract != "" {
		t.Fatalf("proposal %+v", p)
	}
	if !slices.Equal(p.Contracts, []string{"1.13", "1.14"}) {
		t.Errorf("contracts %v", p.Contracts)
	}
}

func TestSettingsRefusals(t *testing.T) {
	if _, err := ProposeSettings(nil); !errors.Is(err, ErrNoMachine) {
		t.Errorf("no machine: %v", err)
	}
	ms := settings("", "", "", "")
	ms[1].ID = "w-2"
	if _, err := ProposeSettings(ms); err == nil {
		t.Error("a machine twice is taken")
	}
	if _, err := ProposeSettings(settings("machine: [\n", "", "", "")); err == nil {
		t.Error("settings that are not YAML are taken")
	}
}

// Mutants seen red: differs not counting what the parts hold beyond the
// machine (`n += len(got)` taken out): an extra layer's value is not seen;
// and the own-layer placement taken out of propose (`!covered[i]` read
// as `covered[i]`): Propose's own check refuses.
func TestCheckSettingsProposal(t *testing.T) {
	cp := "machine:\n  sysctls:\n    vm.swappiness: \"10\"\n  certSANs: !replace [a.example]\n"
	w := "machine:\n  sysctls:\n    vm.swappiness: \"10\"\n  network:\n    hostname: w\n"
	ms := settings(cp, cp, w, w)
	p := proposeReady(t, ms)
	if c := CheckSettingsProposal(p.Parts, ms); c.Unchanged != 4 || len(c.Changing) != 0 || len(c.NotChecked) != 0 {
		t.Errorf("the proposal's own check: %+v", c)
	}

	// A value the machine does not hold, one it holds otherwise, one
	// whose tag differs, a part left out.
	extra := append(slices.Clone(p.Parts), Part{Target: Target{Kind: OneMachine, MachineID: "w-1"}, Text: "machine:\n  install:\n    wipe: true\n"})
	if c := CheckSettingsProposal(extra, ms); c.Unchanged != 3 || len(c.Changing) != 1 || c.Changing[0] != (SettingsChange{MachineID: "w-1", Paths: 1}) {
		t.Errorf("an extra value: %+v", c)
	}
	plain := slices.Clone(p.Parts)
	for i := range plain {
		plain[i].Text = strings.ReplaceAll(plain[i].Text, " !replace", "")
	}
	if c := CheckSettingsProposal(plain, ms); c.Unchanged != 2 || len(c.Changing) != 2 || c.Changing[0].MachineID != "cp-1" {
		t.Errorf("a tag dropped: %+v", c)
	}
	var noRole []Part
	for _, part := range p.Parts {
		if part.Target.Kind != OfRole {
			noRole = append(noRole, part)
		}
	}
	if c := CheckSettingsProposal(noRole, ms); c.Unchanged >= 4 || len(c.Changing) == 0 {
		t.Errorf("a part left out: %+v", c)
	}

	without := slices.Clone(ms)
	without[0].Reason = "unreadable" // w-2
	if c := CheckSettingsProposal(p.Parts, without); !slices.Equal(c.NotChecked, []string{"w-2"}) || c.Unchanged != 3 {
		t.Errorf("a machine without settings: %+v", c)
	}
	bad := append(slices.Clone(p.Parts), Part{Target: Target{Kind: All}, Text: "machine: [\n"})
	if c := CheckSettingsProposal(bad, ms); len(c.NotChecked) != 4 {
		t.Errorf("a part that cannot be read: %+v", c)
	}
}

// The check merges parts as the agent merges an intent's parts
// (settingsmerge), not leaf by leaf: a narrower value under a broader map
// replaced whole is set inside that map, which stays one value; a
// narrower !remove of a value a broader part set leaves an emptied map
// that no one text's settings hold, so the machine is changing; a narrower
// value under a broader scalar is not merged at all.
// Mutant seen red: differs reading the texts leaf by leaf (the
// settingsmerge branch taken out).
func TestCheckSettingsProposalMergesAsTheAgent(t *testing.T) {
	replaced := "machine:\n  sysctls: !replace\n    a: \"1\"\n    b: \"2\"\n"
	ms := settings(replaced, replaced, replaced, replaced)
	parts := []Part{
		{Target: Target{Kind: All}, Text: "machine:\n  sysctls: !replace\n    a: \"1\"\n"},
		{Target: Target{Kind: OneMachine, MachineID: "cp-1"}, Text: "machine:\n  sysctls:\n    b: \"2\"\n"},
	}
	c := CheckSettingsProposal(parts, ms)
	if c.Unchanged != 1 || len(c.Changing) != 3 || slices.ContainsFunc(c.Changing, func(x SettingsChange) bool { return x.MachineID == "cp-1" }) {
		t.Errorf("a value set inside a replaced map: %+v", c)
	}

	removed := "machine:\n  sysctls:\n    a: !remove\n"
	ms = settings(removed, removed, removed, removed)
	parts = []Part{
		{Target: Target{Kind: All}, Text: "machine:\n  sysctls:\n    a: \"1\"\n"},
		{Target: Target{Kind: OfRole, Role: ControlPlane}, Text: removed},
	}
	c = CheckSettingsProposal(parts, ms)
	if slices.ContainsFunc(c.Changing, func(x SettingsChange) bool { return x.MachineID == "cp-1" }) == false || c.Unchanged != 0 {
		t.Errorf("a removal that empties a map a broader part made: %+v", c)
	}

	ms = settings(replaced, replaced, replaced, replaced)
	parts = []Part{
		{Target: Target{Kind: All}, Text: "machine:\n  sysctls: \"x\"\n"},
		{Target: Target{Kind: OfRole, Role: Worker}, Text: "machine:\n  sysctls:\n    b: \"2\"\n"},
	}
	c = CheckSettingsProposal(parts, ms)
	if !slices.Equal(c.NotChecked, []string{"w-1", "w-2"}) {
		t.Errorf("a value under a broader scalar: %+v", c)
	}
}
