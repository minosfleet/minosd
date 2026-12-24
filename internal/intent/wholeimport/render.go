package wholeimport

import (
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/minosfleet/minosd/internal/intent"
	"go.yaml.in/yaml/v3"
)

// Layer is one part of an intent of the whole form that reaches a machine:
// the intent's text, or a layer, named as its source.
type Layer struct {
	Name string
	Text string
}

// Source says which part set a field of a rendering, and whether the value
// is one the machine keeps (written KeptTag).
type Source struct {
	Path  intent.Path
	Layer string
	Kept  bool
	// Line is the line of the text, from 1, that holds the field's key; 0
	// when the text written could not be read back to find it.
	Line int
}

// Rendering is the configuration a machine is given from the parts that
// reach it: its documents, and the part that set each field.
type Rendering struct {
	Text    string
	Sources []Source
	// Documents are the ids of the documents the text holds, in its order,
	// a document of its header alone included.
	Documents []string
	// TakenBy, when set, is the part that takes away a path or a document
	// a machine holds and the text does not (a removal of the settings
	// form): Compare names an extra one under it. Nil for the whole form,
	// whose extra paths are named under no part.
	TakenBy func(intent.Path) string
}

// ErrNotRendered says that the parts cannot be rendered: a narrower part
// puts a value over one the machine keeps (each part is checked alone when
// it is saved), or a part is not one the hub keeps.
var ErrNotRendered = errors.New("wholeimport: a part cannot be rendered")

// Render renders the parts that reach a machine, broader first: a
// narrower part's value replaces what the broader ones held at the path,
// under it, or above it (a list whole), but never a value the machine
// keeps; a narrower part's `$patch: delete` removes the field, or the
// named document, the broader ones set. For a proposal's own parts it
// agrees with the rule ProposeSettings checks its proposal by.
func Render(layers []Layer) (Rendering, error) {
	out := newTable(1)
	docs := map[string]bool{}
	type set struct {
		l     *leaf
		v     *value
		layer string
	}
	at := map[string]*set{}
	// under holds, for each path above a key that is set, the keys set
	// beneath it, so that what is above or under a key is found without
	// reading every key set (a key is its document's id and its names,
	// joined by NUL).
	under := map[string]map[string]bool{}
	above := func(k string) []string {
		var out []string
		for i := 0; i < len(k); i++ {
			if k[i] == 0 {
				out = append(out, k[:i])
			}
		}
		return out
	}
	put := func(k string, s *set) {
		if at[k] == nil {
			for _, a := range above(k) {
				if under[a] == nil {
					under[a] = map[string]bool{}
				}
				under[a][k] = true
			}
		}
		at[k] = s
	}
	unset := func(k string) {
		if at[k] == nil {
			return
		}
		for _, a := range above(k) {
			delete(under[a], k)
		}
		delete(at, k)
	}
	var order []string
	ordered := map[string]bool{}
	// keptAtOrAbove says whether a value the machine keeps is set at the
	// key, or a value that holds one at a path above it.
	keptAtOrAbove := func(key string) bool {
		if s := at[key]; s != nil && s.v.kept {
			return true
		}
		for _, a := range above(key) {
			if s := at[a]; s != nil && holdsKept(s.v) {
				return true
			}
		}
		return false
	}
	// drop unsets each of keys that match.
	drop := func(keys []string, match func(k string) bool) {
		for _, k := range keys {
			if at[k] != nil && match(k) {
				unset(k)
			}
		}
	}
	// beneath are the keys set under k, and k itself when withSelf.
	beneath := func(k string, withSelf bool) []string {
		out := make([]string, 0, len(under[k])+1)
		if withSelf {
			out = append(out, k)
		}
		for x := range under[k] {
			out = append(out, x)
		}
		return out
	}
	for _, layer := range layers {
		t := newTable(1)
		if err := t.read(0, layer.Text); err != nil {
			return Rendering{}, fmt.Errorf("%w: %s: %v", ErrNotRendered, layer.Name, err)
		}
		for _, id := range t.dorder {
			d := t.docs[id]
			if removesDocument(t, id) {
				// The check refuses the removal of a document that holds a
				// kept value; the rendering keeps one all the same.
				left := false
				drop(beneath(id, false), func(k string) bool {
					if holdsKept(at[k].v) {
						left = true
						return false
					}
					return true
				})
				if !left {
					delete(docs, id)
				}
				continue
			}
			if out.docs[id] == nil {
				out.docs[id] = &doc{id: id, header: d.header}
				out.dorder = append(out.dorder, id)
			}
			docs[id] = true
		}
		for _, key := range t.order {
			l := t.leaves[key]
			if removesDocument(t, l.doc.id) {
				continue
			}
			v := l.values[0]
			names := l.names
			if names[len(names)-1] == "$patch" {
				if strings.TrimSpace(v.canon) != "delete" || len(names) < 2 {
					return Rendering{}, fmt.Errorf("%w: %s: a directive other than a removal", ErrNotRendered, layer.Name)
				}
				parent := l.doc.id + "\x00" + strings.Join(names[:len(names)-1], "\x00")
				// The check refuses a removal at, under or above a kept
				// value; the rendering keeps one all the same.
				drop(beneath(parent, true), func(k string) bool {
					return !holdsKept(at[k].v)
				})
				continue
			}
			// A value the machine keeps is never replaced: a narrower
			// value at or under it says nothing. Else a narrower value
			// replaces what a broader part held at the path, under it, or
			// above it, but the kept values under it, which an empty one
			// (a map or a null) or a kept one then leaves as they are.
			if keptAtOrAbove(key) {
				continue
			}
			if s := at[key]; s != nil && holdsKept(s.v) {
				switch {
				case emptyOrList(v.node) && (empty(v.node) || len(v.node.Content) == 0):
					// An empty value or list over a list that holds a
					// kept value: the list stays.
					continue
				case !emptyOrList(v.node):
					return Rendering{}, fmt.Errorf("%w: %s: a value over what the machine keeps", ErrNotRendered, layer.Name)
				}
				// A list written whole, with its own kept values,
				// replaces it.
			}
			keptUnder := false
			drop(beneath(key, false), func(k string) bool {
				if holdsKept(at[k].v) {
					keptUnder = true
					return false
				}
				return true
			})
			drop(above(key), func(string) bool { return true })
			if keptUnder {
				if !empty(v.node) && !emptyList(v.node) && !v.kept {
					return Rendering{}, fmt.Errorf("%w: %s: a value over what the machine keeps", ErrNotRendered, layer.Name)
				}
				unset(key)
				continue
			}
			if !ordered[key] {
				ordered[key] = true
				order = append(order, key)
			}
			ol := &leaf{key: key, doc: out.docs[l.doc.id], names: names}
			put(key, &set{l: ol, v: v, layer: layer.Name})
		}
	}
	// Sources in the order of the text: documents in the order they first
	// came, fields in the order they were first set.
	p := &part{docs: docs}
	byDoc := map[string][]*set{}
	for _, key := range order {
		if s := at[key]; s != nil && docs[s.l.doc.id] {
			byDoc[s.l.doc.id] = append(byDoc[s.l.doc.id], s)
		}
	}
	var (
		sources   []Source
		names     [][]string
		documents []string
	)
	for _, id := range out.dorder {
		if docs[id] {
			documents = append(documents, id)
		}
		for _, s := range byDoc[id] {
			p.add(s.l, s.v)
			sources = append(sources, Source{Path: intent.Path{Document: id, Path: intent.RenderNames(s.l.names)}, Layer: s.layer, Kept: s.v.kept})
			names = append(names, s.l.names)
		}
	}
	text, err := p.text(out)
	if err != nil {
		return Rendering{}, fmt.Errorf("%w: %v", ErrNotRendered, err)
	}
	keyLines(text, documents, sources, names)
	return Rendering{Text: text, Sources: sources, Documents: documents}, nil
}

