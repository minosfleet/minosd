package intent

import (
	"slices"
	"strings"

	"go.yaml.in/yaml/v3"
)

// The whole form of an intent: its text and layers are the machines' whole
// configuration, saved from a config import. A value that stays on the
// machine (a field Talos's own redaction changes, or the cluster's
// identity) is written as a scalar tagged KeptTag and holding nothing; the
// agent fills it from the machine. The images upgrades own are never in
// the text: the agent takes them from the machine.

// KeptTag marks a value that stays on the machine.
const KeptTag = "!kept"

// upgradeOwned are the image fields the Talos and Kubernetes upgrades own,
// per document kind, as field names from the document's top.
var upgradeOwned = map[string][][]string{
	"v1alpha1": {
		{"cluster", "apiServer", "image"},
		{"cluster", "controllerManager", "image"},
		{"cluster", "scheduler", "image"},
		{"cluster", "proxy", "image"},
		{"machine", "kubelet", "image"},
		{"machine", "install", "image"},
	},
	"KubeAPIServerConfig":         {{"image"}},
	"KubeControllerManagerConfig": {{"image"}},
	"KubeSchedulerConfig":         {{"image"}},
	"KubeProxyConfig":             {{"image"}},
	"KubeletConfig":               {{"image"}},
	// Since 1.14 the installer's image may stand in its own document.
	"UnattendedInstallConfig": {{"installer", "image"}},
}

// UpgradeOwned are the image fields upgrades own in a document of a kind
// ("" for the machine configuration), as field names from the document's
// top: the text of the whole form never holds them, and an apply takes
// them from the machine.
func UpgradeOwned(kind string) [][]string {
	var out [][]string
	for _, f := range upgradeOwned[docKind(kind)] {
		out = append(out, slices.Clone(f))
	}
	return out
}

// docKind is the key of the lists above for a document's kind.
func docKind(kind string) string {
	if kind == "" {
		return "v1alpha1"
	}
	return kind
}

// names are the field names of a path, without its list elements.
func names(segs []seg) []string {
	var out []string
	for _, s := range segs {
		if !s.list {
			out = append(out, s.name)
		}
	}
	return out
}

// match says whether names are want, "*" standing for any map key.
func match(want, names []string) bool {
	if len(want) != len(names) {
		return false
	}
	for i := range want {
		if want[i] != "*" && want[i] != names[i] {
			return false
		}
	}
	return true
}

// identityAt says whether a path is one of the cluster's identity fields
// or lies under one.
func identityAt(kind string, segs []seg) bool {
	n := names(segs)
	for _, want := range identityFields[docKind(kind)] {
		if len(n) >= len(want) && match(want, n[:len(want)]) {
			return true
		}
	}
	return false
}

// keptAt says whether a value may be written `!kept` at a path: a field
// Talos's redaction changes, or the identity.
func keptAt(kind string, segs []seg) bool {
	if identityAt(kind, segs) {
		return true
	}
	for _, want := range redactedFields[docKind(kind)] {
		if match(want, names(segs)) {
			return true
		}
	}
	return false
}

// upgradeOwnedAt says whether a path is an image field upgrades own.
func upgradeOwnedAt(kind string, segs []seg) bool {
	n := names(segs)
	for _, want := range upgradeOwned[docKind(kind)] {
		if match(want, n) {
			return true
		}
	}
	return false
}

// IsIdentity is identityAt for field names: whether a value marked KeptTag
// there is the cluster's identity rather than a secret.
func IsIdentity(document string, fieldNames []string) bool {
	kind := document
	if kind == "v1alpha1" {
		kind = ""
	}
	kind, _, _ = strings.Cut(kind, "/")
	segs := make([]seg, len(fieldNames))
	for i, n := range fieldNames {
		segs[i] = seg{name: n}
	}
	return identityAt(kind, segs)
}

// withoutKept is a copy of a document without the map entries whose value
// is tagged KeptTag.
func withoutKept(root *yaml.Node) *yaml.Node {
	c := clone(root)
	dropKept(c)
	return c
}

func dropKept(n *yaml.Node) {
	switch n.Kind {
	case yaml.MappingNode:
		for i := 0; i+1 < len(n.Content); {
			v := n.Content[i+1]
			if v.Kind == yaml.ScalarNode && v.Tag == KeptTag {
				n.Content = slices.Delete(n.Content, i, i+2)
				continue
			}
			dropKept(v)
			i += 2
		}
	case yaml.SequenceNode:
		for _, e := range n.Content {
			dropKept(e)
		}
	}
}

// A layer of the whole form may remove what a broader part sets, with
// Talos's own directive: a field,
//
//	machine:
//	  network:
//	    kubespan:
//	      $patch: delete
//
// or a named document, written with its apiVersion, kind and name and the
// directive alone. The machine configuration itself (v1alpha1), the
// cluster's identity and the images upgrades own are never removed, and
// nothing in a list element is (a list is written whole). The text of the
// intent removes nothing: a line left out of it is removed.

