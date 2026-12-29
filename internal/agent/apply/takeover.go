package apply

import (
	"context"
	"errors"
	"time"

	"github.com/minosfleet/minosd/internal/agent/handover"
	"github.com/minosfleet/minosd/internal/agent/livelist"
)

// ErrAbandoned is the cause a run's context is canceled with when it was
// left to a takeover (handover.ErrAbandoned).
var ErrAbandoned = handover.ErrAbandoned

// abandoned says that the run was left to a takeover.
func abandoned(ctx context.Context) bool {
	return errors.Is(context.Cause(ctx), ErrAbandoned)
}

// lastOf is what a takeover's last report says of the machine at addr.
func lastOf(last []MachineResult, addr string) (MachineResult, bool) {
	for _, m := range last {
		if m.Machine == addr {
			return m, true
		}
	}
	return MachineResult{}, false
}

// clockSkew is how far the clocks of two pods of the agent may differ: the
// try's time in the last report is another pod's.
const clockSkew = 5 * time.Second

// tryTimes is how many tries the last report says were, or may have been,
// sent to the machine; a log with steps left out counts as many. A try whose
// answer was lost counts, and so does one the report ends before.
func tryTimes(m MachineResult) int {
	if m.StepsLeftOut > 0 {
		return 2
	}
	n := 0
	about := false // a try was about to be sent
	for _, s := range m.Steps {
		switch {
		case s.Kind == StepReadAgain && s.Outcome == OutcomeDone:
			if about {
				n++ // the one before was never answered: its session was gone
			}
			about = true
		case s.Kind == StepSentTry:
			about = false
			if s.Outcome == OutcomeDone || s.Reason == ReasonAnswerLost || s.Reason == ReasonCanceled {
				n++
			}
		}
	}
	if about {
		n++
	}
	return n
}

// lastTry is what the last report says of the machine's try: when Talos
// had answered it (at), its window, and the earliest it may have begun:
// the time of the step before it, noted right before the try is sent, or
// answer, the most an apply may take, before at when that step is not in
// the report. at is
// zero when the report has no such step, and when a later try was sent, or
// was about to be, whose answer it does not say: the one pending may be
// that one, and its time is not known. Steps left out stand before the
// newest: a try found before them may not be the last.
func lastTry(m MachineResult, answer time.Duration) (at, begun time.Time, window time.Duration) {
	steps := m.Steps
	for i := len(steps) - 1; i >= 0; i-- {
		s := steps[i]
		if s.Kind == StepReadAgain && s.Outcome == OutcomeDone {
			break
		}
		if s.Kind != StepSentTry {
			continue
		}
		if s.Outcome != OutcomeDone || s.At.IsZero() || s.Seconds <= 0 || (m.StepsLeftOut > 0 && i < len(steps)-1) {
			break
		}
		begun = s.At.Add(-answer)
		if i > 0 && m.StepsLeftOut == 0 && !steps[i-1].At.IsZero() && !steps[i-1].At.After(s.At) {
			begun = steps[i-1].At
		}
		return s.At, begun, time.Duration(s.Seconds) * time.Second
	}
	return time.Time{}, time.Time{}, 0
}

