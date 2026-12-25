package run

import (
	"context"
	"errors"
	"github.com/minosfleet/minosd/internal/agent/handover"
	"github.com/minosfleet/minosd/internal/agent/livelist"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/minosfleet/minosd/internal/link/linkclient"
)

// Applier runs one apply request in the cluster: the manage mode's engine
// (cmd/minosd-agent, manage_on.go). The observe build has none, so its
// agent says observe in every Hello and never asks for a request.
type Applier interface {
	// Apply applies the intent, its text and its layers, to the machines of
	// the cluster (each on the parts that reach it) and
	// returns when it is done or ctx ends. progress is told the machines
	// each time one of them changes; it must be quick. proceed is asked
	// before each machine and blocks until the next may begin; an error
	// calls the rollout off. chosen, when not empty, limits the run to the
	// machines named by these addresses: the others are not read for a
	// change and are told notChosen. refused, when not empty, says why the
	// run reached no machine: a word of a closed list.
	Apply(ctx context.Context, in linkclient.Intent, chosen []string, progress func([]linkclient.MachineStep), proceed func(context.Context) error) (machines []linkclient.MachineStep, refused string)
}

// BatchApplier is an Applier that takes a request's workers in batches
// after the first worker: count machines, or percent of the chosen workers;
// both 0 is one at a time. The manage build's Applier is one; with another,
// a request runs one machine at a time.
type BatchApplier interface {
	ApplyBatched(ctx context.Context, in linkclient.Intent, chosen []string, count, percent int, ack []livelist.Word, shown, values map[string]string, progress func([]linkclient.MachineStep), proceed func(context.Context) error) (machines []linkclient.MachineStep, refused string)
}

// TakeoverApplier is a BatchApplier that takes a request over from an
// earlier session (linkclient.ApplyOffer.Takeover): last is the last
// report of its machines the hub took. Only an agent whose Applier is one
// asks for takeovers.
type TakeoverApplier interface {
	ApplyTakeover(ctx context.Context, in linkclient.Intent, chosen []string, count, percent int, ack []livelist.Word, shown, values map[string]string, last []linkclient.MachineStep, progress func([]linkclient.MachineStep), proceed func(context.Context) error) (machines []linkclient.MachineStep, refused string)
}

// takesTakeover says that the agent asks for takeovers in this session.
func (a *Agent) takesTakeover() bool {
	_, ok := a.cfg.Apply.(TakeoverApplier)
	return ok && a.applyTakeover
}

// How the loop follows apply requests.
const (
	// applyPoll is how often an agent in the manage mode asks for a
	// request while it runs none.
	applyPoll = 30 * time.Second
	// applyBeat is how often a run is reported when nothing changed: the
	// hub fails a request it does not hear of for ten minutes.
	applyBeat = 15 * time.Second
	// applyTick is how often the loop looks at a run.
	applyTick = 5 * time.Second
	// applyLastWord bounds the wait for a run whose term ended, and its
	// last report.
	applyLastWord = 5 * time.Second
	// applySilence is how long a run goes on without a report the hub
	// took before it is called off: the hub cannot follow it.
	applySilence = 2 * time.Minute
	// applyEndRefusals is how many times the hub may refuse the report of
	// a run's end before the agent drops it.
	applyEndRefusals = 3
)

// The agent's own refusals of a request, words of the hub's closed list.
const (
	refusedIntentChanged    = "intentChanged"
	refusedIntentUnreadable = "intentUnreadable"
)

// What a refused takeover says of the machines it was left, words of the
// engine's closed lists.
const (
	stateApplying     = "applying"
	statePending      = "pending"
	stateFailed       = "failed"
	stateSkipped      = "skipped"
	reasonHalted      = "halted"
	reasonNotJudged   = "notJudged"
	reasonUnexpected  = "unexpected"
	reasonUnreachable = "unreachable"
	refusedMembers    = "membersUnknown"
)

