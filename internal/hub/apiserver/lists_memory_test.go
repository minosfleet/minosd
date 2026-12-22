package apiserver

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/auth"
	"github.com/minosfleet/minosd/internal/hub/events"
	intent "github.com/minosfleet/minosd/internal/intent/intentview"
	"github.com/minosfleet/minosd/internal/store"
	"github.com/minosfleet/minosd/internal/store/sqlite"
)

// heldReads is a store that looks at what is held in memory each time a
// large row is read: the reports of a cluster.
type heldReads struct {
	store.Store
	weigh       bool
	first, most uint64
}

type heldQueries struct {
	store.Queries
	h *heldReads
}

func (h *heldReads) Read(ctx context.Context, fn func(store.Queries) error) error {
	return h.Store.Read(ctx, func(q store.Queries) error { return fn(heldQueries{q, h}) })
}

func (h *heldReads) reset(weigh bool) {
	h.weigh, h.first, h.most = weigh, 0, 0
	// Twice: what pools keep of the work before is let go at the second.
	runtime.GC()
	runtime.GC()
}

func (h *heldReads) look() {
	if !h.weigh {
		return
	}
	runtime.GC()
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	if h.first == 0 {
		h.first = m.HeapAlloc
	}
	h.most = max(h.most, m.HeapAlloc)
}

// grew is how much more was held at one of the reads than at the first.
func (h *heldReads) grew() uint64 { return h.most - h.first }

func (q heldQueries) ListIntentReports(ctx context.Context, clusterID string) ([]store.IntentReport, error) {
	q.h.look()
	return q.Queries.ListIntentReports(ctx, clusterID)
}

var listsNow = time.Date(2026, 12, 2, 0, 0, 0, 0, time.UTC)

func newHeldHub(t *testing.T, fill func(q store.Queries) error) (*Server, *heldReads) {
	t.Helper()
	db, err := sqlite.Open(context.Background(), filepath.Join(t.TempDir(), "minosd.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := db.Write(context.Background(), fill); err != nil {
		t.Fatal(err)
	}
	held := &heldReads{Store: db}
	s, err := New(Options{Store: held, Events: events.NewLog(100), Auth: noRevalidate{}, Log: slog.New(slog.DiscardHandler), AgentStale: time.Minute, AgentSilence: 2 * time.Minute, GroupsMaxAge: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	s.now = func() time.Time { return listsNow }
	return s, held
}

// A list of clusters holds the reports of one cluster at a time: what the
// others hold is counted and let go before the next is read.
func TestAListOfClustersHoldsTheReportsOfOne(t *testing.T) {
	const clusters, paths = 24, 1500
	ctx := context.Background()
	text := "machine:\n  sysctls:\n    a: \"1\"\n"
	var list []string
	for i := range paths {
		list = append(list, fmt.Sprintf(`{"document":"v1alpha1","path":"machine.sysctls.some.long.name.of.a.setting.%d","state":"matches"}`, i))
	}
	report := "[" + strings.Join(list, ",") + "]"
	s, held := newHeldHub(t, func(q store.Queries) error {
		for n := range clusters {
			id := fmt.Sprintf("cl-%02d", n)
			m := server.Machine{Id: MachineID(id, "10.5.0.2"), ClusterId: id, Addresses: []string{"10.5.0.2"}}
			if err := q.InsertCluster(ctx, store.Cluster{ID: id, Name: "name-" + id, Etag: "e", CreatedAt: 1, AttachmentState: "connected"}); err != nil {
				return err
			}
			if err := q.PutClusterIntent(ctx, store.ClusterIntent{ClusterID: id, ID: "in-" + id, Patches: text, Version: 1, Digest: intent.Digest(text), SavedByKind: "anonymous", Etag: "e"}); err != nil {
				return err
			}
			if err := q.UpsertMachine(ctx, store.Machine{ID: m.Id, ClusterID: id, Doc: mustJSON(m)}); err != nil {
				return err
			}
			if err := q.UpsertClusterObserved(ctx, store.ClusterObserved{ClusterID: id, LastSeenAt: sql.NullInt64{Int64: store.Micros(listsNow), Valid: true}, Observed: sql.NullString{String: mustJSON(server.ClusterObserved{}), Valid: true}}); err != nil {
				return err
			}
			if err := q.PutIntentReport(ctx, store.IntentReport{MachineID: m.Id, ClusterID: id, IntentVersion: 1, IntentDigest: intent.Digest(text), ReportedAt: store.Micros(listsNow), Paths: report}); err != nil {
				return err
			}
		}
		return nil
	})
	held.reset(true)
	r, err := s.ListClusters(readsAs(auth.Grant{Role: auth.Admin, Fleet: true}), server.ListClustersRequestObject{})
	got, ok := r.(server.ListClusters200JSONResponse)
	if err != nil || !ok || len(got.Items) != clusters {
		t.Fatalf("%T, %v", r, err)
	}
	for _, c := range got.Items {
		if c.Observed == nil || c.Observed.Intent == nil || c.Observed.Intent.Matches != 1 {
			t.Fatalf("the counts of %s: %+v", c.Id, c.Observed)
		}
	}
	// One report alone is this long as text, and longer read.
	if all := uint64(clusters * len(report)); held.first == 0 || held.grew() > all/4 {
		t.Errorf("%d kB more were held at a later cluster than at the first; the reports of the %d clusters are %d kB", held.grew()>>10, clusters, all>>10)
	}
}
