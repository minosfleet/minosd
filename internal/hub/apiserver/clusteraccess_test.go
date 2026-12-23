package apiserver

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"path/filepath"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/audit"
	"github.com/minosfleet/minosd/internal/auth"
	"github.com/minosfleet/minosd/internal/hub/events"
	"github.com/minosfleet/minosd/internal/store"
	"github.com/minosfleet/minosd/internal/store/sqlite"
)

// faultyStore hands its callers Queries that fail where a test says.
type faultyStore struct {
	store.Store
	listClusters, insertAudit error
}

func (f *faultyStore) Read(ctx context.Context, fn func(store.Queries) error) error {
	return f.Store.Read(ctx, func(q store.Queries) error { return fn(&faultyQueries{q, f}) })
}

func (f *faultyStore) Write(ctx context.Context, fn func(store.Queries) error) error {
	return f.Store.Write(ctx, func(q store.Queries) error { return fn(&faultyQueries{q, f}) })
}

type faultyQueries struct {
	store.Queries
	f *faultyStore
}

func (q *faultyQueries) ListClusters(ctx context.Context) ([]store.Cluster, error) {
	if q.f.listClusters != nil {
		return nil, q.f.listClusters
	}
	return q.Queries.ListClusters(ctx)
}

func (q *faultyQueries) InsertAuditEvent(ctx context.Context, e store.AuditEvent) error {
	if q.f.insertAudit != nil {
		return q.f.insertAudit
	}
	return q.Queries.InsertAuditEvent(ctx, e)
}

// labelStand is a store with a user bound as operator to env=prod, a cluster
// labelled so, and one whose labels are valid JSON of the wrong shape: a
// decoder fills env=prod before it fails on zone.
func labelStand(t *testing.T) (*Server, *faultyStore) {
	t.Helper()
	ctx := context.Background()
	db, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "minosd.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	clock := time.Date(2026, 11, 30, 1, 0, 0, 0, time.UTC)
	if err := db.Write(ctx, func(q store.Queries) error {
		if err := q.InsertUser(ctx, store.User{ID: "us-op", Issuer: "https://idp.example", Subject: "op", Etag: "e", CreatedAt: store.Micros(clock)}); err != nil {
			return err
		}
		for id, labels := range map[string]string{"cl-good": `{"env":"prod"}`, "cl-bad": `{"env":"prod","zone":1}`} {
			if err := q.InsertCluster(ctx, store.Cluster{ID: id, Name: id, Labels: sql.NullString{String: labels, Valid: true}, Etag: "e",
				CreatedAt: store.Micros(clock), AttachmentState: "connected"}); err != nil {
				return err
			}
		}
		return q.InsertRoleBinding(ctx, store.RoleBinding{ID: "rb-prod", SubjectKind: "user", SubjectID: "us-op", Role: "operator", Scope: "labels",
			ClusterIds: "[]", ClusterLabels: `{"env":"prod"}`, Etag: "e", CreatedAt: store.Micros(clock)})
	}); err != nil {
		t.Fatal(err)
	}
	fs := &faultyStore{Store: db}
	ev := events.NewLog(100)
	s, err := New(Options{PatchesStart: true, Store: fs, Events: ev, Auth: noRevalidate{}, Log: slog.New(slog.DiscardHandler), AgentStale: time.Minute,
		AgentSilence: 2 * time.Minute, GroupsMaxAge: time.Hour, Audit: audit.NewRecorder(fs, ev, slog.New(slog.DiscardHandler))})
	if err != nil {
		t.Fatal(err)
	}
	s.now = func() time.Time { return clock }
	return s, fs
}

func asFleetAdmin() context.Context {
	return auth.WithPrincipal(context.Background(), &auth.Principal{Kind: auth.KindUser, UserID: "us-admin", Grants: []auth.Grant{{Role: auth.Admin, Fleet: true}}})
}

