package intent

import (
	"bytes"
	"errors"
	"io"
	"slices"
	"strings"

	"go.yaml.in/yaml/v3"

	"github.com/minosfleet/minosd/internal/talosbase"
)

// The revert of an apply: a new version of the intent made from the
// version before the one the apply applied (the earlier), with a removal
// for each path the reverted version added where no machine had the field
// before the apply. A path the earlier version names goes back to its value
// there. A path whose earlier value the hub does not know is said, and the
// owner chooses: write a value, leave it as it is, or remove it. The hub
// never guesses a value.

// RevertPart is a part of a version: its text (Layer "") or a layer.
type RevertPart struct {
	Layer string
	// Target is a layer's kept target as JSON; "" for the text.
	Target   string
	Position int64
	Patches  string
	Removals []Removal
}

// PartPath is a path of one part of a version.
type PartPath struct {
	Layer string
	Path
}

// Before is what the machines had at the paths of the reverted version
// before the apply, as the hub kept it when the apply was asked for: from
// the reports then current. Complete is false when a machine of the
// cluster had no report against that version. Present holds the paths some
// machine named: true when some machine had the field (matches, differs or
// invalid), false when every machine that named it lacked it (absent). A
// path that no machine named reached none.
type Before struct {
	Complete bool
	Present  map[PartPath]bool
}

// RevertAction is what a revert does at a path.
type RevertAction string

const (
	// RevertRemove: the reverted version added the field where no machine
	// had it; the new version removes it.
	RevertRemove RevertAction = "remove"
	// RevertRestore: the earlier version names the path; its value (or its
	// removal) goes back.
	RevertRestore RevertAction = "restore"
	// RevertUnnamed: the reverted version added the path, and it reached no
	// machine before the apply: the new version no longer names it, and
	// nothing is removed.
	RevertUnnamed RevertAction = "unnamed"
	// RevertUnknown: the earlier value is not known (a machine had the
	// field before, the hub kept nothing of the machines then, or the
	// reverted version removed the field). The owner chooses.
	RevertUnknown RevertAction = "unknown"
	// RevertDocumentAdded: the path is in a document the reverted version
	// added to the part. A revert removes no document: nothing is written,
	// and the document stays on the machines it reached.
	RevertDocumentAdded RevertAction = "documentAdded"
)

// The owner's choices for an unknown path.
const (
	ChoiceLeave  RevertAction = "leave"
	ChoiceRemove RevertAction = "remove"
	ChoiceValue  RevertAction = "value"
)

// RevertChoice is the owner's choice for an unknown path; Value is YAML
// text, only with ChoiceValue.
type RevertChoice struct {
	Action RevertAction
	Value  string
}

// RevertEntry is one path of the revert, with what it does and, for an
// unknown path, the owner's choice ("" when none was given).
type RevertEntry struct {
	PartPath
	Action RevertAction
	Chosen RevertAction
}

// RevertPlan is the new version's parts and what the revert does per path.
type RevertPlan struct {
	Entries []RevertEntry
	Parts   []RevertPart
}

// RevertError says why a revert cannot be made; Path names the path or
// layer when there is one.
type RevertError struct {
	Reason string
	Path   *PartPath
}

func (e *RevertError) Error() string { return "intent: the revert cannot be made: " + e.Reason }

// The reasons of a RevertError.
const (
	RevertTargetChanged    = "targetChanged"
	RevertChoiceNotAsked   = "choiceNotAsked"
	RevertChoiceMissing    = "choiceMissing"
	RevertValueNotWritable = "valueNotWritable"
	RevertUnreadable       = "unreadable"
	RevertNotRemovable     = "notRemovable"
)

// scalarLeaf says whether a leaf's value is one a removal may delete: a
// string, a number or a boolean (also a map key holding one), never a map,
// a section or a list, which would take the machines' own values there
// besides; a removal's own leaf stands for such a scalar.
func scalarLeaf(l Leaf) bool {
	if l.Remove {
		return true
	}
	switch l.Value.(type) {
	case string, bool, int, int64, uint64, float64:
		return true
	}
	return false
}

// sameValue says whether two leaves of one path set the same value.
func sameValue(a, b Leaf) bool {
	x, errX := a.ValueJSON()
	y, errY := b.ValueJSON()
	return errX == nil && errY == nil && bytes.Equal(x, y)
}

func revertErr(reason string, p *PartPath) error { return &RevertError{Reason: reason, Path: p} }

