package intent

import (
	"slices"

	"go.yaml.in/yaml/v3"
)

// A text may remove one thing with Talos's own directive: a key of a node's
// labels or taints, written as Talos's patcher reads it,
//
//	taints:
//	  node-role.kubernetes.io/control-plane:
//	    $patch: delete
//
// Nothing else: every other directive, and this one anywhere else, is
// refused (patchDirective). Such a key becomes a removal's leaf (removal.go):
// the agent deletes it with Talos's patcher, and the comparison judges it
// met when the machine's configuration does not have it. The machine's
// configuration is all that minosd changes: whether the Node loses the
// label or the taint is Talos's and Kubernetes's (a worker may not change
// its own taints under NodeRestriction; a key the machine holds in the
// other form, machine.nodeTaints beside a KubeNodeConfig, stays).

// deletePlaces are the maps whose keys a text may remove: the node's labels
// and taints, in the KubeNodeConfig document (Talos 1.14 on) and in the
// machine configuration (before it).
var deletePlaces = []struct {
	kind  string
	names []string
}{
	{"KubeNodeConfig", []string{"labels"}},
	{"KubeNodeConfig", []string{"taints"}},
	{"v1alpha1", []string{"machine", "nodeLabels"}},
	{"v1alpha1", []string{"machine", "nodeTaints"}},
}

// deletable says whether a key at segs, in a document of the kind ("" or
// "v1alpha1" for the machine configuration), is one a text may remove: a
// key directly in one of deletePlaces, never in a list element.
func deletable(kind string, segs []seg) bool {
	if kind == "" {
		kind = "v1alpha1"
	}
	names := make([]string, 0, len(segs))
	for _, s := range segs {
		if s.list {
			return false
		}
		names = append(names, s.name)
	}
	for _, p := range deletePlaces {
		if p.kind == kind && len(names) == len(p.names)+1 && slices.Equal(names[:len(p.names)], p.names) {
			last := p.names[len(p.names)-1]
			return !((last == "labels" || last == "nodeLabels") && keptLabels[names[len(names)-1]])
		}
	}
	return false
}

// keptLabels are the labels a text never removes: the control plane's role
// label, which the agent's gates read to find the control planes (a
// removal would take it off the Node and then fail every gate).
var keptLabels = map[string]bool{"node-role.kubernetes.io/control-plane": true}

// deleteMarker says whether a value is the directive and nothing else: a
// mapping of the one plain key "$patch" with the text "delete".
func deleteMarker(v *yaml.Node) bool {
	if v.Kind != yaml.MappingNode || v.ShortTag() != "!!map" || len(v.Content) != 2 || v.Anchor != "" {
		return false
	}
	k, d := v.Content[0], v.Content[1]
	return k.Kind == yaml.ScalarNode && k.Tag == "!!str" && k.Value == "$patch" && k.Anchor == "" &&
		d.Kind == yaml.ScalarNode && d.Tag == "!!str" && d.Value == "delete" && d.Anchor == ""
}

// withoutDeletes returns a copy of a document's root with every key that
// deletable and deleteMarker take removed (a map they leave empty stays,
// empty); ok is false when there is none, and root is returned as it is. The
// copy is what Talos's loader is given: it refuses the directive outside a
// patch.
func withoutDeletes(root *yaml.Node, kind string) (out *yaml.Node, ok bool) {
	c := clone(root)
	if strip(c, kind, nil) {
		return c, true
	}
	return root, false
}

// strip removes the deletes under n, which is at segs; it says whether it
// removed any.
func strip(n *yaml.Node, kind string, segs []seg) bool {
	if n.Kind != yaml.MappingNode {
		return false
	}
	removed := false
	for i := 0; i+1 < len(n.Content); {
		k, v := n.Content[i], n.Content[i+1]
		child := append(slices.Clone(segs), seg{name: k.Value})
		if k.Kind == yaml.ScalarNode && deletable(kind, child) && deleteMarker(v) {
			n.Content = slices.Delete(n.Content, i, i+2)
			removed = true
			continue
		}
		if strip(v, kind, child) {
			removed = true
		}
		i += 2
	}
	return removed
}

func clone(n *yaml.Node) *yaml.Node {
	if n == nil {
		return nil
	}
	c := *n
	c.Content = make([]*yaml.Node, len(n.Content))
	for i, e := range n.Content {
		c.Content[i] = clone(e)
	}
	c.Alias = nil
	return &c
}

// WithoutDeletes is withoutDeletes for the validation of a text: the
// document's root with the removals of node labels and taints taken out,
// and whether any was.
func WithoutDeletes(root *yaml.Node, kind string) (*yaml.Node, bool) {
	return withoutDeletes(root, kind)
}
