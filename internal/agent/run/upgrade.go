package run

import (
	"context"
	"errors"
	"log/slog"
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

// DrainHolder is an Upgrader whose runs may pause on a held drain with the
// pods named, and delete the pods a resume picks: DrainHolds says whether
// the agent's account has the rights for it now (listing disruption
// budgets, deleting pods). An Upgrader that is not one never says it.
type DrainHolder interface {
	DrainHolds(ctx context.Context) bool
}

// UpgradeControl is how the loop drives an upgrade run: the engine's
// upgrade.Control in the link's words.
type UpgradeControl struct {
	// Report is given the run each time it changes; it is quick.
	Report func(linkclient.UpgradeProgress)
	// Proceed, before each machine or batch, and Taken, before each cordon
	// and each reboot, return once a report of the run given after the call began
	// was taken by the hub in the run's session without stop; an error
	// when the run was called off or fenced first.
	Proceed, Taken func(context.Context) error
	// Resume returns when the hub gave the resume of the run's pause
	// after it took the report of that pause; an error when the run was
	// called off first. A resume given before is of an earlier pause and
	// is dropped (the hub gives it again while the pause is the one it
	// was given for). The pause is the one the last report (Paused)
	// named: a resume that names another step is dropped, and while the
	// run pauses after each step a resume must name it.
	Resume func(context.Context) error
	// Pauses is where the run pauses, as the hub said it last: in the
	// offer, then in the answer to each report taken. The engine reads it
	// at each step's boundary after Proceed returned, so a report made at
	// that boundary, after the step before ended, was taken and its answer
	// said it: a pause asked while that step ran is seen there.
	Pauses func() linkclient.UpgradePauses
	// Fence ends when this process may change no machine any more.
	Fence context.Context
	// Live is false once the fence's deadline has passed by the clock,
	// also before its timer cut the fence.
	Live func() bool
	// Picks are the pods callers picked to delete past their disruption
	// budgets in the resume that ended the run's last pause, until the
	// next one: the engine reads them when it tries a held machine again.
	Picks func() []linkclient.PodPick
	// WaitPicks are the pods callers picked while the run waits for the
	// holds of the machine, given since the run's last pause: the engine
	// reads them at each look of that wait.
	WaitPicks func(machine string) []linkclient.PodPick
	// HandOver returns once a report of the run made after the call began
	// was taken by the hub without stop, as Proceed; from then on the run
	// is handed over: when the Upgrader returns, its end is not reported,
	// and the agent ends its term, names the request in its HandOver to
	// the hub and lets a standby pod take the Lease (Yielded).
	HandOver func(context.Context) error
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
	// upgradeRetry is the pause of the reporter after a report the hub did
	// not answer.
	upgradeRetry = time.Second
	// upgradeRefusedMax bounds the pause after refused reports, which
	// doubles from upgradeRetry.
	upgradeRefusedMax = 30 * time.Second
	// rightsTries is how many times a review of the rights that got no
	// answer is asked before a Hello goes out without upgrade_requests.
	rightsTries = 3
)

// ErrNotDecided is wrapped by an Upgrader's Ready when whether the agent
// runs upgrade requests could not be read (a review the API server did not
// answer): the Hello waits and asks again, rather than saying no.
var ErrNotDecided = errors.New("run: whether the agent runs upgrade requests could not be read")

// Why a run is fenced: the cause of its fence.
var (
	errFenceSilence = errors.New("the hub has taken no report of the upgrade request in time")
	errFenceSession = errors.New("the session the upgrade request was given in is over")
	errFenceTerm    = errors.New("this process no longer holds the agent's Lease")
	errFenceUnknown = errors.New("the hub no longer gives the upgrade request to this session")
	errFenceStopped = errors.New("the agent stopped reporting")
	errFenceDropped = errors.New("the hub no longer takes reports of upgrade requests")
	errFenceRefused = errors.New("the hub refused the end of the upgrade request")
	errFenceHanded  = errors.New("the upgrade request was handed over to a standby pod")
)

// upgradeRun is the upgrade request the agent runs, from its offer until
// its goroutine ended and the hub took its end, or it was fenced. Its
// reports go out from a reporter of its own (report), in the session the
// request was given in: neither they nor the fence wait on the loop.
type upgradeRun struct {
	request string
	// takeover says that the offer went on with a run of an earlier
	// session.
	takeover bool
	// epoch and stream are the session the request was given in.
	epoch  uint64
	stream string
	cancel context.CancelFunc
	fence  context.Context
	cut    context.CancelCauseFunc
	done   chan struct{}
	// reporter is closed when the reporter ended.
	reporter chan struct{}
	// wake tells the reporter that something changed.
	wake chan struct{}

	mu sync.Mutex
	// last is the engine's last report; has says that there is one.
	last linkclient.UpgradeProgress
	has  bool
	// changed says that last is not reported yet; seq counts the changes
	// and the marks; took is the seq of the last report the hub took.
	changed   bool
	seq, took uint64
	// deadline is when the run may change machines no more without
	// another report taken: UpgradeFence after the last one taken was
	// sent. timer cuts the fence then (expire), unless the deadline moved
	// since it was set: gen counts the deadlines, and a timer's callback of
	// an earlier one does nothing. dur is UpgradeFence.
	deadline time.Time
	timer    *time.Timer
	gen      uint64
	dur      time.Duration
	// expired is called once a run is fenced for its silence; nil for
	// nothing.
	expired func()
	// revs numbers the reports the reporter sends.
	revs *revisions
	// over says that the hub took the run's end.
	over bool
	// sessionLost says that the hub answered a report Fenced: the loop ends
	// the session.
	sessionLost bool
	// handedOver says that the run was handed over at a step's boundary
	// (UpgradeControl.HandOver): its end is not reported, and the loop
	// ends the term once its goroutine ended.
	handedOver bool
	// pauses is where the run pauses, as the hub said it last.
	pauses linkclient.UpgradePauses
	// resume is the last resume the hub gave and the run did not use yet;
	// resumeGot says there is one. resumeCh is closed, and made again, at
	// each resume.
	resume      *linkclient.UpgradeStep
	resumePicks []linkclient.PodPick
	resumeGot   bool
	resumeCh    chan struct{}
	// pauseSeq is the seq of the report that entered the run's current
	// pause: a resume given before the hub took it is a copy of one given
	// for an earlier pause (the hub gives a resume on each poll until it
	// takes a report that shows the run went on), and is dropped.
	pauseSeq uint64
	// picks are the pods picked to delete: those of the resume that ended
	// the last pause, by UID, until the next pause ends. An offer's are
	// not taken: a session that takes a request over deletes nothing a
	// person did not pick at a pause it reached itself.
	picks []linkclient.PodPick
	// waitPicks are the pods picked while the run waits for them, by
	// machine, once by UID, until the run's next pause.
	waitPicks map[string][]linkclient.PodPick

	// Used by the loop only: the session was ended for this run's silence.
	ended0 bool
}

func (r *upgradeRun) progress(p linkclient.UpgradeProgress) {
	r.mu.Lock()
	p.Machines = slices.Clone(p.Machines)
	entered := p.Phase == linkclient.UpgradePaused && (r.last.Phase != linkclient.UpgradePaused || !sameStep(r.last.Next, p.Next))
	r.last, r.has, r.changed = p, true, true
	r.seq++
	if entered {
		r.pauseSeq = r.seq
		r.resume, r.resumePicks, r.resumeGot = nil, nil, false
		// A pick made during a wait does not outlive it: what a person
		// picks at the pause comes with its resume.
		r.waitPicks = nil
	}
	r.mu.Unlock()
	r.poke()
}

// sameStep says whether two steps a pause names are the same.
func sameStep(a, b *linkclient.UpgradeStep) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

// poke wakes the reporter, without waiting.
func (r *upgradeRun) poke() {
	select {
	case r.wake <- struct{}{}:
	default:
	}
}

func (r *upgradeRun) report() (p linkclient.UpgradeProgress, has, changed bool, seq uint64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	p = r.last
	p.Machines = slices.Clone(p.Machines)
	return p, r.has, r.changed, r.seq
}

// taken records that the hub took the report made at seq, sent at sent,
// answering with pauses: the fence moves to UpgradeFence after sent; an
// end taken stops it. The pauses are kept before the report counts as
// taken, so that a Proceed that returns has them.
func (r *upgradeRun) taken(seq uint64, sent time.Time, end bool, pauses linkclient.UpgradePauses) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if pauses != linkclient.PausesUnsaid {
		r.pauses = pauses
	}
	if seq == r.seq {
		r.changed = false
	}
	r.took = max(r.took, seq)
	if r.fence.Err() != nil {
		return
	}
	if end {
		r.over = true
		r.gen++
		r.timer.Stop()
		return
	}
	r.setDeadline(sent.Add(r.dur))
}