// keyLines sets the line of each source's key, read back from the text
// written: its documents in the order of documents, each key found by name
// from its document's root. A text that does not read back as many
// documents leaves every line 0, as does a key not found.
func keyLines(text string, documents []string, sources []Source, names [][]string) {
	dec := yaml.NewDecoder(strings.NewReader(text))
	var roots []*yaml.Node
	for {
		var n yaml.Node
		if err := dec.Decode(&n); err != nil {
			if !errors.Is(err, io.EOF) {
				return
			}
			break
		}
		if len(n.Content) != 1 {
			return
		}
		roots = append(roots, n.Content[0])
	}
	if len(roots) != len(documents) {
		return
	}
	byID := make(map[string]*yaml.Node, len(documents))
	for i, id := range documents {
		byID[id] = roots[i]
	}
	for i := range sources {
		at, line := byID[sources[i].Path.Document], 0
		for _, name := range names[i] {
			if at == nil || at.Kind != yaml.MappingNode {
				line = 0
				break
			}
			var next *yaml.Node
			for j := 0; j+1 < len(at.Content); j += 2 {
				if at.Content[j].Value == name {
					next, line = at.Content[j+1], at.Content[j].Line
					break
				}
			}
			if next == nil {
				line = 0
				break
			}
			at = next
		}
		sources[i].Line = line
	}
}

// removesDocument says whether a part's document is a named document's
// removal: its header and `$patch: delete` alone.
func removesDocument(t *table, id string) bool {
	l := t.leaves[id+"\x00$patch"]
	return l != nil && strings.TrimSpace(l.values[0].canon) == "delete"
}

// empty says whether a value holds nothing: an empty map or a null.
func empty(n *yaml.Node) bool {
	return n != nil && ((n.Kind == yaml.MappingNode && len(n.Content) == 0) || (n.Kind == yaml.ScalarNode && n.Tag == "!!null"))
}

// holdsKept says whether a value is kept or is a list that holds a kept
// value.
func holdsKept(v *value) bool {
	return v.kept || nodeHoldsKept(v.node)
}

func nodeHoldsKept(n *yaml.Node) bool {
	if n == nil {
		return false
	}
	if n.Kind == yaml.ScalarNode && n.Tag == intent.KeptTag {
		return true
	}
	for _, c := range n.Content {
		if nodeHoldsKept(c) {
			return true
		}
	}
	return false
}

// emptyList says whether a value is a list without items.
func emptyList(n *yaml.Node) bool {
	return n != nil && n.Kind == yaml.SequenceNode && len(n.Content) == 0
}

// emptyOrList says whether a value holds nothing or is a list.
func emptyOrList(n *yaml.Node) bool {
	return empty(n) || (n != nil && n.Kind == yaml.SequenceNode)
}
