package wholeimport

import (
	"fmt"
	"slices"
	"strings"

	"github.com/minosfleet/minosd/internal/intent"
	"go.yaml.in/yaml/v3"
)

// A machine compared with an intent of the whole form: the configuration
// the parts that reach it render (Render) against the machine's own, read
// as a config import reads it (intent.ReadWhole: Talos's redaction, `!kept`,
// the images upgrades own left out). Both are texts of the whole form, so
// they are compared leaf by leaf, in one form; what comes out is paths and
// states, never a value.

// Difference states. A path that matches is not listed.
const (
	// Differs: the machine holds another value at the path.
	Differs = "differs"
	// Absent: the machine does not hold the path.
	Absent = "absent"
	// Extra: the machine holds the path and the rendering does not; an
	// apply of the rendering would remove it.
	Extra = "extra"
)

// Difference is a path at which a machine is not what its rendering says,
// with the part that set the path in the rendering ("" for the intent's
// text, and for Extra but where the rendering says which part takes it
// away, Rendering.TakenBy). A Path of the document alone (Path.Path "") says that
// the document is on one side only: Absent, the rendering holds it and the
// machine does not (an apply adds it); Extra, the machine holds it and the
// rendering does not (an apply removes it). Its fields are listed besides.
type Difference struct {
	Path  intent.Path
	State string
	Layer string
}

// Compare compares a rendering with a machine's configuration in the whole
// form and returns the paths that do not match, in the rendering's order
// and then the machine's.
//
//   - A value the rendering keeps matches whatever the machine holds there,
//     nothing included, in a list item too: the machine's own value is the
//     one an apply keeps.
//   - A rendering path that holds nothing (an empty map, a null) where the
//     machine holds values under it differs: an apply would remove them.
//   - Scalars are compared by their text, not their YAML tag (8080 and
//     "8080" are one value to a typed field); a list by its items, in order;
//     a map by its keys.
//   - An empty map, a null or an empty list is the same as nothing: Talos
//     writes none of them back.
//   - A path the rendering sets where the machine holds a map under it (or
//     the other way round) differs at the rendering's path; the machine's
//     paths under or above it are not listed again.
//   - A document on one side only is named as a document first (its
//     header alone included), then by its fields.
func Compare(r Rendering, machine string) ([]Difference, error) {
	out, _, err := CompareHeld(r, machine)
	return out, err
}

// CompareHeld is Compare, and held says for each difference what the
// machine holds there, in a form that is the same for the same value
// whatever its writing: the value at the path, every value under or above
// it, "" for a document and where the machine holds nothing. It is the
// machine's own text: it is digested with the cluster's key and goes
// nowhere else.
func CompareHeld(r Rendering, machine string) (out []Difference, held []string, err error) {
	want := newTable(1)
	if err := want.read(0, r.Text); err != nil {
		return nil, nil, err
	}
	have := newTable(1)
	if err := have.read(0, machine); err != nil {
		return nil, nil, err
	}
	layerOf := make(map[intent.Path]string, len(r.Sources))
	for _, s := range r.Sources {
		layerOf[s.Path] = s.Layer
	}
	// Machine paths a rendering's path already speaks for: the same path,
	// a path under it, or the one above it. Found by ancestors, so that
	// the cost grows with the depth of a path, not with the machine's size.
	covered := map[string]bool{}
	// near[key]: the machine's paths that hold a value under or above the
	// rendering's path key.
	near := map[string][]string{}
	for _, hk := range have.order {
		for a := ancestor(hk); a != ""; a = ancestor(a) {
			if want.leaves[a] != nil {
				covered[hk] = true
				if !nothing(have.leaves[hk].values[0].node) {
					near[a] = append(near[a], hk)
				}
			}
		}
	}
	for _, key := range want.order {
		for a := ancestor(key); a != ""; a = ancestor(a) {
			if h := have.leaves[a]; h != nil {
				covered[a] = true
				if !nothing(h.values[0].node) {
					near[key] = append(near[key], a)
				}
			}
		}
	}
	takenBy := func(p intent.Path) string {
		if r.TakenBy == nil {
			return ""
		}
		return r.TakenBy(p)
	}
	add := func(d Difference, h string) { out, held = append(out, d), append(held, h) }
	for _, id := range want.dorder {
		if have.docs[id] == nil {
			add(Difference{Path: intent.Path{Document: id}, State: Absent}, "")
		}
	}
	for _, id := range have.dorder {
		if want.docs[id] == nil {
			p := intent.Path{Document: id}
			add(Difference{Path: p, State: Extra, Layer: takenBy(p)}, "")
		}
	}
	for _, key := range want.order {
		w := want.leaves[key]
		p := intent.Path{Document: w.doc.id, Path: intent.RenderNames(w.names)}
		wv := w.values[0]
		var hv *value
		if h := have.leaves[key]; h != nil {
			hv = h.values[0]
			covered[key] = true
		}
		switch {
		case wv.kept:
			continue
		case near[key] != nil:
			// The machine holds a value under the path (or above it): an
			// apply of the rendering, which holds another value here or
			// nothing, would replace it.
			var b strings.Builder
			for _, hk := range near[key] {
				fmt.Fprintf(&b, "%q %q\n", hk, have.leaves[hk].values[0].canon)
			}
			add(Difference{Path: p, State: Differs, Layer: layerOf[p]}, b.String())
		case hv == nil || nothing(hv.node):
			if !nothing(wv.node) {
				add(Difference{Path: p, State: Absent, Layer: layerOf[p]}, "")
			}
		case nothing(wv.node), !sameValue(wv.node, hv.node):
			add(Difference{Path: p, State: Differs, Layer: layerOf[p]}, hv.canon)
		}
	}
	for _, key := range have.order {
		h := have.leaves[key]
		if covered[key] || nothing(h.values[0].node) {
			continue
		}
		// A document the rendering removes whole, or never had, holds its
		// paths as extra too: an apply would remove them.
		p := intent.Path{Document: h.doc.id, Path: intent.RenderNames(h.names)}
		add(Difference{Path: p, State: Extra, Layer: takenBy(p)}, h.values[0].canon)
	}
	return out, held, nil
}

