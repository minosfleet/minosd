package talosbase

import (
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/siderolabs/talos/pkg/machinery/config"
	"github.com/siderolabs/talos/pkg/machinery/config/configpatcher"
	"github.com/siderolabs/talos/pkg/machinery/config/machine"
)

// TestTextRoundTrip: for every fixpoint case, the difference written as one
// text and compiled back renders the live configuration, byte for byte on
// Talos's encoding of each document. The text holds no `$patch: delete`
// but for a whole document, and uses the tags where the difference
// deletes.
func TestTextRoundTrip(t *testing.T) {
	for _, made := range created {
		for _, patched := range []bool{false, true} {
			cp, w := cluster(t, made, patched)
			bundle, err := BundleOf(cp)
			if err != nil {
				t.Fatal(err)
			}
			for role, live := range map[machine.Type]config.Provider{machine.TypeControlPlane: cp, machine.TypeWorker: w} {
				in, err := InputsOf(live, made)
				if err != nil {
					t.Fatal(err)
				}
				base, err := Base(in, bundle, role)
				if err != nil {
					t.Fatal(err)
				}
				d, err := Difference(base, live)
				if err != nil {
					t.Fatal(err)
				}
				text, err := Text(d)
				if err != nil {
					t.Fatal(err)
				}
				c, err := Compile(text)
				if err != nil {
					t.Fatalf("%s %s: Compile(Text): %v", made, role, err)
				}
				r, err := Render(base, c)
				if err != nil {
					t.Fatal(err)
				}
				same, err := sameEncoding(r, live)
				if err != nil {
					t.Fatal(err)
				}
				if !same {
					t.Errorf("created on %s (patched %v), %s: the text does not render live", made, patched, role)
				}
				// Every deletion is written, as a tag or as a whole document.
				want := strings.Count(string(d.Deletions), "$patch: delete")
				got := strings.Count(string(text), ReplaceTag) + strings.Count(string(text), RemoveTag) + strings.Count(string(text), "$patch: delete")
				if got != want {
					t.Errorf("created on %s, %s: %d deletions written as %d", made, role, want, got)
				}
			}
		}
	}
}

// TestTextTags: the patched clusters' differences are written with the
// tags a person would write: the PodSecurity namespaces replaced, the
// discovery of a 1.13 cluster removed.
func TestTextTags(t *testing.T) {
	for _, c := range []struct {
		made *config.VersionContract
		want []string
	}{
		{config.TalosVersion1_13, []string{"discovery: " + RemoveTag}},
		{config.TalosVersion1_14, []string{"namespaces: " + ReplaceTag, "$patch: delete"}},
	} {
		cp, _ := cluster(t, c.made, true)
		bundle, err := BundleOf(cp)
		if err != nil {
			t.Fatal(err)
		}
		in, err := InputsOf(cp, c.made)
		if err != nil {
			t.Fatal(err)
		}
		base, err := Base(in, bundle, machine.TypeControlPlane)
		if err != nil {
			t.Fatal(err)
		}
		d, err := Difference(base, cp)
		if err != nil {
			t.Fatal(err)
		}
		text, err := Text(d)
		if err != nil {
			t.Fatal(err)
		}
		for _, w := range c.want {
			if !strings.Contains(string(text), w) {
				t.Errorf("%s: the text lacks %q", c.made, w)
			}
		}
	}
}

// TestCompileWritten: a text as a person writes it. Applied on a
// configuration that has certSANs and a sysctl, !replace gives exactly
// the new list, !remove takes the sysctl away, a list in a separate
// document is replaced, a !replace of absent labels states them and a
// !remove of an absent kubelet section does nothing.
func TestCompileWritten(t *testing.T) {
	cp, _ := cluster(t, config.TalosVersion1_14, false)
	start, err := patch(cp, "machine:\n  certSANs: [old.example]\n  sysctls:\n    net.core.somaxconn: \"4096\"\n    vm.swappiness: \"10\"\n")
	if err != nil {
		t.Fatal(err)
	}
	text := `machine:
  certSANs: !replace [new.example, 10.0.0.10]
  sysctls:
    net.core.somaxconn: !remove
  nodeLabels: !replace
    pool: db
  kubelet: !remove
---
apiVersion: v1alpha1
kind: KubeAdmissionControlConfig
name: PodSecurity
configuration:
  exemptions:
    namespaces: !replace [monitoring]
`
	s, err := Compile([]byte(text))
	if err != nil {
		t.Fatal(err)
	}
	r, err := Render(start, s)
	if err != nil {
		t.Fatal(err)
	}
	docs, _, err := documents(r)
	if err != nil {
		t.Fatal(err)
	}
	m := docs[v1alpha1ID].body["machine"].(map[string]any)
	if got := m["certSANs"]; !reflect.DeepEqual(got, []any{"new.example", "10.0.0.10"}) {
		t.Errorf("certSANs %v", got)
	}
	sys := m["sysctls"].(map[string]any)
	if _, ok := sys["net.core.somaxconn"]; ok {
		t.Error("a !remove left the sysctl")
	}
	if sys["vm.swappiness"] != "10" {
		t.Errorf("a !remove touched another sysctl: %v", sys)
	}
	if _, ok := m["kubelet"]; ok {
		t.Error("a !remove of an absent section left one")
	}
	if got := m["nodeLabels"]; !reflect.DeepEqual(got, map[string]any{"pool": "db"}) {
		t.Errorf("nodeLabels %v", got)
	}
	var ps map[string]any
	for id, d := range docs {
		if strings.HasSuffix(id, "/KubeAdmissionControlConfig/PodSecurity") {
			ps = d.body
		}
	}
	ns := ps["configuration"].(map[string]any)["exemptions"].(map[string]any)["namespaces"]
	if !reflect.DeepEqual(ns, []any{"monitoring"}) {
		t.Errorf("namespaces %v", ns)
	}
}

