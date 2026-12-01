package sqlite

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/store"
)

// TestCommitCost measures what a commit of the store costs on the disk it
// runs on: the figure the design of the report commits rests on
// (docs/adr/0039-snapshot-commits.md). It is a measurement, not a check,
// and runs only when asked: "make commit-cost".
//
// MINOSD_COMMIT_COST_DIR names the directory of the database file; without
// it the test's temporary directory is used. The figure belongs to the file
// system under that directory.
func TestCommitCost(t *testing.T) {
	if os.Getenv("MINOSD_COMMIT_COST") == "" {
		t.Skip("a measurement, not a check: run make commit-cost")
	}
	dir := os.Getenv("MINOSD_COMMIT_COST_DIR")
	if dir == "" {
		dir = t.TempDir()
	} else {
		var err error
		if dir, err = os.MkdirTemp(dir, "minosd-commit-cost-"); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.RemoveAll(dir) })
	}
	ctx := context.Background()
	s, err := Open(ctx, filepath.Join(dir, "minosd.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	if err := s.Write(ctx, func(q store.Queries) error {
		return q.InsertCluster(ctx, store.Cluster{ID: "c-1", Name: "one", Etag: "e", AttachmentState: "connected"})
	}); err != nil {
		t.Fatal(err)
	}

	measure := func(what string, n int, fn func(q store.Queries, i int) error) {
		took := make([]time.Duration, n)
		start := time.Now()
		for i := range n {
			at := time.Now()
			if err := s.Write(ctx, func(q store.Queries) error { return fn(q, i) }); err != nil {
				t.Fatal(err)
			}
			took[i] = time.Since(at)
		}
		total := time.Since(start)
		slices.Sort(took)
		t.Logf("%s: %d commits one after the other: median %s, 95th percentile %s, slowest %s; %.0f commits a second",
			what, n, took[n/2], took[n*95/100], took[n-1], float64(n)/total.Seconds())
	}

	// One small row: what a Hello or a delta writes.
	measure("one row of 200 bytes", 500, func(q store.Queries, i int) error {
		return q.UpsertMachine(ctx, store.Machine{ID: "mc-small", ClusterID: "c-1", Doc: fmt.Sprintf("%0200d", i)})
	})
	// A snapshot published in one transaction: 100 machines of 64 KiB each.
	doc := strings.Repeat("x", 64<<10)
	measure("6.4 MiB in 100 rows", 20, func(q store.Queries, i int) error {
		for m := range 100 {
			if err := q.UpsertMachine(ctx, store.Machine{ID: fmt.Sprintf("mc-%d", m), ClusterID: "c-1", Doc: doc[:len(doc)-1] + fmt.Sprint(i%10)}); err != nil {
				return err
			}
		}
		return nil
	})
	// The same bytes as 16 chunks, each committed by itself: what a durable
	// assembly would cost.
	chunk := strings.Repeat("y", 400<<10)
	measure("6.4 MiB as 16 chunks, one commit each (a chunk)", 160, func(q store.Queries, i int) error {
		return q.UpsertMachine(ctx, store.Machine{ID: fmt.Sprintf("chunk-%d", i%16), ClusterID: "c-1", Doc: chunk[:len(chunk)-1] + fmt.Sprint(i%10)})
	})
}
