package apiserver

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"

	"golang.org/x/mod/semver"

	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/describe"
	"github.com/minosfleet/minosd/internal/hub/events"
	"github.com/minosfleet/minosd/internal/store"
)

// upgradesWaiting are the kinds whose version in the description is newer
// than one the cluster runs, as its agent last reported: a description
// starts no upgrade, so each waits for a person. None without a report.
func upgradesWaiting(v describe.Versions, o *server.ClusterObserved) []server.UpgradeKind {
	if o == nil {
		return nil
	}
	var out []server.UpgradeKind
	for _, k := range []struct {
		kind     server.UpgradeKind
		declared string
		runs     []string
	}{
		{server.UpgradeKindTalos, v.Talos, o.TalosVersions},
		{server.UpgradeKindKubernetes, v.Kubernetes, versionsOf(o.KubernetesVersions)},
	} {
		if !semver.IsValid(k.declared) {
			continue
		}
		for _, r := range k.runs {
			if semver.IsValid(r) && semver.Compare(r, k.declared) < 0 {
				out = append(out, k.kind)
				break
			}
		}
	}
	return out
}

// ringUpgradeWaits rings the bell when the description just saved, of
// the given version, names a version newer than the cluster runs: once
// per description version.
func ringUpgradeWaits(ctx context.Context, q store.Queries, ev *events.Batch, clusterID string, d *describe.Description, version, at int64) error {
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
	if len(upgradesWaiting(d.Versions, &o)) == 0 {
		return nil
	}
	key := store.NotificationUpgradeWaits + "/" + clusterID + "/" + strconv.FormatInt(version, 10)
	return notify(ctx, q, ev, store.Notification{Key: key, At: at, ClusterID: clusterID, Kind: store.NotificationUpgradeWaits})
}