// adopt judges, at a takeover, the machine the last report shows applying:
// the run that left it may have sent a try that is still pending.
//
//   - A try is pending and holds exactly what the intent builds on the
//     configuration it would roll back to: it is the request's, and it is
//     judged as the run would have judged it (the settling time or the
//     Node, the gates, the workers before) from the time the report gives
//     for the try, and kept with the window's margin left. Without that
//     time, or with too little of the window left to judge it, nothing is
//     sent until Talos took the try back; the machine is then one whose
//     try went back.
//   - No try is pending and the machine holds the intent: the run kept it
//     before it ended; it is confirmed.
//   - No try is pending and the machine does not hold the intent: the try
//     went back, and the machine is run again as a fresh one; or, when
//     fresh is false (the run taken over had stopped), or nothing says
//     what the machine held before the try (compared), so that a change made
//     by hand since would be overwritten unasked, it ends rolled back. So
//     does a change that restarts pods of a control plane: a session is
//     lost with an API server that does not come back, and a second try
//     would take it away for a second window.
//   - Anything else (a pending try of something else): failed, as
//     overwritten, with nothing sent.
//
// leave, when set, is why nothing may be sent any more (the rollout was
// called off, or the control planes are not healthy): the machine is
// judged with reads only, and a pending try is left to its window. A ctx
// that ended is a call-off.
func (e *Engine) adopt(ctx context.Context, tg target, cps []target, w want, prev *prevCheck, last MachineResult, fresh bool, leave Reason) (r MachineResult) {
	unlock := e.lock(tg.addr)
	locked := true
	defer func() {
		if locked {
			unlock()
		}
	}()
	if e.cfg.Memory != nil {
		// Another agent's try is on the machine: a comparison may have read
		// what Talos takes back, however this ends.
		defer e.cfg.Memory.Forget(tg.addr)
	}
	r = MachineResult{Machine: tg.addr, ControlPlane: tg.controlPlane, State: Applying, Started: last.Started}
	if r.Started.IsZero() {
		r.Started = e.cfg.Now()
	}
	defer func() {
		if recover() != nil {
			r = e.end(ctx, r, Failed, ReasonUnexpected)
		}
	}()
	fail := func(k StepKind, why Reason) MachineResult {
		e.note(tg.addr, LogStep{Kind: k, Outcome: OutcomeFailed, Reason: why})
		return e.end(ctx, r, Failed, why)
	}
	if abandoned(ctx) {
		return e.left(r)
	}
	if ctx.Err() != nil {
		ctx, leave = context.WithoutCancel(ctx), ReasonCanceled
	}
	fresh = fresh && leave == ""
	if tg.untold != "" {
		// Its try may be pending or kept: failed, not refused.
		return fail(StepPlanned, tg.untold)
	}
	if tg.guess {
		// Another machine may answer at the address: what is read there is
		// not known to be this one's, and nothing is sent.
		return fail(StepReadConfig, ReasonUnreachable)
	}
	t, err := e.cfg.Open(ctx)
	if err != nil {
		return fail(StepReadConfig, ReasonUnreachable)
	}
	defer t.Close() //nolint:errcheck // a reader that does not close has nothing to lose
	active, why := e.read(ctx, t, tg.addr)
	if why != "" {
		return fail(StepReadConfig, why)
	}
	tag, why := e.version(ctx, t, tg.addr)
	if why != "" {
		return fail(StepReadConfig, why)
	}
	rctx, cancel := context.WithTimeout(ctx, e.cfg.ReadTimeout)
	read, found, err := t.StoredConfig(rctx, tg.addr)
	cancel()
	if err != nil {
		return fail(StepReadConfig, ReasonUnreachable)
	}
	var stored []byte
	if found {
		if stored, why = ownerOf(read); why != "" {
			return fail(StepReadConfig, why)
		}
	}
	pending := found && !sameConfig(active, stored)
	if !found {
		// After a boot the kept configuration has no resource until an
		// apply keeps one: the active one's version tells whether anything
		// was applied since.
		rctx, cancel := context.WithTimeout(ctx, e.cfg.ReadTimeout)
		v, err := t.ActiveVersion(rctx, tg.addr)
		cancel()
		if err != nil {
			return fail(StepReadConfig, ReasonUnreachable)
		}
		pending = v != bootVersion
	}
	if pending && found && w.values == nil {
		// The kept configuration is what the machine held before the try:
		// a request that named no values holds it to those.
		if b, err := bindValues(tg.addr, stored, w); err == nil {
			w.values = b
		}
	}
	// again says whether the machine may be run again once its try went
	// back: not where the run taken over had stopped, not when it was run
	// again once already (a try that cost the term each time would
	// otherwise be sent without end), and not over values nobody compared.
	again := fresh && tryTimes(last) <= 1 && w.values != nil
	// sentBefore says that the report tells of a try. A machine is told of
	// as applying before its try is sent: a session that ended in between
	// sent it nothing, and it is judged as one never tried.
	sentBefore := tryTimes(last) > 0
	_, holds := w.build(active, tag, e.ack)
	holdsIntent := holds == ReasonNoChange
	if !pending {
		if holdsIntent {
			e.cfg.Log.Info("agent: apply: at a takeover the machine keeps the request's change already", "machine", tg.addr)
			e.note(tg.addr, LogStep{Kind: StepKept, Outcome: OutcomeDone})
			return e.end(ctx, r, Confirmed, "")
		}
		if !again {
			e.note(tg.addr, LogStep{Kind: StepRolledBack, Outcome: OutcomeDone, Reason: ReasonWindow})
			return e.end(ctx, r, RolledBack, ReasonWindow)
		}
		if sentBefore && tg.controlPlane && restartsPods(w, active, tag, e.ack) {
			e.cfg.Log.Warn("agent: apply: at a takeover the machine's try had gone back, and the change restarts the control plane's pods; it is not tried again", "machine", tg.addr)
			e.note(tg.addr, LogStep{Kind: StepRolledBack, Outcome: OutcomeDone, Reason: ReasonWindow})
			return e.end(ctx, r, RolledBack, ReasonWindow)
		}
		e.cfg.Log.Info("agent: apply: at a takeover the machine's try had gone back; it is run again", "machine", tg.addr)
		locked = false
		unlock()
		tg.wentBack = sentBefore
		return e.machine(ctx, tg, cps, w, prev)
	}
	// A pending try: is it this request's?
	var before []byte
	if found {
		sent, why := w.build(stored, tag, e.ack)
		if why != "" || !sameConfig(sent, active) {
			return fail(StepReadConfig, ReasonOverwritten)
		}
		before = stored
	} else if !holdsIntent {
		// Without a kept configuration a try that went back since the boot
		// reads as pending: the machine does not run the request's change,
		// so its try is gone; the machine is judged as any other, once.
		if !again || sentBefore && tg.controlPlane && restartsPods(w, active, tag, e.ack) {
			e.note(tg.addr, LogStep{Kind: StepRolledBack, Outcome: OutcomeDone, Reason: ReasonWindow})
			return e.end(ctx, r, RolledBack, ReasonWindow)
		}
		locked = false
		unlock()
		tg.wentBack = sentBefore
		return e.machine(ctx, tg, cps, w, prev)
	}
	sent := active
	at, tried, window := lastTry(last, e.cfg.ApplyTimeout)
	// The report's times are another pod's: the window is counted from the
	// earliest the try may have begun by this pod's clock. A time from the
	// future or a window longer than any the engine sends is no time.
	longest := e.cfg.long().window + MaxGrace
	if !tried.IsZero() && (at.After(e.cfg.Now().Add(clockSkew)) || window <= 0 || window > longest) {
		e.cfg.Log.Warn("agent: apply: at a takeover the last report's time of the try is out of bounds; it is not used", "machine", tg.addr)
		tried = time.Time{}
	}
	if !tried.IsZero() {
		tried = tried.Add(-clockSkew)
	}
	e.note(tg.addr, LogStep{Kind: StepReadConfig, Outcome: OutcomeDone})
	if tried.IsZero() {
		// When the try was sent is not known: its window cannot be held to
		// a margin. Talos takes it back; the machine is then run again.
		e.cfg.Log.Warn("agent: apply: at a takeover a try of the request is pending and its time is not known; it is left to its window", "machine", tg.addr)
		locked = false
		unlock()
		return e.untilBack(ctx, tg, cps, w, prev, r, before, sent, 0, again)
	}
	// The run's timing: the longer one for a change that restarts the
	// control plane's pods, or when what was there before is not known on
	// a control plane. The settling time counts from the takeover.
	tw := e.cfg.short()
	if tg.controlPlane && (before == nil || len(restarts(before, sent)) > 0) {
		tw = e.cfg.long()
	}
	tw.window = window
	if leave != "" {
		return e.afterWindow(ctx, t, r, tg, before, sent, tried, tw, leave)
	}
	// The gate of a new connection: the ports one reaches now are held to
	// it; with none reached, nothing could be told, and nothing is kept.
	var fresh2 []int
	if e.cfg.Dial != nil {
		if fresh2 = e.freshPorts(ctx, tg.addr); len(fresh2) == 0 {
			e.note(tg.addr, LogStep{Kind: StepChecksAfter, Outcome: OutcomeFailed, Reason: ReasonGates, Gate: GateNewConnection, GateMachine: tg.addr})
			return e.afterWindow(ctx, t, r, tg, before, sent, tried, tw, ReasonGates)
		}
	}
	var nw *metaWait
	if before != nil {
		nw = e.metaWaitOf(t, before, sent)
	}
	if nw == nil {
		// The settling time follows the controller manager's node monitor
		// as the run's own does; one that cannot be read keeps nothing.
		settle, why := e.settle(ctx, t, tg, cps, sent)
		if why != "" {
			e.note(tg.addr, LogStep{Kind: StepReadAgain, Outcome: OutcomeFailed, Reason: why})
			return e.afterWindow(ctx, t, r, tg, before, sent, tried, tw, why)
		}
		tw.settle = max(tw.settle, settle)
	}
	least := tw.settle
	if nw != nil {
		least = 0 // the Node may show the change already
	}
	// The passes of the gates in a row, and one more poll for their reads.
	least += time.Duration(e.cfg.Stable) * e.cfg.Poll
	if !e.cfg.Now().Add(least).Before(tried.Add(tw.window - tw.margin)) {
		// The gates could not pass in time, however healthy the machine
		// is: judging it would only call it unhealthy.
		e.cfg.Log.Info("agent: apply: at a takeover too little is left of the window of a pending try to judge it; it is left to its window", "machine", tg.addr)
		locked = false
		unlock()
		return e.untilBack(ctx, tg, cps, w, prev, r, before, sent, window, again)
	}
	e.cfg.Log.Info("agent: apply: at a takeover a try of the request is pending; it is judged", "machine", tg.addr, "tried", tried.UTC().Format(time.RFC3339))
	// The settling time counts from the takeover: what happened before it
	// was not watched.
	// The gate that a restarted static pod's status changed since the try
	// cannot be read: what it was before the try is not known. Ready
	// readings after the full settling time, counted from now, stand in.
	if !e.gates(ctx, t, tg, cps, tried, nil, tw, nw, fresh2) {
		return e.afterWindow(ctx, t, r, tg, before, sent, tried, tw, ReasonGates)
	}
	if prev != nil {
		if f := prev.check(ctx, e, cps); f.gate != "" {
			e.note(tg.addr, LogStep{Kind: StepChecksAfter, Outcome: OutcomeFailed, Reason: ReasonPrevious, Gate: f.gate, GateMachine: f.machine})
			return e.afterWindow(ctx, t, r, tg, before, sent, tried, tw, ReasonPrevious)
		}
	}
	e.note(tg.addr, LogStep{Kind: StepChecksAfter, Outcome: OutcomeDone})
	return e.keep(ctx, t, r, tg, before, sent, tried, tw)
}

