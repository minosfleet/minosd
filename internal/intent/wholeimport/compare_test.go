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
			want:    []string{"extra ExtensionServiceConfig/e  ", "extra ExtensionServiceConfig/e environment "},
		},
		{
			name:    "a document only the rendering holds",
			machine: machine,
			layers:  []Layer{{Name: "l1", Text: "apiVersion: v1alpha1\nkind: ExtensionServiceConfig\nname: e\nenvironment:\n  - A=1\n"}},
			want:    []string{"absent ExtensionServiceConfig/e  ", "absent ExtensionServiceConfig/e environment l1"},
		},
		{
			name:    "a document of its header alone only the rendering holds",
			machine: machine,
			layers:  []Layer{{Name: "l1", Text: "apiVersion: v1alpha1\nkind: TimeSyncConfig\n"}},
			want:    []string{"absent TimeSyncConfig  "},
		},
		{
			name:    "a document of its header alone only the machine holds",
			machine: machine + "---\napiVersion: v1alpha1\nkind: TimeSyncConfig\n",
			want:    []string{"extra TimeSyncConfig  "},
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
	// A kept item in a list matches whatever the machine holds there: the
	// machine's own value is the one an apply keeps.
	plain := strings.Replace(machine, "privateKey: !kept", "privateKey: x", 1)
	if got := diffs(t, []Layer{{Text: text}}, plain); len(got) != 0 {
		t.Fatalf("a kept item against a plain value: %q", got)
	}
	// A value the machine keeps where the rendering writes one differs.
	written := strings.Replace(text, "privateKey: !kept", "mtu: 1400", 1)
	if got := diffs(t, []Layer{{Text: written}}, machine); !slices.Equal(got, []string{"differs v1alpha1 machine.network.interfaces "}) {
		t.Fatalf("a written item against a kept one: %q", got)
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

// A rendering that holds nothing at a path where the machine holds values
// under it differs there: an apply would remove them. So does one a
// narrower layer clears.
func TestCompareNothingOverValuesDiffers(t *testing.T) {
	machine := "version: v1alpha1\nmachine:\n  nodeLabels:\n    a: b\n"
	for _, parts := range [][]Layer{
		{{Text: "version: v1alpha1\nmachine:\n  nodeLabels: {}\n"}},
		{{Text: "version: v1alpha1\nmachine:\n  nodeLabels: null\n"}},
		{{Text: "version: v1alpha1\nmachine:\n  nodeLabels:\n    a: b\n"}, {Name: "l1", Text: "version: v1alpha1\nmachine:\n  nodeLabels: {}\n"}},
	} {
		got := diffs(t, parts, machine)
		if len(got) != 1 || !strings.HasPrefix(got[0], "differs v1alpha1 machine.nodeLabels ") {
			t.Errorf("%q: got %q", parts[len(parts)-1].Text, got)
		}
	}
	// A list item whose key holds nothing is the same as one without it.
	text := "version: v1alpha1\nmachine:\n  network:\n    interfaces:\n      - interface: eth0\n        dhcpOptions: {}\n"
	if got := diffs(t, []Layer{{Text: text}}, "version: v1alpha1\nmachine:\n  network:\n    interfaces:\n      - interface: eth0\n"); len(got) != 0 {
		t.Errorf("an empty map in a list item: %q", got)
	}
	if got := diffs(t, []Layer{{Text: "version: v1alpha1\nmachine:\n  network:\n    interfaces:\n      - interface: eth0\n"}}, text); len(got) != 0 {
		t.Errorf("an empty map in a machine's list item: %q", got)
	}
}

// A kept item key matches a machine item without the key: the machine's
// own (absent) value is the one an apply keeps.
func TestCompareKeptMatchesAnAbsentKeyInAList(t *testing.T) {
	text := "version: v1alpha1\nmachine:\n  network:\n    interfaces:\n      - interface: wg0\n        wireguard:\n          privateKey: !kept\n"
	machine := "version: v1alpha1\nmachine:\n  network:\n    interfaces:\n      - interface: wg0\n        wireguard: {}\n"
	if got := diffs(t, []Layer{{Text: text}}, machine); len(got) != 0 {
		t.Fatalf("got %q", got)
	}
}

// A machine item holding a key whose value is nothing matches a rendering
// item without the key.
func TestCompareAnEmptyMachineMapMatches(t *testing.T) {
	text := "version: v1alpha1\nmachine:\n  network:\n    interfaces:\n      - interface: wg0\n"
	machine := "version: v1alpha1\nmachine:\n  network:\n    interfaces:\n      - interface: wg0\n        wireguard:\n          peers: []\n"
	if got := diffs(t, []Layer{{Text: text}}, machine); len(got) != 0 {
		t.Fatalf("got %q", got)
	}
}

// An empty map that is the choice an element of a list makes is no nothing
// beside another choice: a disk's key by the TPM is not one by the node's id.
func TestCompareTellsTwoChoicesOfAnElementApart(t *testing.T) {
	disk := func(key string) string {
		return "version: v1alpha1\nmachine:\n  systemDiskEncryption:\n    state:\n      provider: luks2\n      keys:\n        - slot: 0\n          " + key + "\n"
	}
	for _, c := range []struct {
		hub, machine string
		differs      bool
	}{
		{"tpm: {}", "nodeID: {}", true},
		{"nodeID: {}", "tpm: {}", true},
		{"tpm: {}", "tpm: {}", false},
		{"tpm: {}", "lockToState: null", false},
		{"nodeID: {}", "nodeID: {}\n          tpm: null", false},
	} {
		got := diffs(t, []Layer{{Text: disk(c.hub)}}, disk(c.machine))
		if (len(got) == 1 && strings.HasPrefix(got[0], "differs v1alpha1 machine.systemDiskEncryption.state.keys ")) != c.differs || len(got) > 1 {
			t.Errorf("%s against %s: %q", c.hub, c.machine, got)
		}
	}
}

// CompareHeld says beside each difference what the machine holds there: a
// value changed by hand changes what is said at a path that differs, at one
// only the machine holds, and at a value under a path the rendering sets.
func TestCompareHeldSaysTheValueOfEachDifference(t *testing.T) {
	const base = "version: v1alpha1\nmachine:\n  type: !kept\n  sysctls:\n    x: \"1\"\n"
	for name, tc := range map[string]struct{ machine, was, is string }{
		"differs":   {"version: v1alpha1\nmachine:\n  type: !kept\n  sysctls:\n    x: VALUE\n", "\"2\"", "\"3\""},
		"extra":     {"version: v1alpha1\nmachine:\n  type: !kept\n  sysctls:\n    x: \"1\"\n    y: VALUE\n", "\"2\"", "\"3\""},
		"under one": {"version: v1alpha1\nmachine:\n  type: !kept\n  sysctls:\n    x:\n      deeper: VALUE\n", "\"2\"", "\"3\""},
	} {
		t.Run(name, func(t *testing.T) {
			r, err := Render([]Layer{{Text: base}})
			if err != nil {
				t.Fatal(err)
			}
			held := func(value string) (string, string) {
				ds, hs, err := CompareHeld(r, strings.Replace(tc.machine, "VALUE", value, 1))
				if err != nil || len(ds) == 0 || len(hs) != len(ds) {
					t.Fatalf("%v with %v: %v", ds, hs, err)
				}
				return fmt.Sprint(ds), strings.Join(hs, "|")
			}
			d1, h1 := held(tc.was)
			d2, h2 := held(tc.is)
			if d1 != d2 {
				t.Fatalf("the value alone changed the differences: %s, %s", d1, d2)
			}
			if h1 == h2 {
				t.Errorf("both values are said to be %q", h1)
			}
		})
	}
}
