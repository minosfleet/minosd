package hub

import (
	"context"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/store"
)

// The jobs' sweep ends an upgrade request that waited too long also when
// nobody touches its cluster.
func TestTheSweepEndsAnOldUpgradeRequest(t *testing.T) {
	ctx := context.Background()
	st := openStore(t)
	old := store.Micros(time.Now().Add(-2 * time.Hour))
	if err := st.Write(ctx, func(q store.Queries) error {
		if err := q.InsertCluster(ctx, store.Cluster{ID: "cl-1", Name: "one", Etag: "e", AttachmentState: "connected"}); err != nil {
			return err
		}
		return q.InsertUpgradeRequest(ctx, store.UpgradeRequest{ID: "up-000000000000000000000001", ClusterID: "cl-1", Kind: "talos", ToVersion: "v1.14.7",
			Drain: true, DrainTimeoutSeconds: 600, State: "pending", RequestedByKind: "anonymous", CreatedAt: old, UpdatedAt: old, Machines: "[]"})
	}); err != nil {
		t.Fatal(err)
	}
	jobs := &Jobs{Store: st, Events: &recorded{}, Refresher: noRefresh{}, Log: quiet(), Poll: time.Hour, Wake: make(chan struct{}),
		Sweep: time.Hour, SessionIdle: time.Hour, IdempotencyTTL: time.Hour}
	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() { defer close(done); jobs.Run(runCtx) }()
	defer func() { cancel(); <-done }()
	deadline := time.Now().Add(5 * time.Second)
	for {
		var r store.UpgradeRequest
		if err := st.Read(ctx, func(q store.Queries) (err error) {
			r, err = q.GetUpgradeRequest(ctx, "up-000000000000000000000001")
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if r.State == "failed" && r.Reason.String == "notTaken" {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("not ended by the sweep: %+v", r)
		}
		time.Sleep(10 * time.Millisecond)
	}
}
