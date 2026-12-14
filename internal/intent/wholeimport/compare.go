package wholeimport

import (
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
// with the part that set the path in the rendering ("" for Extra, and for
// the intent's text).
type Difference struct {
	Path  intent.Path
	State string
	Layer string
}

// Compare compares a rendering with a machine's configuration in the whole
// form and returns the paths that do not match, in the rendering's order
// and then the machine's.
//
//   - A value the rendering keeps matches whatever the machine holds there:
//     the machine's own value is the one an apply keeps.
//   - Scalars are compared by their text, not their YAML tag (8080 and
//     "8080" are one value to a typed field); a list by its items, in order;
//     a map by its keys.
//   - An empty map, a null or an empty list is the same as nothing: Talos
//     writes none of them back.
//   - A path the rendering sets where the machine holds a map under it (or
//     the other way round) differs at the rendering's path; the machine's
//     paths under or above it are not listed again.
func Compare(r Rendering, machine string) ([]Difference, error) {
	want := newTable(1)
	if err := want.read(0, r.Text); err != nil {
		return nil, err
	}
	have := newTable(1)
	if err := have.read(0, machine); err != nil {
		return nil, err
	}
	layerOf := make(map[intent.Path]string, len(r.Sources))
	for _, s := range r.Sources {
		layerOf[s.Path] = s.Layer
	}
	// Machine paths a rendering's path already speaks for: the same path,
	// a path under it, or the one above it. Found by ancestors, so that
	// the cost grows with the depth of a path, not with the machine's size.
	covered := map[string]bool{}
	// near[key]: the machine holds a value under or above the rendering's
	// path key.
	near := map[string]bool{}
	for _, hk := range have.order {
		for a := ancestor(hk); a != ""; a = ancestor(a) {
			if want.leaves[a] != nil {
				covered[hk] = true
				if !nothing(have.leaves[hk].values[0].node) {
					near[a] = true
				}
			}
		}
	}
	for _, key := range want.order {
		for a := ancestor(key); a != ""; a = ancestor(a) {
			if h := have.leaves[a]; h != nil {
				covered[a] = true
				if !nothing(h.values[0].node) {
					near[key] = true
				}
			}
		}
	}
	var out []Difference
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
		case near[key] && !nothing(wv.node):
			out = append(out, Difference{Path: p, State: Differs, Layer: layerOf[p]})
		case hv == nil || nothing(hv.node):
			if !nothing(wv.node) {
				out = append(out, Difference{Path: p, State: Absent, Layer: layerOf[p]})
			}
		case nothing(wv.node):
			out = append(out, Difference{Path: p, State: Differs, Layer: layerOf[p]})
		case !sameValue(wv.node, hv.node):
			out = append(out, Difference{Path: p, State: Differs, Layer: layerOf[p]})
		}
	}
	for _, key := range have.order {
		h := have.leaves[key]
		if covered[key] || nothing(h.values[0].node) {
			continue
		}
		// A document the rendering removes whole, or never had, holds its
		// paths as extra too: an apply would remove them.
		out = append(out, Difference{Path: intent.Path{Document: h.doc.id, Path: intent.RenderNames(h.names)}, State: Extra})
	}
	return out, nil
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

// sameValue compares two values as a typed configuration reads them.
func sameValue(a, b *yaml.Node) bool {
	if nothing(a) || nothing(b) {
		return nothing(a) == nothing(b)
	}
	ak, bk := a.Kind == yaml.ScalarNode && a.Tag == intent.KeptTag, b.Kind == yaml.ScalarNode && b.Tag == intent.KeptTag
	if ak || bk {
		return ak == bk
	}
	if a.Kind != b.Kind {
		return false
	}
	switch a.Kind {
	case yaml.ScalarNode:
		return a.Value == b.Value
	case yaml.SequenceNode:
		return slices.EqualFunc(a.Content, b.Content, sameValue)
	case yaml.MappingNode:
		if len(a.Content) != len(b.Content) {
			return false
		}
		for i := 0; i+1 < len(a.Content); i += 2 {
			v := valueAt(b, a.Content[i].Value)
			if v == nil || !sameValue(a.Content[i+1], v) {
				return false
			}
		}
		return true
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
