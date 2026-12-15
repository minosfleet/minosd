package intentview

import (
	"fmt"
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
	return view, prop.Parts, nil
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