// applyRun is the request the agent runs, from the offer until the hub
// took the report of its end.
type applyRun struct {
	request string
	cancel  context.CancelCauseFunc
	// ctx is the run's context: not the term's, so that the end of a term
	// reaches the run only through endRun, which decides whether the run
	// is called off or left to a takeover.
	ctx  context.Context
	done chan struct{}
	// takeover says that the run's session promised a takeover: a term
	// that ends before the run does abandons it.
	takeover bool

	mu       sync.Mutex
	machines []linkclient.MachineStep
	refused  string
	ended    bool
	// changed says that something is not reported yet. seq counts the
	// changes; taken is the seq of the last report the hub took.
	changed bool
	seq     uint64
	took    uint64
	// heard is when the hub last took a report of the run (or the offer
	// came); called that the run was called off for silence.
	heard  time.Time
	called bool

	// sentAt is when the loop last sent a report; refusals counts the
	// refused reports of the end. Used by the loop only.
	sentAt   time.Time
	refusals int
}

func (r *applyRun) hear(at time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.heard = at
}

func (r *applyRun) heardAt() time.Time {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.heard
}

// stop calls the run off: no further machine is begun, and the machine
// under its try is watched by the engine until its window ends. It does
// not wait.
func (r *applyRun) stop() {
	if r.cancel != nil {
		r.cancel(nil)
	}
}

// abandon calls the run off for a takeover: the engine sends nothing more
// and stops watching the machine under its try (handover.ErrAbandoned).
// It says whether the run was left: a run called off before (the hub
// stopped it, or stopped taking its reports) keeps that call-off, whose
// end the next term reports.
func (r *applyRun) abandon() bool {
	if r.cancel == nil || r.ctx == nil {
		return false
	}
	r.cancel(handover.ErrAbandoned)
	return errors.Is(context.Cause(r.ctx), handover.ErrAbandoned)
}

func (r *applyRun) progress(ms []linkclient.MachineStep) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.machines, r.changed = slices.Clone(ms), true
	r.seq++
}

// endRefused ends a request that was refused whole. The end names no
// machine, as the link takes a refusal, and the hub keeps what it knew of
// them.
//
// A takeover that was left a machine under a try cannot end so: the machine
// would be applying for good in a request that ended. The machines are ended
// here instead, and the end says no refusal: one left under a try is failed,
// for nobody read what it holds now, and one not reached is skipped. When
// last does not name every chosen machine it cannot be the end of a run, and
// the refusal is all there is to say.
func (r *applyRun) endRefused(last []linkclient.MachineStep, chosen []string, why string, now time.Time) {
	named := func(c string) bool {
		return slices.ContainsFunc(last, func(m linkclient.MachineStep) bool { return m.Machine == c })
	}
	if !slices.ContainsFunc(last, func(m linkclient.MachineStep) bool { return m.State == stateApplying }) ||
		slices.ContainsFunc(chosen, func(c string) bool { return !named(c) }) {
		r.end(nil, why)
		return
	}
	failed := reasonUnexpected
	switch why {
	case reasonUnreachable, refusedMembers:
		failed = reasonUnreachable
	case refusedIntentUnreadable, refusedIntentChanged:
		failed = reasonNotJudged
	}
	out := slices.Clone(last)
	for i := range out {
		switch m := &out[i]; m.State {
		case stateApplying:
			m.State, m.Reason, m.Ended = stateFailed, failed, now
		case statePending:
			m.State, m.Reason = stateSkipped, reasonHalted
		}
	}
	r.end(out, "")
}

func (r *applyRun) end(ms []linkclient.MachineStep, refused string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.machines, r.refused, r.ended, r.changed = slices.Clone(ms), refused, true, true
	r.seq++
}

func (r *applyRun) report() (p linkclient.ApplyProgress, changed bool, seq uint64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return linkclient.ApplyProgress{Request: r.request, Ended: r.ended, Machines: slices.Clone(r.machines), Refused: r.refused}, r.changed, r.seq
}

// taken records that the hub took the report made at seq.
func (r *applyRun) taken(seq uint64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	// Only what was sent counts as taken: a change after it is sent next.
	if seq == r.seq {
		r.changed = false
	}
	r.took = max(r.took, seq)
}