// setDeadline moves the run's deadline to at, as a new generation: a call
// of the timer's callback for an earlier deadline, also one Go runs after
// this (an AfterFunc whose timer had fired already), does nothing. r.mu is
// held.
func (r *upgradeRun) setDeadline(at time.Time) {
	r.deadline = at
	r.gen++
	gen := r.gen
	if r.timer != nil {
		r.timer.Stop()
	}
	r.timer = time.AfterFunc(time.Until(at), func() { r.expire(gen) })
}

// expire is the timer's callback for the deadline of generation gen: it
// cuts the fence for the run's silence, judged under r.mu with the
// renewal, only when gen is still the run's deadline and the run is not
// over or fenced already.
func (r *upgradeRun) expire(gen uint64) {
	r.mu.Lock()
	if gen != r.gen || r.over || r.fence.Err() != nil {
		r.mu.Unlock()
		return
	}
	r.cut(errFenceSilence)
	r.mu.Unlock()
	if r.expired != nil {
		r.expired()
	}
}

// revisions numbers the reports of one upgrade request in one session: a
// run of the request given again in the same session goes on with its
// numbers, so that the hub never takes one of its reports as older than
// one of the run before.
type revisions struct {
	request string
	epoch   uint64
	mu      sync.Mutex
	n       uint64
}

