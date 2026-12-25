// Package settingsmerge merges the settings texts of an intent's parts
// that reach one machine (talosbase's form: Talos patches with !replace,
// !remove and !kept), broader first, into one settings text. The agent
// renders a machine from that text over Talos's base; the hub holds a
// proposal and a report to the same merge, so that the two cannot read
// the parts otherwise.
//
// The merge has no types: the agent holds its result to Talos's patcher
// applying the parts one after another, and refuses a machine where the
// two differ elsewhere than at a list a narrower part replaced whole.
package settingsmerge

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"

	"github.com/minosfleet/minosd/internal/intent"
	"github.com/minosfleet/minosd/internal/talosbase"
)

// ErrUnreadable says that a part is not a settings text the merge reads:
// not YAML documents of mappings, or a document whose header differs from
// a broader part's for the same document.
var ErrUnreadable = errors.New("settingsmerge: a part is not a settings text the merge reads")

// ErrUnder says that a narrower part sets a value under a broader value it
// cannot be set in (a scalar, a list, !kept, a map that holds `$patch`, a
// document removed whole).
var ErrUnder = errors.New("settingsmerge: a narrower setting is under a broader value it cannot be set in")

// Part is the settings text of one part that reaches the machine, and the
// part's layer id ("" for the intent's own text).
type Part struct {
	Layer string
	Text  string
}

// Result is what Merge gives: the merged text; the made text (the maps a
// narrower !remove emptied, each `{}`, applied after the merged text); the
// values of the merged text with the part that set each; and the paths
// (ListKey) where a narrower list replaced a broader one whole and is the
// value merged; and the ids of the documents the parts name, a document
// of its header alone included.
type Result struct {
	Merged, Made string
	Leaves       []Leaf
	Lists        []string
	Documents    []string
}

// Node is the leaf's value as merged.
func (l Leaf) Node() *yaml.Node { return l.node }

// Made says the leaf is a map a narrower !remove emptied.
func (l Leaf) Made() bool { return l.made }

// Empty says the leaf is an empty map or a null: it only states its path
// and gives no value, under it or at it.
func (l Leaf) Empty() bool { return l.empty }

// Valued are the leaves that give a value: none that is Empty. A path
// under an empty map is the base's, as ExtraAt reads it.
func Valued(leaves []Leaf) []Leaf {
	var out []Leaf
	for _, l := range leaves {
		if !l.empty {
			out = append(out, l)
		}
	}
	return out
}

// ValueAt is the value at key in the mapping m; nil when m is not a
// mapping or holds no such key.
func ValueAt(m *yaml.Node, key string) *yaml.Node { return valueAt(m, key) }

// Leaf is one value of the merged settings: the document's id
// ("v1alpha1", the kind, or "kind/name"), the field names from its top
// (["$patch"] for a document removed whole), and the part that set it.
type Leaf struct {
	Document string
	Names    []string
	Layer    string
	node     *yaml.Node
	key      string
	// inside says the value was set inside a broader one replaced whole
	// (setUnder): it is written there, not on its own.
	inside bool
	// empty says the value is an empty map or a null (noValue): it only
	// states the path, and gives way to any other value.
	empty bool
	// made says the value is a map a broader part made and a narrower
	// !remove emptied: Talos's patcher leaves it there, empty. It is
	// written in the made text, not in the merged one (a map that holds
	// only removals gives no value in Compile). It is empty too.
	made bool
}

// Merge merges the settings texts of the parts that reach a machine,
// broader first, into one settings text: what applying them one after
// another with talosctl gives, but that a narrower list replaces a broader
// one whole where talosctl appends it.
//
// A value is a scalar, a list (an empty one too), a tagged value
// (!replace, !remove, !kept) or a map that holds `$patch`; maps merge key
// by key. An empty map, an empty string or a null, none of them tagged,
// changes nothing: it is kept only where no other part holds a value at
// its path, under it or above it (there it states the path, as a document
// that holds only `installer: {}` states the document), and a later value
// at or under it replaces it. A document of its header alone states the
// document.
//
// A narrower part's value replaces what a broader part holds at its path
// and under it. A narrower !remove of a value a broader part set leaves
// the map that held it in place, empty, as Talos's patcher does applying
// the parts in turn (the made text). Under a broader map replaced whole
// (!replace) it is set inside that map, which keeps its other keys and
// stays replaced: a narrower !remove takes the key out of it, a narrower
// !replace is set there untagged. Under a broader !remove a narrower value
// makes the path a map replaced whole that holds it alone, and a narrower
// !remove changes nothing. Under any other broader value, and for a
// `$patch` under a replaced map, it gives ErrUnder. A document removed
// whole (`$patch: delete` at its top) is one value at the document.
func Merge(parts []Part) (Result, error) { return MergeIn(context.Background(), parts) }

