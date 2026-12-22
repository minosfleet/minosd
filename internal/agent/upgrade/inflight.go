package upgrade

import (
	"context"
	"errors"
	"net/netip"
	"time"

	"github.com/minosfleet/minosd/internal/agent/observe"
)

// inflight judges, before anything is planned, each machine the session
// taken over left in a step (installed, cordoned, draining, rebooting or
// checking), in the run's order, one at a time; false stops the run.
//
// A machine that runs the target now rebooted into it: its gates are
// waited for and its node is uncordoned only when the report's word says
// the request cordoned it (cordonedByRun, with a request that drains):
// never when it says cordoning (the cordon's answer was not heard) or
// cordonedBefore. A machine on its old version that was
// installed, cordoned or draining is installed again by the plan. One
// reported rebooting or checking on its old version has booted when its
// boot time is after the step's start, or when its boot ID differs from
// this session's first reading of it; booted, it is a rollback by Talos;
// not yet, and the engine waits for the boot it was asked for, up to
// BootWait, and reads the version again. A call-off is heard while the
// engine waits; once the machine runs the target, its gates and uncordon
// run to their end.
func (r *run) inflight(ctx context.Context) bool {
	for _, en := range r.entries {
		switch en.last {
		case Installed, Cordoned, Draining, Rebooting, Checking:
		default:
			continue
		}
		// A held machine is part of a pause: nothing of it moves before a
		// person resumed, also when it runs the target meanwhile.
		if !en.chosen || en.step.State.final() || en.takenHeld {
			continue
		}
		if !r.begin(ctx, en) {
			return false
		}
		if !r.judge(ctx, en) {
			return false
		}
	}
	return true
}

// judge is one machine of inflight: true when it ends done, or is left to
// the plan.
func (r *run) judge(ctx context.Context, en *entry) (ok bool) {
	e := r.e
	defer func() {
		if recover() != nil {
			ok = r.fail(en, Failed, ReasonUnexpected)
		}
	}()
	en.uncordon = r.req.Drain && en.takenCordonedByRun && en.nodeUID != ""
	until := e.cfg.Now().Add(e.cfg.BootWait)
	var tag string
	read := r.itself(ctx, en, until)
	if read {
		tag, read = r.versionWithin(ctx, en, until)
	}
	switch {
	case ctx.Err() != nil:
		en.begun = true
		return r.fail(en, Failed, ReasonCanceled)
	case en.another:
		en.begun = true
		return r.fail(en, Failed, ReasonUnreachable)
	case !read:
		en.begun = true
		return r.fail(en, Failed, ReasonBootLost)
	case tag == r.req.ToVersion:
		// Its node may be cordoned by a cordon whose answer was not heard:
		// it is not read, and the machine says the cordon kept, so that no
		// pause holds it, also after another takeover.
		if en.takenCordoning {
			en.kept, en.unknownCordon = ReasonCordonKept, true
			e.cfg.Log.Warn("agent: upgrade: a machine at the version was taken over from a cordon whose answer was not heard; its node is said kept cordoned and is not uncordoned", "machine", en.addr)
		}
		return r.atTarget(ctx, en)
	case en.last == Installed || en.last == Cordoned || en.last == Draining:
		// Not rebooted: installed again by the plan's verified digest.
		return true
	}
	en.begun = true
	firstID, _ := r.bootID(ctx, en)
	until = e.cfg.Now().Add(e.cfg.BootWait)
	for {
		booted, answered, now := r.bootSeen(ctx, en, firstID)
		if now != "" {
			tag = now
		}
		if tag == r.req.ToVersion {
			return r.atTarget(ctx, en)
		}
		if booted {
			break
		}
		if !e.cfg.Now().Before(until) {
			if answered {
				// It answers, and has not booted since its step began.
				return r.fail(en, InstalledNotRebooted, ReasonReboot)
			}
			return r.fail(en, Failed, ReasonBootLost)
		}
		if err := e.cfg.Sleep(ctx, e.cfg.Poll); err != nil {
			return r.fail(en, Failed, ReasonCanceled)
		}
	}
	// Booted since its step began, and not on the target: its version once
	// it answers says what it booted.
	if tag, read = r.versionWithin(ctx, en, e.cfg.Now().Add(e.cfg.BootWait)); ctx.Err() != nil {
		return r.fail(en, Failed, ReasonCanceled)
	} else if !read {
		return r.fail(en, Failed, ReasonBootLost)
	}
	if tag == r.req.ToVersion {
		return r.atTarget(ctx, en)
	}
	if en.step.FromVersion != "" && tag == en.step.FromVersion {
		e.cfg.Log.Warn("agent: upgrade: the machine booted its previous version again", "machine", en.addr)
		return r.fail(en, RolledBackByTalos, ReasonRolledBack)
	}
	return r.fail(en, Failed, ReasonOtherVersion)
}