// ancestor is the key of the path above a leaf's key, "" at a document's
// top (a key is the document's id and the field names, joined by NUL).
func ancestor(key string) string {
	i := strings.LastIndexByte(key, 0)
	if i < 0 || strings.IndexByte(key[:i], 0) < 0 {
		return ""
	}
	return key[:i]
}

// nothing says whether a value is the same as no value: an empty map, a
// null or an empty list.
func nothing(n *yaml.Node) bool {
	return n == nil || empty(n) || emptyList(n)
}

// void says whether a value is the same as no value all through: nothing,
// or a map whose every value is void.
func void(n *yaml.Node) bool {
	if nothing(n) {
		return true
	}
	if n.Kind != yaml.MappingNode {
		return false
	}
	for i := 0; i+1 < len(n.Content); i += 2 {
		if !void(n.Content[i+1]) {
			return false
		}
	}
	return true
}

// sameValue compares two values as a typed configuration reads them.
func sameValue(a, b *yaml.Node) bool {
	// a is the rendering's: a value it keeps matches whatever the machine
	// holds there, nothing included, in a list too.
	if a != nil && a.Kind == yaml.ScalarNode && a.Tag == intent.KeptTag {
		return true
	}
	if void(a) || void(b) {
		if void(a) && void(b) {
			return true
		}
		// A map of the rendering against nothing on the machine matches
		// when each of its values does: values it keeps, or nothing.
		if !void(a) && a.Kind == yaml.MappingNode {
			for i := 0; i+1 < len(a.Content); i += 2 {
				if !sameValue(a.Content[i+1], nil) {
					return false
				}
			}
			return true
		}
		return false
	}
	// A value the machine keeps matches only one the rendering keeps.
	if b.Kind == yaml.ScalarNode && b.Tag == intent.KeptTag {
		return false
	}
	if a.Kind != b.Kind {
		return false
	}
	switch a.Kind {
	case yaml.ScalarNode:
		return a.Value == b.Value
	case yaml.SequenceNode:
		return slices.EqualFunc(a.Content, b.Content, sameElement)
	case yaml.MappingNode:
		// A key whose value is nothing is the same as no key.
		for i := 0; i+1 < len(a.Content); i += 2 {
			if !sameValue(a.Content[i+1], valueAt(b, a.Content[i].Value)) {
				return false
			}
		}
		for i := 0; i+1 < len(b.Content); i += 2 {
			if valueAt(a, b.Content[i].Value) == nil && !void(b.Content[i+1]) {
				return false
			}
		}
		return true
	}
	return false
}

// sameElement is sameValue for two elements of a list. There an empty map
// can be the choice the element makes: Talos seals a disk's key by what
// `tpm: {}` or `nodeID: {}` names. Two elements that each hold an empty map
// under a name the other lacks are two choices, not the same nothing.
func sameElement(a, b *yaml.Node) bool {
	if a.Kind == yaml.MappingNode && b.Kind == yaml.MappingNode && choosesBeside(a, b) && choosesBeside(b, a) {
		return false
	}
	return sameValue(a, b)
}

// choosesBeside says whether a holds an empty map under a name b lacks.
func choosesBeside(a, b *yaml.Node) bool {
	for i := 0; i+1 < len(a.Content); i += 2 {
		if v := a.Content[i+1]; v.Kind == yaml.MappingNode && len(v.Content) == 0 && valueAt(b, a.Content[i].Value) == nil {
			return true
		}
	}
	return false
}

func valueAt(m *yaml.Node, key string) *yaml.Node {
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == key {
			return m.Content[i+1]
		}
	}
	return nil
}