// MergeIn is Merge that ends with the context's error once ctx is over. The
// time of a merge grows with the square of the values: 20,000 take some 10 s.
func MergeIn(ctx context.Context, parts []Part) (_ Result, err error) {
	defer func() {
		if recover() != nil {
			err = ErrUnreadable
		}
	}()
	var lists []string
	listOver := map[string]bool{}
	type docOf struct {
		id     string
		header []*yaml.Node
	}
	var docs []*docOf
	byID := map[string]*docOf{}
	var have []Leaf
	for _, p := range parts {
		ds, err := documents(p.Text)
		if err != nil {
			return Result{}, ErrUnreadable
		}
		for _, d := range ds {
			id, header := DocID(d)
			if old := byID[id]; old == nil {
				byID[id] = &docOf{id: id, header: header}
				docs = append(docs, byID[id])
			} else if !sameHeader(old.header, header) {
				return Result{}, ErrUnreadable
			}
			var add []Leaf
			for i := 0; i+1 < len(d.Content); i += 2 {
				k, v := d.Content[i], d.Content[i+1]
				if isHeaderKey(k.Value) && d.Kind == yaml.MappingNode && valueAt(d, "kind") != nil {
					continue
				}
				if k.Value == "$patch" {
					add = append(add, Leaf{Document: id, Names: []string{k.Value}, node: v, key: id})
					continue
				}
				add = leavesOf(add, id, []string{k.Value}, v)
			}
			for _, l := range add {
				if err := ctx.Err(); err != nil {
					return Result{}, err
				}
				l.Layer = p.Layer
				if l.empty {
					// An empty map or a null changes nothing held.
					if slices.ContainsFunc(have, func(h Leaf) bool {
						return h.key == l.key || strings.HasPrefix(h.key, l.key+"\x00") || strings.HasPrefix(l.key, h.key+"\x00")
					}) {
						continue
					}
					have = append(have, l)
					continue
				}
				// A narrower value replaces what a broader part held at
				// the path and under it, and an empty value above it. A
				// removal of what a broader part made leaves the map it
				// was in, empty, as Talos's patcher does: the parent of
				// the path when a value was at it or under it, or the
				// empty map above it (a null above it makes no map).
				var made [][]string
				if isRemoval(l.node) {
					for _, h := range have {
						switch {
						case (h.key == l.key || strings.HasPrefix(h.key, l.key+"\x00")) && !isRemoval(h.node):
							if len(l.Names) > 1 {
								made = append(made, l.Names[:len(l.Names)-1])
							}
						case isEmptyMap(h.node) && strings.HasPrefix(l.key, h.key+"\x00"):
							made = append(made, h.Names)
						}
					}
				}
				kept := have[:0]
				delete(listOver, l.key)
				for _, h := range have {
					if h.key == l.key && isList(h.node) && isList(l.node) {
						listOver[l.key] = true
					}
					if h.key == l.key || strings.HasPrefix(h.key, l.key+"\x00") || h.empty && strings.HasPrefix(l.key, h.key+"\x00") {
						continue
					}
					kept = append(kept, h)
				}
				have = kept
				// Above it, it is set inside the nearest broader value.
				above := -1
				for i, h := range have {
					if strings.HasPrefix(l.key, h.key+"\x00") && (above < 0 || len(h.key) > len(have[above].key)) {
						above = i
					}
				}
				if above >= 0 {
					over, err := setUnder(have[above], l)
					if err != nil {
						return Result{}, err
					}
					if over {
						listOver[l.key] = true
					}
					if isRemoval(l.node) {
						// Nothing is written: the key is out of the map.
						continue
					}
					l.inside = true
				}
				// A made map is left out where the merge already holds it
				// or a value under it: the result is the same (an empty map
				// merged into a map changes nothing, and a made map at a
				// path is dropped by any removal that would make it again),
				// the text is shorter.
				for _, names := range made {
					key := l.Document + "\x00" + strings.Join(names, "\x00")
					if slices.ContainsFunc(have, func(h Leaf) bool {
						return h.key == key || strings.HasPrefix(h.key, key+"\x00") && !isRemoval(h.node)
					}) {
						continue
					}
					have = append(have, Leaf{Document: l.Document, Names: names, Layer: l.Layer,
						node: &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}, key: key, empty: true, made: true})
				}
				have = append(have, l)
			}
		}
	}
	var out, madeOut []*yaml.Node
	for _, d := range docs {
		root := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
		root.Content = append(root.Content, d.header...)
		madeRoot := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
		madeRoot.Content = append(madeRoot.Content, d.header...)
		for _, l := range have {
			switch {
			case l.Document != d.id || l.inside:
			case l.made:
				putAt(madeRoot, l.Names, l.node)
			default:
				putAt(root, l.Names, l.node)
			}
		}
		out = append(out, root)
		if len(madeRoot.Content) > len(d.header) {
			madeOut = append(madeOut, madeRoot)
		}
	}
	merged, err := encodeSettings(out)
	if err != nil {
		return Result{}, err
	}
	made, err := encodeSettings(madeOut)
	if err != nil {
		return Result{}, err
	}
	// A list replaced whole stays so only while a list of a narrower part
	// is the value at its path: every later value at the path clears the
	// mark, and one above it drops the leaf.
	for _, h := range have {
		if listOver[h.key] {
			lists = append(lists, ListKey(listID(byID[h.Document].header, h.Document), h.Names))
		}
	}
	ids := make([]string, 0, len(docs))
	for _, d := range docs {
		ids = append(ids, d.id)
	}
	return Result{Merged: merged, Made: made, Leaves: have, Lists: lists, Documents: ids}, nil
}

