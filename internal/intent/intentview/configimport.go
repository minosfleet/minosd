package intentview

import (
	"fmt"
	"math"
	"strconv"
	"time"

	"github.com/minosfleet/minosd/internal/api/server"
	core "github.com/minosfleet/minosd/internal/intent"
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

// ProposeImport is the proposal of a read, in the contract's form, with
// its parts as a save writes them. It is the same for the same read.
func ProposeImport(importID, clusterID string, readAt time.Time, r ImportReading) (server.ConfigImportProposal, []wholeimport.Part, error) {
	ms := make([]wholeimport.Machine, 0, len(r.Machines))
	for _, m := range r.Machines {
		w := wholeimport.Machine{ID: m.ID, Role: wholeimport.Role(m.Role), Text: m.Text}
		for _, p := range m.OwnedByUpgrades {
			w.OwnedByUpgrades = append(w.OwnedByUpgrades, core.Path{Document: p.Document, Path: p.Path})
		}
		ms = append(ms, w)
	}
	prop, err := wholeimport.Propose(ms, core.IsIdentity)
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
	}
	for _, p := range prop.Parts {
		target, err := PartTarget(p.Target)
		if err != nil {
			return server.ConfigImportProposal{}, nil, err
		}
		view.Parts = append(view.Parts, server.ConfigImportPart{Target: target, Patches: p.Text, Paths: int32(p.Paths), Machines: int32(p.Machines)})
		// A layer is checked as a layer, as its save and its reads check it.
		check := CheckWholeLayer
		if p.Target.Kind == wholeimport.All {
			check = CheckWhole
		}
		if _, refused := check(p.Text); refused != nil {
			view.RefusedParts = append(view.RefusedParts, server.IntentImportRefusedPart{Reason: server.IntentImportPartRefused, Refused: refused, Target: target})
		}
	}
	for _, k := range prop.Kept {
		view.Kept = append(view.Kept, server.ConfigImportKept{Document: k.Path.Document, Path: k.Path.Path, Reason: server.ConfigImportKeptReason(k.Reason), Machines: int32(k.Machines)})
	}
	view.Check = CheckProposal(prop.Parts, ms)
	return view, prop.Parts, nil
}

// CheckProposal holds a proposal against its own read: each machine is
// rendered from the parts that reach it, in their order, and compared with
// its read as the cluster's comparison compares. A machine is counted
// unchanged only when the comparison names no difference.
func CheckProposal(parts []wholeimport.Part, ms []wholeimport.Machine) server.ConfigImportCheck {
	out := server.ConfigImportCheck{Changing: []server.ConfigImportCheckMachine{}, NotChecked: []string{}}
	for _, m := range ms {
		var layers []wholeimport.Layer
		for i, p := range parts {
			reaches := p.Target.Kind == wholeimport.All ||
				(p.Target.Kind == wholeimport.OfRole && p.Target.Role == m.Role) ||
				(p.Target.Kind == wholeimport.OneMachine && p.Target.MachineID == m.ID)
			if reaches {
				layers = append(layers, wholeimport.Layer{Name: strconv.Itoa(i), Text: p.Text})
			}
		}
		r, err := wholeimport.Render(layers)
		if err != nil {
			out.NotChecked = append(out.NotChecked, m.ID)
			continue
		}
		diffs, err := wholeimport.Compare(r, m.Text)
		switch {
		case err != nil:
			out.NotChecked = append(out.NotChecked, m.ID)
		case len(diffs) == 0:
			out.Unchanged++
		default:
			out.Changing = append(out.Changing, server.ConfigImportCheckMachine{MachineId: m.ID, Paths: int32(min(len(diffs), math.MaxInt32))})
		}
	}
	return out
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
