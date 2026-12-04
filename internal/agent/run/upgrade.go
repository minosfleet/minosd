package run

import (
	"context"
	"errors"
	"slices"
	"sync"
	"time"

	"github.com/minosfleet/minosd/internal/link/linkclient"
)

// Upgrader runs upgrade requests in the cluster: the manage build's
// engine (cmd/minosd-agent, upgrade_on.go, over internal/agent/upgrade and
// internal/agent/nodes). The observe build has none: its agent never says
// that it runs upgrade requests and is never given one.
type Upgrader interface {
	// Ready says whether the agent may say, in its next Hello, that it
	// runs upgrade requests: nil, or why not (the agent's own pod is not
	// named to it, or its account lacks a right of the manage mode's
	// ClusterRole, or that could not be read).
	Ready(ctx context.Context) error
	// Upgrade runs the request of the offer and returns its last report.
	// ctx ends with ctl.Fence, and on a call-off.
	Upgrade(ctx context.Context, offer linkclient.UpgradeOffer, ctl UpgradeControl) linkclient.UpgradeProgress
}

// UpgradeControl is how the loop drives an upgrade run: the engine's
// upgrade.Control in the link's words.
type UpgradeControl struct {
	// Report is given the run each time it changes; it is quick.
	Report func(linkclient.UpgradeProgress)
	// Proceed, before each machine or batch, and Taken, before each
	// reboot, return once a report of the run given after the call began
	// was taken by the hub in the run's session without stop; an error
	// when the run was called off or fenced first.
	Proceed, Taken func(context.Context) error
	// Resume returns when the hub gave the resume of the run's pause,
	// also one given before the run came to it; an error when the run was
	// called off first.
	Resume func(context.Context) error
	// Fence ends when this process may change no machine any more.
	Fence context.Context
}

// How the loop follows an upgrade request.
const (
	// UpgradeFence is how long after a report the hub took (counted from
	// when that report was sent, which is before the hub took it) the run
	// may change machines without another report taken: then it is
	// fenced. The hub gives the run to another session only after it has
	// heard nothing of it for two minutes (its takeover's quiet), counted
	// from when it took the last report; so this process changes nothing
	// from at most 90 s after that, and the 30 s left are for the calls
	// the fence cuts to end. A test holds it below the hub's quiet.
	UpgradeFence = 90 * time.Second
	// upgradeReady bounds the questions asked before a Hello whether the
	// agent may say that it runs upgrade requests.
	upgradeReady = 10 * time.Second
)

// Why a run is fenced: the cause of its fence.
var (
	errFenceSilence = errors.New("the hub has taken no report of the upgrade request in time")
	errFenceSession = errors.New("the session the upgrade request was given in is over")
	errFenceTerm    = errors.New("this process no longer holds the agent's Lease")
	errFenceUnknown = errors.New("the hub no longer gives the upgrade request to this session")
	errFenceStopped = errors.New("the agent stopped reporting")
	errFenceDropped = errors.New("the hub no longer takes reports of upgrade requests")
)

// upgradeRun is the upgrade request the agent runs, from its offer until
// its goroutine ended and, in its session, the hub took the report of its
// end.
type upgradeRun struct {
	request string
	// epoch is the session the request was given in: its reports are sent
	// in that session only.
	epoch  uint64
	cancel context.CancelFunc
	fence  context.Context
	cut    context.CancelCauseFunc
	done   chan struct{}

	mu sync.Mutex
	// last is the engine's last report; has says that there is one.
	last linkclient.UpgradeProgress
	has  bool
	// changed says that last is not reported yet; seq counts the changes
	// and the marks; took is the seq of the last report the hub took.
	changed   bool
	seq, took uint64
	// timer cuts the fence UpgradeFence after the last report taken was
	// sent; dur is that time.
	timer *time.Timer
	dur   time.Duration
	// resumed is closed once the hub gave the run's resume.
	resumed    chan struct{}
	resumeOnce sync.Once

	// Used by the loop only. sentAt is when the loop last sent a report;
	// refusals counts the refused reports of the end; dropped says that
	// the run is reported no more; endTaken that the hub took its end.
	sentAt   time.Time
	refusals int
	dropped  bool
	endTaken bool
}

