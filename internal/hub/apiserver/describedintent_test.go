package apiserver

import (
	"testing"

	"github.com/minosfleet/minosd/internal/describe"
	"github.com/minosfleet/minosd/internal/link/intentanswer"
	"github.com/minosfleet/minosd/internal/store"
)

// A rendering the describe package accepts is one the store keeps.
func TestTheRenderingsBoundsAreTheStores(t *testing.T) {
	if describe.MaxIntentLayers != store.IntentLayersKept || describe.MaxIntentAnswer > store.IntentLayerTextsMax {
		t.Errorf("describe: %d layers, %d bytes; store: %d layers, %d bytes", describe.MaxIntentLayers, describe.MaxIntentAnswer, store.IntentLayersKept, store.IntentLayerTextsMax)
	}
}

// The offline bound of a rendering is the agent's read less the 4 KiB its
// answer keeps for the rest: a description the describe package accepts
// is one the hub's save takes.
func TestTheRenderingsBoundIsTheAgentsRead(t *testing.T) {
	if describe.MaxIntentAnswer+4<<10 != intentanswer.MaxBytes {
		t.Errorf("describe: %d bytes and 4 KiB; the agent reads %d", describe.MaxIntentAnswer, intentanswer.MaxBytes)
	}
}
