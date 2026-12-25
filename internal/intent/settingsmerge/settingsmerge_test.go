package settingsmerge

import (
	"context"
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

// ExtraAt: what a machine holds and the rendering does not is taken away
// by the part whose value is nearest above it when that value removes or
// replaces (!remove, !replace, a map with $patch, a document's $patch:
// delete); is the base's under no value or one that only states the path;
// and is given, so not extra, under any other value.
func TestExtraAt(t *testing.T) {
	r, err := Merge([]Part{
		{Text: "machine:\n  sysctls:\n    a: \"1\"\n  kubelet:\n    extraArgs: !replace\n      x: \"1\"\n  install: {}\n"},
		{Layer: "w", Text: "machine:\n  sysctls:\n    a: !remove\n  kubelet:\n    extraArgs:\n      y: \"2\"\n---\napiVersion: v1alpha1\nkind: KmsgLogConfig\nname: remote\n$patch: delete\n"},
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		doc, path, layer string
		kind             Extra
	}{
		{"v1alpha1", "machine.sysctls.a", "w", ExtraTaken},
		{"v1alpha1", "machine.sysctls.b", "", ExtraBase},
		{"v1alpha1", "machine.kubelet.extraArgs.z", "", ExtraTaken},
		{"v1alpha1", "machine.install.extraKernelArgs", "", ExtraBase},
		{"v1alpha1", "machine.network.hostname", "", ExtraBase},
		{"KmsgLogConfig/remote", "", "w", ExtraTaken},
		{"KmsgLogConfig/remote", "url", "w", ExtraTaken},
		{"v1alpha1", "", "", ExtraGiven},
		{"EthernetConfig/eth0", "", "", ExtraBase},
	} {
		layer, kind := ExtraAt(r.Leaves, intent.Path{Document: c.doc, Path: c.path})
		if layer != c.layer || kind != c.kind {
			t.Errorf("%s %s: %q %d, want %q %d", c.doc, c.path, layer, kind, c.layer, c.kind)
		}
	}
	r, err = Merge([]Part{{Text: "machine:\n  sysctls:\n    a: \"1\"\n"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, kind := ExtraAt(r.Leaves, intent.Path{Document: "v1alpha1", Path: "machine.sysctls.a.b"}); kind != ExtraGiven {
		t.Errorf("under a scalar the settings give: %d", kind)
	}
}

// A zero at the path itself is one Talos may leave out of what it writes, so
// a machine that holds another value there holds an extra one: a report that
// says so is true. Any other value, or a zero under a path, is given.
func TestExtraAtAZero(t *testing.T) {
	for value, want := range map[string]Extra{
		"0": ExtraBase, "0x0": ExtraBase, "0.0": ExtraBase, "false": ExtraBase, "0s": ExtraBase, `"0s"`: ExtraBase, `"0"`: ExtraBase,
		"1350": ExtraGiven, "true": ExtraGiven, "5s": ExtraGiven, "zero": ExtraGiven, "[]": ExtraBase, "[0]": ExtraGiven,
	} {
		r, err := Merge([]Part{{Layer: "l", Text: "apiVersion: v1alpha1\nkind: LinkConfig\nname: eth0\nmtu: " + value + "\n"}})
		if err != nil {
			t.Fatal(value, err)
		}
		if layer, kind := ExtraAt(r.Leaves, intent.Path{Document: "LinkConfig/eth0", Path: "mtu"}); kind != want || layer != "" {
			t.Errorf("mtu: %s: %q %d, want no layer and %d", value, layer, kind, want)
		}
		if _, kind := ExtraAt(r.Leaves, intent.Path{Document: "LinkConfig/eth0", Path: "mtu.x"}); kind != ExtraGiven {
			t.Errorf("under mtu: %s: %d", value, kind)
		}
	}
}

// Named gives a leaf's own path and the paths inside a map it gives; an
// empty map, a null, a made map and a document removed whole name nothing,
// and a `$patch` key is never a name.
func TestNamed(t *testing.T) {
	for name, c := range map[string]struct {
		text string
		want []string
	}{
		"a value and a list":   {"machine:\n  sysctls:\n    a: \"1\"\n  certSANs: [x]\n", []string{"machine.certSANs", "machine.sysctls.a"}},
		"a map replaced":       {"machine:\n  nodeLabels: !replace\n    pool: a\n    zone: {r: b}\n", []string{"machine.nodeLabels", "machine.nodeLabels.pool", "machine.nodeLabels.zone", "machine.nodeLabels.zone.r"}},
		"a removal":            {"machine:\n  features:\n    diskQuotaSupport: !remove\n", []string{"machine.features.diskQuotaSupport"}},
		"an empty map, a null": {"machine:\n  install: {}\n  kubelet: null\n", nil},
		"a document removed":   {"apiVersion: v1alpha1\nkind: KmsgLogConfig\nname: remote\n$patch: delete\n", nil},
		"a dotted key":         {"machine:\n  sysctls:\n    net.core.somaxconn: \"1\"\n", []string{`machine.sysctls."net.core.somaxconn"`}},
	} {
		r, err := Merge([]Part{{Text: c.text}})
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		var got []string
		for _, p := range Named(r.Leaves) {
			got = append(got, p.Path)
		}
		slices.Sort(got)
		if !slices.Equal(got, c.want) {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
	}
}

// endsLater is a context that is over once it was asked a few times.
type endsLater struct {
	context.Context
	left int
}

func (c *endsLater) Err() error {
	if c.left--; c.left < 0 {
		return context.DeadlineExceeded
	}
	return nil
}

// A merge ends with its context, also between two values of one part: a
// large part takes seconds.
func TestAMergeEndsWithItsContext(t *testing.T) {
	parts := []Part{{Text: "machine:\n  sysctls:\n    a: \"1\"\n    b: \"2\"\n    c: \"3\"\n    d: \"4\"\n"}}
	if _, err := MergeIn(&endsLater{Context: context.Background(), left: 2}, parts); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("a merge whose time is over: %v", err)
	}
	if r, err := MergeIn(&endsLater{Context: context.Background(), left: 1000}, parts); err != nil || len(r.Leaves) != 4 {
		t.Errorf("a merge in time: %v, %d values", err, len(r.Leaves))
	}
}
