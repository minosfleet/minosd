package compare

import (
	"bytes"
	"cmp"
	"errors"
	"slices"

	"github.com/siderolabs/talos/pkg/machinery/config/machine"
	"go.yaml.in/yaml/v3"

	"github.com/minosfleet/minosd/internal/intent"
	"github.com/minosfleet/minosd/internal/link/linkclient"
)

// The intent as parts: its text, which reaches every machine, then its
// targeted layers in the order they take effect (rank, then position, then
// id), so that a narrower one wins on the same field. Each machine is held
// to the parts that reach it, merged into one set of leaves as one text
// holding all of them would be (Effective).

// Part is the text (Layer "") or one layer, with its leaves and its target.
// A part of an intent of the whole form (WholeParts) has its text instead
// of leaves: the text is a configuration, not patches.
type Part struct {
	Layer  string
	Leaves []intent.Leaf
	// Whole says the part is of the whole form; Text is its text then.
	Whole bool
	// Settings says the part is of the settings form (SettingsParts);
	// Text is its text then, and contract the intent's contract.
	Settings bool
	Text     string
	contract string
	target   linkclient.Layer
}

// ErrParts says that a part of the intent is refused by this agent's
// checks, or that the intent holds nothing: nothing is compared or applied.
var ErrParts = errors.New("compare: the intent's parts cannot be read by this agent")

// Parts reads an intent's text and layers. A text this program's checks
// refuse refuses the whole intent: a machine is never held to some of the
// parts that reach it.
func Parts(in linkclient.Intent) ([]Part, error) {
	var out []Part
	if in.Patches != "" || len(in.Removals) > 0 {
		leaves, err := intent.PartLeaves(in.Patches, removals(in.Removals))
		if err != nil {
			return nil, ErrParts
		}
		out = append(out, Part{Leaves: leaves})
	}
	layers := slices.Clone(in.Layers)
	slices.SortStableFunc(layers, func(a, b linkclient.Layer) int {
		return cmp.Or(cmp.Compare(a.Rank, b.Rank), cmp.Compare(a.Position, b.Position), cmp.Compare(a.ID, b.ID))
	})
	for _, l := range layers {
		if l.ID == "" {
			return nil, ErrParts
		}
		leaves, err := intent.PartLeaves(l.Patches, removals(l.Removals))
		if err != nil {
			return nil, ErrParts
		}
		out = append(out, Part{Layer: l.ID, Leaves: leaves, target: l})
	}
	if len(out) == 0 {
		return nil, ErrParts
	}
	return out, nil
}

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

// Effective is what holds a machine to the intent: the leaves of the parts
// that reach it, merged in their order as Talos's patcher would apply them
// one after another, and for each leaf the layer whose value takes effect
// ("" for the text).
//
//   - A field named by several parts takes the last one's value.
//   - A list that Talos's merge appends to holds the elements of each part,
//     in order, without de-duplication, as Talos's own append does.
//   - A field Talos replaces whole (the struct tag merge:"replace", or a
//     key of a map that merges itself) takes the last part's value; when a
//     later part names anything under such a field, every leaf an earlier
//     part has under it is dropped, as the later patch replaces the field.
//   - A path of one part that lies under the path of another is not
//     merged: the machine cannot be judged (ErrUndecided), since the order
//     of the two would decide.
//
// No part reaching the machine gives no leaf.
func Effective(parts []Part, f Facts) (leaves []intent.Leaf, layers []string, err error) {
	type entry struct {
		leaf  intent.Leaf
		layer string
		part  int
	}
	var have []entry
	docs := map[string]bool{}
	// A path of one part under a path of another: the full paths and the
	// strict prefixes seen, by the parts that named them.
	fulls, under := map[string][]int{}, map[string][]int{}
	other := func(parts []int, pi int) bool {
		for _, q := range parts {
			if q != pi {
				return true
			}
		}
		return false
	}
	keyOf := func(l intent.Leaf, n int) string {
		key := l.Kind + "\x00" + l.Name
		for _, s := range l.Names[:n] {
			key += "\x00" + s
		}
		return key
	}
	for pi, p := range parts {
		ok, err := p.reaches(f)
		if err != nil {
			return nil, nil, err
		}
		if !ok {
			continue
		}
		// What this part replaces whole, where an earlier part has a
		// leaf in the same document.
		replaced := map[string]bool{}
		ks := make([]int, len(p.Leaves))
		for i, l := range p.Leaves {
			if !docs[l.Kind+"\x00"+l.Name] {
				continue
			}
			k, err := replacedAt(l)
			if err != nil {
				return nil, nil, ErrUndecided
			}
			ks[i] = k
			if k > 0 {
				replaced[keyOf(l, k)] = true
			}
		}
		if len(replaced) > 0 {
			kept := have[:0]
			for _, e := range have {
				drop := false
				for n := 1; n <= len(e.leaf.Names) && !drop; n++ {
					drop = replaced[keyOf(e.leaf, n)]
				}
				if !drop {
					kept = append(kept, e)
				}
			}
			have = kept
		}
		for i, l := range p.Leaves {
			for n := 1; n < len(l.Names); n++ {
				key := keyOf(l, n)
				if other(fulls[key], pi) {
					return nil, nil, ErrUndecided
				}
				under[key] = append(under[key], pi)
			}
			full := keyOf(l, len(l.Names))
			if other(under[full], pi) {
				return nil, nil, ErrUndecided
			}
			fulls[full] = append(fulls[full], pi)
			docs[l.Kind+"\x00"+l.Name] = true
			merged := false
			for j := range have {
				if have[j].leaf.Path != l.Path {
					continue
				}
				// A field this part replaces was dropped above; what is
				// left of the same path is appended to only by a list
				// nothing replaces.
				a, aList := have[j].leaf.Value.([]any)
				b, bList := l.Value.([]any)
				out := l
				if aList && bList && ks[i] == 0 {
					out.Value = append(slices.Clone(a), b...)
					both := *have[j].leaf.Node
					both.Content = append(slices.Clone(both.Content), l.Node.Content...)
					out.Node = &both
				}
				have[j] = entry{leaf: out, layer: p.Layer, part: pi}
				merged = true
				break
			}
			if !merged {
				have = append(have, entry{leaf: l, layer: p.Layer, part: pi})
			}
		}
	}
	for _, e := range have {
		leaves = append(leaves, e.leaf)
		layers = append(layers, e.layer)
	}
	return leaves, layers, nil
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

// removals are the link's removals as the intent's checks take them.
func removals(rs []linkclient.Removal) []intent.Removal {
	out := make([]intent.Removal, 0, len(rs))
	for _, r := range rs {
		out = append(out, intent.Removal{APIVersion: r.APIVersion, Kind: r.Kind, Name: r.Name, Names: r.Names})
	}
	return out
}
