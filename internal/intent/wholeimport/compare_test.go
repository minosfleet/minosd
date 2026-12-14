package wholeimport

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

func diffs(t *testing.T, parts []Layer, machine string) []string {
	t.Helper()
	r, err := Render(parts)
	if err != nil {
		t.Fatalf("Render: %v", err)
	}
	ds, err := Compare(r, machine)
	if err != nil {
		t.Fatalf("Compare: %v", err)
	}
	out := []string{}
	for _, d := range ds {
		out = append(out, fmt.Sprintf("%s %s %s %s", d.State, d.Path.Document, d.Path.Path, d.Layer))
	}
	return out
}

func TestCompareNamesOnlyWhatDoesNotMatch(t *testing.T) {
	base := "version: v1alpha1\nmachine:\n  token: !kept\n  type: !kept\n  kubelet:\n    extraArgs:\n      a: \"1\"\n  sysctls:\n    x: \"1\"\n"
	machine := "version: v1alpha1\nmachine:\n  token: !kept\n  type: !kept\n  kubelet:\n    extraArgs:\n      a: 1\n  sysctls:\n    x: \"1\"\n"
	if got := diffs(t, []Layer{{Text: base}}, machine); len(got) != 0 {
		t.Fatalf("an equal machine (a scalar's tag aside) differs: %v", got)
	}
	cases := []struct {
		name, machine string
		layers        []Layer
		want          []string
	}{
		{
			name:    "a value changed on the machine",
			machine: strings.Replace(machine, "x: \"1\"", "x: \"2\"", 1),
			want:    []string{"differs v1alpha1 machine.sysctls.x "},
		},
		{
			name:    "a value the machine lacks",
			machine: strings.Replace(machine, "  sysctls:\n    x: \"1\"\n", "", 1),
			want:    []string{"absent v1alpha1 machine.sysctls.x "},
		},
		{
			name:    "a value only the machine holds",
			machine: machine + "cluster:\n  network:\n    dnsDomain: x.local\n",
			want:    []string{"extra v1alpha1 cluster.network.dnsDomain "},
		},
		{
			name:    "a document only the machine holds",
			machine: machine + "---\napiVersion: v1alpha1\nkind: ExtensionServiceConfig\nname: e\nenvironment:\n  - A=1\n",
			want:    []string{"extra ExtensionServiceConfig/e environment "},
		},
		{
			name:    "a layer's value is named under the layer",
			machine: machine,
			layers:  []Layer{{Name: "l1", Text: "version: v1alpha1\nmachine:\n  sysctls:\n    x: \"9\"\n"}},
			want:    []string{"differs v1alpha1 machine.sysctls.x l1"},
		},
		{
			name:    "a map where the rendering has a scalar",
			machine: strings.Replace(machine, "x: \"1\"", "x:\n      y: \"1\"", 1),
			want:    []string{"differs v1alpha1 machine.sysctls.x "},
		},
		{
			name:    "a kept value the rendering does not hold is extra",
			machine: machine + "cluster:\n  secret: !kept\n",
			want:    []string{"extra v1alpha1 cluster.secret "},
		},
		{
			name:    "a list in another order",
			machine: machine + "cluster:\n  apiServer:\n    certSANs: [b, a]\n",
			layers:  []Layer{{Name: "l1", Text: "version: v1alpha1\ncluster:\n  apiServer:\n    certSANs: [a, b]\n"}},
			want:    []string{"differs v1alpha1 cluster.apiServer.certSANs l1"},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := diffs(t, append([]Layer{{Text: base}}, c.layers...), c.machine)
			if !slices.Equal(got, c.want) {
				t.Fatalf("got %q, want %q", got, c.want)
			}
		})
	}
}

func TestCompareTakesNothingAsNothing(t *testing.T) {
	// Talos writes back no empty map, null or empty list: a rendering that
	// holds one matches a machine without the path, and the other way round.
	base := "version: v1alpha1\nmachine:\n  sysctls: {}\n  certSANs: []\n  env: null\n"
	if got := diffs(t, []Layer{{Text: base}}, "version: v1alpha1\nmachine:\n  type: worker\n"); !slices.Equal(got, []string{"extra v1alpha1 machine.type "}) {
		t.Fatalf("got %q", got)
	}
	if got := diffs(t, []Layer{{Text: "version: v1alpha1\nmachine:\n  type: worker\n"}}, "version: v1alpha1\nmachine:\n  type: worker\n  sysctls: {}\n"); len(got) != 0 {
		t.Fatalf("an empty map on the machine differs: %q", got)
	}
}

func TestCompareKeepsWhatTheRenderingKeeps(t *testing.T) {
	// A kept value in the rendering matches whatever the machine holds:
	// the machine's own is the one kept.
	text := "version: v1alpha1\nmachine:\n  token: !kept\n  network:\n    interfaces:\n      - interface: eth0\n        wireguard:\n          privateKey: !kept\n"
	machine := "version: v1alpha1\nmachine:\n  token: !kept\n  network:\n    interfaces:\n      - interface: eth0\n        wireguard:\n          privateKey: !kept\n"
	if got := diffs(t, []Layer{{Text: text}}, machine); len(got) != 0 {
		t.Fatalf("got %q", got)
	}
	// A list whose kept item became a plain value differs.
	changed := strings.Replace(machine, "privateKey: !kept", "privateKey: x", 1)
	if got := diffs(t, []Layer{{Text: text}}, changed); !slices.Equal(got, []string{"differs v1alpha1 machine.network.interfaces "}) {
		t.Fatalf("got %q", got)
	}
}

func TestCompareRefusesWhatItCannotRead(t *testing.T) {
	r, err := Render([]Layer{{Text: "version: v1alpha1\nmachine:\n  type: worker\n"}})
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range []string{"- a list\n", "version: v1alpha1\nmachine: &a\n  x: 1\n", ": :"} {
		if _, err := Compare(r, m); err == nil {
			t.Errorf("Compare took %q", m)
		}
	}
}
