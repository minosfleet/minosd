package intentview

import (
	"fmt"
	"math"
	"slices"
	"time"

	"github.com/minosfleet/minosd/internal/api/server"
	core "github.com/minosfleet/minosd/internal/intent"
	"github.com/minosfleet/minosd/internal/intent/validate"
	"github.com/minosfleet/minosd/internal/intent/wholeimport"
)

// ImportReading is what the hub keeps of a config import's read: each
// machine read, by the hub's machine id, with its role and its
// configuration as the agent sent it.
type ImportReading struct {
	Machines []ImportMachine `json:"machines"`
}

// ImportMachine is one machine of a read.
type ImportMachine struct {
	ID string `json:"id"`
	// Role is "controlplane" or "worker".
	Role string `json:"role"`
	// Text is the configuration, every document, with `!kept` where a
	// value stays on the machine.
	Text string `json:"text"`
	// OwnedByUpgrades are the image fields the agent left out.
	OwnedByUpgrades []ImportPath `json:"ownedByUpgrades,omitempty"`
	// Read is the agent's keyed digest of the read (intent.ReadDigestForm),
	// at the address the read named the machine by: an apply request made
	// after this read carries it to the agent. Empty from an agent before
	// it.
	Read string `json:"read,omitempty"`
	// Addr is that address.
	Addr string `json:"addr,omitempty"`
	// Settings is the machine's difference from Talos's generated base of
	// Contract, one text with !replace and !remove, as the agent sent it
	// and the hub checked it (core.CheckSettings); SettingsReason says why
	// there is none. Empty with a Contract: the machine is its base, so a
	// machine has settings when Contract is set, never by Settings alone.
	// All three empty from an agent before them.
	Settings       string `json:"settings,omitempty"`
	SettingsReason string `json:"settingsReason,omitempty"`
	Contract       string `json:"contract,omitempty"`
	// Contracts are the sizes of the contracts the agent tried.
	Contracts []ContractSize `json:"contracts,omitempty"`
	// Rendered is the machine's configuration as the cluster's intent of
	// the settings form, version RenderedVersion, renders it over Talos's
	// base, in Text's form, as the agent sent it and the hub checked it as
	// it checks Text; RenderedReason says why there is none. All empty when
	// the agent held no such intent, and from an agent before them.
	Rendered        string `json:"rendered,omitempty"`
	RenderedVersion int64  `json:"renderedVersion,omitempty"`
	RenderedReason  string `json:"renderedReason,omitempty"`
}

// ContractSize is a contract's size, as the agent measured it.
type ContractSize struct {
	Contract string `json:"contract"`
	Lines    int    `json:"lines"`
	Secret   bool   `json:"secret,omitempty"`
}

// ImportPath is a field path of a read.
type ImportPath struct {
	Document string `json:"document"`
	Path     string `json:"path"`
}

// PartTarget is a proposal part's target as the API gives it: nil for the
// intent's text.
func PartTarget(t wholeimport.Target) (*server.IntentLayerTarget, error) {
	var out server.IntentLayerTarget
	var err error
	switch t.Kind {
	case wholeimport.All:
		return nil, nil
	case wholeimport.OfRole:
		err = out.FromIntentLayerRoleTarget(server.IntentLayerRoleTarget{Kind: server.IntentLayerTargetRole, Role: server.MachineRole(t.Role)})
	case wholeimport.OneMachine:
		err = out.FromIntentLayerMachineTarget(server.IntentLayerMachineTarget{Kind: server.IntentLayerTargetMachine, MachineId: t.MachineID})
	default:
		return nil, fmt.Errorf("a proposal part of an unknown target %d", t.Kind)
	}
	return &out, err
}

// CheckSettingsText judges an intent's text or layer by the checks the
// agent judges it with (core.CheckSettings): nil when it is taken, else
// the refused parts with the reason, each by its line and, when known, its
// path: a secret's as an intent of patches names it, the identity's and any
// other's looked up (package validate), a document of a name kept for the
// agent by its first line. The place explains a refusal and
// decides none; no text is taken. The verdict is kept (checked).
func CheckSettingsText(text string) []server.IntentRefusedPart {
	if text == "" {
		return nil
	}
	return slices.Clone(settingsVerdict(text).parts)
}

// refusedSettings are the refused parts of a text the settings' check
// refused, and why it did.
func refusedSettings(text, why string) []server.IntentRefusedPart {
	var parts []core.Part
	switch why {
	case core.SettingsSecret:
		// A private key anywhere, as the scan of patches finds it.
		_, refused := core.CheckDetailedWith(text, redaction)
		for _, r := range refused {
			if r.Part.Reason == core.ReasonKeyMaterial {
				parts = append(parts, r.Part)
			}
		}
		if parts == nil {
			parts = validate.SettingsHeld(text, true)
		}
		if parts == nil {
			parts = []core.Part{{Line: 1, Reason: core.ReasonSecretField}}
		}
	case core.SettingsIdentity:
		if parts = validate.SettingsHeld(text, false); parts == nil {
			parts = []core.Part{{Line: 1, Reason: core.ReasonIdentityValue}}
		}
	case core.SettingsAgentDocument:
		if parts = validate.AgentDocuments(text); parts == nil {
			parts = []core.Part{{Line: 1, Reason: core.ReasonAgentDocument}}
		}
	default:
		parts = []core.Part{validate.SettingsRefused(text)}
	}
	out := make([]server.IntentRefusedPart, len(parts))
	for i, p := range parts {
		out[i] = server.IntentRefusedPart{Line: p.Line, Path: p.Path, Reason: server.IntentRefusalReason(p.Reason)}
	}
	return out
}