// partLeaves are a kept part's leaves; an empty part has none.
func partLeaves(p RevertPart) ([]Leaf, error) {
	if p.Patches == "" && len(p.Removals) == 0 {
		return nil, nil
	}
	return PartLeaves(p.Patches, p.Removals)
}

// PlanRevert makes the revert of the reverted version to the earlier one.
// Parts are given text first, then layers; the plan's parts are in the same
// order: every part of the earlier version, and a layer the reverted version
// added only when the revert removes or writes something through it. A
// choice for a path that is not unknown is refused; without dryRun so is an
// unknown path without a choice.
func PlanRevert(earlier, reverted []RevertPart, before *Before, choices map[PartPath]RevertChoice, dryRun bool) (RevertPlan, error) {
	byLayer := func(ps []RevertPart) map[string]*RevertPart {
		m := map[string]*RevertPart{}
		for i := range ps {
			m[ps[i].Layer] = &ps[i]
		}
		return m
	}
	eBy, rBy := byLayer(earlier), byLayer(reverted)
	var order []string
	for _, ps := range [][]RevertPart{earlier, reverted} {
		for _, p := range ps {
			if !slices.Contains(order, p.Layer) {
				order = append(order, p.Layer)
			}
		}
	}
	// The text first, then layers by id, so that the entries keep one order.
	slices.SortStableFunc(order, func(a, b string) int { return strings.Compare(a, b) })

	// Whether some machine had a path, or was held to it, under any part:
	// a removal in one part reaches machines that named the path under
	// another.
	presentAny, namedAny := map[Path]bool{}, map[Path]bool{}
	if before != nil {
		for k, present := range before.Present {
			namedAny[k.Path] = true
			presentAny[k.Path] = presentAny[k.Path] || present
		}
	}
	var plan RevertPlan
	asked := map[PartPath]bool{}
	for _, layer := range order {
		e, r := eBy[layer], rBy[layer]
		if e != nil && r != nil && e.Target != r.Target {
			return RevertPlan{}, revertErr(RevertTargetChanged, &PartPath{Layer: layer})
		}
		var eLeaves, rLeaves []Leaf
		var err error
		if e != nil {
			if eLeaves, err = partLeaves(*e); err != nil {
				return RevertPlan{}, revertErr(RevertUnreadable, &PartPath{Layer: layer})
			}
		}
		if r != nil {
			if rLeaves, err = partLeaves(*r); err != nil {
				return RevertPlan{}, revertErr(RevertUnreadable, &PartPath{Layer: layer})
			}
		}
		eAt := map[Path]Leaf{}
		eDocs := map[string]bool{}
		for _, l := range eLeaves {
			eAt[l.Path] = l
			eDocs[l.Kind+"\x00"+l.Name] = true
		}
		rAt := map[Path]bool{}
		next := RevertPart{Layer: layer}
		if e != nil {
			next = *e
			next.Removals = slices.Clone(e.Removals)
		} else {
			next.Target, next.Position = r.Target, r.Position
		}
		type write struct {
			leaf  Leaf
			value string
		}
		var writes []write
		for _, l := range rLeaves {
			rAt[l.Path] = true
			pp := PartPath{Layer: layer, Path: l.Path}
			if el, ok := eAt[l.Path]; ok {
				if el.Remove != l.Remove || !sameValue(el, l) {
					plan.Entries = append(plan.Entries, RevertEntry{PartPath: pp, Action: RevertRestore})
				}
				continue
			}
			action := RevertUnknown
			switch {
			case l.Remove:
				// The reverted version removed a field the earlier one did
				// not name: what the machines had there is gone.
			case l.Kind != "" && !eDocs[l.Kind+"\x00"+l.Name]:
				action = RevertDocumentAdded
			case before == nil || !before.Complete:
			default:
				switch {
				case !namedAny[l.Path]:
					action = RevertUnnamed
				case presentAny[l.Path] || !scalarLeaf(l):
					// Some machine had it, under this part or another, or
					// it is a map or a list: the owner chooses.
				default:
					action = RevertRemove
				}
			}
			entry := RevertEntry{PartPath: pp, Action: action}
			switch action {
			case RevertRemove:
				next.Removals = append(next.Removals, removalOf(l))
			case RevertUnknown:
				asked[pp] = true
				c, ok := choices[pp]
				switch {
				case !ok && !dryRun:
					return RevertPlan{}, revertErr(RevertChoiceMissing, &pp)
				case !ok:
				case c.Action == ChoiceLeave:
					entry.Chosen = ChoiceLeave
				case c.Action == ChoiceRemove && !scalarLeaf(l):
					return RevertPlan{}, revertErr(RevertNotRemovable, &pp)
				case c.Action == ChoiceRemove:
					entry.Chosen = ChoiceRemove
					next.Removals = append(next.Removals, removalOf(l))
				case c.Action == ChoiceValue && c.Value != "":
					entry.Chosen = ChoiceValue
					writes = append(writes, write{leaf: l, value: c.Value})
				default:
					return RevertPlan{}, revertErr(RevertValueNotWritable, &pp)
				}
			}
			plan.Entries = append(plan.Entries, entry)
		}
		for _, l := range eLeaves {
			if !rAt[l.Path] {
				plan.Entries = append(plan.Entries, RevertEntry{PartPath: PartPath{Layer: layer, Path: l.Path}, Action: RevertRestore})
			}
		}
		for _, w := range writes {
			text, err := writeValue(next.Patches, w.leaf, w.value)
			if err != nil {
				pp := PartPath{Layer: layer, Path: w.leaf.Path}
				return RevertPlan{}, revertErr(RevertValueNotWritable, &pp)
			}
			next.Patches = text
		}
		if e == nil && next.Patches == "" && len(next.Removals) == 0 {
			// A layer the reverted version added, of which nothing stays.
			continue
		}
		plan.Parts = append(plan.Parts, next)
	}
	for pp := range choices {
		if !asked[pp] {
			p := pp
			return RevertPlan{}, revertErr(RevertChoiceNotAsked, &p)
		}
	}
	return plan, nil
}