// encodeSettings writes documents as one settings text.
func encodeSettings(docs []*yaml.Node) (string, error) {
	var b bytes.Buffer
	for i, d := range docs {
		if i > 0 {
			b.WriteString("---\n")
		}
		talosbase.KeepText(d)
		enc := yaml.NewEncoder(&b)
		enc.SetIndent(2)
		if err := enc.Encode(d); err != nil {
			return "", ErrUnreadable
		}
		if err := enc.Close(); err != nil {
			return "", ErrUnreadable
		}
	}
	return b.String(), nil
}

// documents are the documents of a settings text, each a mapping.
func documents(text string) ([]*yaml.Node, error) {
	var out []*yaml.Node
	dec := yaml.NewDecoder(strings.NewReader(text))
	for {
		var d yaml.Node
		err := dec.Decode(&d)
		if errors.Is(err, io.EOF) {
			return out, nil
		}
		if err != nil || d.Kind != yaml.DocumentNode || len(d.Content) != 1 || d.Content[0].Kind != yaml.MappingNode {
			return nil, ErrUnreadable
		}
		out = append(out, d.Content[0])
	}
}

func isHeaderKey(k string) bool { return k == "apiVersion" || k == "kind" || k == "name" }

// DocID is a settings document's id as a Path names it, and its
// header: none for the machine configuration (a document without a kind).
func DocID(d *yaml.Node) (string, []*yaml.Node) {
	kind := valueAt(d, "kind")
	if kind == nil || kind.Value == "" {
		return "v1alpha1", nil
	}
	var header []*yaml.Node
	for i := 0; i+1 < len(d.Content); i += 2 {
		if isHeaderKey(d.Content[i].Value) {
			header = append(header, d.Content[i], d.Content[i+1])
		}
	}
	id := kind.Value
	if name := valueAt(d, "name"); name != nil && name.Value != "" {
		id += "/" + name.Value
	}
	return id, header
}

func sameHeader(a, b []*yaml.Node) bool {
	if len(a) != len(b) {
		return false
	}
	for i := 0; i+1 < len(a); i += 2 {
		v := valueAtPairs(b, a[i].Value)
		if v == nil || v.Value != a[i+1].Value {
			return false
		}
	}
	return true
}

func valueAtPairs(pairs []*yaml.Node, key string) *yaml.Node {
	for i := 0; i+1 < len(pairs); i += 2 {
		if pairs[i].Value == key {
			return pairs[i+1]
		}
	}
	return nil
}

func valueAt(m *yaml.Node, key string) *yaml.Node {
	if m == nil || m.Kind != yaml.MappingNode {
		return nil
	}
	return valueAtPairs(m.Content, key)
}

