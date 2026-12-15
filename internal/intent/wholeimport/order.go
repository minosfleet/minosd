package wholeimport

import (
	"bytes"
	"errors"
	"io"
	"slices"
	"strings"

	"go.yaml.in/yaml/v3"
)

// The order of documents and of a mapping's keys says nothing to Talos, and
// a rendering's order is that of its parts: a document or a field a role
// layer holds comes after the base's. A machine whose configuration is the
// rendering's, in another order, would show every such line as moved, and
// one written from the rendering would have its lines moved. OrderLike and
// OrderNodeLike put a configuration in another's order, so that what is
// shown and what is written differ from the machine only where a value
// does.

// OrderLike is text with its documents in like's order and each document's
// keys ordered as the same document's in like (OrderNodeLike); a document
// like does not hold comes after those it does, in text's own order. A
// document is known by its kind and name, the machine configuration's by
// neither. The documents are written as Render writes them.
func OrderLike(text, like string) (string, error) {
	docs, err := docNodes(text)
	if err != nil {
		return "", err
	}
	ref, err := docNodes(like)
	if err != nil {
		return "", err
	}
	at := make(map[string]int, len(ref))
	for i, d := range ref {
		if _, seen := at[d.key]; !seen {
			at[d.key] = i
		}
	}
	rank := func(d keyed) int {
		if i, ok := at[d.key]; ok {
			return i
		}
		return len(ref)
	}
	slices.SortStableFunc(docs, func(a, b keyed) int { return rank(a) - rank(b) })
	out := make([]string, 0, len(docs))
	for _, d := range docs {
		if i, ok := at[d.key]; ok {
			OrderNodeLike(d.root, ref[i].root)
		}
		var b bytes.Buffer
		enc := yaml.NewEncoder(&b)
		enc.SetIndent(2)
		if err := enc.Encode(d.root); err != nil {
			return "", err
		}
		if err := enc.Close(); err != nil {
			return "", err
		}
		out = append(out, b.String())
	}
	return strings.Join(out, "---\n"), nil
}

// OrderNodeLike reorders, in place, the keys of the mapping n as like's
// keys run: the keys like holds first, in like's order, the others after,
// in n's own order; and so on down the mappings under the same key. A list
// is left whole, its elements' keys included: a list is one value, compared
// as it is written (Compare), so its writing is never changed.
func OrderNodeLike(n, like *yaml.Node) {
	if n == nil || like == nil || n.Kind != like.Kind {
		return
	}
	if n.Kind == yaml.MappingNode {
		at := map[string]int{}
		for j := 0; j+1 < len(like.Content); j += 2 {
			if _, seen := at[like.Content[j].Value]; !seen {
				at[like.Content[j].Value] = j / 2
			}
		}
		pairs := make([][2]*yaml.Node, 0, len(n.Content)/2)
		for j := 0; j+1 < len(n.Content); j += 2 {
			pairs = append(pairs, [2]*yaml.Node{n.Content[j], n.Content[j+1]})
		}
		rank := func(p [2]*yaml.Node) int {
			if i, ok := at[p[0].Value]; ok {
				return i
			}
			return len(at)
		}
		slices.SortStableFunc(pairs, func(a, b [2]*yaml.Node) int { return rank(a) - rank(b) })
		for i, p := range pairs {
			n.Content[2*i], n.Content[2*i+1] = p[0], p[1]
			if j, ok := at[p[0].Value]; ok {
				OrderNodeLike(p[1], like.Content[2*j+1])
			}
		}
	}
}

// keyed is a document's mapping with its key: kind and name, joined by NUL.
type keyed struct {
	key  string
	root *yaml.Node
}

// docNodes are a text's documents in order. A document that is not a
// mapping, or a node with an anchor or an alias, makes the text unreadable:
// moving a key past another could change what an alias names.
func docNodes(text string) ([]keyed, error) {
	var out []keyed
	dec := yaml.NewDecoder(strings.NewReader(text))
	for {
		var d yaml.Node
		err := dec.Decode(&d)
		if errors.Is(err, io.EOF) {
			return out, nil
		}
		if err != nil {
			return nil, err
		}
		if len(d.Content) == 0 {
			continue
		}
		m := d.Content[0]
		if m.Kind != yaml.MappingNode {
			return nil, errors.New("wholeimport: a document that is not a mapping")
		}
		if hasAnchor(m) {
			return nil, errors.New("wholeimport: an anchor or alias")
		}
		out = append(out, keyed{key: scalarOf(m, "kind") + "\x00" + scalarOf(m, "name"), root: m})
	}
}

// scalarOf is a mapping's scalar value at a key, or "".
func scalarOf(m *yaml.Node, key string) string {
	for j := 0; j+1 < len(m.Content); j += 2 {
		if m.Content[j].Value == key && m.Content[j+1].Kind == yaml.ScalarNode {
			return m.Content[j+1].Value
		}
	}
	return ""
}

// hasAnchor says whether a node or one under it has an anchor or is an
// alias.
func hasAnchor(n *yaml.Node) bool {
	if n.Kind == yaml.AliasNode || n.Anchor != "" {
		return true
	}
	for _, c := range n.Content {
		if hasAnchor(c) {
			return true
		}
	}
	return false
}