// restartsPods says whether the change w makes of active restarts static
// pods. One that cannot be built is judged by the machine's own path.
func restartsPods(w want, active []byte, tag string, ack []livelist.Word) bool {
	sent, why := w.build(active, tag, ack)
	return why == "" && len(restarts(active, sent)) > 0
}

// requestsTry says whether the try pending on a machine is the request's
// own: the machine runs exactly what the request builds on what it keeps.
func (e *Engine) requestsTry(ctx context.Context, t Talos, tg target) bool {
	active, why := e.read(ctx, t, tg.addr)
	if why != "" {
		return false
	}
	tag, why := e.version(ctx, t, tg.addr)
	if why != "" {
		return false
	}
	rctx, cancel := context.WithTimeout(ctx, e.cfg.ReadTimeout)
	defer cancel()
	read, found, err := t.StoredConfig(rctx, tg.addr)
	if err != nil || !found {
		return false
	}
	stored, why := ownerOf(read)
	if why != "" {
		return false
	}
	sent, why := tg.want.build(stored, tag, e.ack)
	return why == "" && sameConfig(sent, active)
}

// judgeLeft judges the machines a takeover found under a try that have not
// ended, when the rollout stops before their turn for why: each may hold or
// even keep the change, and none is run again. A call-off and control
// planes that are not healthy, read again before each worker, let nothing
// more be kept. Keeping a try is a write as any other: the run's term is
// asked for once before the first (Engine.proceed), and an error calls the
// rest off.
func (e *Engine) judgeLeft(ctx context.Context, targets []target, ms []MachineResult, cps []target, why Reason) {
	asked := false
	for i, t := range targets {
		if t.last == nil || ms[i].State != Pending {
			continue
		}
		if why == ReasonHalted && !asked && e.proceed != nil {
			if asked = true; e.proceed(ctx) != nil {
				why = ReasonCanceled
			}
		}
		leave := why
		if why == ReasonHalted {
			leave = ""
			if !t.controlPlane && e.controlPlanesCheck(ctx, cps).gate != "" {
				leave = ReasonControlPlanes
			}
		}
		ms[i] = e.adopt(ctx, t, cps, t.want, nil, *t.last, false, leave)
	}
}

