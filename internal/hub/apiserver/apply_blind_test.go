package apiserver

import (
	"database/sql"
	"strings"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/store"
)

// An agent that cannot read its cluster can neither compare nor apply: a
// request is refused with agentCannotRead while its word is current, and
// taken again once a report came after the word.
func TestAnApplyIsRefusedWhileTheAgentCannotRead(t *testing.T) {
	h := newChosenHub(t, true, "10.5.0.2", "10.5.0.3")
	h.write(func(q store.Queries) error { _, err := q.NextClusterIntentVersion(h.ctx, "cl-1"); return err })
	seen := func(at time.Time) {
		h.write(func(q store.Queries) error {
			return q.UpsertClusterObserved(h.ctx, store.ClusterObserved{ClusterID: "cl-1", LastSeenAt: sql.NullInt64{Int64: store.Micros(at), Valid: true}})
		})
	}
	seen(h.clock.Add(-2 * time.Minute))
	h.write(func(q store.Queries) error {
		return q.UpsertClusterReadFailure(h.ctx, store.ClusterReadFailure{ClusterID: "cl-1", Reason: "noMachinesListed",
			Since: store.Micros(h.clock.Add(-time.Minute)), HeardAt: store.Micros(h.clock.Add(-10 * time.Second))})
	})
	p, ok := h.create().(server.CreateApplyRequest409ApplicationProblemPlusJSONResponse)
	if !ok || p.Conflict != server.ApplyConflictAgentCannotRead || p.Detail == nil || !strings.Contains(*p.Detail, "noMachinesListed") {
		t.Fatalf("an apply while the agent cannot read: %#v, want 409 agentCannotRead naming the reason", p)
	}

	// A report after the word: the word is no longer current.
	seen(h.clock)
	if _, ok := h.create().(server.CreateApplyRequest201JSONResponse); !ok {
		t.Fatalf("an apply after the agent read again: %#v, want 201", h.create())
	}
}
