package main

import (
	"context"
	"testing"
	"time"
)

// waiter is a Lease holder that never leads: another pod holds the Lease.
type waiter struct{ led bool }

func (w *waiter) Run(ctx context.Context, work func(context.Context)) error {
	<-ctx.Done()
	return nil
}

// A pod learns the API servers' addresses whether or not it holds the
// Lease: the learning starts before the Lease is taken, runs while another
// pod holds it, and has ended when the pod's life does.
func TestAPodLearnsWithoutTheLease(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	started, ended := make(chan struct{}), make(chan struct{})
	learn := func(ctx context.Context) {
		close(started)
		<-ctx.Done()
		// It ends late on purpose: the pod's life must wait for it, not
		// only tell it to stop.
		time.Sleep(200 * time.Millisecond)
		close(ended)
	}
	w := &waiter{}
	done := make(chan error, 1)
	go func() {
		done <- runPod(ctx, learn, w, func(context.Context) { w.led = true })
	}()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("a pod that does not hold the Lease does not learn")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the pod's life did not end")
	}
	select {
	case <-ended:
	default:
		t.Error("the learning outlived the pod's life")
	}
	if w.led {
		t.Error("the holder ran a term")
	}
}