// wholeDeletable says whether a layer may remove the field at segs: not in
// a list element, not a key of the document's header, and no field Talos
// redacts, no identity and no image upgrades own lies at, under or above
// it.
func wholeDeletable(kind string, segs []seg) bool {
	for _, s := range segs {
		if s.list {
			return false
		}
	}
	if len(segs) == 1 && (header("")[segs[0].name] || header("x")[segs[0].name]) {
		// No document's header is removed, the machine configuration's
		// own included: what reads as a document would change.
		return false
	}
	n := names(segs)
	for _, want := range protected(kind) {
		if len(want) >= len(n) && match(want[:len(n)], n) {
			return false
		}
		if len(n) > len(want) && match(want, n[:len(want)]) {
			return false
		}
	}
	return true
}

// header are the keys of a document's header: what names it.
func header(kind string) map[string]bool {
	if kind == "" {
		return map[string]bool{"version": true}
	}
	return map[string]bool{"apiVersion": true, "kind": true, "name": true}
}

// protected are the fields of a kind a layer never removes nor replaces
// from above: those Talos redacts, the identity and the images upgrades
// own.
func protected(kind string) [][]string {
	k := docKind(kind)
	out := slices.Clone(redactedFields[k])
	out = append(out, identityFields[k]...)
	return append(out, upgradeOwned[k]...)
}

// documentRemoval checks a document of the whole form that holds the
// directive at its top: in a layer, a document's removal written with its
// header (apiVersion v1alpha1, a kind Talos knows) and the directive
// alone. The machine configuration, and a kind that holds a field Talos
// redacts, the identity or an image upgrades own, are never removed;
// anything else is refused.
func (c *checker) documentRemoval(root *yaml.Node, kind, doc string) {
	ok := c.layer && kind != "" && kind != "v1alpha1" && len(protected(kind)) == 0 && scalarAt(root, "apiVersion") == "v1alpha1"
	for i := 0; ok && i+1 < len(root.Content); i += 2 {
		k, v := root.Content[i], root.Content[i+1]
		switch {
		case k.Kind != yaml.ScalarNode || k.Tag != "!!str" || k.Anchor != "" || v.Anchor != "" || v.Kind == yaml.AliasNode:
			ok = false
		case k.Value == "$patch":
			ok = v.Kind == yaml.ScalarNode && v.Tag == "!!str" && v.Value == "delete"
		case k.Value == "apiVersion" || k.Value == "kind" || k.Value == "name":
			ok = v.Kind == yaml.ScalarNode && v.ShortTag() == "!!str" && echoable(v.Value)
		default:
			ok = false
		}
	}
	if !ok {
		c.refuse(root.Line, "$patch", ReasonPatchDirective)
		return
	}
	if len(doc) > maxDocumentBytes {
		c.refuse(root.Line, "", ReasonNotConfigDocument)
		return
	}
	// A kind Talos's loader knows: the header alone is loaded.
	head := clone(root)
	dropKey(head, "$patch")
	if _, outcome := redactedPaths(head, c.redact, &c.probes); outcome != probeOK {
		c.refuse(root.Line, "", ReasonNotConfigDocument)
		return
	}
	if c.docs[doc] {
		c.refuse(root.Line, "", ReasonDuplicateDocument)
		return
	}
	c.docs[doc] = true
	c.deletes++
}

// hasKey says whether a mapping holds the key.
func hasKey(m *yaml.Node, key string) bool {
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == key {
			return true
		}
	}
	return false
}

// withoutMarkers is a copy of a document without the entries whose value
// is the delete directive: what Talos's loader is given of a layer.
func withoutMarkers(root *yaml.Node) *yaml.Node {
	c := clone(root)
	dropMarkers(c)
	return c
}

func dropMarkers(n *yaml.Node) {
	if n.Kind != yaml.MappingNode {
		for _, e := range n.Content {
			dropMarkers(e)
		}
		return
	}
	for i := 0; i+1 < len(n.Content); {
		if deleteMarker(n.Content[i+1]) {
			n.Content = slices.Delete(n.Content, i, i+2)
			continue
		}
		dropMarkers(n.Content[i+1])
		i += 2
	}
}

// dropKey removes a key from a mapping.
func dropKey(m *yaml.Node, key string) {
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == key {
			m.Content = slices.Delete(m.Content, i, i+2)
			return
		}
	}
}

// hasControl says whether a name holds a control character: a map key, a
// kind or a name of the whole form holds none, so that no path a part
// names is read as another (the rendering joins names with NUL).
func hasControl(s string) bool {
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return true
		}
	}
	return false
}