// untilBack waits, with reads only, for a pending try to go back that
// cannot be judged, at most window (0: not known) or the longest one, and
// the wait for a rollback; then the machine is run again from what it
// holds. A try that does not go back fails the machine (rollbackNotSeen).
//
// The wait takes minutes: before the machine is run again, what a machine
// begins with is asked again, the run's term and for a worker the control
// planes (a control plane's own run reads them). Without either the
// machine ends rolled back, for that reason. Called off during the wait, it
// is still read until the try went back, and is not run again.
//
// A machine that is not run again ends rolled back only once it holds what
// it held before the try: one that holds something else until the wait ends
// was changed by someone else (overwritten).
func (e *Engine) untilBack(ctx context.Context, tg target, cps []target, w want, prev *prevCheck, r MachineResult, before, sent []byte, window time.Duration, fresh bool) MachineResult {
	until := e.cfg.Now().Add(max(window, e.cfg.long().window) + e.cfg.RollbackWait)
	why, seen := ReasonWindow, ReasonRollbackNotSeen
	if tg.controlPlane && (before == nil || len(restarts(before, sent)) > 0) {
		// As of a try that had gone back: a session lost with the API
		// server would be lost again.
		fresh = false
	}
	for {
		gone, back := e.tryGone(ctx, tg.addr, before, sent)
		if gone && fresh {
			switch {
			case e.proceed != nil && e.proceed(ctx) != nil:
				fresh, why = false, ReasonCanceled
			case !tg.controlPlane && e.controlPlanesCheck(ctx, cps).gate != "":
				fresh, why = false, ReasonControlPlanes
			default:
				tg.wentBack = back
				return e.machine(ctx, tg, cps, w, prev)
			}
		}
		if back {
			e.note(tg.addr, LogStep{Kind: StepRolledBack, Outcome: OutcomeDone, Reason: why})
			return e.end(ctx, r, RolledBack, why)
		}
		if gone {
			seen = ReasonOverwritten
		}
		if !e.cfg.Now().Before(until) {
			e.note(tg.addr, LogStep{Kind: StepRolledBack, Outcome: OutcomeFailed, Reason: seen})
			return e.end(ctx, r, Failed, seen)
		}
		if err := e.cfg.Sleep(ctx, e.cfg.Poll); err != nil {
			switch {
			case abandoned(ctx):
				return e.left(r)
			case ctx.Err() == nil:
				// A sleep that failed without its context ending.
				e.note(tg.addr, LogStep{Kind: StepRolledBack, Outcome: OutcomeFailed, Reason: ReasonCanceled})
				return e.end(ctx, r, Failed, ReasonCanceled)
			}
			ctx, fresh, why = context.WithoutCancel(ctx), false, ReasonCanceled
		}
	}
}

