package wholeimport

import (
	"fmt"
	"strings"
	"testing"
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
	// A value the machine keeps is shown as the mark, never as a value.
	for _, v := range vs {
		if strings.Contains(v.Cluster, "token") {
			t.Errorf("a kept value is a difference: %+v", v)
		}
	}
}