func (r *upgradeRun) progress(p linkclient.UpgradeProgress) {
	r.mu.Lock()
	defer r.mu.Unlock()
	p.Machines = slices.Clone(p.Machines)
	r.last, r.has, r.changed = p, true, true
	r.seq++
}

func (r *upgradeRun) report() (p linkclient.UpgradeProgress, has, changed bool, seq uint64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	p = r.last
	p.Machines = slices.Clone(p.Machines)
	return p, r.has, r.changed, r.seq
}

// taken records that the hub took the report made at seq, sent at sent:
// the fence is moved to UpgradeFence after sent.
func (r *upgradeRun) taken(seq uint64, sent time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if seq == r.seq {
		r.changed = false
	}
	r.took = max(r.took, seq)
	if r.fence.Err() == nil {
		r.timer.Reset(r.dur - time.Since(sent))
	}
}

// tookAny says whether the hub took any report of the run.
func (r *upgradeRun) tookAny() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.took > 0
}

func (r *upgradeRun) tookSince(seq uint64) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.took >= seq
}

// mark makes the next report one made after it, and returns its seq.
func (r *upgradeRun) mark() uint64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.seq++
	r.changed = true
	return r.seq
}

// resume latches the hub's resume of the run's pause: a resume that comes
// before the engine reaches its pause is kept for it.
func (r *upgradeRun) resume() { r.resumeOnce.Do(func() { close(r.resumed) }) }

func (r *upgradeRun) waitResume(ctx context.Context) error {
	select {
	case <-r.resumed:
		return ctx.Err()
	case <-ctx.Done():
		return ctx.Err()
	}
}

// ended says whether the run's goroutine has ended.
func (r *upgradeRun) ended() bool {
	select {
	case <-r.done:
		return true
	default:
		return false
	}
}

// upgrades says that the agent runs upgrade requests: the manage mode,
// with the manage build's Upgrader, and not after it took an agent update.
// Whether it may say so in a Hello is upgradesNow's to decide.
func (a *Agent) upgrades() bool { return a.manage() && a.cfg.Upgrade != nil && !a.updated }

// upgradesNow says whether the next Hello says that the agent runs upgrade
// requests: only when upgrades() and the Upgrader is ready now. Why it is
// not is logged once, and again when it changes.
func (a *Agent) upgradesNow(ctx context.Context) bool {
	if !a.upgrades() {
		return false
	}
	rctx, cancel := context.WithTimeout(ctx, upgradeReady)
	defer cancel()
	err := a.cfg.Upgrade.Ready(rctx)
	why := ""
	if err != nil {
		why = err.Error()
	}
	if why != a.upgradeWhy {
		a.upgradeWhy = why
		if why == "" {
			a.log.Info("agent: the agent runs upgrade requests: its own pod is named to it and its account has the rights of the manage mode's ClusterRole")
		} else {
			a.log.Warn("agent: the agent does not say that it runs upgrade requests, and the hub gives it none", "why", why)
		}
	}
	return err == nil
}

// upgradeHeld fences the run the agent follows when its session is over
// or the agent stopped reporting, and forgets a run that is over once its
// goroutine has ended.
func (a *Agent) upgradeHeld() {
	run := a.up
	if run == nil {
		return
	}
	switch {
	case a.stopped != "":
		a.fenceUp(errFenceStopped)
	case !a.session || run.epoch != a.epoch:
		a.fenceUp(errFenceSession)
	case run.fence.Err() != nil && !run.dropped && !run.tookAny():
		// Fenced before the hub took any report of it: it changed nothing,
		// and its end would end a request the hub gives again (a takeover
		// is given until a report is taken). It is reported no more; the
		// next offer of the request is a run of its own.
		a.log.Warn("agent: the upgrade request was fenced before the hub took a report of it; it is reported no more", "request", run.request)
		run.dropped = true
	}
	if (run.dropped || run.endTaken) && run.ended() {
		a.up = nil
	}
}

// fenceUp fences the run the agent follows, for why: it changes no
// machine from now on, and is reported no more.
func (a *Agent) fenceUp(why error) {
	run := a.up
	if run == nil || run.fence.Err() != nil {
		return
	}
	a.log.Warn("agent: the upgrade request this agent runs changes no machine any more; the next session of the agent takes it over", "request", run.request, "why", why.Error())
	run.cut(why)
	run.dropped = true
}

