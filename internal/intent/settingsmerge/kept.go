package settingsmerge

import (
	"bytes"
	"errors"
	"io"
	"slices"

	"go.yaml.in/yaml/v3"

	"github.com/minosfleet/minosd/internal/intent"
	"github.com/minosfleet/minosd/internal/talosbase"
)

// byDocument are a configuration's documents by their ids (DocID).
func byDocument(raw []byte) (map[string]*yaml.Node, error) {
	dec := yaml.NewDecoder(bytes.NewReader(raw))
	have := map[string]*yaml.Node{}
	for {
		var d yaml.Node
		err := dec.Decode(&d)
		if errors.Is(err, io.EOF) {
			return have, nil
		}
		if err != nil || d.Kind != yaml.DocumentNode || len(d.Content) != 1 {
			return nil, ErrUnreadable
		}
		id, _ := DocID(d.Content[0])
		have[id] = d.Content[0]
	}
}

// KeptMissing are the paths of the values of the merged settings that
// write a !kept the machine (raw) does not hold, also inside a value
// replaced whole and inside a list element: there the machine must hold
// the same element (sameListElement) with a value at that place. A !kept
// the machine does not hold would be left out of what is applied, not
// kept.
func KeptMissing(leaves []Leaf, raw []byte) ([]intent.Path, error) {
	if !slices.ContainsFunc(leaves, func(l Leaf) bool { return holdsKeptNode(l.Node()) }) {
		return nil, nil
	}
	have, err := byDocument(raw)
	if err != nil {
		return nil, err
	}
	var missing []intent.Path
	for _, l := range leaves {
		if !holdsKeptNode(l.Node()) {
			continue
		}
		at := have[l.Document]
		for _, k := range l.Names {
			at = valueAt(at, k)
		}
		if !keptUnder(l.Node(), at) {
			missing = append(missing, intent.Path{Document: l.Document, Path: intent.RenderNames(l.Names)})
		}
	}
	return missing, nil
}

func isKeptNode(n *yaml.Node) bool { return n.Kind == yaml.ScalarNode && n.Tag == talosbase.KeptTag }

// HoldsKept says whether a value keeps something on the machine: it is
// tagged !kept, or holds a value that is.
func HoldsKept(n *yaml.Node) bool { return n != nil && holdsKeptNode(n) }

func holdsKeptNode(n *yaml.Node) bool {
	return isKeptNode(n) || slices.ContainsFunc(n.Content, holdsKeptNode)
}

// keptUnder says whether m, the machine's value where the settings hold n,
// holds a value at every !kept under n.
func keptUnder(n, m *yaml.Node) bool {
	switch {
	case isKeptNode(n):
		return m != nil && !(m.Kind == yaml.ScalarNode && (m.Value == "" || m.Tag == "!!null"))
	case n.Kind == yaml.MappingNode:
		for i := 0; i+1 < len(n.Content); i += 2 {
			if v := n.Content[i+1]; holdsKeptNode(v) && !keptUnder(v, valueAt(m, n.Content[i].Value)) {
				return false
			}
		}
	case n.Kind == yaml.SequenceNode:
		for i, e := range n.Content {
			if !holdsKeptNode(e) {
				continue
			}
			if m == nil || m.Kind != yaml.SequenceNode || i >= len(m.Content) {
				return false
			}
			if me := m.Content[i]; !sameListElement(e, me) || !keptUnder(e, me) {
				return false
			}
		}
	}
	return true
}

// listElementKeys name the element of a list Talos keeps secrets in: a
// link by its name or its selector, a VLAN by its id, a WireGuard peer by
// its public key. As the apply does, the machine's element is the one at
// the same index, and it must be the same element.
var listElementKeys = []string{"interface", "deviceSelector", "vlanId", "publicKey"}

// sameListElement says whether the machine's list element m is the
// settings' element e: equal at every key of listElementKeys either holds,
// with at least one such key; for elements without one, equal at every
// value but the !kept ones.
func sameListElement(e, m *yaml.Node) bool {
	if e.Kind != yaml.MappingNode || m.Kind != yaml.MappingNode {
		return equalButKept(e, m)
	}
	named := false
	for _, k := range listElementKeys {
		a, b := valueAt(e, k), valueAt(m, k)
		if a == nil && b == nil {
			continue
		}
		if a == nil || b == nil || !equalButKept(a, b) {
			return false
		}
		named = true
	}
	return named || equalButKept(e, m)
}

// equalButKept says whether n and m are equal, a !kept in n equal to any
// value of m.
func equalButKept(n, m *yaml.Node) bool {
	switch {
	case isKeptNode(n):
		return m != nil
	case m == nil || n.Kind != m.Kind:
		return false
	case n.Kind == yaml.ScalarNode:
		return n.Value == m.Value
	case n.Kind == yaml.MappingNode:
		if len(n.Content) != len(m.Content) {
			return false
		}
		for i := 0; i+1 < len(n.Content); i += 2 {
			if !equalButKept(n.Content[i+1], valueAt(m, n.Content[i].Value)) {
				return false
			}
		}
		return true
	case n.Kind == yaml.SequenceNode:
		if len(n.Content) != len(m.Content) {
			return false
		}
		for i := range n.Content {
			if !equalButKept(n.Content[i], m.Content[i]) {
				return false
			}
		}
		return true
	}
	return false
}

// FillKept is a settings text with the machine's own value (raw) in place
// of each !kept, for a render the owner makes with the machine's
// configuration at hand. missing are the paths of the text's values that
// keep what the machine does not hold (KeptMissing); the text is empty then.
// What it gives holds the machine's secrets.
func FillKept(text string, raw []byte) (filled string, missing []intent.Path, err error) {
	defer func() {
		if recover() != nil {
			filled, missing, err = "", nil, ErrUnreadable
		}
	}()
	r, err := Merge([]Part{{Text: text}})
	if err != nil {
		return "", nil, err
	}
	if missing, err = KeptMissing(r.Leaves, raw); err != nil || len(missing) > 0 {
		return "", missing, err
	}
	have, err := byDocument(raw)
	if err != nil {
		return "", nil, err
	}
	docs, err := documents(text)
	if err != nil {
		return "", nil, err
	}
	for _, d := range docs {
		id, _ := DocID(d)
		fill(d, have[id])
	}
	filled, err = encodeSettings(docs)
	return filled, nil, err
}

// fill puts the machine's value m at every !kept under n. KeptMissing has
// said that the machine holds one at each.
func fill(n, m *yaml.Node) {
	switch n.Kind {
	case yaml.MappingNode:
		for i := 0; i+1 < len(n.Content); i += 2 {
			v, at := n.Content[i+1], valueAt(m, n.Content[i].Value)
			if isKeptNode(v) {
				c := *at
				n.Content[i+1] = &c
				continue
			}
			if holdsKeptNode(v) {
				fill(v, at)
			}
		}
	case yaml.SequenceNode:
		for i, e := range n.Content {
			if holdsKeptNode(e) {
				fill(e, m.Content[i])
			}
		}
	}
}
