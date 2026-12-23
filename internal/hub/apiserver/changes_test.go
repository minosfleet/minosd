package apiserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/api/search"
	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/auth"
	"github.com/minosfleet/minosd/internal/hub/events"
	"github.com/minosfleet/minosd/internal/store"
	"github.com/minosfleet/minosd/internal/store/sqlite"
)

// changeReads counts what is read of the changes of the clusters.
type changeReads struct {
	store.Store
	rows, most int            // all the rows, and the most of one query
	clusters   map[string]int // the rows of each cluster
}

type countedReads struct {
	store.Queries
	c *changeReads
}

func (s *changeReads) Read(ctx context.Context, fn func(store.Queries) error) error {
	return s.Store.Read(ctx, func(q store.Queries) error { return fn(countedReads{q, s}) })
}

func (q countedReads) ListClusterChanges(ctx context.Context, clusterID string, from store.ChangeQuery) ([]store.Change, error) {
	rows, err := q.Queries.ListClusterChanges(ctx, clusterID, from)
	q.c.rows, q.c.most = q.c.rows+len(rows), max(q.c.most, len(rows))
	q.c.clusters[clusterID] += len(rows)
	return rows, err
}

func (s *changeReads) reset() { s.rows, s.most, s.clusters = 0, 0, map[string]int{} }

var changesFrom = time.Date(2026, 12, 1, 1, 0, 0, 0, time.UTC)