// tookSince says whether the hub took a report made at seq or later.
func (r *applyRun) tookSince(seq uint64) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.took >= seq
}

// mark makes a mark in the run's reports: the next report is made after
// it (it counts as a change), and its seq is returned.
func (r *applyRun) mark() uint64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.seq++
	r.changed = true
	return r.seq
}

// manage says that the agent applies requests: the owner set the manage
// mode and this build has the engine.
func (a *Agent) manage() bool { return a.cfg.Apply != nil }

// applyStep follows apply requests in the session: it reports the run that
// is going, or asks for a request when none is. ended says that the step
// ends with wait (the session or the reporting ended).
func (a *Agent) applyStep(ctx context.Context) (wait time.Duration, ended bool) {
	if !a.manage() || !a.session || !a.applyRequests || a.noApply {
		return 0, false
	}
	// A word of the hub asks now what the poll would ask later: the
	// report of the run (which carries a stop), or the next request.
	woken := a.woken
	a.woken = false
	if a.run != nil {
		return a.reportRun(ctx, woken)
	}
	if run := a.abandoned; run != nil {
		select {
		case <-run.done:
			a.abandoned = nil
		default:
			// The engine is still ending the run left to the takeover.
			return 0, false
		}
	}
	if wait, ended, ok := a.upgradeStep(ctx, woken); ok {
		return wait, ended
	}
	if a.updateReport != nil {
		return a.reportUpdate(ctx)
	}
	if a.updated {
		// A process that took an agent update asks for nothing more: its
		// pod is being replaced, and a run it began would end with it.
		// Its report was taken or dropped: it gives the Lease up (step).
		return 0, false
	}
	if !woken && a.now().Before(a.nextPoll) {
		return 0, false
	}
	a.nextPoll = a.now().Add(a.cfg.ApplyPoll)
	// Every offer is asked for only by a process whose Deployment still
	// runs the manage mode, read now.
	if !a.templateManage(ctx) {
		return 0, false
	}
	offer, ok, began, err := a.poll(ctx)
	if done, w, ended := a.applyAnswer(ctx, "asking for an apply request", err); done || !ok {
		return w, ended
	}
	if offer.Update != nil {
		a.update(ctx, *offer.Update)
		return a.reportUpdate(ctx)
	}
	switch {
	case offer.Upgrade != nil && a.upgrades() && a.upgradeRequests:
		a.startUpgrade(ctx, *offer.Upgrade, began)
		return 0, false
	case offer.Check != nil && a.upgradeRequests && a.upgradeChecks():
		a.startCheck(ctx, *offer.Check)
		return 0, false
	case offer.Upgrade != nil, offer.Resume != nil, offer.Check != nil:
		// Not an answer this agent asked for: the poll said whether it
		// takes upgrade requests (linkclient refuses them otherwise), and
		// a resume names a run this agent does not follow.
		a.log.Warn("agent: the hub gave an upgrade request, its resume or a check of one that this agent does not run; it is not taken")
		return 0, false
	}
	a.start(ctx, offer)
	return a.reportRun(ctx, true)
}

