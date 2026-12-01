package apiserver

import (
	"context"
	"database/sql"
	"time"

	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/store"
)

// DefaultAgentStale and DefaultAgentSilence are how long an agent that has
// joined may go without a report before its cluster is shown as stale, and
// then as disconnected. An agent reports a snapshot every minute by default,
// so these are two and three reports missed: a cluster whose agent is gone
// is said so within minutes, and what it last reported is shown as last
// known from the second minute.
const (
	DefaultAgentStale   = 2 * time.Minute
	DefaultAgentSilence = 3 * time.Minute
)

// AttachmentState is the state a cluster is shown in at now. The store keeps
// whether an agent has joined; whether it still reports is read from the
// time of its last report, never stored, so that no write races a report and
// a restarted hub shows the truth at once. A joined cluster with no report
// time at all, or one older than silence, is disconnected; one older than
// stale and younger than silence is stale. A report time ahead of now is
// judged by the same distance: the hub's clock went back, and the report
// time cannot tell whether the agent still reports; a live agent's next
// report puts it right. stale is below silence (New and the hub's settings
// refuse anything else).
//
// Any other stored state is shown as it is: pending, and detached, which an
// agent's goodbye records. Detached stays, whatever the time of the last
// report, until a granted Hello of the agent, an enrolment or a published
// snapshot records connected again; from then the time rule applies.
func AttachmentState(stored string, lastSeen sql.NullInt64, now time.Time, stale, silence time.Duration) server.AttachmentState {
	s := server.AttachmentState(stored)
	if s != server.AttachmentStateConnected && s != server.AttachmentStateStale && s != server.AttachmentStateDisconnected {
		return s
	}
	if !lastSeen.Valid {
		return server.AttachmentStateDisconnected
	}
	d := now.Sub(store.Time(lastSeen.Int64))
	switch {
	case d >= silence || d <= -silence:
		return server.AttachmentStateDisconnected
	case d >= stale || d <= -stale:
		return server.AttachmentStateStale
	}
	return server.AttachmentStateConnected
}

// WatchAttachments tells the event streams of this process when a cluster
// goes from connected to stale, from stale to disconnected, or back, by the
// passing of time alone: nothing is written then, so nothing else would publish it. It reads
// every interval until ctx ends. A cluster seen for the first time is only
// remembered: a stream that opens reads the current state anyway.
func (s *Server) WatchAttachments(ctx context.Context, every time.Duration) {
	t := time.NewTicker(every)
	defer t.Stop()
	shown := map[string]server.AttachmentState{}
	for {
		now := s.now()
		next := map[string]server.AttachmentState{}
		err := s.store.Read(ctx, func(q store.Queries) error {
			rows, err := q.ListClusters(ctx)
			if err != nil {
				return err
			}
			observed, err := q.ListClusterObserved(ctx)
			if err != nil {
				return err
			}
			seen := make(map[string]sql.NullInt64, len(observed))
			for _, o := range observed {
				seen[o.ClusterID] = o.LastSeenAt
			}
			for _, r := range rows {
				next[r.ID] = AttachmentState(r.AttachmentState, seen[r.ID], now, s.stale, s.silence)
			}
			return nil
		})
		switch {
		case err != nil && ctx.Err() == nil:
			s.log.WarnContext(ctx, "the attachment states could not be read; they are read again at the next tick", "error", err.Error())
		case err == nil:
			for id, st := range next {
				if was, ok := shown[id]; ok && was != st {
					s.events.Publish(server.ResourceKindCluster, id, server.Updated, id)
				}
			}
			shown = next
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}
