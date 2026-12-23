package apiserver

import (
	"context"
	"database/sql"
	"log/slog"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/hub/events"
	"github.com/minosfleet/minosd/internal/link/content"
	"github.com/minosfleet/minosd/internal/link/linkv1alpha1"
	"github.com/minosfleet/minosd/internal/store"
	"github.com/minosfleet/minosd/internal/store/sqlite"
)

func TestBehindComparesWithTheLastFinishedUpgrade(t *testing.T) {
	t0 := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	req := func(id, kind, to, state string, ended time.Time, chosen bool) store.UpgradeRequest {
		r := store.UpgradeRequest{ID: id, Kind: kind, ToVersion: to, State: state, RequestedByKind: "user", RequestedByID: sql.NullString{String: "u1", Valid: true}}
		if !ended.IsZero() {
			r.EndedAt = sql.NullInt64{Int64: store.Micros(ended), Valid: true}
		}
		if chosen {
			r.ChosenMachines = sql.NullString{String: `["m1"]`, Valid: true}
		}
		return r
	}
	observed := func(at time.Time, talos []string, kube ...string) *server.ClusterObserved {
		return &server.ClusterObserved{ObservedAt: at, TalosVersions: talos, KubernetesVersions: &kube}
	}
	kubeDone := req("k1", "kubernetes", "v1.37.3", "done", t0, false)
	for _, c := range []struct {
		name     string
		o        *server.ClusterObserved
		requests []store.UpgradeRequest
		want     map[server.UpgradeKind][]string
	}{
		{"a stale apply after the upgrade", observed(t0.Add(time.Minute), []string{"v1.14.7"}, "v1.37.1", "v1.37.3"),
			[]store.UpgradeRequest{kubeDone}, map[server.UpgradeKind][]string{server.UpgradeKindKubernetes: {"v1.37.1"}}},
		{"everything at the version", observed(t0.Add(time.Minute), nil, "v1.37.3"), []store.UpgradeRequest{kubeDone}, nil},
		{"newer than the upgrade", observed(t0.Add(time.Minute), nil, "v1.37.3", "v1.38.0"), []store.UpgradeRequest{kubeDone}, nil},
		{"a view read before the upgrade ended", observed(t0, nil, "v1.37.1"), []store.UpgradeRequest{kubeDone}, nil},
		{"no upgrade through the hub", observed(t0.Add(time.Minute), []string{"v1.13.0"}, "v1.30.0"), nil, nil},
		{"a request that failed or was canceled is no word", observed(t0.Add(time.Minute), nil, "v1.37.1"),
			[]store.UpgradeRequest{req("k2", "kubernetes", "v1.37.3", "failed", t0, false), req("k3", "kubernetes", "v1.37.3", "canceled", t0, false)}, nil},
		{"a request over chosen machines is no word", observed(t0.Add(time.Minute), []string{"v1.13.12"}, "v1.37.3"),
			[]store.UpgradeRequest{req("t1", "talos", "v1.14.7", "done", t0, true)}, nil},
		{"the newest finished request counts, a downgrade through the hub included",
			observed(t0.Add(2*time.Hour), []string{"v1.14.5"}, "v1.37.1"),
			[]store.UpgradeRequest{kubeDone, req("k4", "kubernetes", "v1.37.1", "done", t0.Add(time.Hour), false), req("t2", "talos", "v1.14.7", "done", t0, false)},
			map[server.UpgradeKind][]string{server.UpgradeKindTalos: {"v1.14.5"}}},
		{"a request still open is no word", observed(t0.Add(time.Minute), nil, "v1.37.1"),
			[]store.UpgradeRequest{req("k5", "kubernetes", "v1.37.3", "running", time.Time{}, false)}, nil},
		{"no view", nil, []store.UpgradeRequest{kubeDone}, nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			got := behindOf(c.o, c.requests)
			if len(got) != len(c.want) {
				t.Fatalf("behind %+v, want %v", got, c.want)
			}
			for _, b := range got {
				want, ok := c.want[b.Kind]
				if !ok || len(want) != len(b.Older) {
					t.Fatalf("behind %+v, want %v", got, c.want)
				}
				for i := range want {
					if b.Older[i] != want[i] {
						t.Errorf("older %v, want %v", b.Older, want)
					}
				}
				if b.RequestedBy.Id == nil || *b.RequestedBy.Id != "u1" || b.EndedAt.IsZero() || b.RequestId == "" {
					t.Errorf("the request is not named: %+v", b)
				}
			}
		})
	}
	// The expected version and the request are the newest finished one.
	got := behindOf(observed(t0.Add(time.Minute), nil, "v1.36.9"), []store.UpgradeRequest{req("k0", "kubernetes", "v1.37.0", "done", t0.Add(-time.Hour), false), kubeDone})
	if len(got) != 1 || got[0].Expected != "v1.37.3" || got[0].RequestId != "k1" || !got[0].EndedAt.Equal(t0) {
		t.Errorf("behind %+v", got)
	}
}

