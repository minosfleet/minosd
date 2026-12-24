package wholeimport

import (
	"errors"
	"maps"
	"strings"
	"testing"
)

// Rendering the parts of a proposal that reach a machine gives it back its
// configuration, and names the part each field came from.
func TestRenderGivesEachMachineItsConfiguration(t *testing.T) {
	ms := machines()
	p, err := ProposeSettings(ms)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range ms {
		var reach []Layer
		for i, part := range p.Parts {
			if part.Target.Kind == All || part.Target.Role == m.Role || part.Target.MachineID == m.ID {
				reach = append(reach, Layer{Name: string(rune('a' + i)), Text: part.Text})
			}
		}
		r, err := Render(reach)
		if err != nil {
			t.Fatal(err)
		}
		got, _, err := leavesOf([]string{r.Text})
		if err != nil {
			t.Fatal(err)
		}
		want, _, err := leavesOf([]string{m.Settings})
		if err != nil {
			t.Fatal(err)
		}
		if !maps.Equal(got, want) {
			t.Errorf("%s: got %v\nwant %v", m.ID, got, want)
		}
		if len(r.Sources) != len(want) {
			t.Errorf("%s: %d sources for %d fields", m.ID, len(r.Sources), len(want))
		}
		// Each field is on a line of its own that holds a key. A field
		// set later under a map already written is written in that map, so
		// the lines need not follow the order of the fields.
		lines := strings.Split(r.Text, "\n")
		seen := map[int]string{}
		for _, src := range r.Sources {
			if src.Line < 1 || src.Line > len(lines) || !strings.Contains(lines[src.Line-1], ":") {
				t.Errorf("%s: %s %s on line %d", m.ID, src.Path.Document, src.Path.Path, src.Line)
			} else if other, ok := seen[src.Line]; ok {
				t.Errorf("%s: %s and %s on one line, %d", m.ID, other, src.Path.Path, src.Line)
			}
			seen[src.Line] = src.Path.Path
		}
	}
}

// Each field of a rendering names the line of the text that holds its key,
// in every document, whichever part set it.
func TestRenderNamesTheLineOfEachField(t *testing.T) {
	base := "version: v1alpha1\nmachine:\n  type: worker\n  network:\n    hostname: a\n---\napiVersion: v1alpha1\nkind: TimeSyncConfig\nntp:\n  servers:\n    - a\n"
	layer := "version: v1alpha1\nmachine:\n  network:\n    hostname: b\n  token: !kept\n"
	r, err := Render([]Layer{{Text: base}, {Name: "l1", Text: layer}})
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(r.Text, "\n")
	got := map[string]string{}
	for _, src := range r.Sources {
		if src.Line < 1 || src.Line > len(lines) {
			t.Fatalf("%s on line %d of %d", src.Path.Path, src.Line, len(lines))
		}
		got[src.Path.Path] = strings.TrimSpace(lines[src.Line-1]) + " <" + src.Layer + ">"
	}
	want := map[string]string{
		"machine.type":             "type: worker <>",
		"machine.network.hostname": "hostname: b <l1>",
		"machine.token":            "token: !kept <l1>",
		"ntp.servers":              "servers: <>",
	}
	if !maps.Equal(got, want) {
		t.Errorf("got %v\nwant %v\ntext:\n%s", got, want, r.Text)
	}
}

