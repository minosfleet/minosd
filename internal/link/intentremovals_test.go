package link

import (
	"context"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/hub/apiserver"
	"github.com/minosfleet/minosd/internal/store"
)

// The Hello's word that the agent takes removals is kept with the epoch it
// opens, through the link's own Hello; the removals reach the agent in that
// session. A later Hello that does not say it takes the capability back,
// and the agent is given no intent at all (never the text without its
// removals).
func TestTheHelloCarriesTheRemovalsForItsSession(t *testing.T) {
	s := newStand(t)
	s.withIntents()
	s.withApply(time.Minute)
	s.server.intentSet = apiserver.LinkIntent
	a, _ := s.joined("cl-1", "s1")
	s.saveIntent("cl-1", intentText, 2)
	s.write(func(ctx context.Context, q store.Queries) error {
		row, err := q.GetClusterIntent(ctx, "cl-1")
		if err != nil {
			return err
		}
		row.Removals = `[{"names":["machine","nodeLabels","example.com/gone"]}]`
		return q.PutClusterIntent(ctx, row)
	})

	req := helloOf("s1")
	req.IntentLayers, req.IntentRemovals = true, true
	hr, reason := helloTo(t, s.server, a.id, req)
	if reason != "" || hr.GetSession() == nil {
		t.Fatalf("no session: %v %q", hr, reason)
	}
	epoch := hr.GetSession().GetEpoch()
	if c := s.clusterRow("cl-1"); c.AgentRemovalsEpoch != int64(epoch) {
		t.Fatalf("the Hello's word kept as epoch %d, want %d", c.AgentRemovalsEpoch, epoch)
	}
	if resp, _, err := s.readIntent(a.id, epoch, "s1"); err != nil || len(resp.GetIntent().GetRemovals()) != 1 {
		t.Errorf("the removals in the session whose Hello said it: %v, %v", resp, err)
	}

	req.IntentRemovals = false
	hr, reason = helloTo(t, s.server, a.id, req)
	if reason != "" || hr.GetSession() == nil {
		t.Fatalf("no session: %v %q", hr, reason)
	}
	if c := s.clusterRow("cl-1"); c.AgentRemovalsEpoch != 0 {
		t.Errorf("a Hello without the word left the capability at epoch %d", c.AgentRemovalsEpoch)
	}
	if resp, _, err := s.readIntent(a.id, hr.GetSession().GetEpoch(), "s1"); err != nil || resp.GetNone() == nil {
		t.Errorf("the intent after a Hello that did not say it: %v, %v; want none", resp, err)
	}
}