// upgradeStep follows the upgrade request the agent runs, in the session:
// it reports the run, and asks the hub for the resume of its pause. ok is
// false when the agent follows no upgrade request (the apply step goes on
// with its own); wait and ended are the apply step's.
func (a *Agent) upgradeStep(ctx context.Context, woken bool) (wait time.Duration, ended, ok bool) {
	run := a.up
	if run == nil {
		return 0, false, false
	}
	if run.epoch != a.epoch || !a.session {
		a.fenceUp(errFenceSession)
	}
	if run.dropped || run.endTaken {
		// Nothing more is asked of the hub until its goroutine has ended:
		// a takeover of the same request is not run beside it.
		if run.ended() {
			a.up = nil
		}
		return 0, false, true
	}
	if wait, ended := a.reportUpgrade(ctx, false); ended || a.up != run || run.dropped || run.endTaken {
		return wait, ended, true
	}
	// The resume of the pause comes in the reply of a poll.
	if !woken && a.now().Before(a.nextPoll) {
		return 0, false, true
	}
	a.nextPoll = a.now().Add(a.cfg.ApplyPoll)
	offer, okOffer, _, err := a.poll(ctx)
	if done, w, ended := a.applyAnswer(ctx, "asking for the resume of an upgrade request", err); done || !okOffer {
		if done && !ended && a.noApply {
			a.fenceUp(errFenceDropped)
		}
		return w, ended, true
	}
	switch {
	case offer.Resume != nil && offer.Resume.Request == run.request:
		a.log.Info("agent: the hub gave the resume of the upgrade request's pause", "request", run.request)
		run.resume()
	case offer.Upgrade != nil && offer.Upgrade.Request == run.request:
		// The same request given again: the answer that took it may have
		// been lost. It is the run that goes on, never a second one.
		a.log.Debug("agent: the hub gave the upgrade request this agent runs again; it is the same run", "request", run.request)
	default:
		a.log.Warn("agent: the hub gave something else while an upgrade request runs; it is not taken", "request", run.request)
	}
	return 0, false, true
}

// poll asks for the next request, an update, an upgrade request or the
// resume of one; began is when the ask began, or, when the answers of
// earlier asks in this session were not read, when the first of them
// began: an offer may have been given in one of those.
func (a *Agent) poll(ctx context.Context) (offer linkclient.ApplyOffer, ok bool, began time.Time, err error) {
	start := time.Now()
	err = a.call(func() (err error) {
		offer, ok, err = a.cfg.Link.Poll(ctx, a.epoch, a.stream, a.upgradeRequests)
		return err
	})
	began = start
	if !a.unread.IsZero() {
		began = a.unread
	}
	if err != nil {
		if a.unread.IsZero() {
			a.unread = start
		}
		return offer, ok, began, err
	}
	a.unread = time.Time{}
	return offer, ok, began, nil
}

// startUpgrade takes an upgrade offer: the engine runs it in a goroutine
// of its own, fenced UpgradeFence after began, the earliest the hub may
// have given it, until a report is taken.
func (a *Agent) startUpgrade(ctx context.Context, offer linkclient.UpgradeOffer, began time.Time) {
	fence, cut := context.WithCancelCause(ctx)
	runCtx, cancel := context.WithCancel(fence)
	run := &upgradeRun{request: offer.Request, epoch: a.epoch, cancel: cancel, fence: fence, cut: cut, done: make(chan struct{}),
		resumed: make(chan struct{}), dur: a.cfg.UpgradeFence}
	run.timer = time.AfterFunc(run.dur-time.Since(began), func() {
		if fence.Err() == nil {
			cut(errFenceSilence)
			a.log.Warn("agent: the hub has taken no report of the upgrade request in time; it changes no machine any more", "request", offer.Request, "fence", run.dur.String())
		}
	})
	a.up = run
	a.log.Info("agent: an upgrade request was taken; it changes no machine before the hub took a report of it", "request", offer.Request,
		"toVersion", offer.ToVersion, "chosenMachines", len(offer.Machines), "drain", offer.Drain, "takeover", offer.Takeover, "lastMachines", len(offer.Last))
	ctl := UpgradeControl{Report: run.progress, Proceed: a.upgradeTaken(run), Taken: a.upgradeTaken(run), Resume: run.waitResume, Fence: fence}
	go func() {
		defer close(run.done)
		defer cancel()
		defer run.timer.Stop()
		p := a.cfg.Upgrade.Upgrade(runCtx, offer, ctl)
		p.Phase = linkclient.UpgradeEnded
		run.progress(p)
		a.log.Info("agent: the upgrade request ended", "request", offer.Request, "reason", p.Reason)
	}()
}