// leavesOf adds the values under v, at names, to out: a map that is
// not a value itself is walked key by key.
func leavesOf(out []Leaf, id string, names []string, v *yaml.Node) []Leaf {
	if v.Kind == yaml.MappingNode && len(v.Content) > 0 && (v.Tag == "" || v.Tag == "!!map") && valueAt(v, "$patch") == nil {
		for i := 0; i+1 < len(v.Content); i += 2 {
			out = leavesOf(out, id, append(slices.Clone(names), v.Content[i].Value), v.Content[i+1])
		}
		return out
	}
	return append(out, Leaf{Document: id, Names: names, node: v, key: id + "\x00" + strings.Join(names, "\x00"), empty: noValue(v)})
}

// noValue says whether v is an empty map, an empty string or a null, none
// tagged: no value of Talos's patcher's merge over a field of a value
// type. A list, empty or not, is a value: it replaces a list whole. Where
// a field is of another type, the cross-check of renderSettings refuses
// what the merge would get wrong.
func noValue(v *yaml.Node) bool {
	switch v.Kind {
	case yaml.MappingNode:
		return (v.Tag == "" || v.Tag == "!!map") && len(v.Content) == 0
	case yaml.ScalarNode:
		return v.Tag == "!!null" || v.Tag == "!!str" && v.Value == ""
	}
	return false
}

// isEmptyMap says whether n is an empty map, untagged.
func isEmptyMap(n *yaml.Node) bool {
	return n.Kind == yaml.MappingNode && (n.Tag == "" || n.Tag == "!!map") && len(n.Content) == 0
}

func isRemoval(n *yaml.Node) bool { return n.Kind == yaml.ScalarNode && n.Tag == talosbase.RemoveTag }

// isList says whether n is a list that is merged (untagged): Talos's
// patcher appends such a list to one already there, where the merge
// takes it whole.
func isList(n *yaml.Node) bool {
	return n.Kind == yaml.SequenceNode && (n.Tag == "" || n.Tag == "!!seq")
}

// listID is a document's id of the merge as talosbase.Diff has it:
// "v1alpha1", or "apiVersion/kind/name".
func listID(header []*yaml.Node, id string) string {
	if id == "v1alpha1" {
		return id
	}
	var version, kind, name any
	if v := valueAtPairs(header, "apiVersion"); v != nil {
		version = v.Value
	}
	if k := valueAtPairs(header, "kind"); k != nil {
		kind = k.Value
	}
	if n := valueAtPairs(header, "name"); n != nil {
		name = n.Value
	}
	return fmt.Sprintf("%v/%v/%v", version, kind, name)
}

// setUnder sets l, a narrower value, inside h, the broader value above its
// path: inside a map replaced whole (or a plain map set inside one), or in
// place of a !remove as a map replaced whole that holds it alone. Inside a
// replaced map a !remove takes the key out and a !replace is set untagged
// (Talos takes no tag inside a replaced value). Nodes are changed in
// place, so that a value set inside one set inside h is changed where it
// is written.
// over says that a list of l replaced a list there.
func setUnder(h Leaf, l Leaf) (over bool, err error) {
	n := h.node
	if len(h.Names) == 1 && h.Names[0] == "$patch" || len(l.Names) <= len(h.Names) {
		return false, ErrUnder
	}
	// A directive inside a replaced value is not Talos's to read there.
	if valueAt(l.node, "$patch") != nil {
		return false, ErrUnder
	}
	switch {
	case isRemoval(n):
		if isRemoval(l.node) {
			return false, nil
		}
		*n = yaml.Node{Kind: yaml.MappingNode, Tag: talosbase.ReplaceTag}
	case n.Kind == yaml.MappingNode && n.Tag == talosbase.ReplaceTag:
	case h.inside && n.Kind == yaml.MappingNode && (n.Tag == "" || n.Tag == "!!map"):
	default:
		return false, ErrUnder
	}
	rel := l.Names[len(h.Names):]
	if isRemoval(l.node) {
		return false, removeInside(n, rel)
	}
	list := isList(l.node)
	if l.node.Tag == talosbase.ReplaceTag {
		switch l.node.Kind {
		case yaml.MappingNode:
			l.node.Tag = "!!map"
		case yaml.SequenceNode:
			l.node.Tag = "!!seq"
		default:
			return false, ErrUnder
		}
	}
	return setInside(n, rel, l.node, list)
}