func TestRenderRules(t *testing.T) {
	base := "version: v1alpha1\nmachine:\n  token: !kept\n  network:\n    hostname: base\n    kubespan:\n      enabled: true\n  certSANs:\n    - a\n    - b\n" +
		"---\napiVersion: v1alpha1\nkind: ExtensionServiceConfig\nname: nut-client\nenvironment:\n  - A=1\n" +
		"---\napiVersion: v1alpha1\nkind: HostnameConfig\n"
	role := "version: v1alpha1\nmachine:\n  certSANs:\n    - c\n  network:\n    kubespan:\n      $patch: delete\n" +
		"---\napiVersion: v1alpha1\nkind: ExtensionServiceConfig\nname: nut-client\n$patch: delete\n"
	one := "version: v1alpha1\nmachine:\n  network:\n    hostname: cp-1\n"
	r, err := Render([]Layer{{"base", base}, {"controlplane", role}, {"cp-1", one}})
	if err != nil {
		t.Fatal(err)
	}
	want := "version: v1alpha1\nmachine:\n  token: !kept\n  network:\n    hostname: cp-1\n  certSANs:\n    - c\n---\napiVersion: v1alpha1\nkind: HostnameConfig\n"
	if r.Text != want {
		t.Errorf("text:\n%s\nwant:\n%s", r.Text, want)
	}
	got := map[string]string{}
	for _, s := range r.Sources {
		got[s.Path.Document+" "+s.Path.Path] = s.Layer
		if s.Path.Path == "machine.token" && !s.Kept {
			t.Error("machine.token is not marked kept")
		}
	}
	for path, layer := range map[string]string{"v1alpha1 machine.token": "base", "v1alpha1 machine.network.hostname": "cp-1", "v1alpha1 machine.certSANs": "controlplane"} {
		if got[path] != layer {
			t.Errorf("%s from %q, want %q (%v)", path, got[path], layer, got)
		}
	}
	if len(got) != 3 {
		t.Errorf("sources: %v", got)
	}
	// A value replaces a map above it, and a map replaces a value.
	r, err = Render([]Layer{{"base", "version: v1alpha1\nmachine:\n  features:\n    a: 1\n    b: 2\n"}, {"l", "version: v1alpha1\nmachine:\n  features: {}\n"}})
	if err != nil || r.Text != "version: v1alpha1\nmachine:\n  features: {}\n" {
		t.Errorf("a value over a map: %q, %v", r.Text, err)
	}
	// A document removed and written again by a narrower part.
	r, err = Render([]Layer{{"base", base}, {"role", role}, {"one", "apiVersion: v1alpha1\nkind: ExtensionServiceConfig\nname: nut-client\nenvironment:\n  - B=2\n"}})
	if err != nil || !strings.Contains(r.Text, "B=2") || strings.Contains(r.Text, "A=1") {
		t.Errorf("a document written again: %q, %v", r.Text, err)
	}
	if _, err := Render([]Layer{{"base", "version: v1alpha1\nmachine:\n  network:\n    $patch: replace\n"}}); !errors.Is(err, ErrNotRendered) {
		t.Errorf("another directive: %v", err)
	}
}

// TestRenderKeepsWhatTheMachineKeepsUnderAnEmptyValue: a narrower part's
// empty map or null replaces the broader values under it but those the
// machine keeps, and then says nothing more.
func TestRenderKeepsWhatTheMachineKeepsUnderAnEmptyValue(t *testing.T) {
	base := "version: v1alpha1\nmachine:\n  type: !kept\n  token: !kept\n  network:\n    hostname: a\n  sysctls:\n    x: \"1\"\n"
	for name, tc := range map[string]struct{ layer, want string }{
		"an empty map":       {"version: v1alpha1\nmachine: {}\n", "version: v1alpha1\nmachine:\n  type: !kept\n  token: !kept\n"},
		"a null":             {"version: v1alpha1\nmachine:\n", "version: v1alpha1\nmachine:\n  type: !kept\n  token: !kept\n"},
		"nothing kept under": {"version: v1alpha1\nmachine:\n  network: {}\n", "version: v1alpha1\nmachine:\n  type: !kept\n  token: !kept\n  sysctls:\n    x: \"1\"\n  network: {}\n"},
	} {
		t.Run(name, func(t *testing.T) {
			r, err := Render([]Layer{{"base", base}, {"one", tc.layer}})
			if err != nil {
				t.Fatal(err)
			}
			if r.Text != tc.want {
				t.Errorf("text:\n%s\nwant:\n%s", r.Text, tc.want)
			}
		})
	}
}

// TestRenderNeverReplacesWhatTheMachineKeeps: a narrower value at or under
// a kept value says nothing, whatever it is.
func TestRenderNeverReplacesWhatTheMachineKeeps(t *testing.T) {
	base := "version: v1alpha1\nmachine:\n  token: !kept\n---\napiVersion: v1alpha1\nkind: KubeEtcdEncryptionConfig\nconfig: !kept\n"
	want := base
	for name, layer := range map[string]string{
		"an empty map at it": "apiVersion: v1alpha1\nkind: KubeEtcdEncryptionConfig\nconfig: {}\n",
		"a value under it":   "apiVersion: v1alpha1\nkind: KubeEtcdEncryptionConfig\nconfig:\n  foo: bar\n",
		"a null at it":       "version: v1alpha1\nmachine:\n  token:\n",
		"a removal under it": "apiVersion: v1alpha1\nkind: KubeEtcdEncryptionConfig\nconfig:\n  foo:\n    $patch: delete\n",
	} {
		t.Run(name, func(t *testing.T) {
			r, err := Render([]Layer{{"base", base}, {"one", layer}})
			if err != nil {
				t.Fatal(err)
			}
			if r.Text != want {
				t.Errorf("text:\n%s\nwant:\n%s", r.Text, want)
			}
		})
	}
}

