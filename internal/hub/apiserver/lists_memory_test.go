package apiserver

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"log/slog"
	"math"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/auth"
	"github.com/minosfleet/minosd/internal/history"
	"github.com/minosfleet/minosd/internal/hub/events"
	intent "github.com/minosfleet/minosd/internal/intent/intentview"
	"github.com/minosfleet/minosd/internal/store"
	"github.com/minosfleet/minosd/internal/store/sqlite"
)

// heldReads is a store that looks at what is held in memory each time a
// large row is read: the reports of a cluster, or an apply request with its
// logs.
type heldReads struct {
	store.Store
	weigh       bool
	first, most uint64
	whole       int // the apply and upgrade requests read whole
}

type heldQueries struct {
	store.Queries
	h *heldReads
}

func (h *heldReads) Read(ctx context.Context, fn func(store.Queries) error) error {
	return h.Store.Read(ctx, func(q store.Queries) error { return fn(heldQueries{q, h}) })
}

func (h *heldReads) reset(weigh bool) {
	h.weigh, h.first, h.most, h.whole = weigh, 0, 0, 0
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

// leastGrew is the least that read made the memory grow in a few tries, or
// the first that is within limit. The whole process is weighed: what else
// it holds (pools, the database's pages) comes and goes and is in some of
// the tries, what read itself holds is in each.
func (h *heldReads) leastGrew(limit uint64, read func()) uint64 {
	least := uint64(math.MaxUint64)
	for range 6 {
		h.reset(true)
		read()
		if least = min(least, h.grew()); least <= limit {
			break
		}
	}
	return least
}

func (q heldQueries) ListIntentReports(ctx context.Context, clusterID string) ([]store.IntentReport, error) {
	q.h.look()
	return q.Queries.ListIntentReports(ctx, clusterID)
}

func (q heldQueries) GetApplyRequest(ctx context.Context, id string) (store.ApplyRequest, error) {
	q.h.look()
	q.h.whole++
	return q.Queries.GetApplyRequest(ctx, id)
}

func (q heldQueries) ListApplyRequests(ctx context.Context, clusterID string) ([]store.ApplyRequest, error) {
	rows, err := q.Queries.ListApplyRequests(ctx, clusterID)
	q.h.whole += len(rows)
	return rows, err
}

func (q heldQueries) GetUpgradeRequest(ctx context.Context, id string) (store.UpgradeRequest, error) {
	q.h.whole++
	return q.Queries.GetUpgradeRequest(ctx, id)
}

func (q heldQueries) ListUpgradeRequests(ctx context.Context, clusterID string) ([]store.UpgradeRequest, error) {
	rows, err := q.Queries.ListUpgradeRequests(ctx, clusterID)
	q.h.whole += len(rows)
	return rows, err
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
	s, err := New(Options{PatchesStart: true, Store: held, Events: events.NewLog(100), Auth: noRevalidate{}, Log: slog.New(slog.DiscardHandler), AgentStale: time.Minute, AgentSilence: 2 * time.Minute, GroupsMaxAge: time.Hour})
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
	// One report alone is this long as text, and longer read.
	all := uint64(clusters * len(report))
	grew := held.leastGrew(all/4, func() {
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
	})
	if held.first == 0 || grew > all/4 {
		t.Errorf("%d kB more were held at a later cluster than at the first; the reports of the %d clusters are %d kB", grew>>10, clusters, all>>10)
	}
}

// newAppliesHub is a hub whose clusters keep each requests, some at one
// time, in every state, with a log for each machine; the older of the open
// ones are past their bound.
func newAppliesHub(t *testing.T, clusters, each, machines, logSteps int) (*Server, *heldReads) {
	ctx := context.Background()
	states := []string{"done", "failed", "canceled", "done", "running", "sent", "pending"}
	return newHeldHub(t, func(q store.Queries) error {
		if err := q.InsertUser(ctx, store.User{ID: "us-1", Issuer: "i", Subject: "s", Email: sql.NullString{String: "a@example.test", Valid: true}, Etag: "e"}); err != nil {
			return err
		}
		for n := range clusters {
			id := fmt.Sprintf("cl-%02d", n)
			if err := q.InsertCluster(ctx, store.Cluster{ID: id, Name: "name-" + id, Etag: "e", CreatedAt: 1, AttachmentState: "connected"}); err != nil {
				return err
			}
			for i := range machines {
				addr := fmt.Sprintf("10.5.0.%d", i+2)
				m := server.Machine{Id: MachineID(id, addr), ClusterId: id, Addresses: []string{addr}}
				if i%5 == 4 {
					continue // gone from the cluster since
				}
				if err := q.UpsertMachine(ctx, store.Machine{ID: m.Id, ClusterID: id, Doc: mustJSON(m)}); err != nil {
					return err
				}
			}
			for i := range each {
				at := listsNow.Add(-time.Duration((each-i)/3) * 9 * time.Minute)
				r := store.ApplyRequest{ID: fmt.Sprintf("ar-%03d-%d", (i*137)%997, n), ClusterID: id, IntentVersion: 1, IntentDigest: "d", State: states[i%len(states)],
					RequestedByKind: "user", RequestedByID: sql.NullString{String: "us-1", Valid: true}, CreatedAt: store.Micros(at), UpdatedAt: store.Micros(at)}
				if r.State != "pending" {
					r.SentAt = sql.NullInt64{Int64: store.Micros(at.Add(time.Second)), Valid: true}
					r.StartedAt = r.SentAt
				}
				if applyFinal(r.State) {
					r.AgentEnded, r.EndedAt = true, sql.NullInt64{Int64: store.Micros(at.Add(4 * time.Minute)), Valid: true}
				}
				var steps []applyStep
				for k := range machines {
					st := applyStep{Machine: fmt.Sprintf("10.5.0.%d", k+2), State: []string{"confirmed", "applying", "pending", "refused", "rolledBack"}[(i+k)%5]}
					if st.State != "pending" {
						st.StartedAt = store.Micros(at.Add(2 * time.Second))
					}
					if st.State == "confirmed" || st.State == "rolledBack" {
						st.EndedAt = store.Micros(at.Add(30 * time.Second))
					}
					for j := range logSteps {
						st.Steps = append(st.Steps, applyLogStep{Step: "read", Outcome: "done", At: store.Micros(at), Paths: []applyLogPath{{Document: "v1alpha1", Path: fmt.Sprintf("machine.sysctls.some.long.name.of.a.setting.%d", j)}}})
					}
					steps = append(steps, st)
				}
				r.Machines = mustJSON(steps)
				if err := q.InsertApplyRequest(ctx, r); err != nil {
					return err
				}
			}
			for i := range 40 {
				at := listsNow.Add(-time.Duration(i) * 100 * time.Second)
				c := server.Change{Id: fmt.Sprintf("ch-%d-%03d", n, i), ClusterId: id, Kind: server.Modified, ObservedAt: at, Path: "machine.a", MachineId: ptr(MachineID(id, fmt.Sprintf("10.5.0.%d", i%machines+2)))}
				if err := q.InsertChange(ctx, store.Change{ID: c.Id, ClusterID: id, ObservedAt: store.Micros(at), Doc: mustJSON(c)}); err != nil {
					return err
				}
			}
		}
		return nil
	})
}

// appliesWhole is every kept request of the clusters as a read of it alone
// shows it.
func appliesWhole(t *testing.T, s *Server, clusters ...string) (out []server.ApplyRequest) {
	t.Helper()
	ctx := context.Background()
	if err := s.store.Read(ctx, func(q store.Queries) error {
		for _, id := range clusters {
			machines, err := machineIDs(ctx, q, id)
			if err != nil {
				return err
			}
			rows, err := q.ListApplyRequests(ctx, id)
			if err != nil {
				return err
			}
			for _, r := range rows {
				v, err := applyView(r, listsNow, ApplyLost, machines)
				if err != nil {
					return err
				}
				if err := nameRequest(ctx, q, &v); err != nil {
					return err
				}
				out = append(out, v)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	return out
}

func asText(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// Every page of a list of apply requests, its order and its cursor are
// those of all the requests read whole, filtered, sorted and cut at once.
func TestAPageOfApplyRequestsIsThatOfAllOfThem(t *testing.T) {
	s, held := newAppliesHub(t, 3, 23, 6, 2)
	fleet := readsAs(auth.Grant{Role: auth.Admin, Fleet: true})
	two := readsAs(auth.Grant{Role: auth.Viewer, Clusters: []string{"cl-00", "cl-02"}})
	whole := map[string][]server.ApplyRequest{"fleet": appliesWhole(t, s, "cl-00", "cl-01", "cl-02"), "two": appliesWhole(t, s, "cl-00", "cl-02"), "one": appliesWhole(t, s, "cl-01")}
	created := func(r server.ApplyRequest) string { return r.CreatedAt.UTC().Format(sortableTime) }
	for _, states := range []*[]server.ApplyRequestState{nil, {}, {server.ApplyFailed}, {server.ApplyRunning, server.ApplySent, server.ApplyPending}, {server.ApplyDone, server.ApplyRunning}} {
		for _, sort := range []server.ApplyRequestSort{server.ApplyRequestSortMinusCreatedAt, server.ApplyRequestSortCreatedAt} {
			for _, size := range []int32{1, 7, 200} {
				for who, all := range whole {
					var after *string
					for page := 1; ; page++ {
						var items []server.ApplyRequest
						for _, r := range all {
							if states == nil || contains(*states, r.State) {
								items = append(items, r)
							}
						}
						spec := sortSpec[server.ApplyRequest]{key: created, desc: sort == server.ApplyRequestSortMinusCreatedAt}
						var (
							sig       string
							got, want []server.ApplyRequest
							gotNext   *string
						)
						held.reset(false)
						if who == "one" {
							p := server.ListApplyRequestsParams{State: states, Sort: &sort, PageSize: &size, Cursor: after}
							sig = signature(p, "cl-01")
							r, err := s.ListApplyRequests(fleet, server.ListApplyRequestsRequestObject{ClusterId: "cl-01", Params: p})
							v, ok := r.(server.ListApplyRequests200JSONResponse)
							if err != nil || !ok {
								t.Fatalf("%T, %v", r, err)
							}
							got, gotNext = v.Items, v.NextCursor
						} else {
							p := server.ListFleetApplyRequestsParams{State: states, Sort: &sort, PageSize: &size, Cursor: after}
							sig = signature(p)
							ctx := fleet
							if who == "two" {
								ctx = two
							}
							r, err := s.ListFleetApplyRequests(ctx, server.ListFleetApplyRequestsRequestObject{Params: p})
							v, ok := r.(server.ListFleetApplyRequests200JSONResponse)
							if err != nil || !ok {
								t.Fatalf("%T, %v", r, err)
							}
							got, gotNext = v.Items, v.NextCursor
						}
						if held.whole > len(got) {
							t.Fatalf("%s: a page of %d requests read %d with their logs", who, len(got), held.whole)
						}
						want, wantNext, err := paginate(items, func(r server.ApplyRequest) string { return r.Id }, spec, sig, after, &size)
						if err != nil {
							t.Fatal(err)
						}
						if asText(t, got) != asText(t, nonNil(want)) || !reflect.DeepEqual(gotNext, wantNext) {
							t.Fatalf("%s, states %v, sort %s, page %d of %d: not the page of all the requests", who, states, sort, page, size)
						}
						if after = wantNext; after == nil {
							break
						}
					}
				}
			}
		}
	}
	// One alone is the same, and one of another cluster is not there.
	want := whole["one"][3]
	r, err := s.GetApplyRequest(fleet, server.GetApplyRequestRequestObject{ClusterId: "cl-01", Id: want.Id})
	if got, ok := r.(server.GetApplyRequest200JSONResponse); err != nil || !ok || asText(t, got) != asText(t, want) {
		t.Errorf("one request: %T, %v", r, err)
	}
	if r, err := s.GetApplyRequest(fleet, server.GetApplyRequestRequestObject{ClusterId: "cl-00", Id: want.Id}); err != nil {
		t.Error(err)
	} else if _, ok := r.(server.GetApplyRequest404ApplicationProblemPlusJSONResponse); !ok {
		t.Errorf("a request of another cluster: %T", r)
	}
	bad := "x"
	if r, err := s.ListApplyRequests(fleet, server.ListApplyRequestsRequestObject{ClusterId: "cl-01", Params: server.ListApplyRequestsParams{Cursor: &bad}}); err != nil {
		t.Error(err)
	} else if _, ok := r.(server.ListApplyRequests400ApplicationProblemPlusJSONResponse); !ok {
		t.Errorf("a cursor that is none: %T", r)
	}
}

// Every page of a history is that of the feed made from every request read
// whole: which change went through which request, and the logs.
func TestAPageOfTheHistoryIsThatOfTheWholeFeed(t *testing.T) {
	s, _ := newAppliesHub(t, 2, 23, 6, 2)
	fleet := readsAs(auth.Grant{Role: auth.Admin, Fleet: true})
	applies := appliesWhole(t, s, "cl-01")
	var changes []server.Change
	if err := s.store.Read(fleet, func(q store.Queries) error {
		return eachChange(fleet, q, "cl-01", store.ChangesFromStart(false, changesBatch), nil, func(c server.Change) { changes = append(changes, c) })
	}); err != nil {
		t.Fatal(err)
	}
	through := 0
	for _, kinds := range []*[]server.HistoryKind{nil, {server.HistoryKindApply}, {server.HistoryKindChange}} {
		for _, sort := range []server.HistorySort{server.HistoryDescending, server.HistoryAscending} {
			for _, size := range []int32{3, 200} {
				var asked []server.HistoryKind
				if kinds != nil {
					asked = *kinds
				}
				entries, err := history.Entries(nil, applies, nil, changes, asked, history.NamerFor(nil), listsNow)
				if err != nil {
					t.Fatal(err)
				}
				p := server.ListClusterHistoryParams{Kind: kinds, Sort: &sort, PageSize: &size}
				for {
					page, next, err := paginate(entries, history.EntryID, sortSpec[history.Entry]{key: history.SortKey, desc: sort == server.HistoryDescending}, signature(p, "cl-01"), p.Cursor, p.PageSize)
					if err != nil {
						t.Fatal(err)
					}
					want := []server.HistoryEntry{}
					for _, e := range page {
						want = append(want, e.Item)
					}
					r, err := s.ListClusterHistory(fleet, server.ListClusterHistoryRequestObject{ClusterId: "cl-01", Params: p})
					got, ok := r.(server.ListClusterHistory200JSONResponse)
					if err != nil || !ok {
						t.Fatalf("%T, %v", r, err)
					}
					text := asText(t, got.Items)
					if text != asText(t, want) || !reflect.DeepEqual(got.NextCursor, next) {
						t.Fatalf("kinds %v, sort %s, size %d: not the page of the whole feed", asked, sort, size)
					}
					through += strings.Count(text, `"applyRequestId"`)
					if p.Cursor = next; next == nil {
						break
					}
				}
			}
		}
	}
	if through == 0 {
		t.Error("no change of the test went through a request")
	}
}

// A page of the history holds the logs of its own requests: those of the
// others are let go as each is read.
func TestAPageOfTheHistoryHoldsItsOwnLogs(t *testing.T) {
	const each = 40
	s, held := newAppliesHub(t, 1, each, 12, 16)
	size := int32(2)
	var all uint64
	read := func() {
		r, err := s.ListClusterHistory(readsAs(auth.Grant{Role: auth.Admin, Fleet: true}),
			server.ListClusterHistoryRequestObject{ClusterId: "cl-00", Params: server.ListClusterHistoryParams{Kind: &[]server.HistoryKind{server.HistoryKindApply}, PageSize: &size}})
		got, ok := r.(server.ListClusterHistory200JSONResponse)
		if err != nil || !ok || len(got.Items) != int(size) {
			t.Fatalf("%T, %v", r, err)
		}
		all = uint64(each * len(asText(t, got.Items)) / int(size))
	}
	read()
	grew := held.leastGrew(all/4, read)
	if held.first == 0 || grew > all/4 {
		t.Errorf("%d kB more were held at a later request than at the first, for a page of %d; the %d kept are %d kB", grew>>10, size, each, all>>10)
	}
}
