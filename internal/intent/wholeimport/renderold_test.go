package wholeimport

import (
	"bytes"
	"fmt"
	"strings"

	"go.yaml.in/yaml/v3"

	"github.com/minosfleet/minosd/internal/intent"
)

// renderOld and textOld are Render and part.text as they were before they
// were made linear: the reference the equivalence test holds them to.
func renderOld(layers []Layer) (Rendering, error) {
	out := newTable(1)
	docs := map[string]bool{}
	type set struct {
		l     *leaf
		v     *value
		layer string
	}
	at := map[string]*set{}
	var order []string
	ordered := map[string]bool{}
	// keptAtOrAbove says whether a value the machine keeps is set at the
	// key, or a value that holds one at a path above it.
	keptAtOrAbove := func(key string) bool {
		for k, s := range at {
			if (k == key && s.v.kept) || (strings.HasPrefix(key, k+"\x00") && holdsKept(s.v)) {
				return true
			}
		}
		return false
	}
	drop := func(match func(k string) bool) {
		for k := range at {
			if match(k) {
				delete(at, k)
			}
		}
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
				drop(func(k string) bool {
					if !strings.HasPrefix(k, id+"\x00") {
						return false
					}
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
				drop(func(k string) bool {
					return (k == parent || strings.HasPrefix(k, parent+"\x00")) && !holdsKept(at[k].v)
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
			drop(func(k string) bool {
				if k == key || !(strings.HasPrefix(k, key+"\x00") || strings.HasPrefix(key, k+"\x00")) {
					return false
				}
				if strings.HasPrefix(k, key+"\x00") && holdsKept(at[k].v) {
					keptUnder = true
					return false
				}
				return true
			})
			if keptUnder {
				if !empty(v.node) && !emptyList(v.node) && !v.kept {
					return Rendering{}, fmt.Errorf("%w: %s: a value over what the machine keeps", ErrNotRendered, layer.Name)
				}
				delete(at, key)
				continue
			}
			if !ordered[key] {
				ordered[key] = true
				order = append(order, key)
			}
			ol := &leaf{key: key, doc: out.docs[l.doc.id], names: names}
			at[key] = &set{l: ol, v: v, layer: layer.Name}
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
	text, err := p.textOld(out)
	if err != nil {
		return Rendering{}, fmt.Errorf("%w: %v", ErrNotRendered, err)
	}
	// The lines came after the linear rewrite: found the same way, so that
	// the two are compared on everything else.
	keyLines(text, documents, sources, names)
	return Rendering{Text: text, Sources: sources, Documents: documents}, nil
}

// removesDocument says whether a part's document is a named document's
// removal: its header and `$patch: delete` alone.
func (p *part) textOld(t *table) (string, error) {
	byDoc := map[string][]placed{}
	for _, pl := range p.leaves {
		byDoc[pl.l.doc.id] = append(byDoc[pl.l.doc.id], pl)
	}
	var docs []string
	for _, id := range t.dorder {
		ls := byDoc[id]
		if len(ls) == 0 && !p.docs[id] {
			continue
		}
		d := t.docs[id]
		root := &yaml.Node{Kind: yaml.MappingNode}
		for _, h := range d.header {
			c := *h
			root.Content = append(root.Content, &c)
		}
		for _, pl := range ls {
			at := root
			for k, name := range pl.l.names {
				last := k == len(pl.l.names)-1
				var next *yaml.Node
				for j := 0; j+1 < len(at.Content); j += 2 {
					if at.Content[j].Value == name {
						next = at.Content[j+1]
						break
					}
				}
				if next == nil {
					if last {
						next = cleanCopy(pl.v.node)
					} else {
						next = &yaml.Node{Kind: yaml.MappingNode}
					}
					at.Content = append(at.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: name}, next)
				} else if last || next.Kind != yaml.MappingNode {
					return "", fmt.Errorf("wholeimport: %s %s is both a value and a map", id, intent.RenderNames(pl.l.names))
				}
				at = next
			}
		}
		var b bytes.Buffer
		enc := yaml.NewEncoder(&b)
		enc.SetIndent(2)
		if err := enc.Encode(root); err != nil {
			return "", err
		}
		if err := enc.Close(); err != nil {
			return "", err
		}
		docs = append(docs, b.String())
	}
	return strings.Join(docs, "---\n"), nil
}
