package format

import (
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"

	"go.yaml.in/yaml/v3"
)

// The rewrite for Talos 1.14: the six fields of the machine configuration
// that Talos 1.14 took to the KubeNodeConfig document move there, forward
// only. Nothing else is rewritten.

// Move is one field that moved: its path in the machine configuration and
// its name in KubeNodeConfig.
type Move struct {
	From []string
	To   string
}

// Moves are the fields the rewrite moves, in the order KubeNodeConfig
// declares their new names (Talos 1.14, config/types/k8s/node.go).
var Moves = []Move{
	{[]string{"machine", "kubelet", "skipNodeRegistration"}, "skipNodeRegistration"},
	{[]string{"machine", "kubelet", "registerWithFQDN"}, "registerWithFQDN"},
	{[]string{"machine", "kubelet", "nodeIP"}, "nodeIP"},
	{[]string{"machine", "nodeLabels"}, "labels"},
	{[]string{"machine", "nodeAnnotations"}, "annotations"},
	{[]string{"machine", "nodeTaints"}, "taints"},
}

// Unmoved are the fields Talos 1.14 also refuses beside KubeNodeConfig that
// have no place in it: they are said by leaving out the control plane's
// taint, a change of meaning the rewrite does not make.
var Unmoved = [][]string{
	{"cluster", "allowSchedulingOnControlPlanes"},
	{"cluster", "allowSchedulingOnMasters"},
}

const nodeKind = "KubeNodeConfig"

func pathText(p []string) string { return strings.Join(p, ".") }

// lookup is the key and value nodes at a path of mappings, with the
// mappings on the way; nil when the path is not there.
func lookup(root *yaml.Node, path []string) (parents []*yaml.Node, key, val *yaml.Node) {
	n := root
	for i, name := range path {
		if n.Kind != yaml.MappingNode {
			return nil, nil, nil
		}
		parents = append(parents, n)
		var k, v *yaml.Node
		for j := 0; j+1 < len(n.Content); j += 2 {
			if n.Content[j].Value == name {
				k, v = n.Content[j], n.Content[j+1]
			}
		}
		if k == nil {
			return nil, nil, nil
		}
		if i == len(path)-1 {
			return parents, k, v
		}
		n = v
	}
	return nil, nil, nil
}

// aliased reports whether a node, or one under it, is an alias, carries an
// anchor, or is a merge key.
func aliased(n *yaml.Node) bool {
	if n.Kind == yaml.AliasNode || n.Anchor != "" || n.Value == "<<" || n.ShortTag() == "!!merge" {
		return true
	}
	return slices.ContainsFunc(n.Content, aliased)
}

// shared reports whether a mapping carries an anchor, is an alias, or holds
// a merge key or an alias among its values.
func shared(m *yaml.Node) bool {
	if m.Anchor != "" || m.Kind == yaml.AliasNode {
		return true
	}
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == "<<" || m.Content[i].ShortTag() == "!!merge" || m.Content[i+1].Kind == yaml.AliasNode {
			return true
		}
	}
	return false
}

// remove takes a key out of a mapping.
func remove(m, key *yaml.Node) {
	for j := 0; j+1 < len(m.Content); j += 2 {
		if m.Content[j] == key {
			m.Content = slices.Delete(m.Content, j, j+2)
			return
		}
	}
}

// keyIn is the key and value of name in a mapping, or nil.
func keyIn(m *yaml.Node, name string) (*yaml.Node, *yaml.Node) {
	for j := 0; j+1 < len(m.Content); j += 2 {
		if m.Content[j].Value == name {
			return m.Content[j], m.Content[j+1]
		}
	}
	return nil, nil
}

// commentsOf takes every comment off a node and the nodes under it, in
// order, as lines without "#".
func commentsOf(n *yaml.Node) []string {
	var out []string
	take := func(s string) {
		for _, l := range strings.Split(s, "\n") {
			l = strings.TrimSpace(l)
			if strings.HasPrefix(l, "#") {
				out = append(out, strings.TrimSpace(l[1:]))
			}
		}
	}
	take(n.HeadComment)
	take(n.LineComment)
	for _, c := range n.Content {
		out = append(out, commentsOf(c)...)
	}
	take(n.FootComment)
	n.HeadComment, n.LineComment, n.FootComment = "", "", ""
	return out
}

