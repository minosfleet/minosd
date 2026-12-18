package apiserver

import (
	"testing"

	"github.com/minosfleet/minosd/internal/describe"
	"github.com/minosfleet/minosd/internal/store"
)

// A rendering the describe package accepts is one the store keeps.
func TestTheRenderingsBoundsAreTheStores(t *testing.T) {
	if describe.MaxIntentLayers != store.IntentLayersKept || describe.MaxIntentText > store.IntentLayerTextsMax {
		t.Errorf("describe: %d layers, %d bytes; store: %d layers, %d bytes", describe.MaxIntentLayers, describe.MaxIntentText, store.IntentLayersKept, store.IntentLayerTextsMax)
	}
}
