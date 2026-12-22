package upgrade

import (
	"context"
	"errors"
	"slices"
	"time"
)

// A drain disruption budgets hold.
//
// Before a machine's cordon (kind talos: before its install too) the run
// reads the budgets over the pods of its node, as the Eviction API would
// decide them now (Nodes.Holds). Pods a person picked at the last pause do
// not count. A hold is said on the machine's step (drainHeld, with the
// pods) and waited for, the node untouched, up to the request's drain
// timeout; still held, the machine stops, held. A drain that the budgets
// still hold at its bound gives the node back and stops it the same way.
// Once every machine of its batch ended its step, the run pauses before
// the held machines (PausedForDrainHeld); a resume tries them again, the
// pods it picks deleted instead of evicted. A pod picked while the run
// waits for it (Control.WaitPicks) ends the wait before the cordon, and the
// drain deletes it. Without Request.DrainHolds
// nothing is read before the cordon, no pick is deleted, and a held drain
// ends the machine drainBlocked.

// picked are the pods callers picked to delete, as the run reads them now.
func (r *run) picked() []PodPick {
	// Only a run that pauses on held drains deletes: one whose rights were
	// not confirmed deletes nothing, whatever it was given.
	if !r.req.DrainHolds || r.ctl.Picks == nil {
		return nil
	}
	return r.ctl.Picks()
}

// waitPicked are the pods callers picked while the run waits for the
// machine's holds, as the run reads them now.
func (r *run) waitPicked(en *entry) []PodPick {
	if !r.req.DrainHolds || r.ctl.WaitPicks == nil {
		return nil
	}
	return r.ctl.WaitPicks(en.addr)
}

// drainPicks are the pods the machine's drain deletes instead of evicting,
// as it reads them before each round.
func (r *run) drainPicks(en *entry) []PodPick {
	return append(slices.Clone(r.picked()), r.waitPicked(en)...)
}

// sayDeleted says on the machine's step that a picked pod was deleted.
func (r *run) sayDeleted(en *entry, p PodPick) {
	r.set(en, func(s *MachineStep) {
		if slices.Contains(s.Deleted, p.UID) {
			return
		}
		s.Deleted = append(slices.Clone(s.Deleted), p.UID)
		if n := len(s.Deleted); n > MaxDeleted {
			s.Deleted = s.Deleted[n-MaxDeleted:]
		}
	})
}

// unpicked are the holds no pick names, by UID.
func unpicked(holds []Hold, picks []PodPick) []Hold {
	var out []Hold
	for _, h := range holds {
		if !slices.ContainsFunc(picks, func(p PodPick) bool { return p.UID == h.UID }) {
			out = append(out, h)
		}
	}
	return out
}

// heldState is the state a machine is said in while the run waits, or is
// paused, for its holds: as it was before its drain. Kind talos: pending
// before its install, installed after it. Kind kubernetes: pending, or,
// for a control plane whose static pods and kube-proxy were moved,
// between them and its kubelet.
func (r *run) heldState(en *entry) State {
	switch {
	case r.req.Kind == KindKubernetes && en.cp:
		// A control plane's drain comes after its static pods and
		// kube-proxy moved, in this step or an earlier one.
		return PreparingKubelet
	case r.req.Kind == KindKubernetes:
		return Pending
	case en.step.InstalledDigest != "" || r.state(en) == Installed:
		return Installed
	}
	return Pending
}

