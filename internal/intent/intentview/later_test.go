package intentview

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/siderolabs/talos/pkg/machinery/config"
	"github.com/siderolabs/talos/pkg/machinery/config/types/v1alpha1"

	"github.com/minosfleet/minosd/internal/api/server"
	core "github.com/minosfleet/minosd/internal/intent"
)

// laterHub makes this process read texts as a hub built with a later Talos
// machinery would: one that also redacts the machine's hostname. The
// verdicts kept are dropped before and after, as a new process has none.
func laterHub(t *testing.T) {
	t.Helper()
	drop := func() {
		checked.Lock()
		checked.m, checked.bytes = nil, 0
		checked.Unlock()
	}
	drop()
	redaction = func(cfg config.Provider, replacement string) config.Provider {
		red := core.TalosRedaction(cfg, replacement)
		for _, doc := range red.Documents() {
			if c, ok := doc.(*v1alpha1.Config); ok && c.MachineConfig != nil && c.MachineConfig.MachineNetwork != nil &&
				c.MachineConfig.MachineNetwork.NetworkHostname != "" {
				c.MachineConfig.MachineNetwork.NetworkHostname = replacement
			}
		}
		return red
	}
	t.Cleanup(func() {
		redaction = core.TalosRedaction
		drop()
	})
}

// kept is a text an earlier hub kept: the pinned machinery does not redact
// the hostname.
const kept = "machine:\n  sysctls:\n    vm.max_map_count: \"262144\"\n  network:\n    hostname: node-hidden-7\n"

// TestAPathALaterMachineryRedactsIsShownRefused: a stored text that names
// a field the hub's machinery now redacts does not lose the path: the
// paths read lists it as refused, with nothing of its value; the agent is
// not given the text; a report against it is refused, and one kept from
// before is not shown.
func TestAPathALaterMachineryRedactsIsShownRefused(t *testing.T) {
	if !Serves(kept) {
		t.Fatal("the pinned machinery refuses the text: the test proves nothing")
	}
	before, _ := Check(kept)
	laterHub(t)

	sums := StoredSummaries(kept, 3)
	if len(sums) != 1 {
		t.Fatalf("summaries %+v, want the one refused part", sums)
	}
	s := sums[0]
	if s.Refused == nil || *s.Refused != server.IntentRefusalReason(core.ReasonRedactedPath) ||
		s.Document != "v1alpha1" || s.Path != "machine.network.hostname" || s.NotCompared != 3 || s.Position != 1 {
		t.Errorf("the refused path %+v (reason %v)", s, s.Refused)
	}
	b, _ := json.Marshal(sums)
	if strings.Contains(string(b), "node-hidden") {
		t.Errorf("the paths read carries the value: %s", b)
	}

	if Serves(kept) {
		t.Error("a text this hub refuses would be given to the agent")
	}

	// A report made against it, by an agent of the earlier machinery.
	var entries []server.IntentPathResult
	for _, p := range before {
		entries = append(entries, server.IntentPathResult{Document: p.Document, Path: p.Path, State: server.IntentMatches})
	}
	if _, err := CheckReport(kept, "v1.14.5", entries); err == nil {
		t.Error("a report against a text this hub refuses was taken")
	}
	report := server.IntentReport{Comparison: server.Current, IntentVersion: ptr(int64(2)), IntentDigest: ptr(Digest(kept)), Paths: entries}
	got := ReportOf(server.Machine{Id: "mc-1"}, &Current{Version: 2, Digest: Digest(kept), Patches: kept, Refused: true}, &report)
	if got.Comparison != server.None || len(got.Paths) != 0 {
		t.Errorf("a report kept against a refused text is shown: %+v", got)
	}
	Count(sums, []server.IntentReport{report})
	if sums[0].NotCompared != 3 || sums[0].Matches != 0 {
		t.Errorf("a refused part was counted: %+v", sums[0])
	}
}

func ptr[T any](v T) *T { return &v }
