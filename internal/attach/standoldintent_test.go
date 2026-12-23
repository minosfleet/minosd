//go:build stand

package attach

import (
	"context"
	"net/http"
	"path/filepath"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/api/client"
	"github.com/minosfleet/minosd/internal/intent"
	"github.com/minosfleet/minosd/internal/store"
	"github.com/minosfleet/minosd/internal/store/sqlite"
)

// patchesIntent leaves an intent of the patches form in the running hub's
// store, as a release that still started intents in it did. The hub starts
// none through its API any more; those that are there still compare, apply
// and revert.
func (h *e2eHub) patchesIntent(t *testing.T, clusterID, text string) client.ClusterIntent {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	st, err := sqlite.Open(ctx, filepath.Join(h.dir, "minosd.db"))
	if err != nil {
		t.Fatalf("opening the hub's store: %v", err)
	}
	defer st.Close()
	digest := ""
	if text != "" {
		digest = intent.Digest(text)
	}
	if err := st.Write(ctx, func(q store.Queries) error {
		version, err := q.NextClusterIntentVersion(ctx, clusterID)
		if err != nil {
			return err
		}
		now := store.Micros(time.Now().UTC())
		return q.PutClusterIntent(ctx, store.ClusterIntent{
			ClusterID: clusterID, ID: "in-" + clusterID, Patches: text, Version: version, Digest: digest, SavedAt: now, CreatedAt: now,
			SavedByKind: "anonymous", Etag: "stand-" + time.Now().UTC().Format("150405.000000"), Form: string(client.IntentFormPatches),
		})
	}); err != nil {
		t.Fatalf("an intent of the patches form: %v", err)
	}
	var in client.ClusterIntent
	if code := h.call(http.MethodGet, "/api/v1alpha1/clusters/"+clusterID+"/intent", nil, nil, &in); code != http.StatusOK {
		t.Fatalf("reading the intent of the patches form: %d", code)
	}
	return in
}