// upgradeTaken waits until a report of the run made after this call was
// taken by the hub without stop. A stop calls the run off before its
// report counts as taken, and the call-off is read again after the taken
// report is seen: a stop is never passed over.
func (a *Agent) upgradeTaken(run *upgradeRun) func(context.Context) error {
	return func(ctx context.Context) error {
		need := run.mark()
		for {
			if err := ctx.Err(); err != nil {
				return err
			}
			if run.tookSince(need) {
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

// reportUpgrade sends what is new of the run, or its last report when
// nothing changed for ApplyBeat; now sends even then.
func (a *Agent) reportUpgrade(ctx context.Context, now bool) (time.Duration, bool) {
	run := a.up
	if run.fence.Err() != nil && !run.tookAny() {
		// Read right before the send: upgradeHeld drops it at the next step.
		return 0, false
	}
	p, has, changed, seq := run.report()
	if !has || (!now && !changed && a.now().Sub(run.sentAt) < a.cfg.ApplyBeat) {
		return 0, false
	}
	sent := time.Now()
	var stop bool
	err := a.call(func() (err error) {
		stop, err = a.cfg.Link.ReportUpgrade(ctx, run.epoch, a.stream, p)
		return err
	})
	end := p.Phase == linkclient.UpgradeEnded
	switch {
	case err == nil:
		// A stop is acted on before the report counts as taken.
		if stop && !end {
			a.log.Info("agent: the hub asks to stop the upgrade request: it was canceled or is no longer followed; no further machine is begun", "request", run.request)
			run.cancel()
		}
		run.sentAt = a.now()
		run.taken(seq, sent)
		if end {
			run.endTaken = true
		}
		return 0, false
	case errors.Is(err, linkclient.ErrUpgradeUnknown):
		a.log.Warn("agent: the hub has no such upgrade request in this session", "request", run.request)
		a.fenceUp(errFenceUnknown)
		return 0, false
	case errors.Is(err, linkclient.ErrReportRefused), errors.Is(err, linkclient.ErrBadAnswer), stop:
		// The hub cannot follow a run whose report it refuses: it is
		// called off; its end is tried a few times, then dropped.
		run.sentAt = a.now()
		run.cancel()
		if end {
			if run.refusals++; run.refusals >= applyEndRefusals {
				a.log.Warn("agent: the hub refused the end of the upgrade request again; it is dropped", "request", run.request, "refusals", run.refusals)
				run.dropped = true
				return 0, false
			}
		}
		a.log.Warn("agent: the hub refused a report of the upgrade request; the run is called off", "request", run.request)
		return 0, false
	}
	done, w, ended := a.applyAnswer(ctx, "reporting an upgrade request", err)
	if !a.session || a.stopped != "" {
		a.fenceUp(errFenceSession)
	}
	if done && !ended && a.noApply {
		a.fenceUp(errFenceDropped)
	}
	return w, ended
}

// endUpgrade fences the run of a term that ended (the Lease was lost, or
// the process ends): it changes no machine from now on. Its end is not
// reported: the agent's own machine may be rebooting under it, and the
// next session takes the request over from the last report the hub took.
// The term waits at most ApplyLastWord for the run's goroutine.
func (a *Agent) endUpgrade() {
	run := a.up
	if run == nil {
		return
	}
	a.fenceUp(errFenceTerm)
	t := time.NewTimer(a.cfg.ApplyLastWord)
	defer t.Stop()
	select {
	case <-run.done:
		a.up = nil
	case <-t.C:
		a.log.Info("agent: the upgrade request's run has not ended yet as this term ends; it changes no machine", "request", run.request)
	}
}
