package apiserver

import (
	"database/sql"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/describe"
	"github.com/minosfleet/minosd/internal/hub/events"
	"github.com/minosfleet/minosd/internal/store"
	"github.com/minosfleet/minosd/internal/store/sqlite"
)

// An upgrade waits for each kind whose described version is newer than a
// version some machine runs; never for one the cluster already runs or
// runs newer, and never without a report.
func TestAnUpgradeWaitsWhereTheDescriptionIsNewer(t *testing.T) {
	kube := func(v ...string) *[]string { return &v }
	cases := []struct {
		name string
		v    describe.Versions
		o    *server.ClusterObserved
		want []server.UpgradeKind
	}{
		{"no report", describe.Versions{Talos: "v1.14.8", Kubernetes: "v1.37.2"}, nil, nil},
		{"the same", describe.Versions{Talos: "v1.14.7", Kubernetes: "v1.37.1"}, &server.ClusterObserved{TalosVersions: []string{"v1.14.7"}, KubernetesVersions: kube("v1.37.1")}, nil},
		{"Kubernetes raised", describe.Versions{Talos: "v1.14.7", Kubernetes: "v1.37.2"}, &server.ClusterObserved{TalosVersions: []string{"v1.14.7"}, KubernetesVersions: kube("v1.37.1")}, []server.UpgradeKind{server.UpgradeKindKubernetes}},
		{"one machine behind", describe.Versions{Talos: "v1.14.7", Kubernetes: "v1.37.1"}, &server.ClusterObserved{TalosVersions: []string{"v1.14.6", "v1.14.7"}, KubernetesVersions: kube("v1.37.1")}, []server.UpgradeKind{server.UpgradeKindTalos}},
		{"older in the file", describe.Versions{Talos: "v1.14.6", Kubernetes: "v1.36.3"}, &server.ClusterObserved{TalosVersions: []string{"v1.14.7"}, KubernetesVersions: kube("v1.37.1")}, nil},
		{"both", describe.Versions{Talos: "v1.15.0", Kubernetes: "v1.38.0"}, &server.ClusterObserved{TalosVersions: []string{"v1.14.7"}, KubernetesVersions: kube("v1.37.1")}, []server.UpgradeKind{server.UpgradeKindTalos, server.UpgradeKindKubernetes}},
	}
	for _, c := range cases {
		if got := upgradesWaiting(c.v, c.o); !slices.Equal(got, c.want) {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}

// The bell rings once per description version that asks for an upgrade.
func TestTheBellRingsWhenADescriptionAsksForAnUpgrade(t *testing.T) {
	ctx := asFleetAdmin()
	db, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "minosd.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	at := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	if err := db.Write(ctx, func(q store.Queries) error {
		if err := q.InsertCluster(ctx, store.Cluster{ID: "cl-1", Name: "cl-1", Etag: "e", CreatedAt: store.Micros(at), AttachmentState: string(server.AttachmentStateConnected)}); err != nil {
			return err
		}
		observed := `{"observedAt":"2026-12-18T10:05:00Z","talosVersions":["v1.14.7"],"kubernetesVersion":"v1.37.1","kubernetesVersions":["v1.37.1"],"health":"healthy","machines":{"total":1,"controlPlane":1,"worker":0,"ready":1}}`
		return q.UpsertClusterObserved(ctx, store.ClusterObserved{ClusterID: "cl-1", LastSeenAt: sql.NullInt64{Int64: store.Micros(at), Valid: true}, Observed: sql.NullString{String: observed, Valid: true}})
	}); err != nil {
		t.Fatal(err)
	}
	save := func(version int64, kube string) {
		t.Helper()
		d := &describe.Description{Versions: describe.Versions{Talos: "v1.14.7", Kubernetes: kube}}
		if err := db.Write(ctx, func(q store.Queries) error {
			return ringUpgradeWaits(ctx, q, &events.Batch{}, "cl-1", d, version, store.Micros(at))
		}); err != nil {
			t.Fatal(err)
		}
	}
	rang := func() int {
		t.Helper()
		n := 0
		if err := db.Read(ctx, func(q store.Queries) error {
			ns, err := q.ListNotifications(ctx)
			for _, x := range ns {
				if x.Kind != store.NotificationUpgradeWaits || x.ClusterID != "cl-1" {
					t.Errorf("a notification %+v", x)
				}
				n++
			}
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return n
	}
	save(1, "v1.37.1")
	if n := rang(); n != 0 {
		t.Fatalf("rang %d times for a description the cluster already runs", n)
	}
	save(2, "v1.37.2")
	save(2, "v1.37.2") // the same version again: once
	if n := rang(); n != 1 {
		t.Fatalf("rang %d times, want once for version 2", n)
	}
	save(3, "v1.37.2")
	if n := rang(); n != 2 {
		t.Fatalf("rang %d times, want again for version 3", n)
	}
}
