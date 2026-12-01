package run

import (
	"context"
	"errors"
	"time"

	"github.com/minosfleet/minosd/internal/link/linkclient"
)

// The hub's words (ApplyWait): while the agent in the manage mode holds a
// session whose hub says it takes ApplyWait, one goroutine keeps a wait
// open at the hub. A word wakes the loop, which then asks what its next
// poll would have asked: the next request, or the report of the run, whose
// answer carries a stop. Nothing of a request travels in a word, and the
// poll stays: a word that is lost costs the wait for it.

// applyWaitGap is the least time between two waits, whatever the hub
// answers: a hub that answers at once (or words every answer) makes the
// agent ask at most once a gap.
const applyWaitGap = time.Second

// wordWaiter is the goroutine that waits for the hub's words in one
// session.
type wordWaiter struct {
	epoch  uint64
	cancel context.CancelFunc
}

// follow starts the wait for the hub's words when the session takes it,
// once per session, and ends a wait of a session that is over. It is
// called by the loop between its steps.
func (a *Agent) follow(ctx context.Context) {
	want := a.manage() && a.session && a.applyRequests && a.applyWaits && !a.noApply && a.stopped == ""
	if w := a.waiter; w != nil && (!want || w.epoch != a.epoch) {
		w.cancel()
		a.waiter = nil
	}
	// A waiter that ended by itself (the hub has no such call, or the
	// session was fenced) stays recorded until its session is over, so it
	// is not started again in it.
	if !want || a.waiter != nil {
		return
	}
	wctx, cancel := context.WithCancel(ctx)
	a.waiter = &wordWaiter{epoch: a.epoch, cancel: cancel}
	go a.waitForWords(wctx, a.epoch, a.stream)
}

// unfollow ends the wait for words: the term ends.
func (a *Agent) unfollow() {
	if a.waiter != nil {
		a.waiter.cancel()
		a.waiter = nil
	}
}

// heard takes a word the waiter heard in the session of epoch: the next
// apply step asks at once. A word of another session is dropped: the wait
// it answered was not of this one.
func (a *Agent) heard(epoch uint64) {
	if !a.session || epoch != a.epoch {
		a.log.Debug("agent: a word of the hub for another session was dropped", "epoch", epoch, "session", a.epoch)
		return
	}
	a.woken = true
}

// waitForWords waits at the hub until ctx ends, the hub has no such call,
// or the session is not this agent's any more. It runs in a goroutine of
// its own and touches nothing of the loop but the words channel.
func (a *Agent) waitForWords(ctx context.Context, epoch uint64, stream string) {
	var (
		mark    uint64
		backoff time.Duration
	)
	for {
		began := time.Now()
		asked := mark
		word, next, err := a.cfg.Link.ApplyWait(ctx, epoch, stream, mark)
		if ctx.Err() != nil {
			return
		}
		gap := applyWaitGap
		switch {
		case err == nil:
			backoff, mark = 0, next
			if word {
				// At most one word is held: more before the loop takes it
				// are the same word.
				select {
				case a.words <- epoch:
				default:
				}
			} else if asked == 0 && next != 0 {
				// The first answer gives the mark the wait is held with.
				gap = 0
			}
		case errors.Is(err, linkclient.ErrUnimplemented):
			a.log.Info("agent: the hub does not tell of apply requests; they are polled for", "epoch", epoch)
			return
		case errors.Is(err, linkclient.ErrFenced), final(err):
			// The loop learns it from its own calls.
			return
		default:
			backoff = grow(backoff, a.cfg.BackoffMin, a.cfg.ApplyPoll)
			gap = max(gap, jitter(backoff))
			a.log.Debug("agent: a wait for the hub's words failed; it is tried again, and requests are polled for meanwhile", "error", err.Error())
		}
		if d := gap - time.Since(began); d > 0 {
			t := time.NewTimer(d)
			select {
			case <-ctx.Done():
				t.Stop()
				return
			case <-t.C:
			}
		}
	}
}
