package postgres

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/store"
)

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

func (r *recorder) times() (waits, commits []time.Duration) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]time.Duration{}, r.waits...), append([]time.Duration{}, r.commit...)
}

// TestWritesAreObserved: every write tells how long it waited for the
// write lock of the database, also when another replica held it, and every
// transaction that reached its commit how long it held the lock.
func TestWritesAreObserved(t *testing.T) {
	ctx := context.Background()
	s, dsn := openTemp(t)
	other, err := Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = other.Close() })
	r := &recorder{}
	s.Observe(r)

	if err := s.Write(ctx, func(store.Queries) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if waits, commits := r.times(); len(waits) != 1 || len(commits) != 1 {
		t.Fatalf("one write: %d waits, %d commits observed", len(waits), len(commits))
	}

	// A write held for a while by another replica: the write of this one
	// waits about as long for the lock of the database.
	const hold = 200 * time.Millisecond
	inside := make(chan struct{})
	first := make(chan error, 1)
	go func() {
		first <- other.Write(ctx, func(store.Queries) error {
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
	waits, commits := r.times()
	if len(waits) != 2 || len(commits) != 2 {
		t.Fatalf("two writes: %d waits, %d commits observed", len(waits), len(commits))
	}
	if w := waits[1]; w < hold/2 {
		t.Errorf("the write behind another replica's waited %s, want about %s", w, hold)
	}
	if c := commits[1]; c >= hold/2 {
		t.Errorf("the write that waited is observed holding the lock for %s; its wait is not its hold", c)
	}

	// A write of this replica held for a while is observed as held.
	if err := s.Write(ctx, func(store.Queries) error { time.Sleep(hold); return nil }); err != nil {
		t.Fatal(err)
	}
	if _, commits := r.times(); len(commits) != 3 || commits[2] < hold {
		t.Errorf("the held transaction is observed as %v, want at least %s", commits, hold)
	}

	// A write that fails before its commit waited, and held nothing that
	// is counted as a commit.
	if err := s.Write(ctx, func(store.Queries) error { return errors.New("no") }); err == nil {
		t.Fatal("the failing write succeeded")
	}
	if waits, commits := r.times(); len(waits) != 4 || len(commits) != 3 {
		t.Errorf("after a rolled back write: %d waits, %d commits observed, want 4 and 3", len(waits), len(commits))
	}
	// A read is not a write.
	if err := s.Read(ctx, func(store.Queries) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if waits, commits := r.times(); len(waits) != 4 || len(commits) != 3 {
		t.Errorf("after a read: %d waits, %d commits observed, want 4 and 3", len(waits), len(commits))
	}
}
