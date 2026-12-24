package link

import (
	"fmt"
	"strings"
	"testing"

	"github.com/minosfleet/minosd/internal/intent"
	"github.com/minosfleet/minosd/internal/link/linkv1alpha1"
)

// A report is taken up to its bounds and refused one past them: 1000 paths
// and 64 bytes of a Talos version, as the contract bounds both, and 1000
// layers reached. The last is the link's own bound, looser than the contract,
// where an intent has at most 100 layers: it only keeps a report from being
// endless. An agent is not trusted with the size of what the hub stores.
func TestAComparisonIsTakenUpToItsBounds(t *testing.T) {
	paths := func(n int) []*linkv1alpha1.IntentPathResult {
		out := make([]*linkv1alpha1.IntentPathResult, n)
		for i := range out {
			out[i] = &linkv1alpha1.IntentPathResult{Document: "MachineConfig", Path: fmt.Sprintf("machine.sysctls.k%d", i), State: linkv1alpha1.IntentPathState_INTENT_PATH_STATE_DIFFERS}
		}
		return out
	}
	layers := func(n int) []string {
		out := make([]string, n)
		for i := range out {
			out[i] = fmt.Sprintf("ly-%d", i)
		}
		return out
	}
	for _, tc := range []struct {
		name  string
		set   func(*linkv1alpha1.IntentReportRequest)
		taken bool
	}{
		{"1000 paths", func(r *linkv1alpha1.IntentReportRequest) { r.Paths = paths(1000) }, true},
		{"1001 paths", func(r *linkv1alpha1.IntentReportRequest) { r.Paths = paths(1001) }, false},
		{"1000 layers", func(r *linkv1alpha1.IntentReportRequest) { r.ReachedLayers = layers(1000) }, true},
		{"1001 layers", func(r *linkv1alpha1.IntentReportRequest) { r.ReachedLayers = layers(1001) }, false},
		{"a Talos version of 64 bytes", func(r *linkv1alpha1.IntentReportRequest) { r.TalosVersion = "v" + strings.Repeat("1", 63) }, true},
		{"a Talos version of 65 bytes", func(r *linkv1alpha1.IntentReportRequest) { r.TalosVersion = "v" + strings.Repeat("1", 64) }, false},
	} {
		r := reportOf(1, "s1", "10.0.0.1", 1, intent.Digest("x"))
		tc.set(r)
		if got := intentReportForm(r); got != tc.taken {
			t.Errorf("%s: taken %v, want %v", tc.name, got, tc.taken)
		}
	}
}