// start takes an offer: the run begins when the intent the agent reads now
// is the version and the digest the offer names; otherwise it ends at once,
// refused, and nothing is applied.
func (a *Agent) start(ctx context.Context, offer linkclient.ApplyOffer) {
	run := &applyRun{request: offer.Request, done: make(chan struct{}), changed: true, seq: 1, heard: a.now(),
		// At a takeover every report carries what the earlier session
		// said of the machines, until the engine says more.
		machines: slices.Clone(offer.Last)}
	a.run = run
	var (
		in  linkclient.Intent
		has bool
	)
	err := a.call(func() (err error) {
		in, has, err = a.cfg.Link.Intent(ctx, a.epoch, a.stream)
		return err
	})
	switch {
	case err != nil:
		a.log.Warn("agent: an apply request was offered and the intent could not be read; it is refused", "request", offer.Request, "error", err.Error())
		run.endRefused(offer.Last, offer.Machines, refusedIntentUnreadable, a.now())
		close(run.done)
		return
	case !has || in.Version != offer.IntentVersion || in.Digest != offer.IntentDigest:
		a.log.Warn("agent: an apply request names another version of the intent than the hub gives now; it is refused", "request", offer.Request, "intentVersion", offer.IntentVersion)
		run.endRefused(offer.Last, offer.Machines, refusedIntentChanged, a.now())
		close(run.done)
		return
	}
	// The run's context is not the term's: the term's end reaches the run
	// through endRun only (deferred by Run), which either calls it off or
	// leaves it to the takeover, as the first cancel of its context.
	runCtx, cancel := context.WithCancelCause(context.WithoutCancel(ctx))
	run.cancel, run.ctx, run.takeover = cancel, runCtx, a.applyTakeover
	a.log.Info("agent: an apply request was taken; applying the intent to the machines", "request", offer.Request, "intentVersion", in.Version,
		"chosenMachines", len(offer.Machines), "batchCount", offer.BatchCount, "batchPercent", offer.BatchPercent, "acknowledged", len(offer.Acknowledged))
	chosen := slices.Clone(offer.Machines)
	if offer.Takeover {
		a.log.Info("agent: the apply request is taken over from an earlier session; the machines it left are judged from what they hold", "request", offer.Request,
			"lastMachines", len(offer.Last))
	}
	a.changing.Add(1)
	go func() {
		defer close(run.done)
		defer cancel(nil)
		defer a.changing.Add(-1)
		var machines []linkclient.MachineStep
		var refused string
		if t, ok := a.cfg.Apply.(TakeoverApplier); ok && offer.Takeover {
			machines, refused = t.ApplyTakeover(runCtx, in, chosen, offer.BatchCount, offer.BatchPercent, livelist.Known(offer.Acknowledged), offer.Shown, offer.Values, offer.Last, run.progress, a.proceed(run))
		} else if b, ok := a.cfg.Apply.(BatchApplier); ok {
			machines, refused = b.ApplyBatched(runCtx, in, chosen, offer.BatchCount, offer.BatchPercent, livelist.Known(offer.Acknowledged), offer.Shown, offer.Values, run.progress, a.proceed(run))
		} else {
			machines, refused = a.cfg.Apply.Apply(runCtx, in, chosen, run.progress, a.proceed(run))
		}
		if refused != "" {
			run.endRefused(offer.Last, chosen, refused, a.now())
		} else {
			run.end(machines, "")
		}
		a.log.Info("agent: the apply request ended", "request", offer.Request, "refused", refused)
	}()
}

// reportRun sends what is new of the run, or a sign of life when nothing
// changed for applyBeat; now sends even then.
func (a *Agent) reportRun(ctx context.Context, now bool) (time.Duration, bool) {
	run := a.run
	p, changed, seq := run.report()
	if !now && !changed && a.now().Sub(run.sentAt) < a.cfg.ApplyBeat {
		return 0, false
	}
	var stop bool
	err := a.call(func() (err error) {
		stop, err = a.cfg.Link.ReportApply(ctx, a.epoch, a.stream, p)
		return err
	})
	switch {
	case err == nil:
		// A stop is acted on before the report counts as taken: a waiting
		// proceed sees the call-off first, never the taken report alone.
		if stop && !p.Ended {
			a.log.Info("agent: the hub asks to stop the apply request: it was canceled or is no longer followed; no further machine is started, and a machine under its try is not confirmed from now on: Talos takes it back when its window ends, unless a confirmation sent before took", "request", run.request)
			run.stop()
		}
		run.sentAt = a.now()
		run.hear(a.now())
		run.taken(seq)
		a.compareAfterEnds(p)
		if p.Ended {
			a.run = nil
		}
		return 0, false
	case errors.Is(err, linkclient.ErrApplyUnknown):
		a.log.Warn("agent: the hub has no such apply request; the run stops and is reported no more", "request", run.request)
		a.drop(run)
		return 0, false
	case errors.Is(err, linkclient.ErrReportRefused), stop:
		// A refusal of the report (for what it carries or for its form)
		// says stop.
		// The hub cannot follow a run whose report it refuses: the run
		// is called off. Its end is tried a few times, then dropped.
		run.sentAt = a.now()
		run.stop()
		if p.Ended {
			if run.refusals++; run.refusals >= applyEndRefusals {
				a.log.Warn("agent: the hub refused the end of the apply request again; it is dropped", "request", run.request, "refusals", run.refusals)
				a.drop(run)
				return 0, false
			}
		}
		a.log.Warn("agent: the hub refused a report of the apply request; the run is called off", "request", run.request)
		return 0, false
	}
	// A final answer for this agent's certificate calls the run off in
	// stop (applyAnswer).
	done, w, ended := a.applyAnswer(ctx, "reporting an apply request", err)
	if done && !ended && a.noApply {
		// A hub without the calls cannot follow the run.
		a.log.Warn("agent: the hub no longer takes apply requests; the run stops", "request", run.request)
		a.drop(run)
	}
	return w, ended
}

