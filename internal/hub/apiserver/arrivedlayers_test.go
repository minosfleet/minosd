package apiserver

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/agent/livelist"
	"github.com/minosfleet/minosd/internal/api/server"
)

// A layer that begins to reach a machine under the same version (its Node
// got the label the layer selects by) brings differences the machine did
// not make: they are new, and not marked as changed on the machine. A
// path of a layer that reached it before is.
func TestADifferenceOfALayerThatJustReachedIsNotTheMachines(t *testing.T) {
	enc := func(es ...server.IntentPathResult) string {
		b, err := json.Marshal(es)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	now := time.Date(2026, 12, 17, 8, 0, 0, 0, time.UTC)
	marked := func(out string) map[string]bool {
		var got []server.IntentPathResult
		if err := json.Unmarshal([]byte(out), &got); err != nil {
			t.Fatal(err)
		}
		m := map[string]bool{}
		for _, e := range got {
			if e.Since == nil {
				t.Errorf("%s has no time", e.Path)
			}
			if e.ChangedOnMachine != nil && *e.ChangedOnMachine {
				m[e.Path] = true
			}
		}
		return m
	}
	base := server.IntentPathResult{Document: "v1alpha1", Path: "machine.sysctls.a", State: server.IntentDiffers}
	late := server.IntentPathResult{Document: "v1alpha1", Path: "machine.nodeAnnotations.m", State: server.IntentAbsent, LayerId: ptr("ly-late")}
	old := server.IntentPathResult{Document: "v1alpha1", Path: "machine.nodeAnnotations.o", State: server.IntentAbsent, LayerId: ptr("ly-old")}
	// The kept report counted ly-old, and named nothing.
	out, err := withSince(enc(base, late, old), "[]", true, now, arrivedLayers(`["ly-old"]`, func(string) bool { return false }))
	if err != nil {
		t.Fatal(err)
	}
	if m := marked(out); len(m) != 2 || !m[base.Path] || !m[old.Path] {
		t.Errorf("marked: %v", m)
	}
}

// The hub's own warnings are no word of the agent's list: each is read
// back as the hub's.
func TestTheHubsWordsAreNoneOfTheAgents(t *testing.T) {
	for _, w := range hubWords {
		if livelist.IsWord(string(w)) {
			t.Errorf("%s is a word of the agent's list too", w)
		}
	}
}
