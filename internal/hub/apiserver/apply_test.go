package apiserver

import (
	"context"
	"database/sql"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/auth"
	"github.com/minosfleet/minosd/internal/hub/events"
	intent "github.com/minosfleet/minosd/internal/intent/intentview"
	"github.com/minosfleet/minosd/internal/link/linkv1alpha1"
	"github.com/minosfleet/minosd/internal/store"
	"github.com/minosfleet/minosd/internal/store/sqlite"
)

// A request shown lost at a read has the time its bound ran out as its
// end, the same at every read, and the same the write records later.
func TestALostRequestShowsAFixedEnd(t *testing.T) {
	sent := time.Date(2026, 11, 26, 12, 0, 0, 0, time.UTC)
	r := store.ApplyRequest{ID: "ar-1", ClusterID: "cl-1", IntentVersion: 1, State: "running", RequestedByKind: "user",
		CreatedAt: store.Micros(sent), UpdatedAt: store.Micros(sent), SentAt: sql.NullInt64{Int64: store.Micros(sent), Valid: true},
		HeardAt: sql.NullInt64{Int64: store.Micros(sent), Valid: true}, Machines: "[]"}
	var ends []time.Time
	for _, later := range []time.Duration{11 * time.Minute, 20 * time.Minute} {
		v, err := applyView(r, sent.Add(later), ApplyLost, nil)
		if err != nil {
			t.Fatal(err)
		}
		if v.State != server.ApplyFailed || v.EndedAt == nil {
			t.Fatalf("not lost: %+v", v)
		}
		ends = append(ends, *v.EndedAt)
	}
	if !ends[0].Equal(ends[1]) || !ends[0].Equal(sent.Add(ApplyLost)) {
		t.Errorf("the end shown moves or is not the bound's: %v", ends)
	}
	_, _, at, _ := applyDue(r, sent.Add(20*time.Minute), ApplyLost)
	if !at.Equal(ends[0]) {
		t.Errorf("the write would record %v, the read showed %v", at, ends[0])
	}
}