// next is the number of the next report sent.
func (v *revisions) next() uint64 {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.n++
	return v.n
}

// live says whether the run may still change machines by the clock: before
// its deadline, and its fence not cut.
func (r *upgradeRun) live() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.fence.Err() == nil && time.Now().Before(r.deadline)
}

func (r *upgradeRun) isOver() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.over
}

func (r *upgradeRun) lostSession() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.sessionLost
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
	r.seq++
	r.changed = true
	seq := r.seq
	r.mu.Unlock()
	r.poke()
	return seq
}

// gotResume latches the hub's resume of the run's pause, until the next
// resume replaces it. One that comes while the run is paused and before
// the hub took the report of that pause is dropped, and entering a pause
// drops one latched before: either is of an earlier pause.
func (r *upgradeRun) gotResume(next *linkclient.UpgradeStep, picks []linkclient.PodPick) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.last.Phase == linkclient.UpgradePaused && r.took < r.pauseSeq {
		// Given before the hub took this pause: of an earlier one.
		return
	}
	r.resume, r.resumePicks, r.resumeGot = next, picks, true
	close(r.resumeCh)
	r.resumeCh = make(chan struct{})
}

// addPicks adds picks to have, once by UID.
func addPicks(have, picks []linkclient.PodPick) []linkclient.PodPick {
	for _, p := range picks {
		if !slices.ContainsFunc(have, func(h linkclient.PodPick) bool { return h.UID == p.UID }) {
			have = append(have, p)
		}
	}
	return have
}

