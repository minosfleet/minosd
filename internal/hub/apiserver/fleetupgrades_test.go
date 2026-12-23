package apiserver

import (
	"context"
	"database/sql"
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/auth"
	"github.com/minosfleet/minosd/internal/store"
)

// Every page of a list of upgrade requests, a cluster's or the fleet's, is
// that of all the requests read whole, filtered, sorted and cut at once: the
// light rows the filter reads give each request the state a read of it
// shows, past its bound, resumed, paused or canceled.
func TestAPageOfUpgradeRequestsIsThatOfAllOfThem(t *testing.T) {
	ctx := context.Background()
	ago := func(d time.Duration) sql.NullInt64 {
		return sql.NullInt64{Int64: store.Micros(listsNow.Add(-d)), Valid: true}
	}
	// Each is asked for an hour ago or longer, so that its state now is what
	// the row says of the time since.
	shapes := []func(r *store.UpgradeRequest){
		func(r *store.UpgradeRequest) { r.State, r.EndedAt = "done", ago(50*time.Minute) },
		// Canceled by another person than the one who asked.
		func(r *store.UpgradeRequest) {
			r.State, r.EndedAt = "canceled", ago(50*time.Minute)
			r.CanceledByKind, r.CanceledByID = sql.NullString{String: "user", Valid: true}, sql.NullString{String: "us-2", Valid: true}
		},
		// Taken and heard of a minute ago; not heard of for long.
		func(r *store.UpgradeRequest) {
			r.State, r.SentAt, r.HeardAt = "running", ago(55*time.Minute), ago(time.Minute)
		},
		func(r *store.UpgradeRequest) {
			r.State, r.SentAt, r.HeardAt = "running", ago(55*time.Minute), ago(30*time.Minute)
		},
		// Given again a minute ago, heard of before that.
		func(r *store.UpgradeRequest) {
			r.State, r.SentAt, r.HeardAt = "sent", ago(time.Minute), ago(30*time.Minute)
		},
		// A pause waits for its caller; resumed a minute ago, for the agent.
		func(r *store.UpgradeRequest) {
			r.State, r.SentAt, r.HeardAt = "paused", ago(55*time.Minute), ago(30*time.Minute)
		},
		func(r *store.UpgradeRequest) {
			r.State, r.SentAt, r.HeardAt, r.ResumeAsked, r.UpdatedAt = "running", ago(55*time.Minute), ago(30*time.Minute), true, ago(time.Minute).Int64
		},
		// Canceled in a pause a minute ago; canceled long ago and still heard
		// of, past its drain.
		func(r *store.UpgradeRequest) {
			r.State, r.SentAt, r.HeardAt, r.CancelRequested, r.CancelAt = "paused", ago(55*time.Minute), ago(30*time.Minute), true, ago(time.Minute)
		},
		func(r *store.UpgradeRequest) {
			r.State, r.SentAt, r.HeardAt, r.CancelRequested, r.CancelAt = "running", ago(55*time.Minute), ago(time.Minute), true, ago(45*time.Minute)
		},
		// Canceled a quarter of an hour ago: its drain may still go on.
		func(r *store.UpgradeRequest) {
			r.State, r.SentAt, r.HeardAt, r.CancelRequested, r.CancelAt = "running", ago(55*time.Minute), ago(time.Minute), true, ago(15*time.Minute)
		},
		func(r *store.UpgradeRequest) { r.State = "pending" },
		func(r *store.UpgradeRequest) { r.State, r.CreatedAt = "pending", ago(time.Second).Int64 },
	}
	clusters := []string{"cl-00", "cl-01", "cl-02"}
	s, held := newHeldHub(t, func(q store.Queries) error {
		if err := q.InsertUser(ctx, store.User{ID: "us-1", Issuer: "i", Subject: "s", Email: sql.NullString{String: "a@example.test", Valid: true}, Etag: "e"}); err != nil {
			return err
		}
		if err := q.InsertUser(ctx, store.User{ID: "us-2", Issuer: "i", Subject: "s2", Email: sql.NullString{String: "b@example.test", Valid: true}, Etag: "e"}); err != nil {
			return err
		}
		for n, id := range clusters {
			if err := q.InsertCluster(ctx, store.Cluster{ID: id, Name: "name-" + id, Etag: "e", CreatedAt: 1, AttachmentState: "connected"}); err != nil {
				return err
			}
			// The machine has an address in every cluster, and an id of its own.
			if err := q.UpsertMachine(ctx, store.Machine{ID: MachineID(id, "192.0.2.1"), ClusterID: id, Doc: "{}"}); err != nil {
				return err
			}
			for i, shape := range shapes {
				at := listsNow.Add(-time.Hour - time.Duration(i/2)*time.Minute)
				r := store.UpgradeRequest{ID: fmt.Sprintf("up-%03d-%d", (i*137)%997, n), ClusterID: id, Kind: "talos", ToVersion: "v1.14.7", Drain: true, DrainTimeoutSeconds: 600,
					RequestedByKind: "user", RequestedByID: sql.NullString{String: "us-1", Valid: true}, CreatedAt: store.Micros(at), UpdatedAt: store.Micros(at), Machines: `[{"machine":"192.0.2.1","state":"pending"}]`}
				shape(&r)
				if err := q.InsertUpgradeRequest(ctx, r); err != nil {
					return err
				}
			}
		}
		return nil
	})
	fleet := readsAs(auth.Grant{Role: auth.Admin, Fleet: true})
	two := readsAs(auth.Grant{Role: auth.Viewer, Clusters: []string{"cl-00", "cl-02"}})
	whole := func(ids ...string) (out []server.UpgradeRequest) {
		for _, id := range ids {
			rows, machines, names, _, err := s.upgradeRows(ctx, id)
			if err != nil {
				t.Fatal(err)
			}
			for _, r := range rows {
				v, err := upgradeView(r, listsNow, UpgradeNotTaken, ApplyLost, machines)
				if err != nil {
					t.Fatal(err)
				}
				for _, a := range upgradeActors(&v) {
					names.fill(a)
				}
				out = append(out, v)
			}
		}
		return out
	}
	for _, r := range whole("cl-01") {
		if r.Machines[0].MachineId == nil || r.State == server.UpgradeCanceled && r.EndedAt.Equal(listsNow.Add(-50*time.Minute)) && (r.CanceledBy == nil || r.CanceledBy.Name == nil) {
			t.Fatalf("the test's request has no machine's id or no name of who canceled it:\n%s", asText(t, r))
		}
	}
	created := func(r server.UpgradeRequest) string { return r.CreatedAt.UTC().Format(sortableTime) }
	seen := map[server.UpgradeRequestState]bool{}
	for who, all := range map[string][]server.UpgradeRequest{"fleet": whole(clusters...), "two": whole("cl-00", "cl-02"), "one": whole("cl-01")} {
		for _, states := range []*[]server.UpgradeRequestState{nil, {server.UpgradeFailed}, {server.UpgradeSent, server.UpgradeRunning, server.UpgradePaused}, {server.UpgradePending}, {server.UpgradeDone, server.UpgradeRunning}} {
			for _, sort := range []server.UpgradeRequestSort{server.UpgradeRequestSortMinusCreatedAt, server.UpgradeRequestSortCreatedAt} {
				for _, size := range []int32{2, 200} {
					var items []server.UpgradeRequest
					for _, r := range all {
						if seen[r.State] = true; states == nil || contains(*states, r.State) {
							items = append(items, r)
						}
					}
					spec := sortSpec[server.UpgradeRequest]{key: created, desc: sort == server.UpgradeRequestSortMinusCreatedAt}
					var after *string
					for {
						var (
							sig     string
							got     []server.UpgradeRequest
							gotNext *string
						)
						held.reset(false)
						if who == "one" {
							p := server.ListUpgradeRequestsParams{State: states, Sort: &sort, PageSize: &size, Cursor: after}
							sig = signature(p, "cl-01")
							r, err := s.ListUpgradeRequests(fleet, server.ListUpgradeRequestsRequestObject{ClusterId: "cl-01", Params: p})
							v, ok := r.(server.ListUpgradeRequests200JSONResponse)
							if err != nil || !ok {
								t.Fatalf("%T, %v", r, err)
							}
							got, gotNext = v.Items, v.NextCursor
						} else {
							p := server.ListFleetUpgradeRequestsParams{State: states, Sort: &sort, PageSize: &size, Cursor: after}
							sig = signature(p)
							as := fleet
							if who == "two" {
								as = two
							}
							r, err := s.ListFleetUpgradeRequests(as, server.ListFleetUpgradeRequestsRequestObject{Params: p})
							v, ok := r.(server.ListFleetUpgradeRequests200JSONResponse)
							if err != nil || !ok {
								t.Fatalf("%T, %v", r, err)
							}
							got, gotNext = v.Items, v.NextCursor
						}
						if held.whole > len(got) {
							t.Fatalf("%s: a page of %d requests read %d with their logs", who, len(got), held.whole)
						}
						want, wantNext, err := paginate(items, func(r server.UpgradeRequest) string { return r.Id }, spec, sig, after, &size)
						if err != nil {
							t.Fatal(err)
						}
						if asText(t, got) != asText(t, nonNil(want)) || !reflect.DeepEqual(gotNext, wantNext) {
							t.Fatalf("%s, states %v, sort %s, pages of %d: not the page of all the requests:\n%s\nwant\n%s", who, states, sort, size, asText(t, got), asText(t, want))
						}
						if after = wantNext; after == nil {
							break
						}
					}
				}
			}
		}
	}
	for _, st := range []server.UpgradeRequestState{server.UpgradeDone, server.UpgradeCanceled, server.UpgradeFailed, server.UpgradeSent, server.UpgradeRunning, server.UpgradePaused, server.UpgradePending} {
		if !seen[st] {
			t.Errorf("no request of the test is %s", st)
		}
	}
}
