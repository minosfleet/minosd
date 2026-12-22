package run

import (
	"context"
	"strings"
	"testing"

	"github.com/minosfleet/minosd/internal/agent/livelist"
	"github.com/minosfleet/minosd/internal/link/linkclient"
)

var shownDigest = strings.Repeat("ab", 32)

var readDigest = strings.Repeat("0", 16) + ":" + strings.Repeat("cd", 32)

// batchEngine is the test engine that takes requests in batches: what it
// was bound to is kept.
type batchEngine struct {
	*engine
	shown  []map[string]string
	reads  []map[string]string
	values []map[string]string
}

func (e *batchEngine) ApplyBatched(ctx context.Context, in linkclient.Intent, chosen []string, _, _ int, _ []livelist.Word, shown, reads, values map[string]string, progress func([]linkclient.MachineStep), proceed func(context.Context) error) ([]linkclient.MachineStep, string) {
	e.mu.Lock()
	e.shown = append(e.shown, shown)
	e.reads = append(e.reads, reads)
	e.values = append(e.values, values)
	e.mu.Unlock()
	return e.Apply(ctx, in, chosen, progress, proceed)
}

// What a request of the whole form was judged on, and the read its owner
// was shown, reach the engine as the offer gave them.
func TestARequestIsAppliedBoundToWhatTheOfferSays(t *testing.T) {
	link := &scripted{has: true, applyRequests: true, intentNow: &linkclient.Intent{Patches: "machine: {}", Version: 4, Digest: offerDigest},
		offers: []linkclient.ApplyOffer{{Request: "ar-1", IntentVersion: 4, IntentDigest: offerDigest, Shown: map[string]string{"10.5.0.2": shownDigest}, Reads: map[string]string{"10.5.0.2": readDigest}, Values: map[string]string{"10.5.0.3": readDigest}}}}
	f := newFixture(t, link)
	e := &batchEngine{engine: newEngine()}
	managing(f, e.engine)
	f.agent.cfg.Apply = e
	f.start()
	f.eventually("the engine is run", func() bool {
		e.mu.Lock()
		defer e.mu.Unlock()
		return len(e.shown) > 0
	})
	close(e.release)
	f.end()
	e.mu.Lock()
	defer e.mu.Unlock()
	if len(e.shown) == 0 || e.shown[0]["10.5.0.2"] != shownDigest || len(e.shown[0]) != 1 {
		t.Errorf("applied bound to %v", e.shown)
	}
	if len(e.reads) == 0 || e.reads[0]["10.5.0.2"] != readDigest || len(e.reads[0]) != 1 {
		t.Errorf("applied bound to the reads %v", e.reads)
	}
	if len(e.values) == 0 || e.values[0]["10.5.0.3"] != readDigest || len(e.values[0]) != 1 {
		t.Errorf("applied bound to the values %v", e.values)
	}
}
