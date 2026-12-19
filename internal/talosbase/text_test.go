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
				if len(d.Deletions) > 0 && !strings.Contains(string(text), ReplaceTag) && !strings.Contains(string(text), RemoveTag) && !strings.Contains(string(text), "$patch: delete") {
					t.Errorf("created on %s, %s: deletions written without a tag", made, role)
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
// document is replaced, and a !replace or !remove of what is not there
// only states it or does nothing.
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
	if _, err := Render(cp, s); err != nil {
		t.Fatalf("Render with pruning: %v", err)
	}
}

// TestCompileRefuses: what a settings text may not hold.
func TestCompileRefuses(t *testing.T) {
	for name, c := range map[string]struct {
		text string
		want error
	}{
		"tag in a list element":    {"machine:\n  network:\n    interfaces:\n      - interface: eth0\n        mtu: !replace 1500\n", ErrTagInList},
		"remove in a list element": {"machine:\n  network:\n    interfaces:\n      - interface: eth0\n        mtu: !remove\n", ErrTagInList},
		"another tag":              {"machine:\n  token: !kept\n", ErrUnknownTag},
		"a tag inside a replace":   {"machine:\n  sysctls: !replace\n    a: !remove\n", ErrUnknownTag},
		"remove with a value":      {"machine:\n  certSANs: !remove [a]\n", ErrRemoveValue},
		"not a mapping":            {"- a\n- b\n", ErrNotSettings},
		"not YAML":                 {"machine: [\n", ErrNotSettings},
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
