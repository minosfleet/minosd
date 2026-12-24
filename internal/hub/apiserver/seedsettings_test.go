package apiserver

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/intent"
	"github.com/minosfleet/minosd/internal/store"
)

// seedSettings keeps a text as version of a cluster's intent, settings over
// Talos 1.14's base that cover the machines at addrs, the first of them the
// control plane. The view gets each machine it lacks, each is compared with
// the version now and holds it, and the cluster's agent, in a session opened
// when there is none, has said that it builds from settings.
func seedSettings(ctx context.Context, q store.Queries, clusterID, text string, version int64, now time.Time, addrs ...string) error {
	ids := []string{}
	for i, a := range addrs {
		id := MachineID(clusterID, a)
		ids = append(ids, id)
		if _, err := q.GetMachine(ctx, id); !errors.Is(err, store.ErrNotFound) {
			if err != nil {
				return err
			}
			continue
		}
		role := server.Worker
		if i == 0 {
			role = server.Controlplane
		}
		doc, err := json.Marshal(server.Machine{Id: id, ClusterId: clusterID, Hostname: "node-" + a, Role: role, Addresses: []string{a}, LastSeenAt: now,
			Versions: server.MachineVersions{Talos: "v1.14.5", Extensions: []server.MachineExtension{}}, Stage: server.MachineStageRunning})
		if err != nil {
			return err
		}
		if err := q.UpsertMachine(ctx, store.Machine{ID: id, ClusterID: clusterID, Doc: string(doc)}); err != nil {
			return err
		}
	}
	covers, err := json.Marshal(ids)
	if err != nil {
		return err
	}
	if err := q.PutClusterIntent(ctx, store.ClusterIntent{ClusterID: clusterID, ID: "in-" + clusterID, Patches: text, Version: version, Digest: intent.Digest(text),
		Form: intent.FormSettings, Contract: "1.14", MachineIds: store.NullString(ptr(string(covers))), CoversBy: store.CoversImport, SavedByKind: "anonymous", Etag: "e"}); err != nil {
		return err
	}
	for _, id := range ids {
		if err := q.PutIntentReport(ctx, store.IntentReport{MachineID: id, ClusterID: clusterID, IntentVersion: version, IntentDigest: intent.Digest(text),
			TalosVersion: "v1.14.5", ReportedAt: store.Micros(now), Paths: "[]"}); err != nil {
			return err
		}
	}
	_, err = seedSession(ctx, q, clusterID, now)
	return err
}

// seedSession is a session of a cluster's agent that has said that it builds
// from settings: the cluster's own, or one opened now. It gives its epoch.
func seedSession(ctx context.Context, q store.Queries, clusterID string, now time.Time) (int64, error) {
	sess, err := q.GetLinkSession(ctx, clusterID)
	if errors.Is(err, store.ErrNotFound) {
		binding := strings.TrimPrefix(intent.Digest(clusterID), "sha256:")[:32]
		if err := q.InsertLinkBinding(ctx, binding, clusterID, store.Micros(now)); err != nil {
			return 0, err
		}
		if _, err := q.ActivateLinkBinding(ctx, binding); err != nil {
			return 0, err
		}
		sess.Epoch, err = q.OpenLinkSession(ctx, clusterID, binding, "s1")
	}
	if err != nil {
		return 0, err
	}
	_, err = q.SetClusterAgentIntentSettings(ctx, clusterID, sess.Epoch)
	return sess.Epoch, err
}

// boundTo is a request written past the API, bound to machines and to what
// they showed as the API binds one.
func boundTo(r store.ApplyRequest, addrs ...string) store.ApplyRequest {
	shown := map[string]string{}
	for _, a := range addrs {
		shown[a] = strings.Repeat("a", 64)
	}
	chosen, _ := json.Marshal(addrs) //nolint:errchkjson // strings
	said, _ := json.Marshal(shown)   //nolint:errchkjson // strings
	r.ChosenMachines, r.Shown = store.NullString(ptr(string(chosen))), store.NullString(ptr(string(said)))
	return r
}