// hasComments reports whether a node or one under it carries a comment.
func hasComments(n *yaml.Node) bool {
	return commented(n) || slices.ContainsFunc(n.Content, hasComments)
}

// ownComments takes a node's own comments off it, not those of the nodes
// under it.
func ownComments(n *yaml.Node) []string {
	saved := n.Content
	n.Content = nil
	out := commentsOf(n)
	n.Content = saved
	return out
}

// addHead puts comment lines above a node's own.
func addHead(n *yaml.Node, lines []string) {
	if len(lines) == 0 {
		return
	}
	var b []string
	for _, l := range lines {
		b = append(b, "# "+l)
	}
	if n.HeadComment != "" {
		b = append(b, n.HeadComment)
	}
	n.HeadComment = strings.Join(b, "\n")
}

// sameData reports whether two nodes decode to the same data.
func sameData(a, b *yaml.Node) bool {
	var x, y any
	if a.Decode(&x) != nil || b.Decode(&y) != nil {
		return false
	}
	return reflect.DeepEqual(x, y)
}

// rewrite moves the fields of Moves out of the machine configuration into
// one KubeNodeConfig document: the one the text has, or a new one after
// the machine configuration.
func (f *formatter) rewrite(chunks []chunk) []chunk {
	machineAt, nodeAt := -1, -1
	for i, c := range chunks {
		if c.doc == nil || c.doc.Content[0].Kind != yaml.MappingNode {
			continue
		}
		root := c.doc.Content[0]
		_, kind := keyIn(root, "kind")
		switch {
		case kind == nil:
			machineAt = i
		case kind.Value == nodeKind:
			nodeAt = i
		}
	}
	if machineAt < 0 {
		return chunks
	}
	root := chunks[machineAt].doc.Content[0]
	for _, p := range Unmoved {
		if _, k, _ := lookup(root, p); k != nil {
			f.refuse(Refusal{Reason: ChangesMeaning, Document: "v1alpha1", Path: pathText(p), Line: k.Line,
				Message: pathText(p) + " has no place in KubeNodeConfig: on Talos 1.14 it is said by leaving out the control plane's NoSchedule taint, a change of meaning the rewrite does not make. Change it by hand"})
		}
	}
	type found struct {
		mv       Move
		parents  []*yaml.Node
		key, val *yaml.Node
	}
	var moving []found
	for _, mv := range Moves {
		parents, k, v := lookup(root, mv.From)
		if k == nil {
			continue
		}
		if aliased(k) || aliased(v) || slices.ContainsFunc(parents, shared) {
			f.refuse(Refusal{Reason: Aliased, Document: "v1alpha1", Path: pathText(mv.From), Line: k.Line,
				Message: "an anchor, an alias or a merge key stands over " + pathText(mv.From) + ": moving it would change what other places of the text read"})
			continue
		}
		if holdsTag(v) || slices.ContainsFunc(parents, tagged) {
			f.refuse(Refusal{Reason: ChangesMeaning, Document: "v1alpha1", Path: pathText(mv.From), Line: k.Line,
				Message: "a tag (!replace, !remove or !kept) stands on " + pathText(mv.From) + ", over it or in it: it says something of the place it stands at, which the rewrite does not carry over. Move the field by hand"})
			continue
		}
		moving = append(moving, found{mv, parents, k, v})
	}
	if len(moving) == 0 || len(f.refusals) > 0 {
		return chunks
	}

	var node *yaml.Node
	if nodeAt >= 0 {
		node = chunks[nodeAt].doc.Content[0]
		if tagged(node) {
			f.refuse(Refusal{Reason: ChangesMeaning, Document: nodeKind, Line: node.Line,
				Message: "the KubeNodeConfig document carries a tag: the rewrite merges nothing into it. Move the fields by hand"})
			return chunks
		}
		if shared(node) || aliased(node) {
			f.refuse(Refusal{Reason: Aliased, Document: nodeKind, Line: node.Line,
				Message: "an anchor, an alias or a merge key stands in the KubeNodeConfig document: the moved fields cannot be merged into it"})
			return chunks
		}
	} else {
		node = &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map", Content: []*yaml.Node{
			{Kind: yaml.ScalarNode, Tag: "!!str", Value: "apiVersion"}, {Kind: yaml.ScalarNode, Tag: "!!str", Value: "v1alpha1"},
			{Kind: yaml.ScalarNode, Tag: "!!str", Value: "kind"}, {Kind: yaml.ScalarNode, Tag: "!!str", Value: nodeKind},
		}}
	}

	// First every conflict, so that a refusal changes nothing.
	for _, m := range moving {
		_, have := keyIn(node, m.mv.To)
		if have == nil {
			continue
		}
		if holdsTag(have) {
			f.refuse(Refusal{Reason: ChangesMeaning, Document: "v1alpha1", Path: pathText(m.mv.From), Line: m.key.Line,
				Message: "KubeNodeConfig " + m.mv.To + " carries a tag (!replace, !remove or !kept): the rewrite merges nothing into it. Move the field by hand"})
			continue
		}
		if m.val.Kind == yaml.MappingNode && have.Kind == yaml.MappingNode && m.mv.To != "nodeIP" {
			for j := 0; j+1 < len(m.val.Content); j += 2 {
				ok, ov := m.val.Content[j], m.val.Content[j+1]
				if _, nv := keyIn(have, ok.Value); nv != nil && !sameData(ov, nv) {
					f.refuse(Refusal{Reason: ConflictingValues, Document: "v1alpha1", Path: pathText(m.mv.From) + "." + ok.Value, Line: ok.Line,
						Message: pathText(m.mv.From) + " and KubeNodeConfig " + m.mv.To + " set " + ok.Value + " to different values: say which stands, then rewrite"})
				}
			}
			continue
		}
		if !sameData(m.val, have) {
			f.refuse(Refusal{Reason: ConflictingValues, Document: "v1alpha1", Path: pathText(m.mv.From), Line: m.key.Line,
				Message: pathText(m.mv.From) + " and KubeNodeConfig " + m.mv.To + " are set to different values: say which stands, then rewrite"})
		}
	}
	if len(f.refusals) > 0 {
		return chunks
	}

	// The comments of what goes away without a place: kept above the first
	// field moved, in the order of the text.
	type orphan struct {
		line  int
		lines []string
	}
	var orphans []orphan
	var first *yaml.Node
	moved := func(path, msg string, line int) {
		f.change(Change{Kind: ChangeCommentMoved, Document: "v1alpha1", Path: path, Line: line, Message: msg})
	}
	for _, m := range moving {
		from := pathText(m.mv.From)
		hk, have := keyIn(node, m.mv.To)
		commentedHere := hasComments(m.key) || hasComments(m.val)
		remove(m.parents[len(m.parents)-1], m.key)
		switch {
		case have == nil:
			m.key.Value = m.mv.To
			m.key.Style = 0
			node.Content = append(node.Content, m.key, m.val)
			if first == nil {
				first = m.key
			}
		case m.val.Kind == yaml.MappingNode && have.Kind == yaml.MappingNode && m.mv.To != "nodeIP":
			kept := commentsOf(m.key)
			for j := 0; j+1 < len(m.val.Content); j += 2 {
				ok, ov := m.val.Content[j], m.val.Content[j+1]
				if nk, _ := keyIn(have, ok.Value); nk != nil {
					addHead(nk, append(commentsOf(ok), commentsOf(ov)...))
					f.change(Change{Kind: ChangeFieldMoved, Document: "v1alpha1", Path: from + "." + ok.Value, Line: ok.Line,
						Message: from + "." + ok.Value + " is set as in KubeNodeConfig " + m.mv.To + ": the old one goes"})
					continue
				}
				have.Content = append(have.Content, ok, ov)
			}
			kept = append(kept, ownComments(m.val)...)
			addHead(hk, kept)
			if first == nil {
				first = hk
			}
		default:
			addHead(hk, append(commentsOf(m.key), commentsOf(m.val)...))
			if first == nil {
				first = hk
			}
		}
		f.change(Change{Kind: ChangeFieldMoved, Document: "v1alpha1", Path: from, Line: m.key.Line,
			Message: from + " moves to " + m.mv.To + " of the KubeNodeConfig document"})
		if commentedHere {
			moved(from, "the comments of "+from+" move with it to KubeNodeConfig", m.key.Line)
		}
	}

	// Parents the move emptied go, from the deepest.
	emptied := map[*yaml.Node]bool{}
	for _, m := range moving {
		for d := len(m.parents) - 1; d >= 1; d-- {
			child := m.parents[d]
			if len(child.Content) > 0 || emptied[child] {
				break
			}
			parent := m.parents[d-1]
			k, _ := keyIn(parent, m.mv.From[d-1])
			if k == nil {
				break
			}
			emptied[child] = true
			orphans = append(orphans, orphan{k.Line, append(commentsOf(k), commentsOf(child)...)})
			remove(parent, k)
			where := pathText(m.mv.From[:d])
			f.change(Change{Kind: ChangeEmptiedRemoved, Document: "v1alpha1", Path: where, Line: k.Line, Message: where + " is left empty and goes"})
		}
	}
	dropMachine := len(root.Content) == 0
	if dropMachine {
		orphans = append(orphans, orphan{0, commentsOf(chunks[machineAt].doc)})
		f.change(Change{Kind: ChangeEmptiedRemoved, Document: "v1alpha1", Message: "the machine configuration's document is left empty and goes"})
	}
	if first != nil {
		slices.SortStableFunc(orphans, func(a, b orphan) int { return a.line - b.line })
		var lines []string
		for _, o := range orphans {
			lines = append(lines, o.lines...)
		}
		if len(lines) > 0 {
			moved("", fmt.Sprintf("%d comments of what is left empty move above %s in KubeNodeConfig", len(lines), first.Value), 0)
		}
		addHead(first, lines)
	}

	if nodeAt < 0 {
		f.change(Change{Kind: ChangeDocumentAdded, Document: nodeKind, Message: "a KubeNodeConfig document is added after the machine configuration"})
		doc := &yaml.Node{Kind: yaml.DocumentNode, Content: []*yaml.Node{node}}
		chunks = slices.Insert(chunks, machineAt+1, chunk{doc: doc})
	}
	if dropMachine {
		chunks = slices.Delete(chunks, machineAt, machineAt+1)
	}
	return chunks
}