// clearHolds reads the budgets over the machine's pods before its cordon:
// true once none holds a pod no pick names, or the read failed (the drain
// itself then judges). A hold is waited for up to the request's drain
// timeout with the node untouched; still held, the machine stops here,
// held (heldOut): the run pauses on it once the machines of its batch
// ended (settle). false also ends the machine when the run is called off.
func (r *run) clearHolds(ctx context.Context, en *entry) bool {
	if !r.req.DrainHolds {
		return true
	}
	e := r.e
	m := Machine{Address: en.addr, Hostname: en.hostname}
	var waitedSince time.Time
	for {
		if ctx.Err() != nil || !r.live() {
			return r.heldEnd(en, ReasonCanceled)
		}
		hctx, cancel := context.WithTimeout(ctx, e.cfg.ReadTimeout)
		holds, err := e.cfg.Nodes.Holds(hctx, m)
		cancel()
		if err != nil {
			// Not a hold: the drain evicts, and a budget that refuses it
			// is named then.
			if ctx.Err() == nil {
				e.cfg.Log.Warn("agent: upgrade: the disruption budgets over the machine's pods could not be read before its cordon; the drain goes on", "machine", en.addr, "error", err.Error())
			}
			r.clearSaid(en)
			return true
		}
		picks := r.picked()
		if len(unpicked(holds, r.waitPicked(en))) < len(holds) {
			// A person picked one of them during this wait: the drain goes
			// on now. It deletes that pod once the node is cordoned, so that
			// the pod is made again elsewhere, and waits for the others with
			// its own bound.
			e.cfg.Log.Info("agent: upgrade: a pod that holds the machine's node was picked to be deleted; the machine's drain goes on", "machine", en.addr)
			r.clearSaid(en)
			return true
		}
		if len(unpicked(holds, picks)) == 0 {
			if !waitedSince.IsZero() {
				e.cfg.Log.Info("agent: upgrade: the disruption budgets over the machine's pods no longer hold", "machine", en.addr)
			}
			r.clearSaid(en)
			return true
		}
		if waitedSince.IsZero() {
			waitedSince = e.cfg.Now()
			e.cfg.Log.Info("agent: upgrade: disruption budgets hold pods of the machine's node; the run waits, the node untouched", "machine", en.addr,
				"pods", holdNames(unpicked(holds, picks)), "wait", r.req.DrainTimeout.String())
		}
		// Every pod held is said, the picked ones too: a pick lasts until
		// the next pause, which shows what may be picked again.
		state := r.heldState(en)
		until := waitedSince.Add(r.req.DrainTimeout)
		if r.keepsACordon() {
			// No pause can come of this wait: its bound is not said.
			until = time.Time{}
		}
		r.set(en, func(s *MachineStep) {
			s.State, s.Reason, s.Holds, s.Waiting, s.HeldUntil = state, ReasonDrainHeld, holds, nil, until
		})
		if e.cfg.Now().Sub(waitedSince) >= r.req.DrainTimeout {
			// The wait is over: its bound is said no more, also after
			// the resume.
			r.set(en, func(s *MachineStep) { s.HeldUntil = time.Time{} })
			r.setHeld(en, true)
			return false
		}
		if err := e.cfg.Sleep(ctx, min(e.cfg.HoldPoll, r.req.DrainTimeout-e.cfg.Now().Sub(waitedSince))); err != nil {
			return r.heldEnd(en, ReasonCanceled)
		}
	}
}

// setHeld marks the machine stopped by its holds, or takes the mark off.
func (r *run) setHeld(en *entry, held bool) {
	r.mu.Lock()
	en.heldOut = held
	if held && r.req.Kind == KindKubernetes && en.cp {
		// Its static pods and kube-proxy were moved and kept: its next
		// step is its kubelet's.
		en.imagesDone = true
	}
	r.mu.Unlock()
}

// isHeld says whether a hold stopped the machine.
func (r *run) isHeld(en *entry) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return en.heldOut
}

// clearSaid takes the word drainHeld and the holds off the machine's step,
// once nothing holds it.
func (r *run) clearSaid(en *entry) {
	if en.step.Reason != ReasonDrainHeld && len(en.step.Holds) == 0 && len(en.step.Waiting) == 0 {
		return
	}
	r.set(en, func(s *MachineStep) {
		if s.Reason == ReasonDrainHeld {
			s.Reason = ""
		}
		s.Holds, s.Waiting, s.HeldUntil = nil, nil, time.Time{}
	})
}

// heldAfterCordon is a drain the budgets still held at its bound: the
// node the run cordoned is given back and the machine stops, held, as
// before its cordon. A cordon the run cannot give back, or keeps
// (cordonKept, nodeReplaced), or a run that does not pause on held drains,
// ends the machine drainBlocked, its node cordoned.
func (r *run) heldAfterCordon(ctx context.Context, en *entry, held *DrainHeld) bool {
	e := r.e
	if !r.req.DrainHolds || en.kept != "" {
		return r.giveUp(ctx, en, ReasonDrainBlocked)
	}
	gaveBack := en.uncordon
	if en.uncordon {
		if !r.uncordonTries(ctx, en) {
			e.cfg.Log.Warn("agent: upgrade: the drain was held and the machine's node could not be given back; the machine ends drainBlocked", "machine", en.addr)
			return r.giveUp(ctx, en, r.cutBy(ReasonDrainBlocked))
		}
		en.uncordon, en.nodeUID = false, ""
	}
	if gaveBack {
		e.cfg.Log.Warn("agent: upgrade: disruption budgets held the drain to its bound; the node was given back", "machine", en.addr,
			"pods", holdNames(held.Holds))
	} else {
		e.cfg.Log.Warn("agent: upgrade: disruption budgets held the drain to its bound; the node stays cordoned as it was before the request", "machine", en.addr,
			"pods", holdNames(held.Holds))
	}
	state := r.heldState(en)
	r.set(en, func(s *MachineStep) {
		s.State, s.Reason, s.Holds, s.Waiting, s.NodeUID, s.HeldUntil = state, ReasonDrainHeld, held.Holds, held.Waiting, "", time.Time{}
	})
	r.setHeld(en, true)
	return false
}