// TestDeletionsArePruned: without the pruning, Talos refuses the delete of
// a path the configuration does not hold (seen here directly; it lets a
// few fields such as nodeLabels pass, most not), which a !replace or
// !remove of something absent would ask for.
func TestDeletionsArePruned(t *testing.T) {
	cp, _ := cluster(t, config.TalosVersion1_14, false)
	s, err := Compile([]byte("apiVersion: v1alpha1\nkind: KubeletConfig\nextraArgs:\n  max-pods: !replace \"250\"\n  image-gc-high-threshold: !remove\n"))
	if err != nil {
		t.Fatal(err)
	}
	ps, err := s.Patches()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := configpatcher.Apply(configpatcher.WithConfig(cp), ps); err == nil {
		t.Fatal("Talos took a delete of an absent path: the pruning is not needed, revisit it")
	}
	r, err := Render(cp, s)
	if err != nil {
		t.Fatalf("Render with pruning: %v", err)
	}
	docs, _, err := documents(r)
	if err != nil {
		t.Fatal(err)
	}
	var args any
	for id, d := range docs {
		if strings.Contains(id, "/KubeletConfig/") {
			args = d.body["extraArgs"]
		}
	}
	if !reflect.DeepEqual(args, map[string]any{"max-pods": "250"}) {
		t.Errorf("extraArgs %v, want only max-pods", args)
	}
}

// TestNestedHeaderNames: a key named name, kind or apiVersion below the top
// of a document is a field like any other: compiled, pruned and written.
func TestNestedHeaderNames(t *testing.T) {
	cp, _ := cluster(t, config.TalosVersion1_14, false)
	cni, err := patch(cp, "cluster:\n  network:\n    cni:\n      name: custom\n      urls: [https://cni.example/cni.yaml]\n")
	if err != nil {
		t.Fatal(err)
	}
	s, err := Compile([]byte("cluster:\n  network:\n    cni:\n      name: !remove\n"))
	if err != nil {
		t.Fatal(err)
	}
	r, err := Render(cni, s)
	if err != nil {
		t.Fatal(err)
	}
	docs, _, err := documents(r)
	if err != nil {
		t.Fatal(err)
	}
	got := docs[v1alpha1ID].body["cluster"].(map[string]any)["network"].(map[string]any)["cni"].(map[string]any)
	if _, ok := got["name"]; ok {
		t.Errorf("a nested name kept after !remove: %v", got)
	}

	// The difference of a configuration that lost such a key, written and
	// compiled back.
	live, err := patch(cp, "apiVersion: v1alpha1\nkind: KubeAdmissionControlConfig\nname: PodSecurity\nconfiguration:\n  kind:\n    $patch: delete\n")
	if err != nil {
		t.Fatal(err)
	}
	bundle, err := BundleOf(cp)
	if err != nil {
		t.Fatal(err)
	}
	in, err := InputsOf(live, config.TalosVersion1_14)
	if err != nil {
		t.Fatal(err)
	}
	base, err := Base(in, bundle, machine.TypeControlPlane)
	if err != nil {
		t.Fatal(err)
	}
	d, err := Difference(base, live)
	if err != nil {
		t.Fatalf("Difference: %v", err)
	}
	text, err := Text(d)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(text), "kind: "+RemoveTag) {
		t.Errorf("the nested kind's removal is not in the text:\n%s", text)
	}
	c, err := Compile(text)
	if err != nil {
		t.Fatal(err)
	}
	back, err := Render(base, c)
	if err != nil {
		t.Fatal(err)
	}
	if same, err := sameEncoding(back, live); err != nil || !same {
		t.Errorf("the text does not render live (%v)", err)
	}
}

