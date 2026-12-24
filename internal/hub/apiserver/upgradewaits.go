package apiserver

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"sync"

	"golang.org/x/mod/semver"

	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/describe"
	"github.com/minosfleet/minosd/internal/hub/events"
	intent "github.com/minosfleet/minosd/internal/intent/intentview"
	"github.com/minosfleet/minosd/internal/store"
)

// ringUpgradeWaits rings the bell when the description just saved names a
// version newer than the cluster runs: once for each upgrade asked for, by
// its kind and versions, however many versions of the description keep
// asking for it.
func ringUpgradeWaits(ctx context.Context, q store.Queries, ev *events.Batch, clusterID string, d *describe.Description, at int64) error {
	if d == nil {
		return nil
	}
	row, err := q.GetClusterObserved(ctx, clusterID)
	if errors.Is(err, store.ErrNotFound) || (err == nil && !row.Observed.Valid) {
		return nil
	} else if err != nil {
		return err
	}
	var o server.ClusterObserved
	if json.Unmarshal([]byte(row.Observed.String), &o) != nil {
		return nil
	}
	for _, u := range intent.RequestedUpgrades(d.Versions, &o, "", store.Time(at)) {
		key := store.NotificationUpgradeWaits + "/" + clusterID + "/" + string(u.Kind) + "/" + u.FromVersion + "/" + u.ToVersion
		str := func(s string) sql.NullString { return sql.NullString{String: s, Valid: true} }
		if err := notify(ctx, q, ev, store.Notification{Key: key, At: at, ClusterID: clusterID, Kind: store.NotificationUpgradeWaits,
			UpgradeKind: str(string(u.Kind)), FromVersion: str(u.FromVersion), ToVersion: str(u.ToVersion)}); err != nil {
			return err
		}
	}
	return nil
}

// keptVersions are the versions the descriptions kept name, by the tag of
// the version that names them: a read of the clusters asks for them each
// time, and parses a description once. A zero value is one that is not read:
// of a form an older release kept, and its card says so.
var keptVersions = struct {
	sync.Mutex
	by map[string]describe.Versions
}{by: map[string]describe.Versions{}}

const maxKeptVersions = 4096

func versionsKept(row store.ClusterDescription) (describe.Versions, bool) {
	keptVersions.Lock()
	v, ok := keptVersions.by[row.Etag]
	keptVersions.Unlock()
	if !ok {
		if u, err := uploadOfRow(row); err == nil {
			if d, err := describe.ParseUpload(u); err == nil {
				v = d.Versions
			}
		}
		keptVersions.Lock()
		if len(keptVersions.by) >= maxKeptVersions {
			clear(keptVersions.by)
		}
		keptVersions.by[row.Etag] = v
		keptVersions.Unlock()
	}
	return v, v != describe.Versions{}
}

// requestedUpgrades are the upgrades the cluster's description asks for,
// those the cluster is not being upgraded to now.
func requestedUpgrades(ctx context.Context, q store.Queries, clusterID string, o *server.ClusterObserved, requests []store.UpgradeRequest) ([]server.RequestedUpgrade, error) {
	row, err := q.GetClusterDescription(ctx, clusterID)
	if errors.Is(err, store.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	v, ok := versionsKept(row)
	if !ok {
		return nil, nil
	}
	var out []server.RequestedUpgrade
next:
	for _, u := range intent.RequestedUpgrades(v, o, row.File, store.Time(row.SavedAt)) {
		for _, r := range requests {
			if !r.EndedAt.Valid && r.Kind == string(u.Kind) && semver.Compare(r.ToVersion, u.ToVersion) >= 0 {
				continue next
			}
		}
		out = append(out, u)
	}
	return out, nil
}
