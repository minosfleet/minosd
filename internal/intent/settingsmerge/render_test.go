package settingsmerge

import (
	"testing"

	"github.com/minosfleet/minosd/internal/talosbase"
)

// Only a difference exactly at a path where a narrower list replaced a
// broader one is taken: not one above it, under it, beside it, nor a
// document only one side holds.
func TestOnlyAListReplacedWholeIsAccepted(t *testing.T) {
	lists := []string{ListKey("v1alpha1", []string{"machine", "certSANs"})}
	at := func(names ...string) talosbase.Diff {
		return talosbase.Diff{ID: "v1alpha1", Kind: "v1alpha1", Names: names}
	}
	if !accepted(lists, at("machine", "certSANs")) {
		t.Error("the list's own path is not taken")
	}
	for name, d := range map[string]talosbase.Diff{
		"above":    at("machine"),
		"under":    at("machine", "certSANs", "x"),
		"beside":   at("machine", "certSANsX"),
		"document": {ID: "v1alpha1", Kind: "v1alpha1", Only: "+"},
		"another":  {ID: "v1alpha1/KubeNodeConfig/<nil>", Kind: "KubeNodeConfig", Names: []string{"machine", "certSANs"}},
	} {
		if accepted(lists, d) {
			t.Errorf("%s is taken", name)
		}
	}
}
