package intentview

import (
	"testing"

	"github.com/minosfleet/minosd/internal/api/server"
)

// Reports are counted against the current version only.
func TestCountTakesOnlyCurrentReports(t *testing.T) {
	paths := []Path{{Document: "v1alpha1", Path: "machine.install.disk"}}
	sums := Summaries(paths, 3)
	cur := server.IntentReport{Comparison: server.Current, Paths: []server.IntentPathResult{{Document: "v1alpha1", Path: "machine.install.disk", State: server.IntentAbsent}}}
	old := cur
	old.Comparison = server.Outdated
	CountSet(sums, []server.IntentReport{cur, old, {Comparison: server.None}}, nil)
	if s := sums[0]; s.Absent != 1 || s.NotCompared != 2 || s.Matches+s.Differs+s.Invalid != 0 {
		t.Errorf("counted %+v", s)
	}
}
