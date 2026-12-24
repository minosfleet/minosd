//go:build stand

package attach

import (
	"context"
	"encoding/json"
	"net/http"
	"path/filepath"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/api/client"
	"github.com/minosfleet/minosd/internal/intent"
	"github.com/minosfleet/minosd/internal/store"
	"github.com/minosfleet/minosd/internal/store/sqlite"
)

// oldIntent leaves an intent of an old form in the running hub's store, as
// a release before 0.2.0-alpha.23 left it, and files with it when it is the
// rendering of a description over an imported base. No API call makes one:
// the hub shows it, compares and applies nothing of it, and takes a new
// configuration in its place.
func (h *e2eHub) oldIntent(t *testing.T, clusterID, text string, files []client.DescriptionFile) client.ClusterIntent {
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
		if files != nil {
			js, err := json.Marshal(files)
			if err != nil {
				return err
			}
			version, err := q.NextClusterDescriptionVersion(ctx, clusterID)
			if err != nil {
				return err
			}
			if err := q.PutClusterDescription(ctx, store.ClusterDescription{ClusterID: clusterID, ID: "ds-" + clusterID, File: files[0].Path, Files: string(js), Version: version,
				SavedByKind: "anonymous", SavedAt: now, CreatedAt: now, Etag: "stand-" + time.Now().UTC().Format("150405.000000")}); err != nil {
				return err
			}
		}
		return q.PutClusterIntent(ctx, store.ClusterIntent{
			ClusterID: clusterID, ID: "in-" + clusterID, Patches: text, Version: version, Digest: digest, SavedAt: now, CreatedAt: now,
			SavedByKind: "anonymous", Etag: "stand-" + time.Now().UTC().Format("150405.000000"), Form: "patches",
		})
	}); err != nil {
		t.Fatalf("an intent of an old form: %v", err)
	}
	var in client.ClusterIntent
	if code := h.call(http.MethodGet, "/api/v1alpha1/clusters/"+clusterID+"/intent", nil, nil, &in); code != http.StatusOK {
		t.Fatalf("reading the intent of an old form: %d", code)
	}
	if in.OldForm == nil || !*in.OldForm {
		t.Fatal("the hub does not say that the intent is of an old form")
	}
	return in
}