// newChangesHub is a server whose clusters cl-00, cl-01, ... keep the changes
// that change gives for each cluster and number.
func newChangesHub(t *testing.T, clusters, each int, change func(cluster, i int) server.Change) (*Server, *changeReads) {
	t.Helper()
	ctx := context.Background()
	db, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "minosd.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := db.Write(ctx, func(q store.Queries) error {
		for n := range clusters {
			id := fmt.Sprintf("cl-%02d", n)
			if err := q.InsertCluster(ctx, store.Cluster{ID: id, Name: fmt.Sprintf("name-%02d", n), Etag: "e", CreatedAt: 1, AttachmentState: "connected"}); err != nil {
				return err
			}
			for i := range each {
				c := change(n, i)
				c.ClusterId = id
				if err := q.InsertChange(ctx, store.Change{ID: c.Id, ClusterID: id, ObservedAt: store.Micros(c.ObservedAt), Doc: mustJSON(c)}); err != nil {
					return err
				}
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	reads := &changeReads{Store: db}
	reads.reset()
	s, err := New(Options{PatchesStart: true, Store: reads, Events: events.NewLog(100), Auth: noRevalidate{}, Log: slog.New(slog.DiscardHandler), AgentStale: time.Minute, AgentSilence: 2 * time.Minute, GroupsMaxAge: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	s.now = func() time.Time { return changesFrom.Add(24 * time.Hour) }
	return s, reads
}

func readsAs(g auth.Grant) context.Context {
	return auth.WithPrincipal(context.Background(), &auth.Principal{Kind: auth.KindUser, UserID: "us-1", Grants: []auth.Grant{g}})
}

// changesWhole answers a list of changes from all of them at once: every
// change of the fleet is filtered, and paginate cuts the page. It says what
// the list means; ListChanges gives the same without holding them all.
func changesWhole(ctx context.Context, t *testing.T, s *Server, p server.ListChangesParams) ([]server.Change, *string, error) {
	t.Helper()
	if p.Sort == nil {
		p.Sort = ptr(server.MinusObservedAt)
	}
	var items []server.Change
	words := search.Parse(p.Q)
	if err := s.store.Read(ctx, func(q store.Queries) error {
		clusters, err := q.ListClusters(ctx)
		if err != nil {
			return err
		}
		for _, cl := range clusters {
			rows, err := q.ListClusterChanges(ctx, cl.ID, store.ChangesFromStart(false, MaxChangesKept))
			if err != nil {
				return err
			}
			for _, row := range rows {
				var c server.Change
				if err := json.Unmarshal([]byte(row.Doc), &c); err != nil {
					return err
				}
				c.ObservedAt = c.ObservedAt.UTC()
				machine := ""
				if c.MachineId != nil {
					machine = *c.MachineId
				}
				if canSee(ctx, cl.ID) && anyOf(p.ClusterId, c.ClusterId) && anyOf(p.Kind, c.Kind) && inWindow(c.ObservedAt, p.Since, p.Until) &&
					(p.MachineId == nil || slices.Contains(*p.MachineId, machine)) &&
					(p.PathPrefix == nil || strings.HasPrefix(c.Path, *p.PathPrefix)) &&
					words.Match(search.Change(c, cl.Name)...) {
					items = append(items, c)
				}
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return paginate(items, func(c server.Change) string { return c.Id }, changeSorts[*p.Sort], signature(p), p.Cursor, p.PageSize)
}

// Every page of a list of changes, its order and its cursor are those of all
// the changes sorted and cut at once, for each sort, filter and page size:
// with many changes observed at one time, some that differ by less than the
// microsecond the store keeps, and some written with another offset.
func TestAPageOfTheChangesIsThatOfAllOfThem(t *testing.T) {
	kinds := []server.ChangeKind{server.Added, server.Removed, server.Modified}
	s, _ := newChangesHub(t, 4, 2*changesBatch+30, func(n, i int) server.Change {
		at := changesFrom.Add(time.Duration(i/40)*time.Second + time.Duration(i%3)*200*time.Nanosecond)
		if i%5 == 0 {
			at = at.In(time.FixedZone("", 3*3600))
		}
		// Ids in no order of time or cluster.
		return server.Change{Id: fmt.Sprintf("ch-%03d-%d", (i*137)%997, n), Kind: kinds[i%len(kinds)], ObservedAt: at,
			Path: fmt.Sprintf("machine.%c.x", 'a'+rune(i%4)), MachineId: ptr(fmt.Sprintf("m-%d", i%7))}
	})
	fleet := readsAs(auth.Grant{Role: auth.Admin, Fleet: true})
	two := readsAs(auth.Grant{Role: auth.Viewer, Clusters: []string{"cl-01", "cl-03"}})
	since, until := changesFrom.Add(time.Second), changesFrom.Add(3*time.Second)
	for name, tc := range map[string]struct {
		ctx    context.Context
		params server.ListChangesParams
	}{
		"the fleet":             {fleet, server.ListChangesParams{}},
		"what the caller sees":  {two, server.ListChangesParams{}},
		"one cluster":           {fleet, server.ListChangesParams{ClusterId: &[]string{"cl-02"}}},
		"a cluster not there":   {fleet, server.ListChangesParams{ClusterId: &[]string{"cl-99"}}},
		"a cluster not seen":    {two, server.ListChangesParams{ClusterId: &[]string{"cl-02", "cl-03"}}},
		"a kind":                {fleet, server.ListChangesParams{Kind: &[]server.ChangeKind{server.Removed}}},
		"a machine and a path":  {fleet, server.ListChangesParams{MachineId: &[]string{"m-3"}, PathPrefix: ptr("machine.b")}},
		"a window":              {fleet, server.ListChangesParams{Since: &since, Until: &until}},
		"words of a cluster":    {fleet, server.ListChangesParams{Q: ptr("name-01")}},
		"words that match none": {fleet, server.ListChangesParams{Q: ptr("nothing-of-this")}},
	} {
		t.Run(name, func(t *testing.T) {
			for _, sort := range []server.ChangeSort{server.MinusObservedAt, server.ObservedAt} {
				for _, size := range []int32{1, 7, 50, 200} {
					p := tc.params
					p.Sort, p.PageSize = &sort, &size
					for page := 1; page <= 25; page++ {
						want, wantNext, err := changesWhole(tc.ctx, t, s, p)
						if err != nil {
							t.Fatal(err)
						}
						r, err := s.ListChanges(tc.ctx, server.ListChangesRequestObject{Params: p})
						got, ok := r.(server.ListChanges200JSONResponse)
						if err != nil || !ok {
							t.Fatalf("%T, %v", r, err)
						}
						if !reflect.DeepEqual(got.Items, nonNil(want)) || !reflect.DeepEqual(got.NextCursor, wantNext) {
							t.Fatalf("sort %s, page %d of %d: not the page of all the changes", sort, page, size)
						}
						if p.Cursor = wantNext; wantNext == nil {
							break
						}
					}
				}
			}
		})
	}

	// A cursor of another list is refused as before.
	_, next, err := changesWhole(fleet, t, s, server.ListChangesParams{})
	if err != nil {
		t.Fatal(err)
	}
	r, err := s.ListChanges(fleet, server.ListChangesRequestObject{Params: server.ListChangesParams{Sort: ptr(server.ObservedAt), Cursor: next}})
	if bad, ok := r.(server.ListChanges400ApplicationProblemPlusJSONResponse); err != nil || !ok || bad.Detail == nil || *bad.Detail != errBadCursor.Error() {
		t.Errorf("a cursor of another sort: %T %v, %v", r, r, err)
	}
}

// A page of the fleet's changes reads a bounded part of each cluster's, not
// all that the fleet keeps, and never holds more than its own page.
func TestAPageOfTheChangesReadsABoundedPart(t *testing.T) {
	const clusters, each = 6, 10 * changesBatch
	s, reads := newChangesHub(t, clusters, each, func(n, i int) server.Change {
		return server.Change{Id: fmt.Sprintf("ch-%d-%05d", n, i), Kind: server.Modified, ObservedAt: changesFrom.Add(time.Duration(i)*time.Second + time.Duration(n)*time.Millisecond), Path: "machine.a"}
	})
	fleet := readsAs(auth.Grant{Role: auth.Admin, Fleet: true})
	for _, sort := range []server.ChangeSort{server.MinusObservedAt, server.ObservedAt} {
		var after *string
		for page := range 4 {
			reads.reset()
			r, err := s.ListChanges(fleet, server.ListChangesRequestObject{Params: server.ListChangesParams{Sort: &sort, Cursor: after}})
			got, ok := r.(server.ListChanges200JSONResponse)
			if err != nil || !ok || len(got.Items) != defaultPageSize {
				t.Fatalf("%T, %v", r, err)
			}
			after = got.NextCursor
			if reads.most > changesBatch || reads.rows > clusters*changesBatch {
				t.Errorf("sort %s, page %d: %d of the fleet's %d changes were read, %d at once; want at most %d, %d at once",
					sort, page, reads.rows, clusters*each, reads.most, clusters*changesBatch, changesBatch)
			}
		}
	}

	// A filter by cluster reads no other cluster.
	reads.reset()
	if _, err := s.ListChanges(fleet, server.ListChangesRequestObject{Params: server.ListChangesParams{ClusterId: &[]string{"cl-03"}}}); err != nil {
		t.Fatal(err)
	}
	if len(reads.clusters) != 1 || reads.clusters["cl-03"] == 0 {
		t.Errorf("the changes of cl-03 read those of %v", reads.clusters)
	}

	// However many changes it is given, a page holds itself and one more.
	top, err := newChangeTop(changeSorts[server.MinusObservedAt], "", nil, ptr(int32(5)))
	if err != nil {
		t.Fatal(err)
	}
	for i := range 1000 {
		top.add(server.Change{Id: fmt.Sprint(i), ObservedAt: changesFrom.Add(time.Duration(i*7%1000) * time.Second)})
		if len(top.items) > 6 {
			t.Fatalf("%d changes are held for a page of 5", len(top.items))
		}
	}
}

// The history of a cluster reads the cluster's own changes: what the rest of
// the fleet keeps costs it nothing.
func TestTheHistoryOfAClusterReadsItsOwnChanges(t *testing.T) {
	s, reads := newChangesHub(t, 3, changesBatch+5, func(n, i int) server.Change {
		return server.Change{Id: fmt.Sprintf("ch-%d-%05d", n, i), Kind: server.Modified, ObservedAt: changesFrom.Add(time.Duration(i) * time.Hour / 100), Path: "machine.a", MachineId: ptr("m-1")}
	})
	r, err := s.ListClusterHistory(readsAs(auth.Grant{Role: auth.Admin, Fleet: true}), server.ListClusterHistoryRequestObject{ClusterId: "cl-01"})
	if got, ok := r.(server.ListClusterHistory200JSONResponse); err != nil || !ok || len(got.Items) == 0 {
		t.Fatalf("%T, %v", r, err)
	}
	if !reflect.DeepEqual(reads.clusters, map[string]int{"cl-01": changesBatch + 5}) {
		t.Errorf("the history of cl-01 read the changes of %v", reads.clusters)
	}
}

// A change that cannot be read is an error of the list, not a gap in it.
func TestAChangeThatCannotBeReadIsAnError(t *testing.T) {
	s, reads := newChangesHub(t, 1, 0, nil)
	ctx := context.Background()
	if err := reads.Write(ctx, func(q store.Queries) error {
		return q.InsertChange(ctx, store.Change{ID: "ch-1", ClusterID: "cl-00", ObservedAt: 1, Doc: "{"})
	}); err != nil {
		t.Fatal(err)
	}
	_, err := s.ListChanges(readsAs(auth.Grant{Role: auth.Admin, Fleet: true}), server.ListChangesRequestObject{})
	if syntax := new(json.SyntaxError); !errors.As(err, &syntax) {
		t.Errorf("the list with a change that cannot be read: %v", err)
	}
}
