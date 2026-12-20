package settingsmerge

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/minosfleet/minosd/internal/intent"
)

// The merge's own cases; the agent's tests (internal/agent/compare) hold
// it to Talos's patcher applying the parts in turn.
func TestMerge(t *testing.T) {
	r, err := Merge([]Part{
		{Text: "machine:\n  certSANs: [a.example]\n  sysctls:\n    a: \"1\"\n    b: \"2\"\n"},
		{Layer: "cp", Text: "machine:\n  certSANs: [b.example]\n  sysctls:\n    b: \"3\"\n---\napiVersion: v1alpha1\nkind: EthernetConfig\nname: eth0\n"},
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"b.example", "a: \"1\"", "b: \"3\"", "kind: EthernetConfig"} {
		if !strings.Contains(r.Merged, want) {
			t.Errorf("merged lacks %q:\n%s", want, r.Merged)
		}
	}
	if strings.Contains(r.Merged, "a.example") {
		t.Errorf("a narrower list did not replace the broader one whole:\n%s", r.Merged)
	}
	if !slices.Equal(r.Lists, []string{ListKey("v1alpha1", []string{"machine", "certSANs"})}) {
		t.Errorf("lists %q", r.Lists)
	}
	if got := SourceOf(r.Leaves, intent.Path{Document: "v1alpha1", Path: "machine.sysctls.b"}); got != "cp" {
		t.Errorf("source of b: %q", got)
	}
	if got := SourceOf(r.Leaves, intent.Path{Document: "v1alpha1", Path: "machine.sysctls.a"}); got != "" {
		t.Errorf("source of a: %q", got)
	}
	if !Sets(r.Leaves, intent.Path{Document: "v1alpha1", Path: "machine.sysctls.a"}) || Sets(r.Leaves, intent.Path{Document: "v1alpha1", Path: "machine.kubelet.image"}) {
		t.Error("Sets does not tell a setting's path from the base's")
	}

	// A removal of what a broader part set leaves the map, empty, in the
	// made text.
	r, err = Merge([]Part{{Text: "machine:\n  sysctls:\n    a: \"1\"\n"}, {Layer: "w", Text: "machine:\n  sysctls:\n    a: !remove\n"}})
	if err != nil || r.Made != "machine:\n  sysctls: {}\n" {
		t.Errorf("made %q (%v)", r.Made, err)
	}
	// A value under a broader scalar cannot be set.
	if _, err := Merge([]Part{{Text: "machine:\n  sysctls: x\n"}, {Layer: "w", Text: "machine:\n  sysctls:\n    a: \"1\"\n"}}); !errors.Is(err, ErrUnder) {
		t.Errorf("under a scalar: %v", err)
	}
	if _, err := Merge([]Part{{Text: "machine: [\n"}}); !errors.Is(err, ErrUnreadable) {
		t.Errorf("not YAML: %v", err)
	}
}