// A read of the cluster, alone or in the list, carries behind.
func TestAClusterReadSaysWhereItIsBehind(t *testing.T) {
	ctx := asFleetAdmin()
	db, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "minosd.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	ended := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	if err := db.Write(ctx, func(q store.Queries) error {
		if err := q.InsertCluster(ctx, store.Cluster{ID: "cl-1", Name: "cl-1", Etag: "e", CreatedAt: store.Micros(ended), AttachmentState: string(server.AttachmentStateConnected)}); err != nil {
			return err
		}
		observed := `{"observedAt":"2026-12-18T10:05:00Z","talosVersions":["v1.14.7"],"kubernetesVersion":"v1.37.1","kubernetesVersions":["v1.37.1","v1.37.3"],"health":"healthy","machines":{"total":2,"controlPlane":1,"worker":1,"ready":2}}`
		if err := q.UpsertClusterObserved(ctx, store.ClusterObserved{ClusterID: "cl-1", LastSeenAt: sql.NullInt64{Int64: store.Micros(ended), Valid: true}, Observed: sql.NullString{String: observed, Valid: true}}); err != nil {
			return err
		}
		return q.InsertUpgradeRequest(ctx, store.UpgradeRequest{ID: "up-000000000000000000000001", ClusterID: "cl-1", Kind: string(server.UpgradeKindKubernetes), ToVersion: "v1.37.3",
			Drain: true, DrainTimeoutSeconds: 600, State: string(server.UpgradeDone), RequestedByKind: "anonymous",
			CreatedAt: store.Micros(ended.Add(-time.Hour)), UpdatedAt: store.Micros(ended), EndedAt: sql.NullInt64{Int64: store.Micros(ended), Valid: true}, Machines: "[]"})
	}); err != nil {
		t.Fatal(err)
	}
	s, err := New(Options{PatchesStart: true, Store: db, Events: events.NewLog(100), Auth: noRevalidate{}, Log: slog.New(slog.DiscardHandler), AgentStale: time.Minute, AgentSilence: 2 * time.Minute, GroupsMaxAge: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	check := func(what string, c server.Cluster) {
		t.Helper()
		if c.Observed == nil || c.Observed.Behind == nil || len(*c.Observed.Behind) != 1 {
			t.Fatalf("%s: behind %+v", what, c.Observed)
		}
		b := (*c.Observed.Behind)[0]
		if b.Kind != server.UpgradeKindKubernetes || b.Expected != "v1.37.3" || len(b.Older) != 1 || b.Older[0] != "v1.37.1" || b.RequestId != "up-000000000000000000000001" {
			t.Errorf("%s: behind %+v", what, b)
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
	if !ok || len(page.Items) != 1 {
		t.Fatalf("ListClusters: %T %+v", list, list)
	}
	check("the list", page.Items[0])
}

// The bell rings once when the cluster first goes back, not at every
// report while it stays back, and again when it goes back after it was
// fixed.
func TestTheBellRingsWhenTheClusterGoesBack(t *testing.T) {
	ctx := asFleetAdmin()
	db, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "minosd.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	ended := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	if err := db.Write(ctx, func(q store.Queries) error {
		if err := q.InsertCluster(ctx, store.Cluster{ID: "cl-1", Name: "cl-1", Etag: "e", CreatedAt: store.Micros(ended), AttachmentState: string(server.AttachmentStateConnected)}); err != nil {
			return err
		}
		return q.InsertUpgradeRequest(ctx, store.UpgradeRequest{ID: "up-1", ClusterID: "cl-1", Kind: string(server.UpgradeKindKubernetes), ToVersion: "v1.37.3",
			Drain: true, DrainTimeoutSeconds: 600, State: string(server.UpgradeDone), RequestedByKind: "anonymous",
			CreatedAt: store.Micros(ended.Add(-time.Hour)), UpdatedAt: store.Micros(ended), EndedAt: sql.NullInt64{Int64: store.Micros(ended), Valid: true}, Machines: "[]"})
	}); err != nil {
		t.Fatal(err)
	}
	view := func(minute int, kube ...string) *server.ClusterObserved {
		return &server.ClusterObserved{ObservedAt: ended.Add(time.Duration(minute) * time.Minute), KubernetesVersions: &kube}
	}
	var last *server.ClusterObserved
	report := func(v *server.ClusterObserved) {
		t.Helper()
		if err := db.Write(ctx, func(q store.Queries) error {
			return ringWentBack(ctx, q, &events.Batch{}, "cl-1", last, v, nil, nil, v.ObservedAt)
		}); err != nil {
			t.Fatal(err)
		}
		last = v
	}
	rang := func() []string {
		t.Helper()
		var out []string
		if err := db.Read(ctx, func(q store.Queries) error {
			ns, err := q.ListNotifications(ctx)
			for _, n := range ns {
				if n.Kind != store.NotificationWentBack || n.UpgradeRequestID.String != "up-1" {
					t.Errorf("a notification %+v", n)
				}
				out = append(out, n.Kind)
			}
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return out
	}
	report(view(-5, "v1.36.3")) // before the upgrade ended: not back
	report(view(1, "v1.37.3"))
	if n := len(rang()); n != 0 {
		t.Fatalf("rang %d times before anything went back", n)
	}
	report(view(2, "v1.36.3", "v1.37.3"))
	report(view(3, "v1.36.3", "v1.37.3"))
	if n := len(rang()); n != 1 {
		t.Fatalf("rang %d times, want once while it stays back", n)
	}
	report(view(4, "v1.37.3"))
	report(view(5, "v1.36.3", "v1.37.3"))
	if n := len(rang()); n != 2 {
		t.Fatalf("rang %d times, want again after it was fixed and went back", n)
	}
}

// reportView gives cluster cl-1 the view a snapshot of its agent makes, a
// minute after the one before.
func reportView(t *testing.T, s *Server, c *clock, v View) {
	t.Helper()
	c.t = c.t.Add(time.Minute)
	o, _, err := ObservationOf(context.Background(), "cl-1", v, c.t)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Observe(context.Background(), "cl-1", o); err != nil {
		t.Fatal(err)
	}
}

// A machine that did not answer keeps the Talos version it was last seen
// with. Only a version read after the upgrade ended says that the cluster
// went back: one from before it says nothing, and one from after it keeps
// saying so while the machine does not answer, with one ring of the bell.
func TestTalosWentBackOnlyByAVersionReadAfterTheUpgrade(t *testing.T) {
	const old, upgraded, first, second = "v1.14.6", "v1.14.7", "10.0.0.1", "10.0.0.2"
	// view is what the two machines answered: "" for one that did not answer.
	view := func(one, two string) View {
		v := View{}
		for i, a := range []string{first, second} {
			v.Objects = append(v.Objects, obj(a, content.KindMember, "", "controlPlane", "true", "addresses[0]", a))
			if tag := []string{one, two}[i]; tag != "" {
				v.Objects = append(v.Objects, obj(a, content.KindVersion, "", "tag", tag))
			} else {
				v.Problems = append(v.Problems, &linkv1alpha1.Problem{Machine: a, What: content.KindVersion, Code: "read-failed"})
			}
		}
		return v
	}
	type step struct {
		what     string
		one, two string
		back     bool
		rings    int
	}
	for _, c := range []struct {
		name  string
		steps []step
	}{
		{"not read since the upgrade", []step{
			{"one machine did not answer after the upgrade", upgraded, "", false, 0},
			{"nor in the next report", upgraded, "", false, 0},
			{"it answers", upgraded, upgraded, false, 0},
		}},
		{"read older since the upgrade", []step{
			{"one machine went back", upgraded, old, true, 1},
			{"it does not answer", upgraded, "", true, 1},
			{"it answers, still back", upgraded, old, true, 1},
			{"it is upgraded again", upgraded, upgraded, false, 1},
			{"it does not answer after that", upgraded, "", false, 1},
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			s, clock := quietCluster(t, time.Minute, 2*time.Minute)
			ctx := asFleetAdmin()
			reportView(t, s, clock, view(old, old))
			clock.t = clock.t.Add(10 * time.Minute)
			if err := s.store.Write(ctx, func(q store.Queries) error {
				return q.InsertUpgradeRequest(ctx, store.UpgradeRequest{ID: "up-1", ClusterID: "cl-1", Kind: string(server.UpgradeKindTalos), ToVersion: upgraded,
					Drain: true, DrainTimeoutSeconds: 600, State: string(server.UpgradeDone), RequestedByKind: "anonymous", Machines: "[]",
					CreatedAt: store.Micros(clock.t.Add(-10 * time.Minute)), UpdatedAt: store.Micros(clock.t), EndedAt: sql.NullInt64{Int64: store.Micros(clock.t), Valid: true}})
			}); err != nil {
				t.Fatal(err)
			}
			for _, st := range c.steps {
				reportView(t, s, clock, view(st.one, st.two))
				resp, err := s.GetCluster(ctx, server.GetClusterRequestObject{Id: "cl-1"})
				if err != nil {
					t.Fatal(err)
				}
				b := resp.(server.GetCluster200JSONResponse).Body.Observed.Behind
				if (b != nil) != st.back || (b != nil && (len(*b) != 1 || !slices.Equal((*b)[0].Older, []string{old}))) {
					t.Errorf("%s: behind %+v, want %v", st.what, b, st.back)
				}
				var kinds []string
				if err := s.store.Read(ctx, func(q store.Queries) error {
					ns, err := q.ListNotifications(ctx)
					for _, n := range ns {
						kinds = append(kinds, n.Kind)
					}
					return err
				}); err != nil {
					t.Fatal(err)
				}
				if len(kinds) != st.rings {
					t.Errorf("%s: the bell rang %v, want %d", st.what, kinds, st.rings)
				}
			}
		})
	}
}
