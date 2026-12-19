package wholeimport

import (
	"fmt"
	"slices"
	"strings"

	"github.com/minosfleet/minosd/internal/intent"
)

// SettingsMachine is one machine's settings as the hub kept them from a
// config import: its difference from Talos's generated base of Contract
// (talosbase), or the reason there is none.
type SettingsMachine struct {
	ID   string
	Role Role
	// Settings is the text the hub's check wrote; empty with a Contract
	// when the machine is its base.
	Settings string
	Contract string
	// Reason says why the machine has no settings, as the agent or the
	// hub's check gave it.
	Reason string
	// OwnedByUpgrades are the image fields the agent left out.
	OwnedByUpgrades []intent.Path
}

// has says whether the machine has settings.
func (m SettingsMachine) has() bool { return m.Reason == "" && m.Contract != "" }

// SettingsState is whether settings could be proposed.
type SettingsState string

const (
	// SettingsReady: every machine has settings of one contract; the
	// parts are proposed.
	SettingsReady SettingsState = "ready"
	// SettingsMissing: a machine has no settings (Without says which and
	// why); nothing is proposed.
	SettingsMissing SettingsState = "settingsMissing"
	// SettingsMixedContracts: the machines' settings are of different
	// contracts (Contracts lists them), so they are differences from
	// different bases; nothing is proposed.
	SettingsMixedContracts SettingsState = "mixedContracts"
)

// Without is a machine without settings and its reason; "" when the hub
// was sent none (an agent before settings).
type Without struct {
	MachineID string
	Reason    string
}

// SettingsProposal is a proposal of settings: the parts, when the state
// is ready, and the contract they are made for.
type SettingsProposal struct {
	Proposal
	State    SettingsState
	Contract string
	// Without are the machines without settings, by id.
	Without []Without
	// Contracts are the contracts the machines name, sorted, when they
	// differ.
	Contracts []string
}

// ProposeSettings places every setting of the machines' settings once, as
// Propose places a configuration's values: the text when every machine
// holds it alike, a role's layer when every machine of that role does,
// else the machine's own layer; a list, a value tagged !replace and a
// document removed whole are one value each, and two machines hold a
// value alike only with the same tag. A machine without settings, or
// settings of different contracts, give no parts but the state that says
// so. Machines are taken in the order of their ids; the parts are held to
// CheckSettingsProposal before they are given.
func ProposeSettings(machines []SettingsMachine) (SettingsProposal, error) {
	if len(machines) == 0 {
		return SettingsProposal{}, ErrNoMachine
	}
	ms := slices.Clone(machines)
	slices.SortFunc(ms, func(a, b SettingsMachine) int { return strings.Compare(a.ID, b.ID) })
	ids, roles := make([]string, len(ms)), make([]Role, len(ms))
	for i, m := range ms {
		ids[i], roles[i] = m.ID, m.Role
	}
	if err := distinct(ids); err != nil {
		return SettingsProposal{}, err
	}

	out := SettingsProposal{Proposal: Proposal{MachineIDs: ids}}
	contracts := map[string]bool{}
	for _, m := range ms {
		if !m.has() {
			out.Without = append(out.Without, Without{MachineID: m.ID, Reason: m.Reason})
			continue
		}
		contracts[m.Contract] = true
	}
	switch {
	case len(out.Without) > 0:
		out.State = SettingsMissing
		return out, nil
	case len(contracts) > 1:
		out.State = SettingsMixedContracts
		out.Contracts = slices.Sorted(func(yield func(string) bool) {
			for c := range contracts {
				if !yield(c) {
					return
				}
			}
		})
		return out, nil
	}

	t, err := readSettings(ms)
	if err != nil {
		return SettingsProposal{}, err
	}
	p, err := t.propose(ids, roles)
	if err != nil {
		return SettingsProposal{}, err
	}
	owned := make([][]intent.Path, len(ms))
	for i, m := range ms {
		owned[i] = m.OwnedByUpgrades
	}
	p.Kept = kept(t, owned, nil)
	if err := t.givesBack(p.Parts, ids, roles); err != nil {
		return SettingsProposal{}, err
	}
	out.Proposal, out.State, out.Contract = p, SettingsReady, ms[0].Contract
	return out, nil
}

// readSettings reads the machines' settings into one table, by index.
func readSettings(ms []SettingsMachine) (*table, error) {
	t := newSettingsTable(len(ms))
	for i, m := range ms {
		if err := t.read(i, m.Settings); err != nil {
			return nil, fmt.Errorf("wholeimport: settings of %s: %w", m.ID, err)
		}
	}
	return t, nil
}

// SettingsChange is a machine the parts would not give its settings, with
// how many leaves and documents differ.
type SettingsChange struct {
	MachineID string
	Paths     int
}

// SettingsCheck is what applying parts would change on the machines
// whose settings they were proposed from.
type SettingsCheck struct {
	Unchanged int
	Changing  []SettingsChange
	// NotChecked are the machines without settings, or whose settings or
	// parts cannot be read, by id.
	NotChecked []string
}

// CheckSettingsProposal holds parts to the machines' settings: for each
// machine, the parts that reach it, merged narrower over broader (a
// narrower value replaces what a broader part holds at its path or under
// it, a list whole), give back exactly its settings, compared parsed,
// tags included. A machine is unchanged only when nothing differs.
func CheckSettingsProposal(parts []Part, machines []SettingsMachine) SettingsCheck {
	out := SettingsCheck{}
	ms := slices.Clone(machines)
	slices.SortFunc(ms, func(a, b SettingsMachine) int { return strings.Compare(a.ID, b.ID) })
	for _, m := range ms {
		if !m.has() {
			out.NotChecked = append(out.NotChecked, m.ID)
			continue
		}
		t, err := readSettings([]SettingsMachine{m})
		if err != nil {
			out.NotChecked = append(out.NotChecked, m.ID)
			continue
		}
		n, err := t.differs(0, reach(parts, m.ID, m.Role))
		switch {
		case err != nil:
			out.NotChecked = append(out.NotChecked, m.ID)
		case n == 0:
			out.Unchanged++
		default:
			out.Changing = append(out.Changing, SettingsChange{MachineID: m.ID, Paths: n})
		}
	}
	return out
}
