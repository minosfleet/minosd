package upgrade

import (
	"context"
	"time"
)

// inflight judges, before anything is planned, each machine the session
// taken over left in a step (installed, cordoned, draining, rebooting or
// checking), in the run's order, one at a time; false stops the run.
//
// A machine that runs the target now rebooted into it: its gates are
// waited for and its node is uncordoned when the report said it was
// cordoned (cordoned, draining, rebooting or checking, with a request
// that drains), never otherwise. A machine on its old version that was
// installed, cordoned or draining is installed again by the plan. One
// reported rebooting or checking on its old version is judged by its boot
// time against the step's start: a boot since then is a rollback by Talos;
// none, and the engine waits for the boot it was asked for, up to
// BootWait, and reads the version again.
func (r *run) inflight(ctx context.Context) bool {
	for _, en := range r.entries {
		switch en.last {
		case Installed, Cordoned, Draining, Rebooting, Checking:
		default:
			continue
		}
		if !en.chosen || en.step.State.final() {
			continue
		}
		if !r.begin(ctx, en) {
			return false
		}
		if !r.judge(context.WithoutCancel(ctx), en) {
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
	en.uncordon = r.req.Drain && en.last != Installed
	tag, read := r.versionWithin(ctx, en, e.cfg.Now().Add(e.cfg.BootWait))
	if !read {
		en.begun = true
		return r.fail(en, Failed, ReasonBootLost)
	}
	if tag == r.req.ToVersion {
		en.begun = true
		r.set(en, func(s *MachineStep) { s.State = Checking })
		return r.gates(ctx, en) && r.finishMachine(ctx, en)
	}
	if en.last == Installed || en.last == Cordoned || en.last == Draining {
		// Not rebooted: installed again by the plan's verified digest.
		return true
	}
	en.begun = true
	booted, read := r.bootedSince(ctx, en)
	if !read {
		return r.fail(en, Failed, ReasonBootLost)
	}
	if !booted {
		// The reboot was asked for and has not come yet: wait for it.
		until := e.cfg.Now().Add(e.cfg.BootWait)
		for !booted {
			if !e.cfg.Now().Before(until) {
				return r.fail(en, InstalledNotRebooted, ReasonReboot)
			}
			if err := e.cfg.Sleep(ctx, e.cfg.Poll); err != nil {
				return r.fail(en, InstalledNotRebooted, ReasonReboot)
			}
			booted, _ = r.bootedSince(ctx, en)
		}
		if tag, read = r.versionWithin(ctx, en, e.cfg.Now().Add(e.cfg.BootWait)); !read {
			return r.fail(en, Failed, ReasonBootLost)
		}
		if tag == r.req.ToVersion {
			r.set(en, func(s *MachineStep) { s.State = Checking })
			return r.gates(ctx, en) && r.finishMachine(ctx, en)
		}
	}
	if en.step.FromVersion != "" && tag == en.step.FromVersion {
		e.cfg.Log.Warn("agent: upgrade: the machine booted its previous version again", "machine", en.addr)
		return r.fail(en, RolledBackByTalos, ReasonRolledBack)
	}
	return r.fail(en, Failed, ReasonOtherVersion)
}

// versionWithin reads the machine's version until it answers or until
// passes; read is false when it never answered.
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

// bootedSince says whether the machine booted after its step began, by its
// boot time (the machine's clock, to the second) against the step's start
// (the agent's clock). The step began with the pull and the install, minutes
// before the reboot: a skew between the two clocks smaller than that does
// not change the answer.
func (r *run) bootedSince(ctx context.Context, en *entry) (booted, read bool) {
	e := r.e
	t, err := e.cfg.Open(ctx)
	if err != nil {
		return false, false
	}
	defer t.Close() //nolint:errcheck // a reader that does not close has nothing to lose
	rctx, cancel := context.WithTimeout(ctx, e.cfg.ReadTimeout)
	defer cancel()
	bt, err := t.BootTime(rctx, en.addr)
	if err != nil || bt.IsZero() {
		return false, false
	}
	return bt.After(en.step.Started), true
}
