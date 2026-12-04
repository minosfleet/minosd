package apiserver

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/store"
	"github.com/minosfleet/minosd/internal/upgradetargets"
)

// openOfTargets reads the upgrade targets of the fixture's cluster and
// returns the open check of its one version.
func openOfTargets(t *testing.T, f *updFixture) server.UpgradeCheck {
	t.Helper()
	return targetsOf(t, f).Versions[0].Checks.Open
}

// targetsOf reads the upgrade targets of the fixture's cluster, from a list
// of one version.
func targetsOf(t *testing.T, f *updFixture) server.GetUpgradeTargets200JSONResponse {
	t.Helper()
	f.s.versions = upgradetargets.Fixed{List: upgradetargets.List{Versions: []string{"v1.14.7"}, Source: server.TalosVersionSourceFile, ListedAt: f.clock}}
	resp, err := f.s.GetUpgradeTargets(f.ctx, server.GetUpgradeTargetsRequestObject{ClusterId: "cl-1"})
	if err != nil {
		t.Fatal(err)
	}
	got, ok := resp.(server.GetUpgradeTargets200JSONResponse)
	if !ok || len(got.Versions) != 1 {
		t.Fatalf("the targets were not read: %#v", resp)
	}
	return got
}

// The open check reads the hub's own records as a create of an upgrade
// request does: an agent update or an apply request that has not ended
// holds the cluster; one past its bound does not.
func TestTheOpenCheckReadsTheHubsRecords(t *testing.T) {
	f := newUpdFixture(t)
	if c := openOfTargets(t, f); c.Result != server.UpgradeCheckPass || c.Reason != server.UpgradeCheckReasonNothingOpen {
		t.Errorf("nothing open: %s %s", c.Result, c.Reason)
	}
	// The fixture's cluster has no report: its view is not current, and
	// the checks that read it are not judged.
	if got := targetsOf(t, f); got.Versions[0].Checks.Path.Reason != server.UpgradeCheckReasonViewNotCurrent ||
		got.Versions[0].Checks.Etcd.Reason != server.UpgradeCheckReasonViewNotCurrent || got.ObservedAt != nil {
		t.Errorf("a cluster that never reported: %+v", got)
	}
	f.create()
	if c := openOfTargets(t, f); c.Result != server.UpgradeCheckFail || c.Reason != server.UpgradeCheckReasonAgentUpdateOpen {
		t.Errorf("an agent update open: %s %s", c.Result, c.Reason)
	}

	g := newUpdFixture(t)
	g.write(func(q store.Queries) error {
		return q.InsertApplyRequest(g.ctx, store.ApplyRequest{ID: "ar-000000000000000000000001", ClusterID: "cl-1", IntentVersion: 1, IntentDigest: "d",
			State: string(server.ApplyRunning), RequestedByKind: "anonymous", CreatedAt: store.Micros(g.clock), UpdatedAt: store.Micros(g.clock), Machines: "[]"})
	})
	if c := openOfTargets(t, g); c.Result != server.UpgradeCheckFail || c.Reason != server.UpgradeCheckReasonApplyOpen {
		t.Errorf("an apply request running: %s %s", c.Result, c.Reason)
	}
	// Past the bound of a lost agent the request has ended, as a read of it
	// shows: it holds nothing.
	g.clock = g.clock.Add(ApplyLost + time.Minute)
	if c := openOfTargets(t, g); c.Result != server.UpgradeCheckPass {
		t.Errorf("an apply request past its bound: %s %s", c.Result, c.Reason)
	}

	// A pending upgrade request holds the cluster until it ends notTaken.
	u := newUpdFixture(t)
	u.write(func(q store.Queries) error {
		return q.InsertUpgradeRequest(u.ctx, store.UpgradeRequest{ID: "up-000000000000000000000001", ClusterID: "cl-1", Kind: string(server.UpgradeKindTalos), ToVersion: "v1.14.7",
			Drain: true, DrainTimeoutSeconds: 600, State: string(server.UpgradePending), RequestedByKind: "anonymous",
			CreatedAt: store.Micros(u.clock), UpdatedAt: store.Micros(u.clock), Machines: "[]"})
	})
	if c := openOfTargets(t, u); c.Result != server.UpgradeCheckFail || c.Reason != server.UpgradeCheckReasonUpgradeOpen {
		t.Errorf("an upgrade request pending: %s %s", c.Result, c.Reason)
	}
	u.clock = u.clock.Add(UpgradeNotTaken + time.Minute)
	if c := openOfTargets(t, u); c.Result != server.UpgradeCheckPass {
		t.Errorf("an upgrade request past its bound: %s %s", c.Result, c.Reason)
	}
}

// gone is a source whose read the caller leaves: the caller goes away
// after the store was read, while the list is.
type gone struct{ cancel func() }

func (g gone) Versions(ctx context.Context) (upgradetargets.List, error) {
	g.cancel()
	<-ctx.Done()
	return upgradetargets.List{}, ctx.Err()
}

// A caller that goes away while the list is read is answered as one, not
// with the 502 of a hub without a list.
func TestACallerThatGoesAwayIsNotA502(t *testing.T) {
	f := newUpdFixture(t)
	ctx, cancel := context.WithCancel(f.ctx)
	defer cancel()
	f.s.versions = gone{cancel: cancel}
	resp, err := f.s.GetUpgradeTargets(ctx, server.GetUpgradeTargetsRequestObject{ClusterId: "cl-1"})
	if !errors.Is(err, context.Canceled) {
		t.Errorf("%#v %v, want the caller's cancellation", resp, err)
	}
}