// atTarget ends a machine found on the target: its gates, then its node,
// to their end whatever happens to the run.
func (r *run) atTarget(ctx context.Context, en *entry) bool {
	en.begun = true
	// It has booted the target: its node is given back only when it ends
	// done, never by the give-back of a machine that kept its old version.
	en.rebootAsked = true
	ctx = r.toEnd
	r.set(en, func(s *MachineStep) {
		s.State = Checking
		if s.Reason == ReasonDrainHeld {
			// It is not held any more: a session that takes this step over
			// passes its gates, where a held one waits for a person. A word
			// of the run's cordon stays: that session gives the node back
			// by it.
			s.Reason, s.Holds, s.Waiting = "", nil, nil
		}
	})
	return r.gates(ctx, en) && r.finishMachine(ctx, en)
}

// itself says whether the machine that answers at en's address is en: at
// once when its node IP was read with the members, else asked again until
// it answers or the time until passes (a machine in the middle of its
// reboot answers later). False when another machine answers (another), when
// none did, or when the wait was called off. Nothing is written to a
// machine it is false for.
func (r *run) itself(ctx context.Context, en *entry, until time.Time) bool {
	e := r.e
	addr, err := netip.ParseAddr(en.addr)
	for en.guess {
		if err != nil || en.another {
			return false
		}
		if t, oerr := e.cfg.Open(ctx); oerr == nil {
			rctx, cancel := context.WithTimeout(ctx, e.cfg.ReadTimeout)
			_, _, aerr := observe.AskNodeIP(rctx, t.NodeIP, []netip.Addr{addr}, en.addrs)
			cancel()
			_ = t.Close()
			en.guess, en.another = aerr != nil, errors.Is(aerr, observe.ErrAnotherMachine)
		}
		if en.guess && !en.another {
			if !e.cfg.Now().Before(until) || e.cfg.Sleep(ctx, e.cfg.Poll) != nil {
				return false
			}
		}
	}
	return true
}

// versionWithin reads the machine's version until it answers or the
// time until passes; read is false when it never answered, or the wait was called
// off.
func (r *run) versionWithin(ctx context.Context, en *entry, until time.Time) (tag string, read bool) {
	e := r.e
	for {
		if t, err := e.cfg.Open(ctx); err == nil {
			tag, _ = e.version(ctx, t, en.addr)
			_ = t.Close()
		}
		if tag != "" {
			return tag, true
		}
		if !e.cfg.Now().Before(until) {
			return "", false
		}
		if err := e.cfg.Sleep(ctx, e.cfg.Poll); err != nil {
			return "", false
		}
	}
}

// bootSeen is one reading of a machine waited for: booted when its boot
// time is after its step's start, by the machine's clock against the
// agent's, or when its boot ID is another than firstID, this session's
// first reading (which no clock touches); answered when any of the reads
// answered; tag its version when it was read.
func (r *run) bootSeen(ctx context.Context, en *entry, firstID string) (booted, answered bool, tag string) {
	e := r.e
	t, err := e.cfg.Open(ctx)
	if err != nil {
		return false, false, ""
	}
	defer t.Close() //nolint:errcheck // a reader that does not close has nothing to lose
	rctx, cancel := context.WithTimeout(ctx, e.cfg.ReadTimeout)
	defer cancel()
	if bt, err := t.BootTime(rctx, en.addr); err == nil && !bt.IsZero() {
		answered = true
		booted = bt.After(en.step.Started)
	}
	if id, err := t.BootID(rctx, en.addr); err == nil && id != "" {
		answered = true
		booted = booted || (firstID != "" && id != firstID)
	}
	if v, err := t.Version(rctx, en.addr); err == nil && v.Tag != "" {
		answered, tag = true, v.Tag
	}
	return booted, answered, tag
}