// contractSizes are the sizes the agent measured, sorted by contract: it
// measures them once, on the first control plane it read, and sends them
// with each machine; the first machine that carries them gives them.
func contractSizes(r ImportReading) []server.ConfigImportContractSize {
	for _, m := range r.Machines {
		if len(m.Contracts) == 0 {
			continue
		}
		out := make([]server.ConfigImportContractSize, 0, len(m.Contracts))
		for _, c := range m.Contracts {
			out = append(out, server.ConfigImportContractSize{Contract: server.TalosLine(c.Contract), Lines: int32(min(max(c.Lines, 0), math.MaxInt32)), Refused: c.Secret})
		}
		slices.SortFunc(out, func(a, b server.ConfigImportContractSize) int { return talosLineCompare(a.Contract, b.Contract) })
		if len(out) > 16 {
			out = out[:16]
		}
		return out
	}
	return nil
}

// talosLineCompare orders Talos lines by their numbers: "1.9" before "1.13".
func talosLineCompare(a, b string) int {
	var am, an, bm, bn int
	_, _ = fmt.Sscanf(a, "%d.%d", &am, &an)
	_, _ = fmt.Sscanf(b, "%d.%d", &bm, &bn)
	if am != bm {
		return am - bm
	}
	return an - bn
}

// ProposeImport is the proposal of a read, in the contract's form, with its
// parts as a save writes them: the machines' settings
// (wholeimport.ProposeSettings), held to those settings
// (wholeimport.CheckSettingsProposal). It is the same for the same read. A
// read whose machines do not all have settings of one contract proposes no
// part and says why in its settings.
func ProposeImport(importID, clusterID string, readAt time.Time, r ImportReading) (server.ConfigImportProposal, []wholeimport.Part, error) {
	ms := make([]wholeimport.SettingsMachine, 0, len(r.Machines))
	for _, m := range r.Machines {
		w := wholeimport.SettingsMachine{ID: m.ID, Role: wholeimport.Role(m.Role), Settings: m.Settings, Contract: m.Contract, Reason: m.SettingsReason}
		for _, p := range m.OwnedByUpgrades {
			w.OwnedByUpgrades = append(w.OwnedByUpgrades, core.Path{Document: p.Document, Path: p.Path})
		}
		ms = append(ms, w)
	}
	prop, err := wholeimport.ProposeSettings(ms)
	if err != nil {
		return server.ConfigImportProposal{}, nil, err
	}
	view := server.ConfigImportProposal{
		ImportId:     importID,
		ClusterId:    clusterID,
		ReadAt:       readAt,
		Parts:        make([]server.ConfigImportPart, 0, len(prop.Parts)),
		RefusedParts: []server.IntentImportRefusedPart{},
		Kept:         make([]server.ConfigImportKept, 0, len(prop.Kept)),
		MachineIds:   append([]string{}, prop.MachineIDs...),
		Settings:     server.ConfigImportSettings{State: server.ConfigImportSettingsState(prop.State)},
	}
	if sizes := contractSizes(r); len(sizes) > 0 {
		view.Contracts = &sizes
	}
	if prop.State != wholeimport.SettingsReady {
		if len(prop.Without) > 0 {
			without := make([]server.ConfigImportSettingsWithout, 0, len(prop.Without))
			for _, w := range prop.Without {
				x := server.ConfigImportSettingsWithout{MachineId: w.MachineID}
				if w.Reason != "" {
					x.Reason = ptrTo(w.Reason)
				}
				without = append(without, x)
			}
			view.Settings.Without = &without
		}
		if len(prop.Contracts) > 0 {
			cs := make([]server.TalosLine, 0, len(prop.Contracts))
			for _, c := range prop.Contracts {
				cs = append(cs, server.TalosLine(c))
			}
			view.Settings.Contracts = &cs
		}
		view.Check = server.ConfigImportCheck{Changing: []server.ConfigImportCheckMachine{}, NotChecked: append([]string{}, prop.MachineIDs...)}
		return view, nil, nil
	}
	view.Contract = ptrTo(server.TalosLine(prop.Contract))
	for _, p := range prop.Parts {
		target, err := PartTarget(p.Target)
		if err != nil {
			return server.ConfigImportProposal{}, nil, err
		}
		view.Parts = append(view.Parts, server.ConfigImportPart{Target: target, Patches: p.Text, Paths: int32(p.Paths), Machines: int32(p.Machines)})
		if refused := CheckSettingsText(p.Text); refused != nil {
			view.RefusedParts = append(view.RefusedParts, server.IntentImportRefusedPart{Reason: server.IntentImportPartRefused, Refused: refused, Target: target})
		}
	}
	for _, k := range prop.Kept {
		view.Kept = append(view.Kept, server.ConfigImportKept{Document: k.Path.Document, Path: k.Path.Path, Reason: server.ConfigImportKeptReason(k.Reason), Machines: int32(k.Machines)})
	}
	c := wholeimport.CheckSettingsProposal(prop.Parts, ms)
	view.Check = server.ConfigImportCheck{Unchanged: int32(c.Unchanged), Changing: make([]server.ConfigImportCheckMachine, 0, len(c.Changing)), NotChecked: append([]string{}, c.NotChecked...)}
	for _, x := range c.Changing {
		view.Check.Changing = append(view.Check.Changing, server.ConfigImportCheckMachine{MachineId: x.MachineID, Paths: int32(min(x.Paths, math.MaxInt32))})
	}
	return view, prop.Parts, nil
}

// CheckMachineText are the refused parts of a machine's whole configuration
// as an agent sends it with an import (every secret and the cluster's
// identity marked `!kept`), or nil: whether the hub may keep it.
func CheckMachineText(text string) []core.Part {
	_, refused := core.CheckWholeDetailedWith(text, redaction)
	var out []core.Part
	for _, r := range refused {
		out = append(out, r.Part)
	}
	return out
}