// gotWaitPicks latches the picks the hub gave while the run waits, and
// returns the new ones. A pick is taken only while the run is not paused
// and its own last report says that the machine takes picks and holds that
// pod, by namespace, name and UID: whatever the hub says, no other pod is
// deleted.
func (r *upgradeRun) gotWaitPicks(picks []linkclient.HeldPodPick) (fresh []linkclient.HeldPodPick) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.last.Phase != linkclient.UpgradeRunning {
		return nil
	}
	for _, p := range picks {
		held := slices.ContainsFunc(r.last.Machines, func(m linkclient.UpgradeMachineStep) bool {
			return m.Machine == p.Machine && m.TakesPicks && slices.ContainsFunc(m.Holds, func(h linkclient.DrainHold) bool {
				return h.UID == p.Pod.UID && h.Namespace == p.Pod.Namespace && h.Name == p.Pod.Name
			})
		})
		have := r.waitPicks[p.Machine]
		if !held || slices.Contains(have, p.Pod) {
			continue
		}
		if r.waitPicks == nil {
			r.waitPicks = map[string][]linkclient.PodPick{}
		}
		r.waitPicks[p.Machine] = append(have, p.Pod)
		fresh = append(fresh, p)
	}
	return fresh
}

// getWaitPicks are the pods picked during the machine's wait so far.
func (r *upgradeRun) getWaitPicks(machine string) []linkclient.PodPick {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.waitPicks[machine])
}

// getPicks are the pods picked to delete so far.
func (r *upgradeRun) getPicks() []linkclient.PodPick {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.picks)
}

func (r *upgradeRun) getPauses() linkclient.UpgradePauses {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.pauses
}

// resumes says whether a resume naming got ends the pause that waits before
// want: one that names that step; one that names none only while the run
// does not pause after each step (a hub that names no step gives no step
// mode).
func resumes(got, want *linkclient.UpgradeStep, steps bool) bool {
	if got == nil {
		return !steps
	}
	return want != nil && *got == *want
}

// resumed is run's waitResume; a run that waits for the owner changes nothing
// meanwhile (Changing).
func (a *Agent) resumed(run *upgradeRun) func(context.Context) error {
	return func(ctx context.Context) error {
		a.changing.Add(-1)
		defer a.changing.Add(1)
		return run.waitResume(ctx)
	}
}

