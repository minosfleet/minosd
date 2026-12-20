package link

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/minosfleet/minosd/internal/hub/apiserver"
	"github.com/minosfleet/minosd/internal/link/intentanswer"
	"github.com/minosfleet/minosd/internal/store"
)

// An intent kept past what an agent reads of one answer (an earlier hub
// kept such) is given to no agent, which would take nothing of it: the
// hub answers that there is none, and gives it again once a layer's delete
// brings it within the bound.
func TestAnIntentLargerThanTheAgentReadsIsGivenToNone(t *testing.T) {
	s := newStand(t)
	s.withIntents()
	s.server.intentSet = apiserver.LinkIntent
	a, e := s.joined("cl-1", "s1")
	s.agentTakesLayers("cl-1", e)
	s.saveIntent("cl-1", intentText, 2)
	// Five layers of 60 KiB, as the API of an earlier hub took them.
	for n := range 5 {
		text := fmt.Sprintf("# %d\n%s", n, strings.Repeat("#\n", 30*1024)) + "machine:\n  sysctls:\n    vm.layer: \"1\"\n"
		s.write(func(ctx context.Context, q store.Queries) error {
			return q.PutIntentLayer(ctx, store.IntentLayer{ID: fmt.Sprint("ly-", n), ClusterID: "cl-1", Target: `{"kind":"role","role":"worker"}`,
				Position: int64(n), Patches: text, SavedByKind: "anonymous", Etag: "e"})
		})
	}
	resp, _, err := s.readIntent(a.id, e, "s1")
	if err != nil || resp.GetNone() == nil {
		t.Fatalf("an intent of five layers of 60 KiB: %v, %v; want none", len(resp.GetIntent().GetLayers()), err)
	}
	s.write(func(ctx context.Context, q store.Queries) error {
		_, err := q.DeleteIntentLayer(ctx, "cl-1", "ly-4")
		return err
	})
	resp, _, err = s.readIntent(a.id, e, "s1")
	if err != nil || len(resp.GetIntent().GetLayers()) != 4 {
		t.Fatalf("an intent of four layers of 60 KiB: %v, %v; want it given", resp.GetNone(), err)
	}
	if size := intentanswer.Size(resp.GetIntent()); size > intentanswer.MaxBytes {
		t.Errorf("an answer of %d bytes was given; an agent reads %d", size, intentanswer.MaxBytes)
	}
}
