package intentview

import (
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/api/server"
)

// A read whose settings the hub cannot place is still proposed whole to a
// caller that named no form; one that asked for settings gets the error.
func TestAReadTheHubCannotPlaceIsProposedWhole(t *testing.T) {
	r := ImportReading{Machines: []ImportMachine{{ID: "mc-1", Role: "worker", Text: "version: v1alpha1\nmachine:\n  sysctls:\n    a: \"1\"\n", Settings: "machine: [", Contract: "1.14"}}}
	view, parts, err := ProposeImportAs("", "ci-1", "cl-1", time.Now(), r)
	if err != nil || view.Form != server.IntentFormWhole || len(parts) == 0 || view.Settings != nil {
		t.Errorf("no form named: form %q, %d parts, settings %v, %v", view.Form, len(parts), view.Settings, err)
	}
	if _, _, err := ProposeImportAs(server.IntentFormSettings, "ci-1", "cl-1", time.Now(), r); err == nil {
		t.Error("settings asked for by name were proposed from a text that is not YAML")
	}
}