// tryGone says that the machine no longer runs sent (gone), and that it
// holds what it held before the try (back). What a machine gone runs is
// judged by the machine's own path, which refuses a try still pending.
//
// Without before, nothing was kept since the machine's boot. Talos taking a
// try back writes no kept configuration, only an apply that keeps does: one
// that is there now is someone else's.
func (e *Engine) tryGone(ctx context.Context, addr string, before, sent []byte) (gone, back bool) {
	t, err := e.cfg.Open(ctx)
	if err != nil {
		return false, false
	}
	defer t.Close() //nolint:errcheck // a reader that does not close has nothing to lose
	now, why := e.read(ctx, t, addr)
	if why != "" || sameConfig(now, sent) {
		return false, false
	}
	if before != nil {
		return true, sameConfig(now, before)
	}
	kept, ok := e.keptSinceBoot(ctx, t, addr)
	return ok, ok && !kept
}

// wentBack says whether a machine that does not run what was sent went back
// to before; known is false when that cannot be read. Of a machine that
// kept nothing since its boot (a takeover; before is nil) what the try goes
// back to is not known: Talos taking it back keeps nothing either, and what
// is kept now is someone else's (tryGone).
func (e *Engine) wentBack(ctx context.Context, t Talos, addr string, now, before []byte) (back, known bool) {
	if before != nil {
		return sameConfig(now, before), true
	}
	kept, known := e.keptSinceBoot(ctx, t, addr)
	return known && !kept, known
}

// keptSinceBoot says whether an apply kept a configuration on the machine
// since its boot; ok is false when it cannot be read.
func (e *Engine) keptSinceBoot(ctx context.Context, t Talos, addr string) (kept, ok bool) {
	rctx, cancel := context.WithTimeout(ctx, e.cfg.ReadTimeout)
	defer cancel()
	_, found, err := t.StoredConfig(rctx, addr)
	return found, err == nil
}

// takeOver applies a takeover's last report to the rollout's machines:
// a chosen machine it says confirmed, or refused for no change, keeps that
// end and its log; one it shows applying is marked to be judged (its
// target's last); one it shows pending runs. halted says that the report
// shows a machine that ended otherwise: the run taken over had stopped.
func (e *Engine) takeOver(targets []target, ms []MachineResult, last []MachineResult, log *stepLog) (halted bool) {
	for i := range targets {
		m, ok := lastOf(last, targets[i].addr)
		if !ok || !targets[i].chosen {
			continue
		}
		log.seed(m.Machine, m.Steps, m.StepsLeftOut)
		m.ControlPlane = targets[i].controlPlane
		switch {
		case m.State == Pending:
			targets[i].unsaid = true
		case m.State == Applying:
			targets[i].last = &m
		case m.State == Confirmed, m.State == Refused && m.Reason == ReasonNoChange:
			ms[i] = m
		default:
			ms[i] = m
			halted = true
		}
	}
	return halted
}
