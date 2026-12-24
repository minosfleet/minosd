package apiserver

import (
	"database/sql"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"golang.org/x/mod/semver"

	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/describe"
	"github.com/minosfleet/minosd/internal/hub/events"
	intent "github.com/minosfleet/minosd/internal/intent/intentview"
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
		var got []server.UpgradeKind
		for _, u := range intent.RequestedUpgrades(c.v, c.o, "cluster.yaml", time.Time{}) {
			got = append(got, u.Kind)
			if semver.Compare(u.FromVersion, u.ToVersion) >= 0 {
				t.Errorf("%s: %+v", c.name, u)
			}
		}
		if !slices.Equal(got, c.want) {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}

// The bell rings once for an upgrade a description asks for, and says from
// which version to which, however many versions of the description ask.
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
	save := func(kube string) {
		t.Helper()
		d := &describe.Description{Versions: describe.Versions{Talos: "v1.14.7", Kubernetes: kube}}
		if err := db.Write(ctx, func(q store.Queries) error {
			return ringUpgradeWaits(ctx, q, &events.Batch{}, "cl-1", d, store.Micros(at))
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
	save("v1.37.1")
	if n := rang(); n != 0 {
		t.Fatalf("rang %d times for a description the cluster already runs", n)
	}
	save("v1.37.2")
	save("v1.37.2") // the next version of the file, for another reason
	if n := rang(); n != 1 {
		t.Fatalf("rang %d times, want once for v1.37.2", n)
	}
	save("v1.37.3")
	if n := rang(); n != 2 {
		t.Fatalf("rang %d times, want again for v1.37.3", n)
	}
	if err := db.Read(ctx, func(q store.Queries) error {
		ns, err := q.ListNotifications(ctx)
		if v := notificationView(ns[0]); v.UpgradeKind == nil || *v.UpgradeKind != server.UpgradeKindKubernetes || *v.FromVersion != "v1.37.1" || *v.ToVersion != "v1.37.3" {
			t.Errorf("%+v", v)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}
