package apiserver

import (
	"database/sql"
	"encoding/hex"
	"log/slog"
	"path/filepath"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/hub/events"
	intent "github.com/minosfleet/minosd/internal/intent/intentview"
	"github.com/minosfleet/minosd/internal/store"
	"github.com/minosfleet/minosd/internal/store/sqlite"
)

// TestAClusterReadCountsItsMachinesAgainstTheIntent: the review saw the
// fleet overview say "Nothing needs attention" while a cluster's intent
// was invalid on its machines; only the cluster's own page read the
// comparison. A read of the cluster, alone or in the list, now carries
// its machines counted by their worst path, as its Intent tab counts them.
func TestAClusterReadCountsItsMachinesAgainstTheIntent(t *testing.T) {
	ctx := asFleetAdmin()
	db, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "minosd.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	now := time.Date(2026, 12, 13, 18, 41, 2, 0, time.UTC)
	text := unique(t)
	// A text this hub refuses, unique so that its verdict is not kept yet.
	refused := "machine:\n  token: x" + hex.EncodeToString([]byte(unique(t))[44:52]) + "\n"
	report := func(machine, paths string, at time.Time) store.IntentReport {
		return store.IntentReport{MachineID: machine, ClusterID: "cl-1", IntentVersion: 1, IntentDigest: intent.Digest(text),
			TalosVersion: "v1.14.5", ReportedAt: store.Micros(at), Paths: paths}
	}
	if err := db.Write(ctx, func(q store.Queries) error {
		if err := q.InsertCluster(ctx, store.Cluster{ID: "cl-1", Name: "cl-1", Etag: "e", CreatedAt: store.Micros(now), AttachmentState: string(server.AttachmentStateConnected)}); err != nil {
			return err
		}
		observed := `{"observedAt":"2026-12-13T18:41:02Z","talosVersions":["v1.14.5"],"health":"healthy","machines":{"total":3,"controlPlane":1,"worker":2,"ready":3}}`
		if err := q.UpsertClusterObserved(ctx, store.ClusterObserved{ClusterID: "cl-1", LastSeenAt: sql.NullInt64{Int64: store.Micros(now), Valid: true}, Observed: sql.NullString{String: observed, Valid: true}}); err != nil {
			return err
		}
		for _, m := range []string{"mc-1", "mc-2", "mc-3", "mc-4"} {
			if err := q.UpsertMachine(ctx, store.Machine{ID: m, ClusterID: "cl-1", Doc: `{"id":"` + m + `","clusterId":"cl-1","hostname":"` + m + `"}`}); err != nil {
				return err
			}
		}
		if err := q.PutClusterIntent(ctx, store.ClusterIntent{ClusterID: "cl-1", ID: "in-1", Patches: text, Version: 1, Digest: intent.Digest(text),
			SavedByKind: string(server.ActorKindAnonymous), SavedAt: store.Micros(now), CreatedAt: store.Micros(now), Etag: "e-1"}); err != nil {
			return err
		}
		if err := q.PutIntentReport(ctx, report("mc-1", `[{"document":"v1alpha1","path":"a","state":"matches"},{"document":"v1alpha1","path":"b","state":"invalid"}]`, now.Add(-time.Minute))); err != nil {
			return err
		}
		if err := q.PutIntentReport(ctx, report("mc-2", `[{"document":"v1alpha1","path":"a","state":"differs"}]`, now)); err != nil {
			return err
		}
		// Against another text of the version: not compared, its invalid path not counted.
		old := report("mc-4", `[{"document":"v1alpha1","path":"a","state":"invalid"}]`, now.Add(time.Minute))
		old.IntentDigest = "sha256:0000000000000000000000000000000000000000000000000000000000000000"
		if err := q.PutIntentReport(ctx, old); err != nil {
			return err
		}
		// A second cluster whose stored text this hub refuses: its reports
		// are not shown, so nothing is counted but not compared.
		if err := q.InsertCluster(ctx, store.Cluster{ID: "cl-2", Name: "cl-2", Etag: "e", CreatedAt: store.Micros(now), AttachmentState: string(server.AttachmentStateConnected)}); err != nil {
			return err
		}
		observed2 := `{"observedAt":"2026-12-13T18:41:02Z","talosVersions":["v1.14.5"],"health":"healthy","machines":{"total":1,"controlPlane":1,"worker":0,"ready":1}}`
		if err := q.UpsertClusterObserved(ctx, store.ClusterObserved{ClusterID: "cl-2", LastSeenAt: sql.NullInt64{Int64: store.Micros(now), Valid: true}, Observed: sql.NullString{String: observed2, Valid: true}}); err != nil {
			return err
		}
		if err := q.UpsertMachine(ctx, store.Machine{ID: "mc-9", ClusterID: "cl-2", Doc: `{"id":"mc-9","clusterId":"cl-2","hostname":"mc-9"}`}); err != nil {
			return err
		}
		if err := q.PutClusterIntent(ctx, store.ClusterIntent{ClusterID: "cl-2", ID: "in-2", Patches: refused, Version: 1, Digest: intent.Digest(refused),
			SavedByKind: string(server.ActorKindAnonymous), SavedAt: store.Micros(now), CreatedAt: store.Micros(now), Etag: "e-2"}); err != nil {
			return err
		}
		return q.PutIntentReport(ctx, store.IntentReport{MachineID: "mc-9", ClusterID: "cl-2", IntentVersion: 1, IntentDigest: intent.Digest(refused),
			TalosVersion: "v1.14.5", ReportedAt: store.Micros(now), Paths: `[{"document":"v1alpha1","path":"machine.token","state":"invalid"}]`})
	}); err != nil {
		t.Fatal(err)
	}
	s, err := New(Options{PatchesStart: true, Store: db, Events: events.NewLog(100), Auth: noRevalidate{}, Log: slog.New(slog.DiscardHandler), AgentStale: time.Minute, AgentSilence: 2 * time.Minute, GroupsMaxAge: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	want := server.IntentNodeCounts{Invalid: 1, Differs: 1, NotCompared: 2, ComparedAt: &now}
	check := func(what string, c server.Cluster) {
		t.Helper()
		if c.Observed == nil || c.Observed.Intent == nil {
			t.Fatalf("%s: no intent counts: %+v", what, c.Observed)
		}
		got := *c.Observed.Intent
		if got.Invalid != want.Invalid || got.Differs != want.Differs || got.Matches != 0 || got.Absent != 0 || got.NotCompared != want.NotCompared ||
			got.ComparedAt == nil || !got.ComparedAt.Equal(now) {
			t.Errorf("%s: intent counts %+v, want %+v", what, got, want)
		}
	}
	one, err := s.GetCluster(ctx, server.GetClusterRequestObject{Id: "cl-1"})
	if err != nil {
		t.Fatal(err)
	}
	got, ok := one.(server.GetCluster200JSONResponse)
	if !ok {
		t.Fatalf("GetCluster: %T", one)
	}
	check("the read", got.Body)
	list, err := s.ListClusters(ctx, server.ListClustersRequestObject{})
	if err != nil {
		t.Fatal(err)
	}
	page, ok := list.(server.ListClusters200JSONResponse)
	if !ok || len(page.Items) != 2 {
		t.Fatalf("ListClusters: %T %+v", list, list)
	}
	check("the list", page.Items[0])
	if c := page.Items[1].Observed.Intent; c == nil || c.NotCompared != 1 || c.Invalid != 0 || c.Matches+c.Differs+c.Absent != 0 {
		t.Errorf("the counts of a refused text: %+v", c)
	}
}

func TestNodeCountsTakeEachMachinesWorstPath(t *testing.T) {
	at := func(m int) *time.Time { v := time.Date(2026, 12, 13, 18, m, 0, 0, time.UTC); return &v }
	path := func(s server.IntentPathState) server.IntentPathResult {
		return server.IntentPathResult{Document: "v1alpha1", Path: "p", State: s}
	}
	current := func(t *time.Time, states ...server.IntentPathState) server.IntentReport {
		r := server.IntentReport{Comparison: server.Current, ReportedAt: t}
		for _, s := range states {
			r.Paths = append(r.Paths, path(s))
		}
		return r
	}
	got := intent.NodeCounts([]server.IntentReport{
		current(at(1), server.IntentMatches, server.IntentAbsent),
		current(at(3), server.IntentAbsent, server.IntentDiffers),
		current(at(2), server.IntentMatches),
		current(at(9)), // no path reaches it: counted nowhere
		{Comparison: server.Outdated},
		{Comparison: server.None},
	}, nil, time.Now())
	if got == nil || got.Matches != 1 || got.Absent != 1 || got.Differs != 1 || got.Invalid != 0 || got.NotCompared != 2 || !got.ComparedAt.Equal(*at(3)) {
		t.Errorf("counts %+v", got)
	}
	if intent.NodeCounts(nil, nil, time.Now()) != nil {
		t.Error("no machine counted gives counts")
	}
	// A machine of an intent of the whole form that holds fields the
	// intent does not, named or only counted, differs: an apply would
	// change it.
	counted := current(at(4), server.IntentMatches)
	counted.UnnamedExtra = ptr(int32(40))
	got = intent.NodeCounts([]server.IntentReport{
		current(at(4), server.IntentMatches, server.IntentExtra),
		counted,
		current(at(4), server.IntentAbsent, server.IntentExtra),
		current(at(4), server.IntentMatches),
	}, nil, time.Now())
	if got == nil || got.Matches != 1 || got.Differs != 3 || got.Absent != 0 {
		t.Errorf("counts of extra fields %+v", got)
	}
	absentCounted := current(at(5), server.IntentAbsent)
	absentCounted.UnnamedExtra = ptr(int32(1))
	invalidCounted := current(at(5), server.IntentInvalid)
	invalidCounted.UnnamedExtra = ptr(int32(1))
	onlyCounted := server.IntentReport{Comparison: server.Current, ReportedAt: at(5), UnnamedExtra: ptr(int32(2))}
	got = intent.NodeCounts([]server.IntentReport{absentCounted, invalidCounted, onlyCounted}, nil, time.Now())
	if got == nil || got.Differs != 2 || got.Invalid != 1 || got.Absent != 0 {
		t.Errorf("counts of counted extra fields %+v", got)
	}
	// A machine a version of the whole form does not cover counts as not
	// imported alone, whatever its comparison says; a set of the patches
	// form covers every machine.
	of := func(id string, r server.IntentReport) server.IntentReport { r.MachineId = id; return r }
	reports := []server.IntentReport{
		of("m1", current(at(6), server.IntentMatches)),
		of("m2", current(at(6), server.IntentDiffers)),
		of("m3", server.IntentReport{Comparison: server.None}),
	}
	got = intent.NodeCounts(reports, &intent.Current{Whole: true, Covers: []string{"m1"}}, time.Now())
	if got == nil || got.NotImported != 2 || got.Matches != 1 || got.Differs != 0 || got.NotCompared != 0 {
		t.Errorf("counts of machines not covered %+v", got)
	}
	got = intent.NodeCounts(reports, &intent.Current{Covers: []string{"m1"}}, time.Now())
	if got == nil || got.NotImported != 0 || got.Differs != 1 || got.NotCompared != 1 {
		t.Errorf("counts of the patches form %+v", got)
	}
}

// The views judge a set by its form: a whole text with `!kept` is not
// refused, so its reports are shown.
func TestTheCurrentSetCarriesItsForm(t *testing.T) {
	text := "version: v1alpha1\nmachine:\n  token: !kept\n"
	s := intentSet{ClusterIntent: store.ClusterIntent{Patches: text, Version: 2, Form: "whole"}, digest: intent.Digest(text)}
	cur := s.current()
	judge(cur)
	if cur == nil || !cur.Whole || cur.Refused {
		t.Fatalf("the current set of a whole intent: %+v", cur)
	}
}
