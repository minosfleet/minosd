package wholeimport

import (
	"slices"

	"go.yaml.in/yaml/v3"
)

// The order of documents and of a mapping's keys says nothing to Talos, and
// a rendering's order is that of its parts: a document or a field a role
// layer holds comes after the base's. A machine whose configuration is the
// rendering's, in another order, would show every such line as moved, and
// one written from the rendering would have its lines moved. OrderNodeLike
// puts a configuration in another's order, so that what is
// written differs from the machine only where a value
// does.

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