// settle runs a group of machines (one, or a batch) and, while a hold
// stopped some of them, pauses before the first of those and tries them
// again: the pause comes once every machine of the group ended its step,
// so that nothing is in flight or cordoned by the run while it is paused.
// false stops the run.
func (r *run) settle(ctx context.Context, group []*entry) bool {
	ok := r.batch(ctx, group)
	for {
		var held []*entry
		for _, en := range group {
			if r.isHeld(en) {
				held = append(held, en)
			}
		}
		if len(held) == 0 {
			return ok
		}
		if !ok {
			// Another machine of the group did not end done: the run
			// stops after it, and the held ones are not tried again.
			r.heldEnds(held, ReasonDrainBlocked)
			return false
		}
		if !r.heldPause(ctx, held) {
			return false
		}
		// The pause has no bound: what was read before these machines is
		// read again before anything changes on them.
		why, g, waited := r.checkSettled(ctx, held[0], func() (Reason, failedGate) { return r.gatesBefore(ctx, held[0]) })
		if why == "" && waited {
			// The run's term is asked again after the wait, as before any
			// machine.
			if r.ctl.Proceed != nil && r.ctl.Proceed(ctx) != nil {
				why = ReasonCanceled
			} else {
				why, g = r.gatesBefore(ctx, held[0])
			}
		}
		if why != "" {
			r.failedAt(held[0], g)
			r.heldEnds(held, r.calledOffOr(ctx, why))
			return false
		}
		group = held
		ok = r.batch(ctx, group)
	}
}

// heldEnds ends machines a hold stopped, for why.
func (r *run) heldEnds(held []*entry, why Reason) {
	onTarget := false
	for _, en := range held {
		r.setHeld(en, false)
		r.heldEnd(en, why)
		onTarget = onTarget || en.heldAtTarget
	}
	if onTarget && why == ReasonCanceled {
		// Those on the target end well: the others say the call-off, so
		// that the run does not end as one that upgraded them all.
		r.stopAll(ReasonCanceled)
	}
}

// heldPause pauses the run before the first of the machines holds
// stopped, each said with its holds; true after the resume. A run that
// cannot pause (another machine keeps something of the run, as for the
// step mode's pauses) ends them drainBlocked; a call-off ends them
// canceled.
func (r *run) heldPause(ctx context.Context, held []*entry) bool {
	e := r.e
	if who := r.holding(); who != nil {
		e.cfg.Log.Error("agent: upgrade: the run cannot pause on a held drain: a machine is still in a step or keeps the run's cordon", "machine", who.addr)
		r.heldEnds(held, ReasonDrainBlocked)
		return false
	}
	if ctx.Err() == nil && r.ctl.Proceed != nil {
		if err := r.ctl.Proceed(ctx); err != nil {
			r.heldEnds(held, ReasonCanceled)
			return false
		}
	}
	if ctx.Err() != nil || !r.live() {
		r.heldEnds(held, ReasonCanceled)
		return false
	}
	en := held[0]
	r.mu.Lock()
	r.phase, r.pausedFor = PhasePaused, PausedForDrainHeld
	r.next = &Step{Machine: en.addr, Part: r.partOf(en)}
	r.mu.Unlock()
	r.report()
	e.cfg.Log.Info("agent: upgrade: paused before the machine whose drain disruption budgets hold", "machine", en.addr, "held", len(held))
	err := errors.New("no resume")
	if r.ctl.Resume != nil {
		err = r.ctl.Resume(ctx)
	}
	r.mu.Lock()
	r.phase, r.pausedFor, r.next = PhaseRunning, PausedForNone, nil
	r.mu.Unlock()
	if err != nil || ctx.Err() != nil {
		r.heldEnds(held, ReasonCanceled)
		return false
	}
	now := e.cfg.Now()
	for _, h := range held {
		r.setHeld(h, false)
		// The step begins again: a boot of the machine during the pause is
		// its owner's, not one this step asked for (bootSeen).
		r.set(h, func(s *MachineStep) {
			if !s.Started.IsZero() {
				s.Started = now
			}
		})
	}
	r.report()
	e.cfg.Log.Info("agent: upgrade: the machines whose drain was held are tried again", "machine", en.addr, "podsPicked", len(r.picked()))
	if ctx.Err() == nil && r.ctl.Proceed != nil {
		if err := r.ctl.Proceed(ctx); err != nil {
			r.heldEnds(held, ReasonCanceled)
			return false
		}
	}
	if ctx.Err() != nil {
		r.heldEnds(held, ReasonCanceled)
		return false
	}
	return true
}