// ---------------------------------------------------------------------------
// The same rewrite on plain data, for the check of the result: written apart
// from the one on the node tree, so that a fault of either shows.

func rewriteData(docs []any) ([]any, error) {
	out := slices.Clone(docs)
	var cfg, node map[string]any
	cfgAt := -1
	for i, d := range out {
		m, ok := d.(map[string]any)
		if !ok {
			continue
		}
		switch kind, _ := m["kind"].(string); kind {
		case "":
			cfg, cfgAt = m, i
		case nodeKind:
			node = m
		}
	}
	if cfg == nil {
		return out, nil
	}
	moved := false
	for _, mv := range Moves {
		parent := cfg
		for _, name := range mv.From[:len(mv.From)-1] {
			next, _ := parent[name].(map[string]any)
			if next == nil {
				parent = nil
				break
			}
			parent = next
		}
		if parent == nil {
			continue
		}
		v, ok := parent[mv.From[len(mv.From)-1]]
		if !ok {
			continue
		}
		moved = true
		if node == nil {
			node = map[string]any{"apiVersion": "v1alpha1", "kind": nodeKind}
			out = append(out, node)
		}
		delete(parent, mv.From[len(mv.From)-1])
		old, have := node[mv.To]
		vm, vIsMap := v.(map[string]any)
		om, oIsMap := old.(map[string]any)
		switch {
		case !have:
			node[mv.To] = v
		case vIsMap && oIsMap && mv.To != "nodeIP":
			for k, x := range vm {
				if y, ok := om[k]; ok && !reflect.DeepEqual(x, y) {
					return nil, fmt.Errorf("%s.%s differs from KubeNodeConfig", pathText(mv.From), k)
				}
				om[k] = x
			}
		case !reflect.DeepEqual(v, old):
			return nil, fmt.Errorf("%s differs from KubeNodeConfig", pathText(mv.From))
		}
		// Parents emptied by this move go.
		for d := len(mv.From) - 1; d >= 1; d-- {
			p := cfg
			for _, name := range mv.From[:d-1] {
				p, _ = p[name].(map[string]any)
			}
			if c, _ := p[mv.From[d-1]].(map[string]any); c != nil && len(c) == 0 {
				delete(p, mv.From[d-1])
				continue
			}
			break
		}
	}
	if !moved {
		return out, nil
	}
	if len(cfg) == 0 {
		out = slices.Delete(out, cfgAt, cfgAt+1)
	}
	if node == nil {
		return nil, errors.New("no KubeNodeConfig after a move")
	}
	return out, nil
}