// removeInside takes the field names out from under m, a map; a path that
// is not there is already out. A value on the way that is not a plain map
// cannot be taken from.
func removeInside(m *yaml.Node, names []string) error {
	for i, k := range names {
		if m.Kind != yaml.MappingNode || valueAt(m, "$patch") != nil {
			return ErrUnder
		}
		at := -1
		for j := 0; j+1 < len(m.Content); j += 2 {
			if m.Content[j].Value == k {
				at = j
				break
			}
		}
		if at < 0 {
			return nil
		}
		if i == len(names)-1 {
			m.Content = slices.Delete(m.Content, at, at+2)
			return nil
		}
		m = m.Content[at+1]
	}
	return ErrUnder
}

// setInside sets v at the field names under m, a map, replacing what is
// there and making the maps on the way; a value on the way that is not a
// plain map or one replaced whole, or one that holds `$patch`, cannot hold
// it.
// over says that a list v (list) replaced a list there.
func setInside(m *yaml.Node, names []string, v *yaml.Node, list bool) (over bool, err error) {
	for i, k := range names {
		if m.Kind != yaml.MappingNode || !(m.Tag == "" || m.Tag == "!!map" || m.Tag == talosbase.ReplaceTag) || valueAt(m, "$patch") != nil {
			return false, ErrUnder
		}
		at := -1
		for j := 0; j+1 < len(m.Content); j += 2 {
			if m.Content[j].Value == k {
				at = j
				break
			}
		}
		if i == len(names)-1 {
			if at >= 0 {
				over = list && isList(m.Content[at+1])
				m.Content[at+1] = v
			} else {
				m.Content = append(m.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: k}, v)
			}
			return over, nil
		}
		if at < 0 {
			next := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
			m.Content = append(m.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: k}, next)
			m = next
			continue
		}
		m = m.Content[at+1]
	}
	return false, ErrUnder
}

// putAt puts v at the path of field names under root, making the
// mappings on the way.
func putAt(root *yaml.Node, names []string, v *yaml.Node) {
	at := root
	for i, k := range names {
		next := valueAt(at, k)
		if i == len(names)-1 {
			at.Content = append(at.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: k}, v)
			return
		}
		if next == nil {
			next = &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
			at.Content = append(at.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: k}, next)
		}
		at = next
	}
}

// SourceOf is the part that set a rendering's path: the one whose merged
// value is nearest at the path or above it; "" when the base gives it (or
// the text).
func SourceOf(leaves []Leaf, p intent.Path) string {
	source, depth := "", -1
	for _, l := range leaves {
		if l.Document != p.Document {
			continue
		}
		if len(l.Names) == 1 && l.Names[0] == "$patch" {
			continue
		}
		lp := intent.RenderNames(l.Names)
		// A map a removal emptied gives only itself: what is under it is
		// the base's or another part's.
		if l.made && p.Path != lp {
			continue
		}
		if (p.Path == lp || strings.HasPrefix(p.Path, lp+".") || strings.HasPrefix(p.Path, lp+"[")) && len(l.Names) > depth {
			source, depth = l.Layer, len(l.Names)
		}
	}
	return source
}

// ListKey names a path of a document by the document's id (as
// talosbase.Diff has it) and its field names.
func ListKey(id string, names []string) string {
	return id + "\x00" + strings.Join(names, "\x00")
}

// Sets says whether a value of the merged settings gives the path p of a
// rendering: a leaf at the path or above it, a map a removal emptied only
// at itself. A path no leaf gives is the base's.
func Sets(leaves []Leaf, p intent.Path) bool {
	for _, l := range leaves {
		if l.Document != p.Document || len(l.Names) == 1 && l.Names[0] == "$patch" {
			continue
		}
		lp := intent.RenderNames(l.Names)
		if l.made && p.Path != lp {
			continue
		}
		if p.Path == lp || strings.HasPrefix(p.Path, lp+".") || strings.HasPrefix(p.Path, lp+"[") {
			return true
		}
	}
	return false
}

// What the settings say of a path or a document a machine holds and its
// rendering does not (an extra one, which an apply takes away).
type Extra int

