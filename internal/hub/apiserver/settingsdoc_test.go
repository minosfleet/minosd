package apiserver

import (
	"encoding/json"
	"fmt"
	"runtime"
	"testing"

	"github.com/minosfleet/minosd/internal/api/server"
	intent "github.com/minosfleet/minosd/internal/intent/intentview"
	"github.com/minosfleet/minosd/internal/link/content"
	"github.com/minosfleet/minosd/internal/link/linkv1alpha1"
)

// labelsView: machines, each with n settings of its own label value (63
// bytes), the paths of machine m starting at first(m).
func labelsView(machines, n int, first func(m int) int) View {
	var objects []*linkv1alpha1.ObservedObject
	for m := range machines {
		fields := make([]*linkv1alpha1.ObservedField, n)
		for i := range n {
			fields[i] = settingField(fmt.Sprintf("machine.nodeLabels{=k%05d}", first(m)+i), "label", clearValue(fmt.Sprintf("%063d", m*n+i)))
		}
		objects = append(objects, &linkv1alpha1.ObservedObject{Machine: fmt.Sprintf("10.%d.%d.%d", m>>16&255, m>>8&255, m&255), Kind: "settings/v1alpha1", Fields: fields})
	}
	return View{Objects: objects}
}

// TestTheWorstSettingsDocumentFitsTheHub: the settings document the hub
// stores for the worst report inside the bounds (every machine of a view
// with the most settings an object holds, 4096 paths in all, each value
// in clear and its own) stays small, and making it allocates a fraction
// of what the chart gives the hub.
func TestTheWorstSettingsDocumentFitsTheHub(t *testing.T) {
	const chartMemory = 256 << 20
	per := content.MaxSettingsFields
	v := labelsView(MaxViewMachines, per, func(m int) int { return (m % (maxSettingsKept / per)) * per })
	// Checked as the link checks it, chunk by chunk.
	for i := 0; i < len(v.Objects); i += 32 {
		if err := content.Check(v.Objects[i:min(i+32, len(v.Objects))], nil); err != nil {
			t.Fatalf("the worst report is not one the hub takes: %v", err)
		}
	}
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	var set server.ClusterSettings = SettingsOf("cl-1", v, nil)
	var rewrite intent.RewriteFacts = RewriteFactsOf("cl-1", v)
	doc, err := json.Marshal(storedSettings{ClusterSettings: set, Rewrite: &rewrite})
	runtime.ReadMemStats(&after)
	if err != nil {
		t.Fatal(err)
	}
	took := int64(after.TotalAlloc - before.TotalAlloc)
	t.Logf("%d machines, %d settings each over %d paths: a document of %d KiB, %d MiB allocated", MaxViewMachines, per, maxSettingsKept, len(doc)>>10, took>>20)
	if raceDetector {
		t.Skip("the race detector allocates for itself; the figure is held in the run without it")
	}
	if len(doc) > 8<<20 {
		t.Errorf("the worst settings document is %d MiB, more than 8", len(doc)>>20)
	}
	// 125 MiB measured, over the whole making and never held at once.
	if took > chartMemory*5/8 {
		t.Errorf("the document of the worst report allocates %d MiB, more than five eighths of the %d MiB the chart gives the hub", took>>20, chartMemory>>20)
	}
}