// drop calls a run off and forgets it: it is reported no more. The engine
// may still watch the machine under its try until its window ends; the
// loop does not wait for that.
func (a *Agent) drop(run *applyRun) {
	run.stop()
	if a.run == run {
		a.run = nil
	}
}

// proceed is asked by the engine before each machine: the next machine
// begins only once the hub took a report made after this ask, so after the
// machine before it ended (also when the engine told nothing of that end).
// It waits otherwise; the loop calls the run off after applySilence, which
// ends the wait.
func (a *Agent) proceed(run *applyRun) func(context.Context) error {
	return func(ctx context.Context) error {
		need := run.mark()
		for {
			if err := ctx.Err(); err != nil {
				return err
			}
			if run.tookSince(need) {
				// A stop calls the run off before its report counts as
				// taken (reportRun), and may have come since the look
				// above: it is never passed over.
				return ctx.Err()
			}
			t := time.NewTimer(min(time.Second, a.cfg.ApplyBeat))
			select {
			case <-ctx.Done():
				t.Stop()
				return ctx.Err()
			case <-t.C:
			}
		}
	}
}

// applySilent calls the run off when the hub has taken none of its reports
// for applySilence: the session was lost, or the hub cannot answer.
func (a *Agent) applySilent() {
	run := a.run
	if run == nil || run.called || run.cancel == nil {
		return
	}
	if a.now().Sub(run.heardAt()) >= a.cfg.ApplySilence {
		run.called = true
		a.log.Warn("agent: the hub has taken no report of the apply request for a while; the run is called off", "request", run.request, "silence", a.cfg.ApplySilence.String())
		run.stop()
	}
}

// applyAnswer acts on the error of an apply call as intentAnswer does for
// the intent's: done says that the step stops here.
func (a *Agent) applyAnswer(ctx context.Context, what string, err error) (done bool, wait time.Duration, ended bool) {
	switch {
	case err == nil:
		return false, 0, false
	case ctx.Err() != nil:
		return true, 0, true
	case errors.Is(err, linkclient.ErrUnimplemented):
		a.noApply = true
		a.log.Info("agent: the hub does not serve apply requests; it is asked again in the next session")
		return true, 0, false
	case errors.Is(err, linkclient.ErrFenced):
		a.session = false
		// An upgrade run of the session changes nothing more, at once.
		a.fenceUp(errFenceSession)
		a.cfg.Link.Close()
		a.say(slog.LevelInfo, StateConnecting, "the hub answered Fenced while "+what+": the session is no longer this agent's; asking for a new one")
		return true, a.fail(), true
	case final(err):
		return true, a.stop(ctx, err), true
	}
	if errors.Is(err, linkclient.ErrNoIdentity) {
		a.identity = false
	}
	a.log.Warn("agent: an apply call failed; it is tried again", "while", what, "error", err.Error(), "hint", hint(err))
	return true, 0, false
}