const (
	// ExtraBase: no value of the settings is at the path or above it, or
	// only one that states the path (an empty map, a null, a map a removal
	// emptied), or a zero or an empty list at the path itself, which Talos
	// does not write for many of its fields: the base does not hold it either, and an
	// apply puts Talos's default back.
	ExtraBase Extra = iota
	// ExtraTaken: the nearest value at the path or above it takes it away:
	// a !remove, a value replaced whole (!replace), a map that holds
	// `$patch`, or the document's `$patch: delete`. The layer is the part
	// that set that value.
	ExtraTaken
	// ExtraGiven: a value of the settings gives the path, so a rendering
	// holds it: a report that names it extra is not true.
	ExtraGiven
)

// ExtraAt says what the settings say of p, a path or a document (p.Path
// "") a machine holds and the rendering does not, and which part takes it
// away. A value set inside one replaced whole is that value's: the
// broader replaced value is the one looked at.
func ExtraAt(leaves []Leaf, p intent.Path) (layer string, kind Extra) {
	var near *Leaf
	depth := -1
	for i := range leaves {
		l := &leaves[i]
		if l.Document != p.Document || l.inside {
			continue
		}
		if len(l.Names) == 1 && l.Names[0] == "$patch" {
			// A document's directive is above every path of it.
			if depth < 0 {
				near, depth = l, 0
			}
			continue
		}
		if p.Path == "" {
			// A field names the document, which the rendering holds.
			return "", ExtraGiven
		}
		lp := intent.RenderNames(l.Names)
		if l.made && p.Path != lp {
			continue
		}
		if (p.Path == lp || strings.HasPrefix(p.Path, lp+".") || strings.HasPrefix(p.Path, lp+"[")) && len(l.Names) > depth {
			near, depth = l, len(l.Names)
		}
	}
	switch {
	case near == nil:
		return "", ExtraBase
	case len(near.Names) == 1 && near.Names[0] == "$patch":
		if near.node.Kind == yaml.ScalarNode && near.node.Value == "delete" {
			return near.Layer, ExtraTaken
		}
		return "", ExtraGiven
	case isRemoval(near.node) || near.node.Tag == talosbase.ReplaceTag ||
		near.node.Kind == yaml.MappingNode && valueAt(near.node, "$patch") != nil:
		return near.Layer, ExtraTaken
	case near.empty, isZero(near.node) && intent.RenderNames(near.Names) == p.Path:
		return "", ExtraBase
	}
	return "", ExtraGiven
}

// isZero says whether n is a number that is zero, a false, a duration of
// nothing or an empty list, untagged: a value many of Talos's fields leave out when their
// configuration is written, as if it were not given.
func isZero(n *yaml.Node) bool {
	if n.Kind == yaml.SequenceNode {
		return n.Tag == "!!seq" && len(n.Content) == 0
	}
	if n.Kind != yaml.ScalarNode {
		return false
	}
	switch n.Tag {
	case "!!bool":
		var b bool
		return n.Decode(&b) == nil && !b
	case "!!int", "!!float":
		var f float64
		return n.Decode(&f) == nil && f == 0
	case "!!str":
		d, err := time.ParseDuration(n.Value)
		return err == nil && d == 0
	}
	return false
}

// Named are the paths the leaves name themselves, in their documents: each
// leaf's own path, and under a map it gives (one replaced whole), the
// paths of that map's values, a list's own path only. A leaf that only
// states its path (an empty map, a null) or a map a removal emptied names
// nothing, nor does a document removed whole: what is under them is the
// base's. These are the only paths a reader of the leaves can tell are
// the settings', with nothing taken from elsewhere.
func Named(leaves []Leaf) []intent.Path {
	var out []intent.Path
	var walk func(doc string, names []string, n *yaml.Node)
	walk = func(doc string, names []string, n *yaml.Node) {
		out = append(out, intent.Path{Document: doc, Path: intent.RenderNames(names)})
		if n == nil || n.Kind != yaml.MappingNode {
			return
		}
		for i := 0; i+1 < len(n.Content); i += 2 {
			k := n.Content[i]
			if k.Kind != yaml.ScalarNode || k.Value == "$patch" {
				continue
			}
			walk(doc, append(slices.Clone(names), k.Value), n.Content[i+1])
		}
	}
	for _, l := range leaves {
		if l.empty || l.made || len(l.Names) == 1 && l.Names[0] == "$patch" {
			continue
		}
		walk(l.Document, l.Names, l.node)
	}
	return out
}
