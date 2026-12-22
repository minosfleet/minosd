package compare

import (
	"slices"
	"testing"

	"github.com/minosfleet/minosd/internal/agent/observe"
	"github.com/minosfleet/minosd/internal/intent"
)

// The digest of a machine's values is of that machine, of the key, and of
// each part of what it holds, whatever the order: another machine's digest
// of the same values never passes for its own.
func TestAValuesDigestIsOfItsMachineKeyAndValues(t *testing.T) {
	key, err := observe.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	other, err := observe.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	hs := []Held{{Document: "v1alpha1", Path: "machine.a", State: "differs", Value: "1"}, {Document: "v1alpha1", Path: "machine.b", State: "absent"}}
	d := ValuesDigest(key, "10.5.0.2", hs)
	if !intent.ReadDigestForm.MatchString(d) {
		t.Fatalf("not of the form: %q", d)
	}
	turned := slices.Clone(hs)
	slices.Reverse(turned)
	if ValuesDigest(key, "10.5.0.2", turned) != d {
		t.Error("the order changes it")
	}
	changed := func(f func(h *Held)) []Held {
		c := slices.Clone(hs)
		f(&c[0])
		return c
	}
	for name, got := range map[string]string{
		"another machine":  ValuesDigest(key, "10.5.0.3", hs),
		"another key":      ValuesDigest(other, "10.5.0.2", hs),
		"another value":    ValuesDigest(key, "10.5.0.2", changed(func(h *Held) { h.Value = "2" })),
		"another path":     ValuesDigest(key, "10.5.0.2", changed(func(h *Held) { h.Path = "machine.c" })),
		"another state":    ValuesDigest(key, "10.5.0.2", changed(func(h *Held) { h.State = "extra" })),
		"another document": ValuesDigest(key, "10.5.0.2", changed(func(h *Held) { h.Document = "X" })),
		"one fewer":        ValuesDigest(key, "10.5.0.2", hs[:1]),
	} {
		if got == d {
			t.Errorf("%s: the same digest", name)
		}
	}
}
