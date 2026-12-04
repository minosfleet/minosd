package apiserver

import (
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
	f.s.versions = upgradetargets.Fixed{List: upgradetargets.List{Versions: []string{"v1.14.7"}, Source: server.TalosVersionSourceFile, ListedAt: f.clock}}
	resp, err := f.s.GetUpgradeTargets(f.ctx, server.GetUpgradeTargetsRequestObject{ClusterId: "cl-1"})
	if err != nil {
		t.Fatal(err)
	}
	got, ok := resp.(server.GetUpgradeTargets200JSONResponse)
	if !ok || len(got.Versions) != 1 {
		t.Fatalf("the targets were not read: %#v", resp)
	}
	return got.Versions[0].Checks.Open
}

// The open check reads the hub's own records as a create of an upgrade
// request does: an agent update or an apply request that has not ended
// holds the cluster; one past its bound does not.
func TestTheOpenCheckReadsTheHubsRecords(t *testing.T) {
	f := newUpdFixture(t)
	if c := openOfTargets(t, f); c.Result != server.UpgradeCheckPass || c.Reason != server.UpgradeCheckReasonNothingOpen {
		t.Errorf("nothing open: %s %s", c.Result, c.Reason)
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
}
