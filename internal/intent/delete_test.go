package intent

import (
	"reflect"
	"testing"
)

// The control plane's taint of Talos 1.14, removed as Talos's patcher reads
// it.
const untaint = `apiVersion: v1alpha1
kind: KubeNodeConfig
taints:
  node-role.kubernetes.io/control-plane:
    $patch: delete
`

// A text removes a node label or taint with Talos's own directive, in the
// KubeNodeConfig document and in the machine configuration: the key is a
// path of the intent, and its leaf is the removal's, as RemovalLeaf makes
// it.
func TestATextRemovesANodeLabelOrTaint(t *testing.T) {
	for _, c := range []struct {
		name, text string
		want       Removal
	}{
		{"taint 1.14", untaint, Removal{APIVersion: "v1alpha1", Kind: "KubeNodeConfig", Names: []string{"taints", "node-role.kubernetes.io/control-plane"}}},
		{"label 1.14", "apiVersion: v1alpha1\nkind: KubeNodeConfig\nlabels:\n  tier: {$patch: delete}\n", Removal{APIVersion: "v1alpha1", Kind: "KubeNodeConfig", Names: []string{"labels", "tier"}}},
		{"quoted", "apiVersion: v1alpha1\nkind: KubeNodeConfig\nlabels:\n  tier: {\"$patch\": 'delete'}\n", Removal{APIVersion: "v1alpha1", Kind: "KubeNodeConfig", Names: []string{"labels", "tier"}}},
		{"label 1.13", "machine:\n  nodeLabels:\n    tier:\n      $patch: delete\n", Removal{Names: []string{"machine", "nodeLabels", "tier"}}},
		{"taint 1.13", "machine:\n  nodeTaints:\n    dedicated: {$patch: delete}\n", Removal{Names: []string{"machine", "nodeTaints", "dedicated"}}},
	} {
		paths, refused := Check(c.text)
		if refused != nil {
			t.Errorf("%s: refused %v", c.name, refused)
			continue
		}
		want, err := RemovalLeaf(c.want)
		if err != nil {
			t.Fatal(err)
		}
		if len(paths) != 1 || paths[0] != want.Path {
			t.Errorf("%s: paths %v, want %v", c.name, paths, want.Path)
		}
		ls, err := Leaves(c.text)
		if err != nil || len(ls) != 1 || !reflect.DeepEqual(ls[0], want) {
			t.Errorf("%s: leaves %+v %v, want %+v", c.name, ls, err, want)
		}
	}
}

// Removals and values side by side keep the order of the text, and a part
// of removals and values goes through PartLeaves.
func TestRemovalsBesideValuesKeepTheirOrder(t *testing.T) {
	text := "apiVersion: v1alpha1\nkind: KubeNodeConfig\nlabels:\n  a: \"1\"\n  b: {$patch: delete}\ntaints:\n  c: {$patch: delete}\n"
	ls, err := PartLeaves(text, nil)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, l := range ls {
		got = append(got, l.Path.Path)
		if l.Remove != (l.Path.Path != "labels.a") {
			t.Errorf("%s: Remove %v", l.Path.Path, l.Remove)
		}
	}
	if !reflect.DeepEqual(got, []string{"labels.a", "labels.b", "taints.c"}) {
		t.Errorf("paths %v", got)
	}
	// A removal the hub keeps of the same key: the order of the two would
	// decide.
	if _, err := PartLeaves(text, []Removal{{APIVersion: "v1alpha1", Kind: "KubeNodeConfig", Names: []string{"taints", "c"}}}); err == nil {
		t.Error("a kept removal of a key the text removes too is taken")
	}
}

// Every other directive, and this one anywhere else, is refused as before.
func TestEveryOtherDirectiveIsRefused(t *testing.T) {
	for name, text := range map[string]string{
		"annotations":        "apiVersion: v1alpha1\nkind: KubeNodeConfig\nannotations:\n  a: {$patch: delete}\n",
		"the whole map":      "apiVersion: v1alpha1\nkind: KubeNodeConfig\ntaints:\n  $patch: delete\n",
		"the map's field":    "apiVersion: v1alpha1\nkind: KubeNodeConfig\ntaints: {$patch: delete}\n",
		"deeper":             "apiVersion: v1alpha1\nkind: KubeNodeConfig\nlabels:\n  a:\n    b: {$patch: delete}\n",
		"replace":            "apiVersion: v1alpha1\nkind: KubeNodeConfig\nlabels:\n  a: {$patch: replace}\n",
		"more beside":        "apiVersion: v1alpha1\nkind: KubeNodeConfig\nlabels:\n  a: {$patch: delete, b: c}\n",
		"other place":        "machine:\n  sysctls:\n    a: {$patch: delete}\n",
		"nodeLabels":         "machine:\n  nodeLabels:\n    $patch: delete\n",
		"in a list":          "machine:\n  certSANs:\n    - $patch: delete\n",
		"other document":     "apiVersion: v1alpha1\nkind: KubeletConfig\nlabels:\n  a: {$patch: delete}\n",
		"no apiVersion":      "kind: KubeNodeConfig\nlabels:\n  a: {$patch: delete}\n",
		"a tag of its own":   "apiVersion: v1alpha1\nkind: KubeNodeConfig\nlabels:\n  a: !foo {$patch: delete}\n",
		"a set":              "apiVersion: v1alpha1\nkind: KubeNodeConfig\nlabels:\n  a: !!set {$patch: delete}\n",
		"an anchor":          "apiVersion: v1alpha1\nkind: KubeNodeConfig\nlabels:\n  a: &x {$patch: delete}\n",
		"the role label":     "apiVersion: v1alpha1\nkind: KubeNodeConfig\nlabels:\n  node-role.kubernetes.io/control-plane: {$patch: delete}\n",
		"the old role label": "machine:\n  nodeLabels:\n    node-role.kubernetes.io/control-plane: {$patch: delete}\n",
	} {
		if _, refused := Check(text); refused == nil {
			t.Errorf("%s: taken", name)
		}
		if _, err := Leaves(text); err == nil {
			t.Errorf("%s: leaves given", name)
		}
	}
}

// What the loader gets is the document without its removals: one of
// removals alone, and one with a value beside them.
func TestWithoutDeletes(t *testing.T) {
	ls, err := Leaves("machine:\n  nodeTaints:\n    a: {$patch: delete}\n")
	if err != nil || len(ls) != 1 {
		t.Fatalf("a machine configuration of one removal: %v %v", ls, err)
	}
	ls, err = Leaves("machine:\n  nodeLabels:\n    a: {$patch: delete}\n  sysctls:\n    x: \"1\"\n")
	if err != nil || len(ls) != 2 || !ls[0].Remove || ls[1].Path.Path != "machine.sysctls.x" {
		t.Fatalf("a removal beside a value: %+v %v", ls, err)
	}
}
