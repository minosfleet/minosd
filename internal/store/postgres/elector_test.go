package postgres_test

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/hub"
	"github.com/minosfleet/minosd/internal/store/postgres"
)

// TestTheJobsHaveOneLeaderAcrossReplicas: the hub's leader election, run by
// two replicas that each have a store of their own on one database. One
// leads; the other takes over when it stops, and never while it leads.
func TestTheJobsHaveOneLeaderAcrossReplicas(t *testing.T) {
	a, dsn := postgres.OpenTemp(t)
	b, err := postgres.Open(context.Background(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()

	var mu sync.Mutex
	leading := map[string]bool{}
	both := false
	lead := func(name string) func(ctx context.Context) {
		return func(ctx context.Context) {
			mu.Lock()
			leading[name] = true
			both = both || leading["a"] && leading["b"]
			mu.Unlock()
			<-ctx.Done()
			mu.Lock()
			leading[name] = false
			mu.Unlock()
		}
	}
	who := func() string {
		mu.Lock()
		defer mu.Unlock()
		out := ""
		for _, n := range []string{"a", "b"} {
			if leading[n] {
				out += n
			}
		}
		return out
	}
	wait := func(want string) {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for who() != want {
			if time.Now().After(deadline) {
				t.Fatalf("leading: %q, want %q", who(), want)
			}
			time.Sleep(5 * time.Millisecond)
		}
	}
	quiet := slog.New(slog.NewTextHandler(io.Discard, nil))
	elector := func(s *postgres.Store, name string) *hub.LeaseElector {
		return &hub.LeaseElector{Store: s, Holder: name, Log: quiet, TTL: 300 * time.Millisecond, Renew: 20 * time.Millisecond}
	}
	ctxA, stopA := context.WithCancel(context.Background())
	ctxB, stopB := context.WithCancel(context.Background())
	defer stopB()
	doneA, doneB := make(chan struct{}), make(chan struct{})
	go func() { defer close(doneA); elector(a, "a").Lead(ctxA, "jobs", lead("a")) }()
	wait("a")
	go func() { defer close(doneB); elector(b, "b").Lead(ctxB, "jobs", lead("b")) }()
	time.Sleep(150 * time.Millisecond) // several rounds in which b could take the lease
	wait("a")
	stopA()
	<-doneA
	wait("b")
	stopB()
	<-doneB
	wait("")
	if both {
		t.Error("both replicas led at the same time")
	}
}

// TestTwoReplicasThatStartTogetherDoNotBothLead: both replicas ask for a
// lease that nobody holds at the same moment, round after round. Each round
// one of them leads, and never both.
func TestTwoReplicasThatStartTogetherDoNotBothLead(t *testing.T) {
	a, dsn := postgres.OpenTemp(t)
	b, err := postgres.Open(context.Background(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	quiet := slog.New(slog.NewTextHandler(io.Discard, nil))
	for round := 1; round <= 20; round++ {
		job := fmt.Sprint("jobs-", round)
		var mu sync.Mutex
		var leading, most, ever int
		lead := func(ctx context.Context) {
			mu.Lock()
			leading++
			ever++
			most = max(most, leading)
			mu.Unlock()
			<-ctx.Done()
			mu.Lock()
			leading--
			mu.Unlock()
		}
		ctx, stop := context.WithCancel(context.Background())
		start := make(chan struct{})
		var done sync.WaitGroup
		for i, s := range []*postgres.Store{a, b} {
			done.Add(1)
			go func() {
				defer done.Done()
				<-start
				e := &hub.LeaseElector{Store: s, Holder: fmt.Sprint("replica-", i), Log: quiet, TTL: time.Second, Renew: 20 * time.Millisecond}
				e.Lead(ctx, job, lead)
			}()
		}
		close(start)
		// The first lease can take longer than a fixed wait on a database
		// that has just started (seen on a hosted runner: no leader after
		// 150 ms in round 1). Wait for a leader, bounded, then watch several
		// renewals of each replica.
		for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(10 * time.Millisecond) {
			mu.Lock()
			n := ever
			mu.Unlock()
			if n > 0 || time.Now().After(deadline) {
				break
			}
		}
		time.Sleep(150 * time.Millisecond)
		mu.Lock()
		atOnce, began := most, ever // what happened before the replicas stop
		mu.Unlock()
		stop()
		done.Wait()
		if atOnce != 1 || began != 1 {
			t.Fatalf("round %d: at most %d replicas led at once, %d leaderships began; want one leader that keeps the lease", round, atOnce, began)
		}
	}
}
