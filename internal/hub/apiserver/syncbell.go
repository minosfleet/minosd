package apiserver

import (
	"context"
	"database/sql"
	"encoding/json"
	"slices"
	"strconv"
	"time"

	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/hub/events"
	intent "github.com/minosfleet/minosd/internal/intent/intentview"
	"github.com/minosfleet/minosd/internal/store"
)

// outOfSyncEvery is the least time between two bells of a cluster for
// changes made outside minosd: a controller that writes a field back and
// forth would else fill the bell.
const outOfSyncEvery = time.Hour

// ringSync rings the bell for what a machine's comparison, about to be
// kept, brings to its cluster: the first machine that differs by a change
// made outside minosd, or a version an external writer sent that would
// change a machine. Silent while an apply of the cluster is open: it is what
// changes the machines then. paths are the machine's as they will be kept,
// before those of its last comparison, "" for none; it is called before
// they are kept.
func ringSync(ctx context.Context, q store.Queries, b *events.Batch, in reportIn, paths, before string, now time.Time) error {
	var entries []server.IntentPathResult
	if err := json.Unmarshal([]byte(paths), &entries); err != nil {
		return err
	}
	differs := in.unnamed > 0 || slices.ContainsFunc(entries, func(e server.IntentPathResult) bool { return e.State != server.IntentMatches })
	if !differs {
		return nil
	}
	requests, err := q.ListApplyRequests(ctx, in.clusterID)
	if err != nil {
		return err
	}
	if slices.ContainsFunc(requests, func(r store.ApplyRequest) bool { return !r.EndedAt.Valid }) {
		return nil
	}
	if intent.ChangedOnMachine(entries) {
		return ringOutOfSync(ctx, q, b, in.clusterID, before, now)
	}
	external, err := ledOutside(ctx, q, in.clusterID)
	if err != nil || !external {
		return err
	}
	return notify(ctx, q, b, store.Notification{Key: store.NotificationVersionWaits + "/" + in.clusterID + "/" + strconv.FormatInt(in.version, 10),
		At: store.Micros(now), ClusterID: in.clusterID, Kind: store.NotificationVersionWaits, IntentVersion: sql.NullInt64{Int64: in.version, Valid: true}})
}

// ringOutOfSync rings unless a machine of the cluster differed so already,
// or the bell rang for it lately.
func ringOutOfSync(ctx context.Context, q store.Queries, b *events.Batch, clusterID, before string, now time.Time) error {
	rows, err := q.ListIntentReports(ctx, clusterID)
	if err != nil {
		return err
	}
	// The machine's own last comparison is no row while it stood aside.
	differed := []string{before}
	for _, r := range rows {
		differed = append(differed, r.Paths)
	}
	for _, paths := range differed {
		var was []server.IntentPathResult
		if json.Unmarshal([]byte(paths), &was) == nil && intent.ChangedOnMachine(was) {
			return nil
		}
	}
	rung, err := q.ListNotifications(ctx)
	if err != nil {
		return err
	}
	if slices.ContainsFunc(rung, func(n store.Notification) bool {
		return n.Kind == store.NotificationOutOfSync && n.ClusterID == clusterID && now.Sub(store.Time(n.At)) < outOfSyncEvery
	}) {
		return nil
	}
	at := store.Micros(now)
	return notify(ctx, q, b, store.Notification{Key: store.NotificationOutOfSync + "/" + clusterID + "/" + strconv.FormatInt(at, 10),
		At: at, ClusterID: clusterID, Kind: store.NotificationOutOfSync})
}