// An agent that keeps reporting a canceled request does not keep it open:
// its reports do not move the time heard, so the request ends agentLost at
// the bound counted from the cancel, and the cluster can then be deleted.
func TestReportsDoNotHoldACanceledRequestOpen(t *testing.T) {
	ctx := context.Background()
	db, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "minosd.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	clock := time.Date(2026, 11, 26, 12, 0, 0, 0, time.UTC)
	text := "machine:\n  nodeLabels:\n    example.com/apply: \"1\"\n"
	if err := db.Write(ctx, func(q store.Queries) error {
		if err := q.InsertCluster(ctx, store.Cluster{ID: "cl-1", Name: "one", Etag: "e", CreatedAt: store.Micros(clock), AttachmentState: "connected"}); err != nil {
			return err
		}
		if _, err := q.SetClusterApply(ctx, "cl-1", store.ApplyOnRequest); err != nil {
			return err
		}
		if _, err := q.SetClusterAgentMode(ctx, "cl-1", store.AgentManage, true, 0, 0, 0); err != nil {
			return err
		}
		return q.PutClusterIntent(ctx, store.ClusterIntent{ClusterID: "cl-1", ID: "in-1", Patches: text, Version: 1, Digest: intent.Digest(text), SavedByKind: "anonymous", Etag: "e"})
	}); err != nil {
		t.Fatal(err)
	}
	s, err := New(Options{PatchesStart: true, Store: db, Events: events.NewLog(100), Auth: noRevalidate{}, Log: slog.New(slog.DiscardHandler), AgentStale: time.Minute, AgentSilence: 2 * time.Minute, GroupsMaxAge: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	s.now = func() time.Time { return clock }
	link := &ApplyLink{}
	write := func(fn func(q store.Queries) error) {
		t.Helper()
		if err := db.Write(ctx, fn); err != nil {
			t.Fatal(err)
		}
	}
	created, err := s.CreateApplyRequest(ctx, server.CreateApplyRequestRequestObject{ClusterId: "cl-1", Body: &server.ApplyRequestCreate{IntentVersion: 1}})
	if err != nil {
		t.Fatal(err)
	}
	r, ok := created.(server.CreateApplyRequest201JSONResponse)
	if !ok {
		t.Fatalf("create: %T", created)
	}
	write(func(q store.Queries) error { _, _, err := link.Offer(ctx, q, "cl-1", 1, clock); return err })
	running := &linkv1alpha1.ApplyProgressRequest{Epoch: 1, Stream: "s", Request: r.Body.Id, Phase: linkv1alpha1.ApplyPhase_APPLY_PHASE_RUNNING,
		Machines: []*linkv1alpha1.MachineStep{{Machine: "10.5.0.2", ControlPlane: true, State: "applying"}}}
	write(func(q store.Queries) error { _, _, _, err := link.Progress(ctx, q, "cl-1", running, clock); return err })
	// The cancel comes a while after the last report: its bound counts
	// from the cancel, not from that report.
	clock = clock.Add(5 * time.Minute)
	if _, err := s.CancelApplyRequest(ctx, server.CancelApplyRequestRequestObject{ClusterId: "cl-1", Id: r.Body.Id}); err != nil {
		t.Fatal(err)
	}
	canceledAt := clock
	for range 100 {
		clock = clock.Add(5 * time.Second)
		var stop bool
		write(func(q store.Queries) (err error) {
			_, stop, _, err = link.Progress(ctx, q, "cl-1", running, clock)
			return err
		})
		if !stop {
			t.Fatal("a report of a canceled request is not answered stop")
		}
	}
	if del, err := s.DeleteCluster(ctx, server.DeleteClusterRequestObject{Id: "cl-1"}); err != nil {
		t.Fatal(err)
	} else if _, refused := del.(server.DeleteCluster409ApplicationProblemPlusJSONResponse); !refused {
		t.Fatalf("a cluster with an open request was deleted: %T", del)
	}
	clock = canceledAt.Add(ApplyLost - time.Second)
	early, err := s.GetApplyRequest(ctx, server.GetApplyRequestRequestObject{ClusterId: "cl-1", Id: r.Body.Id})
	if err != nil {
		t.Fatal(err)
	}
	if v := early.(server.GetApplyRequest200JSONResponse); v.State != server.ApplyRunning {
		t.Errorf("a canceled request ended before its bound from the cancel: %s", v.State)
	}
	clock = canceledAt.Add(ApplyLost)
	got, err := s.GetApplyRequest(ctx, server.GetApplyRequestRequestObject{ClusterId: "cl-1", Id: r.Body.Id})
	if err != nil {
		t.Fatal(err)
	}
	if v := got.(server.GetApplyRequest200JSONResponse); v.State != server.ApplyFailed || *v.Reason != server.ApplyReasonAgentLost {
		t.Errorf("a canceled request still reported on after the bound: %s", v.State)
	}
	if del, err := s.DeleteCluster(ctx, server.DeleteClusterRequestObject{Id: "cl-1"}); err != nil {
		t.Fatal(err)
	} else if _, gone := del.(server.DeleteCluster204Response); !gone {
		t.Errorf("the cluster was not deleted after the bound: %T", del)
	}
}

// The reasons the store accepts are the contract's, in both dialects.
func TestTheStoresReasonsAreTheContracts(t *testing.T) {
	want := map[string]bool{}
	for _, r := range []server.ApplyRequestReason{server.ApplyReasonMachineNotConfirmed, server.ApplyReasonUnreachable, server.ApplyReasonMembersUnknown,
		server.ApplyReasonTooManyMachines, server.ApplyReasonBusy, server.ApplyReasonUnexpected, server.ApplyReasonIntentChanged, server.ApplyReasonIntentRefused,
		server.ApplyReasonIntentUnreadable, server.ApplyReasonAgentObserves, server.ApplyReasonNotTaken, server.ApplyReasonAgentLost, server.ApplyReasonCanceled,
		server.ApplyReasonChosenMachineGone, server.ApplyReasonAgentCannotChoose, server.ApplyReasonAgentCannotLayer, server.ApplyReasonMachineLayerUnresolved, server.ApplyReasonAgentCannotRemove, server.ApplyReasonAgentCannotBatch,
		server.ApplyReasonAgentCannotCheckReads} {
		want[string(r)] = true
	}
	gen, err := os.ReadFile("../../api/server/server.gen.go")
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(string(gen), " ApplyRequestReason = \""); n != len(want) {
		t.Fatalf("the contract has %d reasons of a request, this test names %d", n, len(want))
	}
	re := regexp.MustCompile(`reason IS NULL OR reason IN \(([^)]*)\)`)
	for _, d := range []string{"sqlite", "postgres"} {
		// The newest migration that sets the CHECK is the one in force.
		files, err := filepath.Glob("../../store/" + d + "/migrations/*.sql")
		if err != nil || len(files) == 0 {
			t.Fatalf("%s: no migrations: %v", d, err)
		}
		var m [][]byte
		for _, f := range files {
			sql, err := os.ReadFile(f)
			if err != nil {
				t.Fatal(err)
			}
			if found := re.FindSubmatch(sql); found != nil {
				m = found
			}
		}
		if m == nil {
			t.Fatalf("%s: no CHECK of the reason", d)
		}
		got := map[string]bool{}
		for _, v := range strings.Split(string(m[1]), ",") {
			got[strings.Trim(strings.TrimSpace(v), "'")] = true
		}
		if !maps.Equal(got, want) {
			t.Errorf("%s: the store's reasons %v are not the contract's %v", d, got, want)
		}
	}
}

// The agent link is told after the commit of a request made, and of a
// cancel of one the agent was given; not of a cancel of one it never had,
// and not of a create that was refused.
func TestTheAgentIsToldOfARequestAndOfItsStop(t *testing.T) {
	ctx := context.Background()
	db, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "minosd.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	clock := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)
	text := "machine:\n  nodeLabels:\n    example.com/apply: \"1\"\n"
	if err := db.Write(ctx, func(q store.Queries) error {
		if err := q.InsertCluster(ctx, store.Cluster{ID: "cl-1", Name: "one", Etag: "e", CreatedAt: store.Micros(clock), AttachmentState: "connected"}); err != nil {
			return err
		}
		if _, err := q.SetClusterApply(ctx, "cl-1", store.ApplyOnRequest); err != nil {
			return err
		}
		if _, err := q.SetClusterAgentMode(ctx, "cl-1", store.AgentManage, true, 0, 0, 0); err != nil {
			return err
		}
		return q.PutClusterIntent(ctx, store.ClusterIntent{ClusterID: "cl-1", ID: "in-1", Patches: text, Version: 1, Digest: intent.Digest(text), SavedByKind: "anonymous", Etag: "e"})
	}); err != nil {
		t.Fatal(err)
	}
	var told []string
	s, err := New(Options{PatchesStart: true, Store: db, Events: events.NewLog(100), Auth: noRevalidate{}, Log: slog.New(slog.DiscardHandler), AgentStale: time.Minute,
		AgentSilence: 2 * time.Minute, GroupsMaxAge: time.Hour, ApplyWord: func(id string) { told = append(told, id) }})
	if err != nil {
		t.Fatal(err)
	}
	s.now = func() time.Time { return clock }
	create := func() string {
		t.Helper()
		created, err := s.CreateApplyRequest(ctx, server.CreateApplyRequestRequestObject{ClusterId: "cl-1", Body: &server.ApplyRequestCreate{IntentVersion: 1}})
		if err != nil {
			t.Fatal(err)
		}
		if r, ok := created.(server.CreateApplyRequest201JSONResponse); ok {
			return r.Body.Id
		}
		return ""
	}
	cancel := func(id string) {
		t.Helper()
		if _, err := s.CancelApplyRequest(ctx, server.CancelApplyRequestRequestObject{ClusterId: "cl-1", Id: id}); err != nil {
			t.Fatal(err)
		}
	}
	first := create()
	if first == "" || len(told) != 1 || told[0] != "cl-1" {
		t.Fatalf("a request made: %q, told %v", first, told)
	}
	// Pending: the agent never had it, and nothing is told.
	cancel(first)
	if len(told) != 1 {
		t.Errorf("a cancel of a pending request was told: %v", told)
	}
	second := create()
	if len(told) != 2 {
		t.Fatalf("the second request: told %v", told)
	}
	if err := db.Write(ctx, func(q store.Queries) error { _, _, err := (&ApplyLink{}).Offer(ctx, q, "cl-1", 1, clock); return err }); err != nil {
		t.Fatal(err)
	}
	cancel(second)
	if len(told) != 3 {
		t.Errorf("a cancel of a sent request: told %v", told)
	}
	// A second cancel changes nothing and tells nothing; a create refused
	// while that request is open tells nothing either.
	cancel(second)
	if id := create(); id != "" || len(told) != 3 {
		t.Errorf("a refused create (%q) or a repeated cancel was told: %v", id, told)
	}
}

// The fleet's list filters on the state shown, not the state stored: a
// request never taken is stored pending and shown failed once its bound has
// run out, so it leaves a list of pending requests (read from the open rows)
// and joins one of failed requests (read from every row). A request of a
// cluster the caller has no role on is in neither, and a caller with no
// principal sees nothing.
func TestTheFleetsListFiltersOnTheStateShown(t *testing.T) {
	ctx := context.Background()
	db, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "minosd.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	clock := time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC)
	text := "machine:\n  nodeLabels:\n    example.com/apply: \"1\"\n"
	for _, id := range []string{"cl-1", "cl-2"} {
		if err := db.Write(ctx, func(q store.Queries) error {
			if err := q.InsertCluster(ctx, store.Cluster{ID: id, Name: id, Etag: "e", CreatedAt: store.Micros(clock), AttachmentState: "connected"}); err != nil {
				return err
			}
			if _, err := q.SetClusterApply(ctx, id, store.ApplyOnRequest); err != nil {
				return err
			}
			if _, err := q.SetClusterAgentMode(ctx, id, store.AgentManage, true, 0, 0, 0); err != nil {
				return err
			}
			return q.PutClusterIntent(ctx, store.ClusterIntent{ClusterID: id, ID: "in-" + id, Patches: text, Version: 1, Digest: intent.Digest(text), SavedByKind: "anonymous", Etag: "e"})
		}); err != nil {
			t.Fatal(err)
		}
	}
	s, err := New(Options{PatchesStart: true, Store: db, Events: events.NewLog(100), Auth: noRevalidate{}, Log: slog.New(slog.DiscardHandler), AgentStale: time.Minute, AgentSilence: 2 * time.Minute, GroupsMaxAge: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	s.now = func() time.Time { return clock }
	ids := map[string]string{}
	for _, id := range []string{"cl-1", "cl-2"} {
		created, err := s.CreateApplyRequest(ctx, server.CreateApplyRequestRequestObject{ClusterId: id, Body: &server.ApplyRequestCreate{IntentVersion: 1}})
		if err != nil {
			t.Fatal(err)
		}
		r, ok := created.(server.CreateApplyRequest201JSONResponse)
		if !ok {
			t.Fatalf("create on %s: %T", id, created)
		}
		ids[r.Body.Id] = id
	}
	viewer := auth.WithPrincipal(ctx, &auth.Principal{Kind: auth.KindUser, UserID: "us-1", Grants: []auth.Grant{{Role: auth.Viewer, Clusters: []string{"cl-1"}}}})
	list := func(ctx context.Context, states ...server.ApplyRequestState) []string {
		t.Helper()
		p := server.ListFleetApplyRequestsParams{}
		if states != nil {
			p.State = &states
		}
		resp, err := s.ListFleetApplyRequests(ctx, server.ListFleetApplyRequestsRequestObject{Params: p})
		if err != nil {
			t.Fatal(err)
		}
		page, ok := resp.(server.ListFleetApplyRequests200JSONResponse)
		if !ok {
			t.Fatalf("list: %T", resp)
		}
		var out []string
		for _, r := range page.Items {
			out = append(out, ids[r.Id]+" "+string(r.State))
		}
		return out
	}
	check := func(what string, got []string, want ...string) {
		t.Helper()
		if strings.Join(got, ",") != strings.Join(want, ",") {
			t.Errorf("%s: %v, want %v", what, got, want)
		}
	}
	check("pending, at once", list(viewer, server.ApplyPending), "cl-1 pending")
	check("every state, at once", list(viewer), "cl-1 pending")
	check("no principal", list(ctx))
	clock = clock.Add(ApplyLost)
	check("pending, after the bound", list(viewer, server.ApplyPending))
	check("failed, after the bound", list(viewer, server.ApplyFailed), "cl-1 failed")
	check("pending or failed, after the bound", list(viewer, server.ApplyPending, server.ApplyFailed), "cl-1 failed")
}
