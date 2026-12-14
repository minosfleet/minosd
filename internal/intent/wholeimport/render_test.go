package wholeimport

import (
	"errors"
	"strings"
	"testing"
)

// Rendering the parts of a proposal that reach a machine gives it back its
// configuration, and names the part each field came from.
func TestRenderGivesEachMachineItsConfiguration(t *testing.T) {
	ms := machines()
	p, err := Propose(ms, identity)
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
		got, err := leavesOf([]string{r.Text})
		if err != nil {
			t.Fatal(err)
		}
		want, err := leavesOf([]string{m.Text})
		if err != nil {
			t.Fatal(err)
		}
		if !mapsEqual(got, want) {
			t.Errorf("%s: got %v\nwant %v", m.ID, got, want)
		}
		if len(r.Sources) != len(want) {
			t.Errorf("%s: %d sources for %d fields", m.ID, len(r.Sources), len(want))
		}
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

// TestRenderADocumentRemovedAndWrittenAgain: a narrower part writes a
// document a broader one removed; it holds only what that part sets.
func TestRenderADocumentRemovedAndWrittenAgain(t *testing.T) {
	base := "version: v1alpha1\nmachine:\n  network:\n    hostname: a\n---\napiVersion: v1alpha1\nkind: ExtensionServiceConfig\nname: nut\nenvironment:\n  - A=1\n"
	role := "apiVersion: v1alpha1\nkind: ExtensionServiceConfig\nname: nut\n$patch: delete\n"
	one := "apiVersion: v1alpha1\nkind: ExtensionServiceConfig\nname: nut\nenvironment:\n  - B=2\n"
	r, err := Render([]Layer{{"base", base}, {"role", role}, {"one", one}})
	if err != nil {
		t.Fatal(err)
	}
	want := "version: v1alpha1\nmachine:\n  network:\n    hostname: a\n---\napiVersion: v1alpha1\nkind: ExtensionServiceConfig\nname: nut\nenvironment:\n  - B=2\n"
	if r.Text != want {
		t.Errorf("text:\n%s\nwant:\n%s", r.Text, want)
	}
}
