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
