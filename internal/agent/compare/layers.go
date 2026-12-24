package compare

import (
	"bytes"
	"errors"

	"github.com/siderolabs/talos/pkg/machinery/config/machine"
	"go.yaml.in/yaml/v3"

	"github.com/minosfleet/minosd/internal/link/linkclient"
)

// The intent as parts: its text, which reaches every machine, then its
// targeted layers in the order they take effect (rank, then position, then
// id), so that a narrower one wins on the same field. Each machine is held
// to the parts that reach it, merged over Talos's base (settings.go).

// Part is the text (Layer "") or one layer, a settings text over the base
// of the intent's contract, with its target.
type Part struct {
	Layer    string
	Text     string
	contract string
	target   linkclient.Layer
}

// ErrParts says that a part of the intent is refused by this agent's
// checks, or that the intent holds nothing: nothing is compared or applied.
var ErrParts = errors.New("compare: the intent's parts cannot be read by this agent")

// NeedsLabels says whether a part selects machines by node labels: only
// then are a machine's labels read.
func NeedsLabels(parts []Part) bool {
	for _, p := range parts {
		if p.Layer != "" && p.target.Rank == linkclient.RankLabels {
			return true
		}
	}
	return false
}

// MachineAddresses are the addresses the machine-rank parts name, one per
// part, an empty one included: a rollout holds each to a member it read,
// so that a layer for one machine is never left out of it.
func MachineAddresses(parts []Part) []string {
	var out []string
	for _, p := range parts {
		if p.Layer != "" && p.target.Rank == linkclient.RankMachine {
			out = append(out, p.target.Machine)
		}
	}
	return out
}

// Facts are what a machine is selected by: its address (the name the
// agent's snapshots give it), its role, and the labels of its node as they
// were read before the comparison or the rollout began. A layer never
// selects a machine by labels the same rollout sets.
type Facts struct {
	Address      string
	ControlPlane bool
	// RoleKnown is false when the machine's role could not be told.
	RoleKnown bool
	Labels    map[string]string
	// LabelsKnown is false when the labels were not, or could not be, read.
	LabelsKnown bool
}

// ErrUnknownFacts says that whether a part reaches a machine could not be
// told: the role or the labels a layer selects by were not known.
var ErrUnknownFacts = errors.New("compare: which parts of the intent reach the machine cannot be told")

// reaches says whether a part reaches a machine.
func (p Part) reaches(f Facts) (bool, error) {
	if p.Layer == "" {
		return true, nil
	}
	t := p.target
	switch t.Rank {
	case linkclient.RankRole:
		if !f.RoleKnown {
			return false, ErrUnknownFacts
		}
		return (t.Role == "controlplane") == f.ControlPlane, nil
	case linkclient.RankLabels:
		if !f.LabelsKnown {
			return false, ErrUnknownFacts
		}
		for k, v := range t.Labels {
			if have, ok := f.Labels[k]; !ok || have != v {
				return false, nil
			}
		}
		return true, nil
	case linkclient.RankMachine:
		return t.Machine != "" && t.Machine == f.Address, nil
	}
	return false, ErrUnknownFacts
}

// Role tells a machine's role from its configuration: the type its
// machine configuration document says, read as Talos reads it (an empty
// type is a worker). known is false when no such document can be read.
// Only the type is decoded; nothing else of the configuration is kept.
func Role(raw []byte) (controlPlane, known bool) {
	defer func() {
		if recover() != nil {
			controlPlane, known = false, false
		}
	}()
	dec := yaml.NewDecoder(bytes.NewReader(raw))
	for {
		var doc struct {
			Kind    string `yaml:"kind"`
			Machine *struct {
				Type string `yaml:"type"`
			} `yaml:"machine"`
		}
		if err := dec.Decode(&doc); err != nil {
			return false, false
		}
		if doc.Kind != "" || doc.Machine == nil {
			continue
		}
		t, err := machine.ParseType(doc.Machine.Type)
		if err != nil || t == machine.TypeUnknown {
			return false, false
		}
		return t.IsControlPlane(), true
	}
}