// TestTextRefusesWholeAndStated: a document deleted whole and stated again
// has no text; Text says so instead of writing one Compile refuses.
func TestTextRefusesWholeAndStated(t *testing.T) {
	h := "apiVersion: v1alpha1\nkind: KubeAdmissionControlConfig\nname: PodSecurity\n"
	_, err := Text(Settings{Deletions: []byte(h + "$patch: delete\n"), Sets: []byte(h + "configuration: {}\n")})
	if !errors.Is(err, ErrRepeated) {
		t.Errorf("%v, want ErrRepeated", err)
	}
}

// TestCompileTakes: valid texts a person may write.
func TestCompileTakes(t *testing.T) {
	for name, text := range map[string]string{
		"ending with ---":  "machine:\n  certSANs: [a.example]\n---\n",
		"a core tag":       "machine:\n  nodeLabels:\n    zone: !!str 1\n",
		"a named document": "apiVersion: v1alpha1\nkind: KubeletConfig\n---\napiVersion: v1alpha1\nkind: KubeAdmissionControlConfig\nname: PodSecurity\n",
	} {
		if _, err := Compile([]byte(text)); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// TestCompileRefuses: what a settings text may not hold.
func TestCompileRefuses(t *testing.T) {
	for name, c := range map[string]struct {
		text string
		want error
	}{
		"tag in a list element":     {"machine:\n  network:\n    interfaces:\n      - interface: eth0\n        mtu: !replace 1500\n", ErrTagInList},
		"remove in a list element":  {"machine:\n  network:\n    interfaces:\n      - interface: eth0\n        mtu: !remove\n", ErrTagInList},
		"another tag":               {"machine:\n  token: !keep\n", ErrUnknownTag},
		"a tag inside a replace":    {"machine:\n  sysctls: !replace\n    a: !remove\n", ErrUnknownTag},
		"remove with a value":       {"machine:\n  certSANs: !remove [a]\n", ErrRemoveValue},
		"not a mapping":             {"- a\n- b\n", ErrNotSettings},
		"not YAML":                  {"machine: [\n", ErrNotSettings},
		"a tag on a key":            {"machine:\n  !replace certSANs: [a]\n", ErrUnknownTag},
		"a tag on a document":       {"--- !replace\nmachine:\n  certSANs: [a]\n", ErrUnknownTag},
		"a tag on a header":         {"apiVersion: v1alpha1\nkind: !replace KubeletConfig\n", ErrUnknownTag},
		"a removed header":          {"apiVersion: v1alpha1\nkind: KubeAdmissionControlConfig\nname: !remove\n", ErrUnknownTag},
		"a tag through a handle":    {"%TAG !e! tag:example.com,2000:\n---\nmachine:\n  certSANs: !e!replace [a]\n", ErrUnknownTag},
		"binary":                    {"machine:\n  certSANs: [!!binary aGVsbG8=]\n", ErrUnknownTag},
		"an alias":                  {"machine:\n  certSANs: &s !replace [a]\ncluster:\n  apiServer:\n    certSANs: *s\n", ErrNotPlain},
		"a merge key":               {"machine:\n  nodeLabels:\n    <<: {a: b}\n", ErrNotPlain},
		"a key twice":               {"machine:\n  certSANs: !remove\n  certSANs: [x]\n", ErrRepeated},
		"an empty kind is v1alpha1": {"machine:\n  certSANs: [a]\n---\nkind: \"\"\nmachine:\n  certSANs: !replace [b]\n", ErrRepeated},
		"a header that is a list":   {"apiVersion: v1alpha1\nkind: [a]\n", ErrNotSettings},
		"a document twice":          {"machine:\n  certSANs: [a]\n---\nmachine:\n  certSANs: !replace [b]\n", ErrRepeated},
	} {
		if _, err := Compile([]byte(c.text)); !errors.Is(err, c.want) {
			t.Errorf("%s: %v, want %v", name, err, c.want)
		}
	}
}

// patch applies a plain Talos patch text to a configuration.
func patch(c config.Provider, text string) (config.Provider, error) {
	p, err := configpatcher.LoadPatch([]byte(text))
	if err != nil {
		return nil, err
	}
	out, err := configpatcher.Apply(configpatcher.WithConfig(c), []configpatcher.Patch{p})
	if err != nil {
		return nil, err
	}
	return out.Config()
}

// TestKeptTag: !kept is the marker in the patches and back; it is an
// empty value of a mapping only, and the marker is never written bare.
func TestKeptTag(t *testing.T) {
	s, err := Compile([]byte("machine:\n  registries:\n    config:\n      r.example:\n        auth:\n          password: !kept\n"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(s.Sets), Marker) {
		t.Fatalf("the patches lack the marker:\n%s", s.Sets)
	}
	text, err := Text(s)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(text), "password: "+KeptTag) || strings.Contains(string(text), Marker) {
		t.Errorf("Text:\n%s", text)
	}
	for name, text := range map[string]string{
		"a value beside it":  "machine:\n  token: !kept x\n",
		"a map":              "machine:\n  token: !kept {a: b}\n",
		"a list element":     "machine:\n  certSANs: [!kept ]\n",
		"the marker bare":    "machine:\n  token: REDACTED\n",
		"the marker in list": "machine:\n  certSANs: [REDACTED]\n",
		"a header":           "apiVersion: v1alpha1\nkind: SideroLinkConfig\nname: !kept\n",
	} {
		if _, err := Compile([]byte(text)); err == nil {
			t.Errorf("%s: compiled", name)
		}
	}
}

// TestHeaderOnlyDocumentIsKept: a document of its header alone states
// that the machine holds it with Talos's defaults. Compile keeps it in the
// values, Text writes it again, and the render adds it to a base that
// lacks it; the machine configuration's empty document gives nothing.
func TestHeaderOnlyDocumentIsKept(t *testing.T) {
	cp, _ := cluster(t, config.TalosVersion1_14, false)
	text := "machine:\n  sysctls:\n    vm.swappiness: \"10\"\n---\napiVersion: v1alpha1\nkind: EthernetConfig\nname: eth0\n"
	s, err := Compile([]byte(text))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(s.Sets), "kind: EthernetConfig") {
		t.Fatalf("Compile dropped the document of its header alone:\n%s", s.Sets)
	}
	back, err := Text(s)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(back), "kind: EthernetConfig") || !strings.Contains(string(back), "name: eth0") {
		t.Fatalf("Text dropped the document of its header alone:\n%s", back)
	}
	r, err := Render(cp, s)
	if err != nil {
		t.Fatal(err)
	}
	docs, _, err := documents(r)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := docs["v1alpha1/EthernetConfig/eth0"]; !ok {
		t.Errorf("the render lacks the document of its header alone: %v", keysOf(docs))
	}
	empty, err := Compile([]byte("{}\n"))
	if err != nil {
		t.Fatal(err)
	}
	if !empty.Empty() {
		t.Errorf("an empty machine configuration gave settings: %+v", empty)
	}
}

