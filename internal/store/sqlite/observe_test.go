package sqlite

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/store"
)

// TestPingDoesNotWaitForTheWriter: the hub's readiness probe asks Ping. A
// write that holds the one writer for long must not make the hub look
// unready behind it.
func TestPingDoesNotWaitForTheWriter(t *testing.T) {
	s := openTemp(t)
	ctx := context.Background()
	inside, release := make(chan struct{}), make(chan struct{})
	done := make(chan error, 1)
	go func() {
		done <- s.Write(ctx, func(store.Queries) error {
			close(inside)
			<-release
			return nil
		})
	}()
	<-inside
	pingCtx, cancel := context.WithTimeout(ctx, time.Second)
	err := s.Ping(pingCtx)
	cancel()
	close(release)
	if err != nil {
		t.Errorf("Ping while a write holds the writer: %v", err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	// And Ping does fail when the store cannot be read.
	_ = s.Close()
	if err := s.Ping(ctx); err == nil {
		t.Error("Ping of a closed store succeeded")
	}
}

type recorder struct {
	mu            sync.Mutex
	waits, commit []time.Duration
}

func (r *recorder) WriterWaited(d time.Duration) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.waits = append(r.waits, d)
}

func (r *recorder) Committed(d time.Duration) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.commit = append(r.commit, d)
}

// TestWritesAreObserved: every write tells how long it waited for the
// writer, and every transaction that reached its commit how long it held
// the writer.
func TestWritesAreObserved(t *testing.T) {
	s := openTemp(t)
	r := &recorder{}
	s.Observe(r)
	ctx := context.Background()

	if err := s.Write(ctx, func(store.Queries) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if len(r.waits) != 1 || len(r.commit) != 1 {
		t.Fatalf("one write: %d waits, %d commits observed", len(r.waits), len(r.commit))
	}

	// A write held for a while: the one behind it waits about as long, and
	// the held one's transaction lasts about as long.
	const hold = 100 * time.Millisecond
	inside := make(chan struct{})
	first := make(chan error, 1)
	go func() {
		first <- s.Write(ctx, func(store.Queries) error {
			close(inside)
			time.Sleep(hold)
			return nil
		})
	}()
	<-inside
	if err := s.Write(ctx, func(store.Queries) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if err := <-first; err != nil {
		t.Fatal(err)
	}
	r.mu.Lock()
	waits, commits := append([]time.Duration{}, r.waits...), append([]time.Duration{}, r.commit...)
	r.mu.Unlock()
	if len(waits) != 3 || len(commits) != 3 {
		t.Fatalf("three writes: %d waits, %d commits observed", len(waits), len(commits))
	}
	if w := waits[2]; w < hold/2 {
		t.Errorf("the write behind a held one waited %s, want about %s", w, hold)
	}
	// The held write and the one behind it each tell their commit after
	// their own Commit returned, so the two can be told in either order:
	// the longer of the two is the held one.
	if c := max(commits[1], commits[2]); c < hold {
		t.Errorf("the held transaction is observed as %s, want at least %s", c, hold)
	}

	// A write that fails before its commit waited, and held nothing that
	// is counted as a commit.
	if err := s.Write(ctx, func(store.Queries) error { return errors.New("no") }); err == nil {
		t.Fatal("the failing write succeeded")
	}
	if len(r.waits) != 4 || len(r.commit) != 3 {
		t.Errorf("after a rolled back write: %d waits, %d commits observed, want 4 and 3", len(r.waits), len(r.commit))
	}
}