// applyWait shortens the loop's wait while a run is followed or a poll is
// due.
func (a *Agent) applyWait(wait time.Duration) time.Duration {
	if a.run != nil || a.up != nil {
		// Also without a session: the silence is watched.
		return min(wait, applyTick, a.cfg.ApplyBeat)
	}
	if !a.manage() || !a.session || !a.applyRequests || a.noApply {
		return wait
	}
	return min(wait, max(a.nextPoll.Sub(a.now()), a.cfg.BackoffMin))
}

// endRun ends the run of a term that ended (the Lease was lost, or the
// process ends): the run's context ends with the term's, so no further
// machine is begun. The term waits at most applyLastWord for the run's
// end, so that the process's goodbye and the release of its Lease are not
// held up by the engine's watch of a machine under its try. An end it saw
// is reported once, while the session holds; a run whose end it did not
// see, or did not report, stays for the next term of this process, which
// reports it. A process that ends loses it, and the hub fails the request
// when it hears nothing.
func (a *Agent) endRun(ctx context.Context) {
	run := a.run
	if run == nil {
		return
	}
	left := false
	select {
	case <-run.done:
		// Ended already: its end is reported below.
	default:
		// The hub gives a running request to the next session, which
		// judges the machine under its try: this run sends and says nothing
		// more. Without that promise, or for a run the hub had stopped,
		// the run is called off and the next term reports its end.
		if run.takeover {
			left = run.abandon()
		}
		if !left {
			run.stop()
		}
	}
	t := time.NewTimer(a.cfg.ApplyLastWord)
	select {
	case <-run.done:
		t.Stop()
	case <-t.C:
	}
	if left {
		a.run, a.abandoned = nil, run
		a.log.Info("agent: the apply request was running as this term ended; it is left to the next session, which takes it over", "request", run.request)
		return
	}
	select {
	case <-run.done:
	default:
		a.log.Info("agent: the apply request is still watching a machine under its try as this term ends; the next term reports its end", "request", run.request)
		return
	}
	if !a.session {
		a.log.Info("agent: the apply request ended with this agent's term; its end is reported in the next session", "request", run.request)
		return
	}
	wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), a.cfg.ApplyLastWord)
	defer cancel()
	p, _, seq := run.report()
	if _, err := a.cfg.Link.ReportApply(wctx, a.epoch, a.stream, p); err != nil {
		a.log.Info("agent: the end of the apply request was not reported; it is reported in the next session", "request", run.request, "error", err.Error())
		return
	}
	run.taken(seq)
	a.run = nil
}

// MachinePending and MachineApplying are the engine's words for a machine
// not yet at its end (apply.Pending and apply.Applying; a test of the
// engine holds them equal): the run package does not link the engine,
// which the observe build has none of.
const (
	MachinePending  = "pending"
	MachineApplying = "applying"
)

// compareAfterEnds makes a snapshot, and with it a comparison with the
// intent, owed at once when the hub took the end of a machine of the run
// for the first time: a try kept or taken back changes what the machine
// holds, and the comparison of the last period may have been read before.
func (a *Agent) compareAfterEnds(p linkclient.ApplyProgress) {
	if a.endedSeen == nil || a.endedFor != p.Request {
		a.endedFor, a.endedSeen = p.Request, map[string]bool{}
	}
	for _, m := range p.Machines {
		if m.Ended.IsZero() || m.State == MachinePending || m.State == MachineApplying || a.endedSeen[m.Machine] {
			continue
		}
		a.endedSeen[m.Machine] = true
		a.owed = true
	}
}

// notUnderApply leaves out the machines the apply run is changing now: a
// comparison read under a try may show what Talos then takes back, and is
// not sent; the hub keeps the machine's last one until the machine's end
// is followed by a comparison of its own (compareAfterEnds).
func (a *Agent) notUnderApply(machines []string) []string {
	if a.run == nil {
		return machines
	}
	p, _, _ := a.run.report()
	busy := map[string]bool{}
	for _, m := range p.Machines {
		if m.State == MachineApplying {
			busy[m.Machine] = true
		}
	}
	if len(busy) == 0 {
		return machines
	}
	out := make([]string, 0, len(machines))
	for _, m := range machines {
		if !busy[m] {
			out = append(out, m)
		}
	}
	return out
}