// TestLabelsOfTheWrongShapeReachNoGrant: a cluster whose labels are JSON of
// the wrong shape is in no grant of scope labels, in the access read and in
// the bindings list by cluster, though the part a decoder can read would
// match; the cluster with the same labels written right is.
func TestLabelsOfTheWrongShapeReachNoGrant(t *testing.T) {
	s, _ := labelStand(t)
	ctx := asFleetAdmin()
	t.Run("access read", func(t *testing.T) {
		for id, want := range map[string]bool{"cl-good": true, "cl-bad": false} {
			resp, err := s.ListClusterAccess(ctx, server.ListClusterAccessRequestObject{ClusterId: id})
			if err != nil {
				t.Fatal(err)
			}
			page, ok := resp.(server.ListClusterAccess200JSONResponse)
			if !ok {
				t.Fatalf("%s: %T", id, resp)
			}
			found := false
			for _, e := range page.Items {
				found = found || e.Subject.Id == "us-op"
			}
			if found != want {
				t.Errorf("%s: the operator by labels listed %v, want %v (%+v)", id, found, want, page.Items)
			}
		}
	})
	t.Run("bindings list", func(t *testing.T) {
		for id, want := range map[string]bool{"cl-good": true, "cl-bad": false} {
			resp, err := s.ListRoleBindings(ctx, server.ListRoleBindingsRequestObject{Params: server.ListRoleBindingsParams{ClusterId: &[]string{id}}})
			if err != nil {
				t.Fatal(err)
			}
			page, ok := resp.(server.ListRoleBindings200JSONResponse)
			if !ok {
				t.Fatalf("%s: %T", id, resp)
			}
			found := false
			for _, b := range page.Items {
				found = found || b.Id == "rb-prod"
			}
			if found != want {
				t.Errorf("%s: the binding by labels listed %v, want %v", id, found, want)
			}
		}
	})
}

// TestAFailedReadOfTheClustersFailsTheBindingsList: the bindings list by
// cluster that cannot read the clusters' labels fails; it never answers
// without the bindings of scope labels.
func TestAFailedReadOfTheClustersFailsTheBindingsList(t *testing.T) {
	s, fs := labelStand(t)
	fs.listClusters = errors.New("store: the clusters cannot be read")
	resp, err := s.ListRoleBindings(asFleetAdmin(), server.ListRoleBindingsRequestObject{Params: server.ListRoleBindingsParams{ClusterId: &[]string{"cl-good"}}})
	if !errors.Is(err, fs.listClusters) {
		t.Errorf("the list by cluster with the clusters unreadable: %T %+v, err %v", resp, resp, err)
	}
}

// TestALabelChangeWhoseAuditFailsChangesNothing: the change of a cluster's
// labels and its changeClusterLabels entry are one transaction: when the
// entry cannot be written, the labels stay as they were. With the entry
// written, the same request changes them.
func TestALabelChangeWhoseAuditFailsChangesNothing(t *testing.T) {
	s, fs := labelStand(t)
	ctx := asFleetAdmin()
	labelsOf := func() string {
		var c store.Cluster
		if err := fs.Store.Read(context.Background(), func(q store.Queries) (err error) {
			c, err = q.GetCluster(context.Background(), "cl-good")
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return c.Labels.String
	}
	relabel := func() (server.ReplaceClusterResponseObject, error) {
		return s.ReplaceCluster(ctx, server.ReplaceClusterRequestObject{Id: "cl-good", Params: server.ReplaceClusterParams{IfMatch: "*"},
			Body: &server.ClusterReplace{Name: "cl-good", Labels: &server.Labels{"env": "dev"}}})
	}
	fs.insertAudit = errors.New("store: the audit log cannot be written")
	if resp, err := relabel(); !errors.Is(err, fs.insertAudit) {
		t.Errorf("a change of labels whose entry failed: %T %+v, err %v", resp, resp, err)
	}
	if got := labelsOf(); got != `{"env":"prod"}` {
		t.Errorf("after the failed entry the labels are %s", got)
	}
	fs.insertAudit = nil
	if resp, err := relabel(); err != nil {
		t.Fatal(err)
	} else if _, ok := resp.(server.ReplaceCluster200JSONResponse); !ok {
		t.Fatalf("the change with its entry: %T %+v", resp, resp)
	}
	if got := labelsOf(); got != `{"env":"dev"}` {
		t.Errorf("after the change the labels are %s", got)
	}
}