func keysOf(m map[string]doc) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	return out
}

// Split gives a document's removals and its values, with a stand-in for
// what the machine keeps, wherever it stands.
func TestSplitStandsInForWhatTheMachineKeeps(t *testing.T) {
	for _, tc := range []struct{ name, text, removes, values string }{
		{"kept beside a value", "machine:\n  a: !kept\n  b: 1\n", "", "machine:\n    a: \"for a\"\n    b: 1\n"},
		{"kept in a list's element", "machine:\n  a:\n    - b: !kept\n      c: 1\n", "", "machine:\n    a:\n        - b: \"for b\"\n          c: 1\n"},
		{"kept alone in a map", "machine:\n  a:\n    k: !kept\n  b: !remove\n", "machine:\n    b:\n        $patch: delete\n", "machine:\n    a:\n        k: \"for k\"\n"},
		{"a list replaced", "machine:\n  a: !replace [x]\n", "machine:\n    a:\n        $patch: delete\n", "machine:\n    a: [x]\n"},
		{"a header alone", "apiVersion: v1alpha1\nkind: A\n", "", "apiVersion: v1alpha1\nkind: A\n"},
		{"a document removed", "apiVersion: v1alpha1\nkind: A\n$patch: delete\n", "apiVersion: v1alpha1\nkind: A\n$patch: delete\n", ""},
	} {
		docs, err := decodeNodes([]byte(tc.text))
		if err != nil {
			t.Fatal(err)
		}
		before, _ := encodeNodes(docs)
		removes, values, err := Split(docs[0], func(key string) string { return "for " + key })
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		got := ""
		if values != nil {
			b, err := MarshalKeepingText(values)
			if err != nil {
				t.Fatal(err)
			}
			got = string(b)
		}
		if string(removes) != tc.removes || got != tc.values {
			t.Errorf("%s: removes %q, values %q", tc.name, removes, got)
		}
		if after, _ := encodeNodes(docs); string(after) != string(before) {
			t.Errorf("%s: the document changed: %s", tc.name, after)
		}
	}
}
