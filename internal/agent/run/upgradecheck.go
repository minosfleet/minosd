package run

import (
	"context"
	"errors"
	"time"

	"github.com/minosfleet/minosd/internal/link/linkclient"
)

// Checker is an Upgrader that answers checks of upgrades: what a request
// would find, looked at by the code that runs a request, and nothing
// changed. An Upgrader that is not one never says so in its Hello, and is
// given no check and no request that accepts findings.
type Checker interface {
	Check(ctx context.Context, offer linkclient.UpgradeCheckOffer) linkclient.UpgradeCheckAnswer
}

const (
	// checkBound is how long a check may take: every machine's
	// configuration is read, every image's signature checked and the
	// manifests compared. The hub waits longer (UpgradeCheckLost).
	checkBound = 5 * time.Minute
	// checkTries is how often an answer the hub did not take for a reason
	// of the way is sent.
	checkTries = 6
)

// upgradeCheck is the check the agent runs, or ran last in its session.
type upgradeCheck struct {
	request string
	epoch   uint64
	cancel  context.CancelFunc
	done    chan struct{}
	// refused says that the hub takes no such answer: written before done
	// is closed. The check is not run again for the same end.
	refused bool
}

// upgradeChecks says whether the agent answers checks of upgrades.
func (a *Agent) upgradeChecks() bool {
	_, ok := a.cfg.Upgrade.(Checker)
	return ok && a.upgrades()
}

// startCheck runs a check beside the loop and sends its answer: the loop's
// own work goes on. The hub gives a check again until its answer came; the
// one that runs, or whose answer is on its way, is not begun anew. It is
// called off with the term, by an upgrade request, and by another check.
func (a *Agent) startCheck(ctx context.Context, offer linkclient.UpgradeCheckOffer) {
	c, ok := a.cfg.Upgrade.(Checker)
	if !ok {
		return
	}
	last := a.check
	if last != nil && last.request == offer.Request && last.epoch == a.epoch {
		select {
		case <-last.done:
			// Its answer did not reach the hub: looked at once more, unless
			// the hub refused it.
			if last.refused {
				return
			}
		default:
			return
		}
	}
	a.endCheck()
	term, cancel := context.WithCancel(ctx)
	run := &upgradeCheck{request: offer.Request, epoch: a.epoch, cancel: cancel, done: make(chan struct{})}
	a.check = run
	stream := a.stream
	a.log.Info("agent: a check of an upgrade was taken; it changes nothing", "request", offer.Request, "toVersion", offer.ToVersion, "chosenMachines", len(offer.Machines))
	go func() {
		defer close(run.done)
		defer cancel()
		if last != nil {
			// The engine takes one at a time: the one before was called off,
			// and this one is not over while it runs, called off or not.
			<-last.done
			if term.Err() != nil {
				return
			}
		}
		bound, stop := context.WithTimeout(term, a.cfg.CheckBound)
		answer := c.Check(bound, offer)
		late := errors.Is(bound.Err(), context.DeadlineExceeded)
		stop()
		if term.Err() != nil {
			a.log.Info("agent: a check of an upgrade was called off", "request", offer.Request)
			return
		}
		if late {
			answer = linkclient.UpgradeCheckAnswer{Request: offer.Request, TimedOut: true}
		}
		run.refused = a.sendCheck(term, run.epoch, stream, answer)
	}()
}

// sendCheck sends a check's answer, again after a pause when the hub did
// not answer. refused says that the hub, or this client, takes no such
// answer.
func (a *Agent) sendCheck(ctx context.Context, epoch uint64, stream string, answer linkclient.UpgradeCheckAnswer) (refused bool) {
	pause := upgradeRetry
	for try := 1; ; try++ {
		err := a.cfg.Link.ReportUpgradeCheck(ctx, epoch, stream, answer)
		switch {
		case err == nil:
			a.log.Info("agent: the check of an upgrade was answered", "request", answer.Request, "refused", answer.Refused, "findings", len(answer.Findings),
				"manifests", len(answer.Manifests), "timedOut", answer.TimedOut)
			return false
		case ctx.Err() != nil:
			return false
		case errors.Is(err, linkclient.ErrCheckUnknown), errors.Is(err, linkclient.ErrFenced), errors.Is(err, linkclient.ErrUnimplemented),
			errors.Is(err, linkclient.ErrCheckRefused), errors.Is(err, linkclient.ErrBadAnswer), final(err), try == checkTries:
			// The loop meets the end of a session by itself; the hub gives
			// the check to the next one, or ends it.
			a.log.Warn("agent: the answer to a check of an upgrade was not taken", "request", answer.Request, "error", err.Error())
			return errors.Is(err, linkclient.ErrCheckRefused) || errors.Is(err, linkclient.ErrBadAnswer)
		}
		t := time.NewTimer(pause)
		select {
		case <-ctx.Done():
			t.Stop()
			return false
		case <-t.C:
		}
		pause *= 2
	}
}

// endCheck calls the check off, if one runs. It does not wait for it.
func (a *Agent) endCheck() {
	if a.check != nil {
		a.check.cancel()
	}
}

// gone returns once the check that ran ended, or ctx did: an upgrade
// request waits for it, called off, before it takes the engine.
func (c *upgradeCheck) gone(ctx context.Context) {
	if c == nil {
		return
	}
	select {
	case <-c.done:
	case <-ctx.Done():
	}
}
