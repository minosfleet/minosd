package upgrade

import (
	"context"
	"errors"
	"slices"
)

// A drain disruption budgets hold.
//
// Before a machine's cordon (kind talos: before its install too) the run
// reads the budgets over the pods of its node, as the Eviction API would
// decide them now (Nodes.Holds). Pods a caller picked to delete past their
// budgets do not count. A hold is said on the machine's step (drainHeld,
// with the pods) and waited for, the node untouched, up to the request's
// drain timeout; still held, the run pauses before the machine
// (PausedForDrainHeld). A drain that the budgets still hold at its bound
// gives the node back and pauses the same way. A resume tries the machine
// again, its picks deleted instead of evicted. Without Request.DrainHolds
// nothing is read before the cordon and a held drain ends the machine
// drainBlocked, as before.

// picked are the pods callers picked to delete, as the run reads them now.
func (r *run) picked() []PodPick {
	if r.ctl.Picks == nil {
		return nil
	}
	return r.ctl.Picks()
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
// itself then judges); a hold is waited for up to the request's drain
// timeout, then paused on (heldPause), and read again after the resume.
// false ends the machine (heldPause's).
func (r *run) clearHolds(ctx context.Context, en *entry) bool {
	if !r.req.DrainHolds {
		return true
	}
	e := r.e
	m := Machine{Address: en.addr, Hostname: en.hostname}
	waitedSince, waited := e.cfg.Now(), false
	for {
		if ctx.Err() != nil || !r.live() {
			return r.heldEnd(en, ReasonCanceled)
		}
		hctx, cancel := context.WithTimeout(ctx, e.cfg.ReadTimeout)
		holds, err := e.cfg.Nodes.Holds(hctx, m)
		cancel()
		if err != nil {
			// Not a hold: the drain evicts as before, and a budget that
			// refuses it is named then.
			if ctx.Err() == nil {
				e.cfg.Log.Warn("agent: upgrade: the disruption budgets over the machine's pods could not be read before its cordon; the drain goes on", "machine", en.addr, "error", err.Error())
			}
			r.clearSaid(en)
			return true
		}
		holds = unpicked(holds, r.picked())
		if len(holds) == 0 {
			if waited {
				e.cfg.Log.Info("agent: upgrade: the disruption budgets over the machine's pods no longer hold", "machine", en.addr)
			}
			r.clearSaid(en)
			return true
		}
		state := r.heldState(en)
		if !waited {
			waited = true
			waitedSince = e.cfg.Now()
			e.cfg.Log.Info("agent: upgrade: disruption budgets hold pods of the machine's node; the run waits, the node untouched", "machine", en.addr,
				"pods", holdNames(holds), "wait", r.req.DrainTimeout.String())
		}
		r.set(en, func(s *MachineStep) { s.State, s.Reason, s.Holds = state, ReasonDrainHeld, holds })
		// A session taken over paused here already: no second wait.
		if en.takenHeld || e.cfg.Now().Sub(waitedSince) >= r.req.DrainTimeout {
			en.takenHeld = false
			if !r.heldPause(ctx, en, state) {
				return false
			}
			waited = false
			continue
		}
		if err := e.cfg.Sleep(ctx, min(e.cfg.HoldPoll, r.req.DrainTimeout-e.cfg.Now().Sub(waitedSince))); err != nil {
			return r.heldEnd(en, ReasonCanceled)
		}
	}
}

// clearSaid takes the word drainHeld and the holds off the machine's step,
// once nothing holds it.
func (r *run) clearSaid(en *entry) {
	if en.step.Reason != ReasonDrainHeld && len(en.step.Holds) == 0 {
		return
	}
	r.set(en, func(s *MachineStep) {
		if s.Reason == ReasonDrainHeld {
			s.Reason = ""
		}
		s.Holds = nil
	})
}

// heldAfterCordon is a drain the budgets still held at its bound: the
// node the run cordoned is given back and the run pauses before the
// machine; true to try it again. A cordon the run cannot give back, or
// keeps (cordonKept, nodeReplaced), or a run that does not pause on held
// drains, ends the machine drainBlocked, its node cordoned, as before.
func (r *run) heldAfterCordon(ctx context.Context, en *entry, held *DrainHeld) bool {
	e := r.e
	if !r.req.DrainHolds || en.kept != "" {
		return r.giveUp(ctx, en, ReasonDrainBlocked)
	}
	if en.uncordon {
		if !r.uncordonTries(ctx, en) {
			e.cfg.Log.Warn("agent: upgrade: the drain was held and the machine's node could not be given back; the machine ends drainBlocked", "machine", en.addr)
			return r.giveUp(ctx, en, r.cutBy(ReasonDrainBlocked))
		}
		en.uncordon, en.nodeUID = false, ""
	}
	holds := unpicked(held.Holds, r.picked())
	e.cfg.Log.Warn("agent: upgrade: disruption budgets held the drain to its bound; the node was given back and the run pauses before the machine", "machine", en.addr,
		"pods", holdNames(holds))
	state := r.heldState(en)
	r.set(en, func(s *MachineStep) { s.State, s.Reason, s.Holds, s.NodeUID = state, ReasonDrainHeld, holds, "" })
	return r.heldPause(ctx, en, state)
}

// heldPause pauses the run before the machine for its holds, said on its
// step: once no other machine holds something of the run (the other
// machines of its batch ended), as D167's pauses do; one machine at a time.
// true after the resume; false ends the machine (canceled), or ends it
// unexpected when another machine keeps something of the run.
func (r *run) heldPause(ctx context.Context, en *entry, state State) bool {
	e := r.e
	r.heldMu.Lock()
	defer r.heldMu.Unlock()
	r.mu.Lock()
	en.held = true
	if r.req.Kind == KindKubernetes && en.cp {
		// Its static pods and kube-proxy were moved and kept: its next
		// step is its kubelet's.
		en.imagesDone = true
	}
	r.mu.Unlock()
	defer func() {
		r.mu.Lock()
		en.held = false
		r.mu.Unlock()
	}()
	// The other machines of a batch end first.
	for r.holding() != nil {
		if err := e.cfg.Sleep(ctx, e.cfg.Poll); err != nil {
			return r.heldEnd(en, ReasonCanceled)
		}
	}
	if r.failedOther(en) {
		// Another machine of the batch did not end done: the run stops
		// after it, and this one is not tried again.
		return r.heldEnd(en, ReasonDrainBlocked)
	}
	if ctx.Err() == nil && r.ctl.Proceed != nil {
		if err := r.ctl.Proceed(ctx); err != nil {
			return r.heldEnd(en, ReasonCanceled)
		}
	}
	if ctx.Err() != nil {
		return r.heldEnd(en, ReasonCanceled)
	}
	r.mu.Lock()
	r.phase, r.pausedFor = PhasePaused, PausedForDrainHeld
	r.next = &Step{Machine: en.addr, Part: r.partOf(en)}
	r.mu.Unlock()
	r.report()
	e.cfg.Log.Info("agent: upgrade: paused before the machine whose drain disruption budgets hold", "machine", en.addr, "state", string(state))
	err := errors.New("no resume")
	if r.ctl.Resume != nil {
		err = r.ctl.Resume(ctx)
	}
	r.mu.Lock()
	r.phase, r.pausedFor, r.next = PhaseRunning, PausedForNone, nil
	r.mu.Unlock()
	if err != nil || ctx.Err() != nil {
		return r.heldEnd(en, ReasonCanceled)
	}
	r.report()
	e.cfg.Log.Info("agent: upgrade: the machine whose drain was held is tried again", "machine", en.addr, "podsPicked", len(r.picked()))
	if ctx.Err() == nil && r.ctl.Proceed != nil {
		if err := r.ctl.Proceed(ctx); err != nil {
			return r.heldEnd(en, ReasonCanceled)
		}
	}
	return ctx.Err() == nil || r.heldEnd(en, ReasonCanceled)
}

// failedOther says whether another machine of the run ended neither done
// nor at its version: the run stops after it.
func (r *run) failedOther(en *entry) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, o := range r.entries {
		if o == en {
			continue
		}
		switch o.step.State {
		case Failed, InstalledNotRebooted, RolledBackByTalos:
			return true
		}
	}
	return false
}

// heldEnd ends a machine the run waited or paused on, for why: one not
// changed yet is skipped; one installed is installed and not rebooted; a
// Kubernetes control plane between its static pods and its kubelet failed.
func (r *run) heldEnd(en *entry, why Reason) bool {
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
