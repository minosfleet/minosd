package run

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"time"

	"github.com/minosfleet/minosd/internal/link/intentanswer"
	"github.com/minosfleet/minosd/internal/link/linkclient"
)

// machinesOf are the addresses of the machines a snapshot holds, sorted,
// each once: the machines the hub's view has after it is published.
func machinesOf(s *linkclient.Snapshot) []string {
	if s == nil {
		return nil
	}
	seen := map[string]bool{}
	var out []string
	for _, c := range s.Chunks {
		for _, o := range c.Objects {
			if m := o.GetMachine(); m != "" && !seen[m] {
				seen[m] = true
				out = append(out, m)
			}
		}
	}
	slices.Sort(out)
	return out
}

// compareIntent reads the cluster's intent in the session, compares the
// machines with it and sends a report for each (the link's Intent and
// IntentReport). It writes nothing anywhere but to the hub. Every failure
// is logged and left to the next period, except two: Fenced ends the
// session, and an answer final for the certificate stops the agent; ended
// then says so, with the wait of the step.
func (a *Agent) compareIntent(ctx context.Context, machines []string) (wait time.Duration, ended bool) {
	if a.cfg.Compare == nil || a.noIntent || !a.session {
		return 0, false
	}
	var (
		in  linkclient.Intent
		ok  bool
		err error
	)
	err = a.call(func() (err error) {
		in, ok, err = a.cfg.Link.Intent(ctx, a.epoch, a.stream)
		return err
	})
	if done, w, ended := a.intentAnswer(ctx, "reading the intent", err); done {
		return w, ended
	}
	a.intentTooLarge = false
	if !ok {
		if a.intent != nil {
			a.log.Info("agent: the cluster has no intent any more; nothing is compared")
		}
		a.intent = nil
		return 0, false
	}
	if a.intent == nil || a.intent.Version != in.Version {
		a.log.Info("agent: the intent was read; comparing the machines with it", "version", in.Version)
	}
	a.intent = &in
	if a.cfg.Match != nil && a.intentMatch {
		// What the keys match, among every machine, before the machines
		// are compared: the hub holds a layer to its machine from it.
		if outcomes := a.cfg.Match(ctx, in, machines); len(outcomes) > 0 {
			err := a.call(func() error {
				return a.cfg.Link.IntentMatch(ctx, a.epoch, a.stream, in.Version, in.Digest, outcomes)
			})
			switch {
			case errors.Is(err, linkclient.ErrIntentChanged):
				a.log.Info("agent: the intent changed at the hub while its layers were matched; it is read again in the next period")
				return 0, false
			case errors.Is(err, linkclient.ErrReportRefused):
				a.log.Warn("agent: the hub refused what the agent matched the intent's layers to; the machines are compared without it")
			default:
				if done, w, ended := a.intentAnswer(ctx, "sending what the intent's layers match", err); done {
					return w, ended
				}
				if !in.Agrees(outcomes) {
					// The hub holds the layers anew from what it took:
					// the comparison goes on the intent as it gives it now.
					var again linkclient.Intent
					err = a.call(func() (err error) {
						again, ok, err = a.cfg.Link.Intent(ctx, a.epoch, a.stream)
						return err
					})
					if done, w, ended := a.intentAnswer(ctx, "reading the intent", err); done {
						return w, ended
					}
					if !ok || again.Version != in.Version || again.Digest != in.Digest {
						return 0, false
					}
					in = again
					a.intent = &in
				}
			}
		}
	}
	reports := a.cfg.Compare(ctx, in, a.notUnderApply(machines), machines)
	for _, r := range reports {
		err := a.call(func() error { return a.cfg.Link.ReportIntent(ctx, a.epoch, a.stream, r) })
		switch {
		case errors.Is(err, linkclient.ErrIntentChanged):
			a.log.Info("agent: the intent changed at the hub while the machines were compared; it is read again in the next period")
			return 0, false
		case errors.Is(err, linkclient.ErrReportRefused):
			// What the hub refuses is this report, not the session: the
			// machine may have left the hub's view since.
			a.log.Warn("agent: the hub refused a comparison with the intent; telling it the machine is not compared", "machine", r.Machine)
			if !r.NotCompared {
				nc := linkclient.IntentReport{Machine: r.Machine, IntentVersion: r.IntentVersion, IntentDigest: r.IntentDigest, NotCompared: true, Why: linkclient.ReportRefused}
				if err := a.call(func() error { return a.cfg.Link.ReportIntent(ctx, a.epoch, a.stream, nc) }); err != nil {
					a.log.Warn("agent: the hub did not take that the machine is not compared; the next period tells it again", "machine", r.Machine, "error", err.Error())
				}
			}
			continue
		}
		if done, w, ended := a.intentAnswer(ctx, "sending a comparison", err); done {
			return w, ended
		}
		if a.cfg.Memory != nil && !r.NotCompared {
			a.cfg.Memory.Taken(r.Machine)
		}
	}
	return 0, false
}

// intentAnswer acts on the error of an intent call: done says that the
// pass of the intent stops here; ended that the step ends with wait.
func (a *Agent) intentAnswer(ctx context.Context, what string, err error) (done bool, wait time.Duration, ended bool) {
	switch {
	case err == nil:
		return false, 0, false
	case ctx.Err() != nil:
		return true, 0, true
	case errors.Is(err, linkclient.ErrUnimplemented):
		// A hub of a version without the intent calls: asked again in the
		// next session only. Its machines stay "not compared".
		a.noIntent = true
		a.log.Info("agent: the hub does not serve the intent; it is asked again in the next session")
		return true, 0, false
	case errors.Is(err, linkclient.ErrFenced):
		a.session = false
		a.cfg.Link.Close()
		a.say(slog.LevelInfo, StateConnecting, "the hub answered Fenced while "+what+": the session is no longer this agent's; asking for a new one")
		return true, a.fail(), true
	case final(err):
		return true, a.stop(ctx, err), true
	}
	if errors.Is(err, linkclient.ErrNoIdentity) {
		a.identity = false
	}
	if errors.Is(err, linkclient.ErrIntentTooLarge) {
		if !a.intentTooLarge {
			a.log.Warn("agent: the hub's intent is larger than the agent reads of one answer; nothing is compared until the intent is made smaller", "while", what, "limit", intentanswer.MaxBytes)
		}
		a.intentTooLarge = true
		return true, 0, false
	}
	a.log.Warn("agent: the intent could not be compared in this period", "while", what, "error", err.Error(), "hint", hint(err))
	return true, 0, false
}