// TestRenderKeepsAKeptValueInAList: an empty value above a list that holds
// a kept value, or over it, leaves the list; a removal leaves a kept
// value; a value other than an empty one above a kept value is not
// rendered.
func TestRenderKeepsAKeptValueInAList(t *testing.T) {
	base := "version: v1alpha1\nmachine:\n  token: !kept\n  network:\n    interfaces:\n      - interface: wg0\n        wireguard:\n          privateKey: !kept\n" +
		"---\napiVersion: v1alpha1\nkind: KubeEtcdEncryptionConfig\nconfig: !kept\n"
	for name, layer := range map[string]string{
		"an empty machine":          "version: v1alpha1\nmachine: {}\n",
		"a null network":            "version: v1alpha1\nmachine:\n  network:\n",
		"an empty network":          "version: v1alpha1\nmachine:\n  network: {}\n",
		"a null list":               "version: v1alpha1\nmachine:\n  network:\n    interfaces:\n",
		"an empty list":             "version: v1alpha1\nmachine:\n  network:\n    interfaces: []\n",
		"a removal of the field":    "apiVersion: v1alpha1\nkind: KubeEtcdEncryptionConfig\nconfig:\n  $patch: delete\n",
		"a removal of the document": "apiVersion: v1alpha1\nkind: KubeEtcdEncryptionConfig\n$patch: delete\n",
		"a removal above the list":  "version: v1alpha1\nmachine:\n  network:\n    $patch: delete\n",
	} {
		t.Run(name, func(t *testing.T) {
			r, err := Render([]Layer{{"base", base}, {"one", layer}})
			if err != nil {
				t.Fatal(err)
			}
			for _, want := range []string{"privateKey: !kept", "token: !kept", "config: !kept"} {
				if !strings.Contains(r.Text, want) {
					t.Errorf("%s is gone:\n%s", want, r.Text)
				}
			}
		})
	}
	if _, err := Render([]Layer{{"base", base}, {"one", "version: v1alpha1\nmachine: x\n"}}); !errors.Is(err, ErrNotRendered) {
		t.Errorf("a scalar over kept values: %v", err)
	}
}

// TestRenderKeptCases: what a narrower value does at, over and under a
// kept value or a list that holds one.
func TestRenderKeptCases(t *testing.T) {
	base := "version: v1alpha1\nmachine:\n  token: !kept\n  network:\n    interfaces:\n      - interface: wg0\n        wireguard:\n          privateKey: !kept\n" +
		"---\napiVersion: v1alpha1\nkind: WireguardConfig\nname: wg1\npeers:\n  - publicKey: p\n    presharedKey: !kept\n"
	for name, tc := range map[string]struct {
		layer   string
		keep    []string
		gone    []string
		refused bool
	}{
		"a value at a kept scalar":       {layer: "version: v1alpha1\nmachine:\n  token: abc\n", keep: []string{"token: !kept"}, gone: []string{"abc"}},
		"a map under a list":             {layer: "version: v1alpha1\nmachine:\n  network:\n    interfaces:\n      a: b\n", keep: []string{"privateKey: !kept"}},
		"a document removal over a list": {layer: "apiVersion: v1alpha1\nkind: WireguardConfig\nname: wg1\n$patch: delete\n", keep: []string{"presharedKey: !kept"}},
		"a list with items replaces":     {layer: "version: v1alpha1\nmachine:\n  network:\n    interfaces:\n      - interface: eth0\n", keep: []string{"interface: eth0"}, gone: []string{"wg0"}},
		"an empty list above":            {layer: "version: v1alpha1\nmachine:\n  network: []\n", keep: []string{"privateKey: !kept"}},
		"a scalar at a list":             {layer: "version: v1alpha1\nmachine:\n  network:\n    interfaces: x\n", refused: true},
	} {
		t.Run(name, func(t *testing.T) {
			r, err := Render([]Layer{{"base", base}, {"one", tc.layer}})
			if tc.refused {
				if !errors.Is(err, ErrNotRendered) {
					t.Errorf("rendered: %v\n%s", err, r.Text)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			for _, want := range tc.keep {
				if !strings.Contains(r.Text, want) {
					t.Errorf("%s is not there:\n%s", want, r.Text)
				}
			}
			for _, not := range tc.gone {
				if strings.Contains(r.Text, not) {
					t.Errorf("%s is still there:\n%s", not, r.Text)
				}
			}
		})
	}
}