// removalOf is the removal of a leaf's field.
func removalOf(l Leaf) Removal {
	r := Removal{Names: slices.Clone(l.Names)}
	if l.Kind != "" {
		r.APIVersion, r.Kind, r.Name = l.Identity["apiVersion"], l.Kind, l.Name
	}
	return r
}

// writeValue sets the owner's value (YAML text of one node) at a leaf's
// path in a text, in the leaf's document: the document is added, with the
// identity the leaf's document had, when the text has none. The text is
// written again by the YAML encoder (comments are kept, the layout is the
// encoder's). The caller checks the result as any text is checked.
func writeValue(text string, l Leaf, value string) (string, error) {
	var v yaml.Node
	if err := yaml.Unmarshal([]byte(value), &v); err != nil || v.Kind != yaml.DocumentNode || len(v.Content) != 1 {
		return "", ErrRefused
	}
	val := v.Content[0]
	var docs []*yaml.Node
	if text != "" {
		dec := yaml.NewDecoder(strings.NewReader(text))
		for {
			var d yaml.Node
			err := dec.Decode(&d)
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				return "", ErrRefused
			}
			docs = append(docs, &d)
		}
	}
	var root *yaml.Node
	for _, d := range docs {
		if d.Kind != yaml.DocumentNode || len(d.Content) != 1 || d.Content[0].Kind != yaml.MappingNode {
			continue
		}
		m := d.Content[0]
		if scalarAt(m, "kind") == l.Kind && scalarAt(m, "name") == l.Name {
			root = m
			break
		}
	}
	if root == nil {
		root = &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
		if l.Kind != "" {
			for _, k := range []string{"apiVersion", "kind", "name"} {
				if s := l.Identity[k]; s != "" {
					root.Content = append(root.Content, scalarNode(k), scalarNode(s))
				}
			}
		}
		docs = append(docs, &yaml.Node{Kind: yaml.DocumentNode, Content: []*yaml.Node{root}})
	}
	m := root
	for i, name := range l.Names {
		last := i == len(l.Names)-1
		var found *yaml.Node
		for j := 0; j+1 < len(m.Content); j += 2 {
			if m.Content[j].Value == name {
				found = m.Content[j+1]
				if last {
					m.Content[j+1] = val
				}
				break
			}
		}
		switch {
		case found == nil && last:
			m.Content = append(m.Content, scalarNode(name), val)
		case found == nil:
			next := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
			m.Content = append(m.Content, scalarNode(name), next)
			m = next
		case last:
		case found.Kind != yaml.MappingNode:
			return "", ErrRefused
		default:
			m = found
		}
	}
	var b strings.Builder
	enc := yaml.NewEncoder(&b)
	enc.SetIndent(2)
	for _, d := range docs {
		talosbase.KeepText(d)
		if err := enc.Encode(d); err != nil {
			return "", ErrRefused
		}
	}
	if err := enc.Close(); err != nil {
		return "", ErrRefused
	}
	return b.String(), nil
}

func scalarNode(s string) *yaml.Node {
	return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: s}
}
