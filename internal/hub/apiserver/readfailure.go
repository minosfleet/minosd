package apiserver

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/hub/events"
	"github.com/minosfleet/minosd/internal/store"
)

// ReadFailure is the agent link's hook for an agent's word that it cannot
// read its cluster: kept beside what the agent last reported, until its
// next snapshot (writeView deletes it). The cluster's event goes to the
// streams of publisher() when the word is new or its reason changed; a
// word heard again only moves when it was heard, which the attachment
// state reads at the time of a call.
func ReadFailure(publisher func() events.Publisher) func(ctx context.Context, q store.Queries, clusterID, reason string, now time.Time) (func(), error) {
	return func(ctx context.Context, q store.Queries, clusterID, reason string, now time.Time) (func(), error) {
		prev, err := q.GetClusterReadFailure(ctx, clusterID)
		changed := errors.Is(err, store.ErrNotFound)
		if err != nil && !changed {
			return nil, err
		}
		changed = changed || prev.Reason != reason
		at := store.Micros(now)
		if err := q.UpsertClusterReadFailure(ctx, store.ClusterReadFailure{ClusterID: clusterID, Reason: reason, Since: at, HeardAt: at}); err != nil {
			return nil, err
		}
		return func() {
			if !changed || publisher == nil {
				return
			}
			if p := publisher(); p != nil {
				p.Publish(server.ResourceKindCluster, clusterID, server.Updated, clusterID)
			}
		}, nil
	}
}

// heardAt is when the hub last heard the cluster's agent: its last report,
// or its last word that it cannot read the cluster, whichever is newer.
func heardAt(lastSeen sql.NullInt64, f *store.ClusterReadFailure) sql.NullInt64 {
	if f != nil && (!lastSeen.Valid || f.HeardAt > lastSeen.Int64) {
		return sql.NullInt64{Int64: f.HeardAt, Valid: true}
	}
	return lastSeen
}

// readFailureView is the attachment's readFailure: present while the
// agent's newest word is a failure, heard after its last report.
func readFailureView(lastSeen sql.NullInt64, f *store.ClusterReadFailure) *server.ReadFailure {
	if f == nil || (lastSeen.Valid && f.HeardAt <= lastSeen.Int64) {
		return nil
	}
	return &server.ReadFailure{Reason: server.ReadFailureReason(f.Reason), Since: store.Time(f.Since)}
}

// readFailures reads every cluster's word, by cluster.
func readFailures(ctx context.Context, q store.Queries) (map[string]*store.ClusterReadFailure, error) {
	all, err := q.ListClusterReadFailures(ctx)
	if err != nil {
		return nil, err
	}
	out := make(map[string]*store.ClusterReadFailure, len(all))
	for i := range all {
		out[all[i].ClusterID] = &all[i]
	}
	return out, nil
}

// currentReadFailure is the cluster's word while it is current: heard
// after the agent's last report, as the attachment's readFailure says it;
// nil otherwise.
func currentReadFailure(ctx context.Context, q store.Queries, clusterID string) (*store.ClusterReadFailure, error) {
	f, err := readFailureOf(ctx, q, clusterID)
	if err != nil || f == nil {
		return nil, err
	}
	var lastSeen sql.NullInt64
	o, err := q.GetClusterObserved(ctx, clusterID)
	switch {
	case err == nil:
		lastSeen = o.LastSeenAt
	case !errors.Is(err, store.ErrNotFound):
		return nil, err
	}
	if readFailureView(lastSeen, f) == nil {
		return nil, nil
	}
	return f, nil
}

// readFailureOf reads one cluster's word; nil for none.
func readFailureOf(ctx context.Context, q store.Queries, clusterID string) (*store.ClusterReadFailure, error) {
	f, err := q.GetClusterReadFailure(ctx, clusterID)
	switch {
	case errors.Is(err, store.ErrNotFound):
		return nil, nil
	case err != nil:
		return nil, err
	}
	return &f, nil
}