// waitResume returns once a resume of the pause the last report named was
// given after the hub took that report; a resume of another pause is used
// up and dropped. Each resume ends one pause.
func (r *upgradeRun) waitResume(ctx context.Context) error {
	for {
		r.mu.Lock()
		want, steps := r.last.Next, r.pauses == linkclient.PausesEachStep
		if r.resumeGot {
			got, picks := r.resume, r.resumePicks
			r.resume, r.resumePicks, r.resumeGot = nil, nil, false
			if resumes(got, want, steps) {
				// Only the picks of the resume that ends the pause count,
				// and only until the next pause: a plain resume picks
				// nothing, also of what an earlier one picked.
				r.picks = addPicks(nil, picks)
				r.mu.Unlock()
				return ctx.Err()
			}
		}
		ch := r.resumeCh
		r.mu.Unlock()
		select {
		case <-ch:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

// ended says whether the run's goroutine and its reporter have ended.
func (r *upgradeRun) ended() bool {
	select {
	case <-r.done:
	default:
		return false
	}
	select {
	case <-r.reporter:
		return true
	default:
		return false
	}
}

// upgrades says that the agent runs upgrade requests: the manage mode,
// with the manage build's Upgrader, and not after it took an agent update.
// Whether it may say so in a Hello is upgradesNow's to decide.
func (a *Agent) upgrades() bool { return a.manage() && a.cfg.Upgrade != nil && !a.updated }

// drainHoldsNow says whether the next Hello says that a held drain pauses
// the agent's runs: its Upgrader is a DrainHolder whose account has the
// rights now. A question that got no answer is a no for this session.
func (a *Agent) drainHoldsNow(ctx context.Context) bool {
	h, ok := a.cfg.Upgrade.(DrainHolder)
	if !ok {
		return false
	}
	rctx, cancel := context.WithTimeout(ctx, upgradeReady)
	defer cancel()
	yes := h.DrainHolds(rctx)
	if said := map[bool]string{true: "yes", false: "no"}[yes]; said != a.drainHoldsSaid {
		a.drainHoldsSaid = said
		if yes {
			a.log.Info("agent: a drain disruption budgets hold pauses the upgrade request with the pods named: the agent's account may list disruption budgets and delete pods")
		} else {
			a.log.Warn("agent: a drain disruption budgets hold ends the machine drainBlocked: the agent's account may not list disruption budgets or delete pods (an earlier manage manifest), or that could not be read")
		}
	}
	return yes
}

// upgradesNow says whether the next Hello says that the agent runs upgrade
// requests: only when upgrades() and the Upgrader is ready now. Why it is
// not is logged once, and again when it changes. decided is false when it
// could not be read: the Hello waits and asks again.
func (a *Agent) upgradesNow(ctx context.Context) (yes, decided bool) {
	if !a.upgrades() {
		return false, true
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
		switch {
		case why == "":
			a.log.Info("agent: the agent runs upgrade requests: its own pod is named to it and its account has the rights of the manage mode's ClusterRole")
		case errors.Is(err, ErrNotDecided):
			a.log.Warn("agent: whether the agent runs upgrade requests could not be read; the Hello waits and asks again", "why", why)
		default:
			a.log.Warn("agent: the agent does not say that it runs upgrade requests, and the hub gives it none", "why", why)
		}
	}
	if errors.Is(err, ErrNotDecided) {
		// Asked again a few times, then the Hello goes out without it; the
		// next session asks again.
		if a.rightsUnread++; a.rightsUnread < rightsTries {
			return false, false
		}
	}
	a.rightsUnread = 0
	return err == nil, true
}

// upgradeHeld keeps the run the agent follows to its session: a run whose
// session or term is over, or whose agent stopped, is fenced; a run fenced
// for its silence ends the session it was given in, so that the next one
// takes the request over; a run that is over is forgotten once its
// goroutine and its reporter have ended.
func (a *Agent) upgradeHeld() {
	run := a.up
	if run == nil {
		return
	}
	if run.isHandedOver() && run.ended() {
		// Handed over at a step's boundary: the term ends, and the
		// HandOver names the request.
		a.up = nil
		a.yield(run.request)
		return
	}
	switch {
	case a.stopped != "":
		a.fenceUp(errFenceStopped)
	case !a.session || run.epoch != a.epoch:
		a.fenceUp(errFenceSession)
	case run.lostSession():
		a.sessionOver("the hub answered a report of the upgrade request Fenced")
		a.fenceUp(errFenceSession)
	case errors.Is(context.Cause(run.fence), errFenceSilence) && !run.ended0 && !run.takeover && !run.tookAny():
		// A fresh request fenced before the hub took any report of it:
		// the hub has not seen it run (sent), it changed nothing, and the
		// hub gives it again in this session. It is dropped, the session
		// kept.
		run.ended0 = true
		a.log.Warn("agent: the upgrade request was fenced before the hub took a report of it; it is run again when the hub gives it again", "request", run.request)
	case errors.Is(context.Cause(run.fence), errFenceSilence) && !run.ended0:
		// The hub took no report in time: this session cannot be trusted
		// to say the run's end (the hub would refuse an end it did not
		// ask for). The next session takes the request over from the last
		// report the hub took.
		run.ended0 = true
		a.sessionOver("the hub has taken no report of the upgrade request in time; the next session takes it over")
	}
	// A run handed over is forgotten only by the branch above, which names
	// it in the HandOver: its goroutine may end between the two reads.
	if (run.fence.Err() != nil || run.isOver()) && run.ended() && !run.isHandedOver() {
		a.up = nil
	}
}

// sessionOver ends the session: the next step says Hello again.
func (a *Agent) sessionOver(why string) {
	if !a.session {
		return
	}
	a.session = false
	a.cfg.Link.Close()
	a.say(slog.LevelInfo, StateConnecting, why+"; asking for a new session")
}

// fenceUp fences the run the agent follows, for why: it changes no
// machine from now on, and is reported no more.
func (a *Agent) fenceUp(why error) {
	run := a.up
	if run == nil || run.fence.Err() != nil || run.isOver() {
		return
	}
	a.log.Warn("agent: the upgrade request this agent runs changes no machine any more; the next session of the agent takes it over", "request", run.request, "why", why.Error())
	run.cut(why)
}

// upgradeStep follows the upgrade request the agent runs, in the session:
// it asks the hub for the resume of its pause. Its reports go out on their
// own. ok is false when the agent follows no upgrade request (the apply
// step goes on with its own); wait and ended are the apply step's.
func (a *Agent) upgradeStep(ctx context.Context, woken bool) (wait time.Duration, ended, ok bool) {
	a.upgradeHeld()
	run := a.up
	if run == nil {
		return 0, false, false
	}
	if run.fence.Err() != nil || run.isOver() {
		// Nothing more is asked of the hub until its goroutine has ended:
		// a takeover of the same request is not run beside it.
		return 0, false, true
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
		a.log.Info("agent: the hub gave the resume of the upgrade request's pause", "request", run.request, "step", stepWords(offer.Resume.Next),
			"podsPicked", len(offer.Resume.DeletePods))
		run.gotResume(offer.Resume.Next, offer.Resume.DeletePods)
	case offer.HeldPicks != nil && offer.HeldPicks.Request == run.request:
		// Given again on each poll until the report no longer names the
		// pod: said once.
		for _, p := range run.gotWaitPicks(offer.HeldPicks.Picks) {
			a.log.Info("agent: a caller picked a pod the upgrade request waits for, to be deleted past its disruption budgets", "request", run.request,
				"machine", p.Machine, "pod", p.Pod.Namespace+"/"+p.Pod.Name, "uid", p.Pod.UID)
		}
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
		offer, ok, err = a.cfg.Link.Poll(ctx, a.epoch, a.stream, a.upgradeRequests, a.takesTakeover())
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
// of its own, its reporter in another, fenced UpgradeFence after began, the
// earliest the hub may have given it, until a report is taken.
func (a *Agent) startUpgrade(ctx context.Context, offer linkclient.UpgradeOffer, began time.Time) {
	if !offer.Takeover {
		// A fresh request has not run before anywhere: its fence counts
		// from when this agent received it. A takeover's counts from the
		// earliest ask that may have been given it.
		began = time.Now()
	}
	fence, cut := context.WithCancelCause(ctx)
	runCtx, cancel := context.WithCancel(fence)
	if v := a.upRevisions; v == nil || v.request != offer.Request || v.epoch != a.epoch {
		// A new request, or a new session (a takeover): numbered from 1.
		a.upRevisions = &revisions{request: offer.Request, epoch: a.epoch}
	}
	run := &upgradeRun{request: offer.Request, takeover: offer.Takeover, epoch: a.epoch, stream: a.stream, cancel: cancel, fence: fence, cut: cut, done: make(chan struct{}),
		reporter: make(chan struct{}), wake: make(chan struct{}, 1), resumeCh: make(chan struct{}), dur: a.cfg.UpgradeFence, revs: a.upRevisions,
		pauses: offer.Pauses}
	// A held drain pauses the run only when the session's Hello said so.
	offer.DrainHolds = a.drainHolds
	run.expired = func() {
		a.log.Warn("agent: the hub has taken no report of the upgrade request in time; it changes no machine any more", "request", offer.Request, "fence", run.dur.String())
	}
	run.mu.Lock()
	run.setDeadline(began.Add(run.dur))
	run.mu.Unlock()
	a.up = run
	a.log.Info("agent: an upgrade request was taken; it changes no machine before the hub took a report of it", "request", offer.Request,
		"toVersion", offer.ToVersion, "chosenMachines", len(offer.Machines), "drain", offer.Drain, "takeover", offer.Takeover, "lastMachines", len(offer.Last))
	ctl := UpgradeControl{Report: run.progress, Proceed: a.upgradeTaken(run), Taken: a.upgradeTaken(run), Resume: a.resumed(run), Pauses: run.getPauses,
		Picks: run.getPicks, WaitPicks: run.getWaitPicks, Fence: fence, Live: run.live, HandOver: a.upgradeHandOver(run)}
	// The request looks at everything itself: a check that runs ends.
	a.endCheck()
	check := a.check
	go a.reportUpgrades(run)
	a.changing.Add(1)
	go func() {
		defer close(run.done)
		defer cancel()
		defer a.changing.Add(-1)
		check.gone(runCtx)
		p := a.cfg.Upgrade.Upgrade(runCtx, offer, ctl)
		if run.isHandedOver() {
			// No end: the standby's session takes the request over from the
			// last report the hub took.
			run.cut(errFenceHanded)
			a.log.Info("agent: the upgrade request was handed over at a step's boundary; this pod changes no machine of it any more", "request", offer.Request)
			return
		}
		p.Phase = linkclient.UpgradeEnded
		run.progress(p)
		if !run.isOver() && run.fence.Err() != nil {
			// The run was cut here before the hub took its end: the request
			// is not over in this session, whatever the engine's word. A
			// fresh request fenced for silence before any report is run
			// again in this session, which upgradeHeld says.
			why := context.Cause(run.fence)
			if errors.Is(why, errFenceSilence) && !run.takeover && !run.tookAny() {
				return
			}
			if errors.Is(why, context.Canceled) {
				// The term's context ended first: the Lease was lost or the
				// pod is stopping.
				why = errFenceTerm
			}
			a.log.Warn("agent: this session stopped the upgrade request at its fence, before its end; the hub decides the end: a later session may take it over from its last report", "request", offer.Request,
				"why", why.Error(), "engineReason", p.Reason)
			return
		}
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
			t := time.NewTimer(min(100*time.Millisecond, a.cfg.ApplyBeat))
			select {
			case <-ctx.Done():
				t.Stop()
				return ctx.Err()
			case <-t.C:
			}
		}
	}
}

// upgradeHandOver is the run's HandOver: it waits as Proceed does for a
// report made after the call began to be taken without stop, then marks
// the run handed over.
func (a *Agent) upgradeHandOver(run *upgradeRun) func(context.Context) error {
	taken := a.upgradeTaken(run)
	return func(ctx context.Context) error {
		if err := taken(ctx); err != nil {
			return err
		}
		run.mu.Lock()
		run.handedOver = true
		run.mu.Unlock()
		return nil
	}
}

// isHandedOver says whether the run was handed over.
func (r *upgradeRun) isHandedOver() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.handedOver
}

// reportUpgrades is the run's reporter: it sends every change, and the
// last report again when nothing changed for ApplyBeat, in the run's
// session, until the hub took its end or the run is fenced. It touches
// nothing of the loop: a lost session is said to it by the run.
func (a *Agent) reportUpgrades(run *upgradeRun) {
	defer close(run.reporter)
	var sentAt time.Time
	refusals := 0
	beat := time.NewTimer(a.cfg.ApplyBeat)
	defer beat.Stop()
	// refused is the pause after a refused report, doubled at each one.
	refused := time.Duration(0)
	for {
		select {
		case <-run.fence.Done():
			return
		case <-run.wake:
		case <-beat.C:
		}
		if run.fence.Err() != nil {
			return
		}
		p, has, changed, seq := run.report()
		if !has {
			// Nothing to say yet: the first report wakes the reporter.
			beat.Reset(a.cfg.ApplyBeat)
			continue
		}
		if !changed && time.Since(sentAt) < a.cfg.ApplyBeat {
			beat.Reset(max(a.cfg.ApplyBeat-time.Since(sentAt), time.Millisecond))
			continue
		}
		end := p.Phase == linkclient.UpgradeEnded
		sent := time.Now()
		// Every report sent has a number of its own, also one sent again:
		// a late copy of an earlier one is then never newer at the hub.
		p.Revision = run.revs.next()
		stop, pauses, err := a.cfg.Link.ReportUpgrade(run.fence, run.epoch, run.stream, p)
		if errors.Is(err, linkclient.ErrRevoked) || errors.Is(err, linkclient.ErrUnknown) || errors.Is(err, linkclient.ErrCertificate) {
			// As the loop's calls: an answer final for the certificate is
			// asked once more on a fresh connection before it is taken.
			a.cfg.Link.Close()
			sent = time.Now()
			p.Revision = run.revs.next()
			stop, pauses, err = a.cfg.Link.ReportUpgrade(run.fence, run.epoch, run.stream, p)
		}
		if run.fence.Err() != nil {
			return
		}
		pause := min(upgradeRetry, a.cfg.ApplyBeat)
		switch {
		case err == nil:
			// A stop is acted on before the report counts as taken.
			if stop && !end {
				a.log.Info("agent: the hub asks to stop the upgrade request: it was canceled or is no longer followed; no further machine is begun", "request", run.request)
				run.cancel()
			}
			sentAt = sent
			run.taken(seq, sent, end, pauses)
			if end {
				return
			}
		case errors.Is(err, linkclient.ErrUpgradeUnknown):
			a.log.Warn("agent: the hub has no such upgrade request in this session", "request", run.request)
			run.cut(errFenceUnknown)
			return
		case errors.Is(err, linkclient.ErrFenced):
			run.mu.Lock()
			run.sessionLost = true
			run.mu.Unlock()
			run.cut(errFenceSession)
			return
		case errors.Is(err, linkclient.ErrUnimplemented):
			run.cut(errFenceDropped)
			return
		case final(err):
			run.cut(errFenceStopped)
			return
		case errors.Is(err, linkclient.ErrReportRefused), errors.Is(err, linkclient.ErrBadAnswer), stop:
			// The hub cannot follow a run whose report it refuses: it is
			// called off; its end is tried a few times, then dropped.
			sentAt = sent
			run.cancel()
			refused = min(max(refused*2, pause), upgradeRefusedMax)
			pause = refused
			if end {
				if refusals++; refusals >= applyEndRefusals {
					a.log.Warn("agent: the hub refused the end of the upgrade request again; it is dropped", "request", run.request, "refusals", refusals)
					run.cut(errFenceRefused)
					return
				}
			}
			a.log.Warn("agent: the hub refused a report of the upgrade request; the run is called off", "request", run.request)
		default:
			a.log.Warn("agent: a report of the upgrade request was not answered; it is sent again", "request", run.request, "error", err.Error(), "hint", hint(err))
		}
		beat.Reset(pause)
	}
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
		<-run.reporter
		a.up = nil
	case <-t.C:
		a.log.Info("agent: the upgrade request's run has not ended yet as this term ends; it changes no machine", "request", run.request)
	}
}

// stepWords is a step as the log says it: its part and machine, or "none".
func stepWords(n *linkclient.UpgradeStep) string {
	if n == nil {
		return "none"
	}
	return string(n.Part) + " " + n.Machine
}
