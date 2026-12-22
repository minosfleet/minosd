package wholeimport

import (
	"fmt"
	"testing"

	"go.yaml.in/yaml/v3"
)

func TestCompareValuesGivesWhatEachSideHolds(t *testing.T) {
	base := "version: v1alpha1\nmachine:\n  token: !kept\n  sysctls:\n    x: \"1\"\n  time:\n    servers:\n      - a.example\n"
	layer := "version: v1alpha1\nmachine:\n  sysctls:\n    y: \"2\"\n"
	machine := "version: v1alpha1\nmachine:\n  token: !kept\n  sysctls:\n    x: \"9\"\n  time:\n    servers:\n      - a.example\n      - b.example\n" +
		"cluster:\n  network:\n    dnsDomain: x.local\n" +
		"---\napiVersion: v1alpha1\nkind: ExtensionServiceConfig\nname: e\nenvironment:\n  - A=1\n"
	r, err := Render([]Layer{{Text: base}, {Name: "ly-1", Text: layer}})
	if err != nil {
		t.Fatal(err)
	}
	vs, err := CompareValues(r, machine)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, v := range vs {
		got[v.State+" "+v.Path.Document+" "+v.Path.Path] = fmt.Sprintf("%s|%q|%q", v.Layer, v.Hub, v.Cluster)
	}
	want := map[string]string{
		"differs v1alpha1 machine.sysctls.x":         fmt.Sprintf("|%q|%q", "\"1\"\n", "\"9\"\n"),
		"absent v1alpha1 machine.sysctls.y":          fmt.Sprintf("ly-1|%q|%q", "\"2\"\n", ""),
		"differs v1alpha1 machine.time.servers":      fmt.Sprintf("|%q|%q", "- a.example\n", "- a.example\n- b.example\n"),
		"extra v1alpha1 cluster.network.dnsDomain":   fmt.Sprintf("|%q|%q", "", "x.local\n"),
		"extra ExtensionServiceConfig/e ":            fmt.Sprintf("|%q|%q", "", "apiVersion: v1alpha1\nkind: ExtensionServiceConfig\nname: e\nenvironment:\n    - A=1\n"),
		"extra ExtensionServiceConfig/e environment": fmt.Sprintf("|%q|%q", "", "- A=1\n"),
	}
	for k, w := range want {
		if got[k] != w {
			t.Errorf("%s: got %s, want %s", k, got[k], w)
		}
	}
	if len(got) != len(want) {
		t.Errorf("differences: %v", got)
	}
}

func TestCompareValuesAtTheEdges(t *testing.T) {
	one := func(t *testing.T, hub, machine, path string) Valued {
		t.Helper()
		r, err := Render([]Layer{{Text: hub}})
		if err != nil {
			t.Fatal(err)
		}
		vs, err := CompareValues(r, machine)
		if err != nil {
			t.Fatal(err)
		}
		for _, v := range vs {
			if v.Path.Path == path {
				return v
			}
		}
		t.Fatalf("no difference at %s: %+v", path, vs)
		return Valued{}
	}
	head := "version: v1alpha1\nmachine:\n  token: !kept\n"
	// A value the machine keeps inside a served value is the mark alone.
	v := one(t, head+"  certSANs:\n    - a\n", head+"  certSANs:\n    - a\n    - !kept\n", "machine.certSANs")
	if v.Cluster != "- a\n- !kept\n" {
		t.Errorf("a kept list item: %q", v.Cluster)
	}
	// The machine holds a scalar above the path: its value, at its path.
	v = one(t, head+"  sysctls:\n    a:\n      b: \"1\"\n", head+"  sysctls:\n    a: x\n", "machine.sysctls.a.b")
	if v.State != Differs || v.Cluster != "x\n" || v.ClusterAt != "machine.sysctls.a" || v.Hub != "\"1\"\n" {
		t.Errorf("a scalar above: %+v", v)
	}
	// Nothing above the path (a null, an empty list) is nothing: absent.
	v = one(t, head+"  sysctls:\n    a:\n      b: \"1\"\n", head+"  sysctls:\n    a: []\n", "machine.sysctls.a.b")
	if v.State != Absent || v.Cluster != "" || v.ClusterAt != "" {
		t.Errorf("an empty list above: %+v", v)
	}
	// A map under the rendering's scalar: the subtree.
	v = one(t, head+"  sysctls:\n    a: x\n", head+"  sysctls:\n    a:\n      b: \"1\"\n", "machine.sysctls.a")
	if v.Cluster != "b: \"1\"\n" || v.ClusterAt != "" {
		t.Errorf("a map under: %+v", v)
	}
	// A key written twice: the value Compare judged, the last.
	v = one(t, head+"  sysctls:\n    a: \"2\"\n", head+"  sysctls:\n    a: \"2\"\n    a: \"1\"\n", "machine.sysctls.a")
	if v.Cluster != "\"1\"\n" {
		t.Errorf("a key twice: %q", v.Cluster)
	}
}

// A value that is shown reads back as the value it is, whatever its texts
// start with: a person copies it from there.
func TestCompareValuesShowsATextAsItIs(t *testing.T) {
	head := "version: v1alpha1\nmachine:\n  token: !kept\n  files:\n    - path: /x\n      content: "
	for written, content := range map[string]string{
		"|\n\n        [plugins]\n          x = true": "\n[plugins]\n  x = true\n",
		"|2\n            a: 1\n            b: 2":     "    a: 1\n    b: 2\n",
		"|2\n        \tx\n        \ty":               "\tx\n\ty\n",
	} {
		r, err := Render([]Layer{{Text: head + "a\n"}})
		if err != nil {
			t.Fatal(err)
		}
		vs, err := CompareValues(r, head+written+"\n")
		if err != nil || len(vs) != 1 {
			t.Fatalf("%q: %+v, %v", content, vs, err)
		}
		var got []struct{ Path, Content string }
		if err := yaml.Unmarshal([]byte(vs[0].Cluster), &got); err != nil || len(got) != 1 || got[0].Content != content {
			t.Errorf("%q is shown as %v (%v):\n%s", content, got, err, vs[0].Cluster)
		}
	}
}