// heldTaken pauses a run taken over whose session paused, or was about
// to pause, on held drains: before anything of the run, so that nothing
// changes on a machine until a person resumed. A run that does not pause
// on held drains (its session did not say it, or its rights went) ends
// those machines drainBlocked, untouched. With another machine in a step
// the held machines run in their order instead and are held again; the run
// pauses on them once nothing is in a step, or ends them drainBlocked.
func (r *run) heldTaken(ctx context.Context) bool {
	var held []*entry
	ended := false
	for _, en := range r.entries {
		if !en.takenHeld {
			continue
		}
		en.takenHeld = false
		switch {
		case r.req.DrainHolds && r.req.Drain:
			held = append(held, en)
		default:
			r.e.cfg.Log.Warn("agent: upgrade: a machine taken over held by its budgets ends: this run does not pause on held drains", "machine", en.addr)
			r.heldEnd(en, ReasonDrainBlocked)
			ended = true
		}
	}
	if ended {
		return false
	}
	if len(held) == 0 {
		return true
	}
	for _, en := range held {
		r.setHeld(en, true)
	}
	if r.holding() != nil {
		for _, en := range held {
			r.setHeld(en, false)
		}
		return r.passHeld(ctx, held)
	}
	return r.heldPause(ctx, held) && r.passHeld(ctx, held)
}

// passHeld passes the held machines the plan found on the target: their
// versions are read again, since the pause has no bound, and one that left
// the target meanwhile stops the run. One this request had installed runs
// what the request gave it: it passes the gates, as after its own reboot.
func (r *run) passHeld(ctx context.Context, held []*entry) bool {
	for i, en := range held {
		if !en.heldAtTarget {
			continue
		}
		tag, read := r.versionWithin(ctx, en, r.e.cfg.Now().Add(r.e.cfg.BootWait))
		switch {
		case ctx.Err() != nil || !r.live():
			// Those before this one have ended.
			r.heldEnds(held[i:], ReasonCanceled)
			return false
		case !read && r.heldState(en) == Installed:
			// It ran the target and does not answer: not "not rebooted".
			return r.fail(en, Failed, ReasonUnreachable)
		case !read:
			en.heldAtTarget = false
			return r.heldEnd(en, ReasonUnreachable)
		case tag != r.req.ToVersion:
			en.heldAtTarget = false
			return r.heldEnd(en, ReasonVersionChange)
		case r.heldState(en) == Installed:
			if !r.atTarget(ctx, en) {
				return false
			}
			continue
		}
		r.set(en, func(s *MachineStep) {
			s.State, s.Reason, s.Holds, s.Waiting, s.Ended = AlreadyAt, "", nil, nil, r.e.cfg.Now()
		})
	}
	return true
}

// heldEnd ends a machine the run waited or paused on, for why: one not
// changed yet is skipped; one installed is installed and not rebooted; a
// Kubernetes control plane between its static pods and its kubelet failed.
// One the plan found on the target runs it, whatever called the run off.
func (r *run) heldEnd(en *entry, why Reason) bool {
	if en.heldAtTarget && why == ReasonCanceled {
		r.set(en, func(s *MachineStep) {
			s.State, s.Reason, s.Holds, s.Waiting, s.Ended = AlreadyAt, "", nil, nil, r.e.cfg.Now()
		})
		return false
	}
	switch r.heldState(en) {
	case Pending:
		r.set(en, func(s *MachineStep) { s.State, s.Reason = Skipped, why })
		return false
	case Installed:
		return r.fail(en, InstalledNotRebooted, why)
	}
	return r.fail(en, Failed, why)
}

// holdNames are the pods held, for the log: namespace/name.
func holdNames(holds []Hold) []string {
	out := make([]string, 0, len(holds))
	for _, h := range holds {
		out = append(out, h.Namespace+"/"+h.Name)
	}
	return out
}
