package intent

import (
	"slices"
	"testing"
)

// A path is read back to the field names render wrote it from, its list
// elements left out; anything render does not write is refused.
func TestWholeLeafReadsWhatRenderWrites(t *testing.T) {
	for _, segs := range [][]seg{
		{{name: "machine"}, {name: "nodeLabels"}, {name: "node.kubernetes.io/role"}},
		{{name: "machine"}, {name: "network"}, {name: "interfaces"}, {index: 3, list: true}, {name: "mtu"}},
		{{name: "a"}, {name: `q"uote d`}, {index: 0, list: true}, {index: 12, list: true}},
		{{name: "labels"}, {name: "[x]"}},
	} {
		text := render(segs)
		l, ok := WholeLeaf(Path{Document: "KubeNodeConfig/n1", Path: text}, true)
		if !ok {
			t.Fatalf("%s: not read", text)
		}
		var want []string
		for _, s := range segs {
			if !s.list {
				want = append(want, s.name)
			}
		}
		if !slices.Equal(l.Names, want) || l.Kind != "KubeNodeConfig" || l.Name != "n1" || !l.Remove {
			t.Errorf("%s: read as %q %s/%s, want %q", text, l.Names, l.Kind, l.Name, want)
		}
	}
	if l, ok := WholeLeaf(Path{Document: "v1alpha1", Path: "machine.sysctls"}, false); !ok || l.Kind != "" || len(l.Names) != 2 {
		t.Errorf("the machine configuration's path: %+v %v", l, ok)
	}
	// The document alone: the kind's leaf, with no field names.
	if l, ok := WholeLeaf(Path{Document: "ExtensionServiceConfig/e"}, true); !ok || l.Kind != "ExtensionServiceConfig" || l.Name != "e" || len(l.Names) != 0 || !l.Remove {
		t.Errorf("a document alone: %+v %v", l, ok)
	}
	for _, bad := range []string{".a", "a..b", "a.", "a[x]", `"open`, "a[]", "[0]"} {
		if _, ok := WholeLeaf(Path{Document: "v1alpha1", Path: bad}, false); ok {
			t.Errorf("%q was read", bad)
		}
	}
	if _, ok := WholeLeaf(Path{Document: "/n", Path: "a"}, false); ok {
		t.Error("a document without a kind was read")
	}
}
