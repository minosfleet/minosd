package upgrade

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"time"
)

// execute takes the machines in the run's order, after those another
// session left in a step were judged (inflight): the control planes one at
// a time, a first worker alone, the pause when the request asks for it,
// the workers in batches. A step on the agent's own machine is handed to
// a ready standby's session (ownTurn); with none, that machine is put off
// and goes after every other.
// In the step mode (Pauses) the run pauses after every step that ended
// done, before the next, and workers go one at a time.
// The first machine that does not end done stops the run there: the ones
// after it are skipped.
func (r *run) execute(ctx context.Context) Report {
	var cps, workers, later []*entry
	chosenWorkers, workersDone := 0, 0
	for _, en := range r.entries {
		if en.chosen && !en.cp {
			chosenWorkers++
			// A worker done counts as the first worker also when it is the
			// agent's own machine (done by the session taken over).
			if en.step.State == Done {
				workersDone++
			}
		}
		switch en.step.State {
		case Pending, NotChosen:
		case AlreadyAt:
			// Found at the version by the plan, which is no step; found so
			// when its step began (an end time said), it was one.
			if en.chosen && !en.step.Ended.IsZero() {
				r.stepped = true
			}
		default:
			// A step of the session taken over ended, or was left: the
			// step mode pauses before this run's first step that is not in
			// flight.
			if en.chosen {
				r.stepped = true
			}
		}
		switch {
		case en.resume == "":
		case en.cp:
			cps = append(cps, en)
		default:
			workers = append(workers, en)
		}
	}
	// A run taken over after its pause was reached (a first worker done)
	// pauses before it changes any machine, control planes included: a
	// control plane left pending (one put off, or the one an earlier
	// session handed over at) waits for the resume as the workers do.
	if len(r.req.Last) > 0 && workersDone > 0 {
		r.firstDue = true
	}
	if r.req.Kind == KindKubernetes {
		r.kubeTaken()
	}
	// A pause on held drains the session taken over reached, or was about
	// to reach, comes before anything of this run.
	if len(r.req.Last) > 0 && !r.heldTaken(ctx) {
		return r.finish()
	}
	// A takeover: a machine the session taken over left in a step (a
	// worker, a control plane, or a control plane in its kubelet's step)
	// runs to its end first, whatever its place in the order, so that the
	// pause comes after it and never holds it; this agent's own machine
	// too, since a step in flight is never handed over. The session taken
	// over had begun it in its own order. A control plane in its static
	// pods' step goes first in kubeFirst.
	if len(r.req.Last) > 0 {
		var ok bool
		if cps, ok = r.inFlightFirst(ctx, cps); !ok {
			return r.finish()
		}
		first := workersDone == 0
		if workers, ok = r.inFlightFirst(ctx, workers); !ok {
			return r.finish()
		}
		workersDone = 0
		for _, en := range r.entries {
			if en.chosen && !en.cp && r.state(en) == Done {
				workersDone++
			}
		}
		if first && workersDone > 0 {
			r.firstDue = true
		}
	}
	if r.req.Kind == KindKubernetes {
		switch r.kubeFirst(ctx) {
		case turnHanded:
			return r.handedOver()
		case turnStop:
			return r.finish()
		}
	}
	for _, en := range cps {
		switch r.ownTurn(ctx, en, false) {
		case turnHanded:
			return r.handedOver()
		case turnStop:
			return r.finish()
		case turnPutOff:
			later = append(later, en)
			continue
		}
		if !r.hold(ctx, en) || !r.begin(ctx, en) || !r.before(ctx, en) || !r.settle(ctx, []*entry{en}) {
			return r.finish()
		}
	}
	// A first worker done already (by the session taken over, or judged
	// done just before the plan) is the pause's moment, when machines are
	// left.
	if workersDone > 0 {
		r.firstDue = true
	}
	size := r.req.batchSize(chosenWorkers)
batches:
	for at := 0; at < len(workers); {
		// The agent's own machine next: handed over or put off before
		// anything of its step, its pause included, so that the session
		// that takes the run over pauses there once.
		switch r.ownTurn(ctx, workers[at], false) {
		case turnHanded:
			return r.handedOver()
		case turnStop:
			return r.finish()
		case turnPutOff:
			later = append(later, workers[at])
			workers = slices.Delete(slices.Clone(workers), at, at+1)
			continue
		}
		if !r.hold(ctx, workers[at]) {
			return r.finish()
		}
		n := size
		if workersDone == 0 || r.word == PausesEachStep {
			// The first worker goes alone, and in the step mode each, as
			// the hub said it at this boundary.
			n = 1
		}
		group := workers[at:min(at+n, len(workers))]
		// The agent's own machine further in the batch: nothing of the
		// batch has begun, so the run is handed over here, or the machine
		// is put off and the batch is made again without it, from its
		// boundary: a pause asked while ownTurn waited comes before it.
		for i := 1; i < len(group); i++ {
			switch r.ownTurn(ctx, group[i], false) {
			case turnHanded:
				return r.handedOver()
			case turnStop:
				return r.finish()
			case turnPutOff:
				later = append(later, group[i])
				workers = slices.Delete(slices.Clone(workers), at+i, at+i+1)
				continue batches
			}
		}
		if !r.begin(ctx, group[0]) || !r.before(ctx, group[0]) {
			return r.finish()
		}
		if !r.settle(ctx, group) {
			return r.finish()
		}
		at += len(group)
		// Only a machine that ended done counts as the first worker: one
		// found at the target already did not show the version works.
		first := workersDone == 0
		for _, en := range group {
			if r.state(en) == Done {
				workersDone++
			}
		}
		if first && workersDone > 0 {
			r.firstDue = true
		}
	}
	// The machine put off, last: handed over now if a standby became
	// ready meanwhile, else run by this process.
	for _, en := range later {
		switch r.ownTurn(ctx, en, true) {
		case turnHanded:
			return r.handedOver()
		case turnStop:
			return r.finish()
		}
		if !r.hold(ctx, en) || !r.begin(ctx, en) || !r.before(ctx, en) || !r.settle(ctx, []*entry{en}) {
			return r.finish()
		}
	}
	if r.manifestsDue() {
		r.syncManifests(ctx)
	}
	return r.finish()
}

// turn is what the run does at a step on a machine (ownTurn).
type turn int

const (
	// turnGo: the step goes on here.
	turnGo turn = iota
	// turnPutOff: the machine goes after every other.
	turnPutOff
	// turnHanded: the run was handed over; it returns handedOver.
	turnHanded
	// turnStop: the run was called off or fenced; it returns finish.
	turnStop
)

// ownTurn is asked at the boundary before a step on en, in the run's
// order (last false) or after every other machine (last true). A machine
// that is not the agent's own, or whose step is in flight, goes on. The
// agent's own machine is handed over when tryHandOver can; otherwise, in
// the order, it is put off (and stays so for its later steps), and at the
// end it goes on here.
func (r *run) ownTurn(ctx context.Context, en *entry, last bool) turn {
	if !en.own || r.inFlight(en) {
		return turnGo
	}
	if en.putOff && !last {
		return turnPutOff
	}
	switch handed, stop := r.tryHandOver(ctx, en, r.partOf(en)); {
	case stop:
		return turnStop
	case handed:
		return turnHanded
	case last:
		return turnGo
	}
	r.e.cfg.Log.Info("agent: upgrade: no standby pod of the agent is ready to take the run over; the machine the agent runs on goes after every other", "machine", en.addr)
	r.mu.Lock()
	en.putOff = true
	r.mu.Unlock()
	r.report()
	return turnPutOff
}

// tryHandOver hands the run over before part's step on the agent's own
// machine en when nothing of the run is held, a standby is ready and this
// process did not hand the request over at this step before. handed: the
// run returns handedOver; stop: it was called off or fenced at the
// boundary; neither: the step stays this process's.
func (r *run) tryHandOver(ctx context.Context, en *entry, part Part) (handed, stop bool) {
	if r.ctl.HandOver == nil || r.e.cfg.Standby == nil || ctx.Err() != nil || !r.live() {
		return false, false
	}
	// Asked before anything else: the step's reboot gives the Lease away as
	// a hand-over does.
	ready, stop := r.standbyReady(ctx, en)
	if stop {
		return false, true
	}
	key := r.req.ID + "/" + en.addr + "/" + string(part)
	if r.e.wasHanded(key) {
		r.e.cfg.Log.Info("agent: upgrade: this pod handed the run over at this step before and has it back; it goes on as without a standby", "machine", en.addr, "part", string(part))
		return false, false
	}
	if who := r.holding(); who != nil {
		r.e.cfg.Log.Info("agent: upgrade: the run is not handed over: a machine is still in a step or keeps the run's cordon", "machine", who.addr)
		return false, false
	}
	if !ready {
		return false, false
	}
	r.e.markHanded(key)
	if err := r.ctl.HandOver(ctx); err != nil {
		// Called off or fenced at the boundary, as Proceed's error.
		r.stopAll(ReasonCanceled)
		return false, true
	}
	r.e.cfg.Log.Info("agent: upgrade: the run is handed over to a standby pod of the agent before a step on the machine this pod runs on", "machine", en.addr, "part", string(part))
	return true, false
}

// standbyReady asks whether a standby is ready, and waits while the agent's
// Deployment rolls, for at most RolloutWait in the whole run: handed over
// then, or ended with its machine, the run could go to a pod that only
// observes, and the hub would end the request. Before each further ask the
// hub hears of the run; stop: it was called off or fenced meanwhile. After
// the wait it is a no, as without a standby.
func (r *run) standbyReady(ctx context.Context, en *entry) (ready, stop bool) {
	e := r.e
	waited := false
	for {
		began := e.cfg.Now()
		rctx, cancel := context.WithTimeout(ctx, e.cfg.ReadTimeout)
		ready, err := e.cfg.Standby.Ready(rctx)
		cancel()
		switch {
		case err == nil:
			return ready, false
		case !errors.Is(err, ErrStandbyRolling):
			e.cfg.Log.Warn("agent: upgrade: whether a standby pod of the agent is ready could not be read; the run is not handed over", "machine", en.addr, "error", err.Error())
			return false, false
		case r.rolloutWaited >= e.cfg.RolloutWait:
			e.cfg.Log.Warn("agent: upgrade: the agent's Deployment is still rolling; the run goes on as without a standby", "machine", en.addr, "waited", e.cfg.RolloutWait.String())
			return false, false
		}
		if !waited {
			waited = true
			e.cfg.Log.Info("agent: upgrade: the agent's Deployment is rolling; the run waits for it before a step on the machine this pod runs on", "machine", en.addr, "at_most", e.cfg.RolloutWait.String())
		}
		if e.cfg.Sleep(ctx, e.cfg.Poll) != nil || !r.live() {
			return false, false
		}
		if r.ctl.Proceed != nil {
			if err := r.ctl.Proceed(ctx); err != nil {
				r.stopAll(ReasonCanceled)
				return false, true
			}
		}
		r.rolloutWaited += e.cfg.Now().Sub(began)
	}
}

// handedOver is the run as it stands when it was handed over: no end, and
// nothing given (the last report taken says the same).
func (r *run) handedOver() Report {
	r.mu.Lock()
	rep := r.snapshot()
	r.mu.Unlock()
	rep.HandedOver = true
	return rep
}

// wasHanded says whether this process handed a request over at the step
// key names.
func (e *Engine) wasHanded(key string) bool {
	e.handedMu.Lock()
	defer e.handedMu.Unlock()
	return e.handed[key]
}

// markHanded remembers that this process hands a request over at key.
func (e *Engine) markHanded(key string) {
	e.handedMu.Lock()
	defer e.handedMu.Unlock()
	e.handed[key] = true
}

// inFlightFirst runs to its end each machine of list that is in a step
// (inFlight) and returns the others, in their order; false stops the run.
// A control plane of a Kubernetes request still in its static pods' step
// is left to kubeFirst.
func (r *run) inFlightFirst(ctx context.Context, list []*entry) ([]*entry, bool) {
	rest := list[:0:0]
	for _, en := range list {
		if !r.inFlight(en) || r.req.Kind == KindKubernetes && en.cp && !en.imagesDone {
			rest = append(rest, en)
			continue
		}
		r.e.cfg.Log.Info("agent: upgrade: a machine the earlier session left in a step goes first", "machine", en.addr)
		if !r.hold(ctx, en) || !r.begin(ctx, en) || !r.before(ctx, en) || !r.settle(ctx, []*entry{en}) {
			return nil, false
		}
	}
	return rest, true
}

// pauses is where the run pauses now: as whoever follows the run says it,
// else as the request said it.
func (r *run) pauses() Pauses {
	if r.ctl.Pauses != nil {
		return r.ctl.Pauses()
	}
	return r.req.Pauses
}

// partOf is the step of the run that en's next step is.
func (r *run) partOf(en *entry) Part {
	switch {
	case r.req.Kind != KindKubernetes:
		return PartMachine
	case !en.cp, en.imagesDone:
		return PartKubelet
	}
	return PartMachine
}

// inFlight says whether en is in a step already (left so by the session
// taken over): it goes on to its end without a pause. A control plane
// whose static pods were moved before the kubelets and that waits between
// the two steps is not in one; in its kubelet's step it is.
func (r *run) inFlight(en *entry) bool {
	s := r.state(en)
	if (en.imagesDone || r.waitsForAPIServers(en)) && between(s) {
		return false
	}
	return s != Pending && !s.final()
}

// hold pauses the run before the step of en, part, when it is due: after
// each step that ended done in the step mode, or after the first worker
// when the request asks for it, it was not resumed and the run pauses as
// asked. Never before a step in flight: the pause comes after it. false
// stops the run.
//
// Where the run pauses is read once at each boundary, into word, after a
// report made at the boundary was taken (Proceed): the hub's word comes in
// the answer to a report taken, so a pause asked while the step before
// ran is seen before the next step or batch begins. The batch that
// follows is sized on that word, read again after a pause's resume.
func (r *run) hold(ctx context.Context, en *entry) bool {
	return r.holdPart(ctx, en, r.partOf(en))
}

func (r *run) holdPart(ctx context.Context, en *entry, part Part) bool {
	if r.inFlight(en) {
		// No batch follows a step in flight: at a takeover such a worker
		// went first, alone (inFlightFirst), so word is not read here.
		return true
	}
	return r.pauseBefore(ctx, Step{Machine: en.addr, Part: part}, true, func() {
		if r.state(en) == Pending {
			r.skip(en, ReasonUnexpected)
		} else {
			r.fail(en, Failed, ReasonUnexpected)
		}
	})
}

// pauseBefore pauses the run before the step next when a pause is due
// there (hold); first says whether the pause after the first worker may
// be it. held ends the step next when the run cannot pause. false stops
// the run.
func (r *run) pauseBefore(ctx context.Context, next Step, first bool, held func()) bool {
	if ctx.Err() == nil && r.ctl.Proceed != nil {
		if err := r.ctl.Proceed(ctx); err != nil {
			r.stopAll(ReasonCanceled)
			return false
		}
		r.heard = true
	}
	firstDue, stepped := r.firstDue && first, r.stepped
	r.stepped = true
	if first {
		r.firstDue = false
	}
	p := r.pauses()
	r.word = p
	switch {
	case p == PausesEachStep && stepped:
	case firstDue && p == PausesAsAsked && r.req.PauseAfterFirstWorker && !r.req.Resumed:
	default:
		return true
	}
	// While the run is paused no node is the run's to give back, no try
	// is pending and no machine is in a step: otherwise it does not pause.
	if who := r.holding(); who != nil {
		r.e.cfg.Log.Error("agent: upgrade: the run cannot pause: a machine is still in a step or keeps the run's cordon", "machine", who.addr)
		held()
		return false
	}
	r.mu.Lock()
	r.phase, r.pausedFor = PhasePaused, PausedForFirstWorker
	if p == PausesEachStep {
		r.pausedFor = PausedForStep
	}
	n := next
	r.next = &n
	r.mu.Unlock()
	r.report()
	if p == PausesEachStep {
		r.e.cfg.Log.Info("agent: upgrade: paused before the next step", "machine", next.Machine, "part", string(next.Part))
	} else {
		r.e.cfg.Log.Info("agent: upgrade: paused after the first worker", "machine", next.Machine, "part", string(next.Part))
	}
	err := errors.New("no resume")
	if r.ctl.Resume != nil {
		err = r.ctl.Resume(ctx)
	}
	r.mu.Lock()
	r.phase, r.pausedFor, r.next = PhaseRunning, PausedForNone, nil
	r.mu.Unlock()
	if err != nil || ctx.Err() != nil {
		r.stopAll(ReasonCanceled)
		return false
	}
	r.req.Resumed = true
	r.report()
	// Where the run pauses may have changed while it waited (a caller
	// asked for steps during the pause after the first worker): it is read
	// again, after a report made since the resume was taken, and the batch
	// that follows is sized on it.
	if ctx.Err() == nil && r.ctl.Proceed != nil {
		if err := r.ctl.Proceed(ctx); err != nil {
			r.stopAll(ReasonCanceled)
			return false
		}
		r.heard = true
	}
	r.word = r.pauses()
	return true
}

// holding is a machine that keeps something of the run a pause must not
// hold: a try of its configuration not seen kept or taken back; a node the
// run cordoned and has not ended done, or a cordon it keeps (a node found
// cordoned after a cordon whose answer was not heard among them); a step begun
// and not ended (a control plane whose static pods were moved before the
// kubelets waits between two steps). nil for none.
func (r *run) holding() *entry {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, en := range r.entries {
		s := en.step.State
		switch {
		case en.heldOut:
			// Stopped by its holds, its node given back: nothing of the
			// run is cordoned or in a step there.
		case r.e.tryOpen(en.addr),
			en.uncordon && s != Done,
			en.kept != "",
			s != Pending && !s.final() && !((en.imagesDone || en.apiMoved) && between(s)):
			return en
		}
	}
	return nil
}

// keepsACordon says that a machine of the run keeps a cordon that is not
// the run's to give back (cordonKept, nodeReplaced): the run cannot pause
// then (holding), so a wait for holds ends drainBlocked and no bound of
// it is said.
func (r *run) keepsACordon() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, en := range r.entries {
		if en.kept != "" {
			return true
		}
	}
	return false
}

// keep sets the cordon word a machine keeps, under the run's lock: other
// machines' goroutines read it (keepsACordon). Its own goroutine, the only
// writer, reads it without the lock.
func (r *run) keep(en *entry, why Reason) {
	r.mu.Lock()
	en.kept = why
	r.mu.Unlock()
}

// waitsForAPIServers says that en's API server was moved in kubeFirst's
// first pass and that it waits for its second.
func (r *run) waitsForAPIServers(en *entry) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return en.apiMoved
}

// between are the states a control plane is left in once its static pods
// and kube-proxy were moved and kept, before its kubelet's step.
func between(s State) bool {
	switch s {
	case PullingImages, UpgradingAPIServer, UpgradingControllerManager, UpgradingScheduler, SettingKubeProxy, PreparingKubelet:
		return true
	}
	return false
}

// begin says whether the next machine, or batch, may begin: the run is not
// called off and Proceed lets it. Otherwise every machine not begun is
// skipped, canceled. A Proceed that returned at this boundary, before the
// word was read (hold), with no pause since, is not asked again.
func (r *run) begin(ctx context.Context, en *entry) bool {
	heard := r.heard
	r.heard = false
	if !heard && ctx.Err() == nil && r.ctl.Proceed != nil {
		if err := r.ctl.Proceed(ctx); err != nil {
			r.stopAll(ReasonCanceled)
			return false
		}
	}
	if ctx.Err() != nil {
		r.stopAll(ReasonCanceled)
		return false
	}
	return true
}

// stopAll ends every machine not begun, for why: one the run had not
// reached is skipped; one another session left installed is installed and
// not rebooted; one it left rebooting is failed, since nothing read it.
func (r *run) stopAll(why Reason) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.manifests.State == Pending && r.req.Kind == KindKubernetes {
		// The sync is never begun after a machine that did not end done,
		// nor after a stop: it is skipped with the machines.
		r.manifests.State, r.manifests.Reason = Skipped, why
	}
	for _, en := range r.entries {
		if en.begun || en.step.State.final() {
			continue
		}
		if en.heldAtTarget {
			// Its owner took it to the target during a held pause.
			en.step.State, en.step.Reason, en.step.Holds, en.step.Waiting = AlreadyAt, "", nil, nil
			continue
		}
		switch en.step.State {
		case Pending:
			en.step.State, en.step.Reason = Skipped, why
		case Installed, Cordoned, Draining:
			if r.req.Kind == KindKubernetes {
				// Nothing was installed: the machine keeps what its
				// confirmed changes moved, and its node its cordon.
				en.step.State, en.step.Reason = Failed, why
				continue
			}
			en.step.State, en.step.Reason = InstalledNotRebooted, why
		default:
			en.step.State, en.step.Reason = Failed, why
		}
	}
}

// finish is the run's end: the first machine, in the run's order, that
// did not end as it should says why; none, and the run upgraded every
// machine.
func (r *run) finish() Report {
	// Machines the session taken over left in a step, and this run did not
	// reach, end as stopAll says.
	r.stopAll(ReasonHalted)
	r.giveBack()
	r.mu.Lock()
	rep := r.snapshot()
	r.mu.Unlock()
	for _, m := range rep.Machines {
		switch {
		case m.State == Done, m.State == AlreadyAt, m.State == NotChosen, m.Reason == ReasonHalted:
			continue
		}
		end := endOf(m.Reason)
		if end.refusal() {
			end = EndMachineFailed
		}
		return r.end(end, "")
	}
	// Every machine runs the version: a Kubernetes upgrade is done once its
	// manifests are synced.
	r.mu.Lock()
	m := r.manifests
	r.mu.Unlock()
	switch {
	case r.req.Kind != KindKubernetes, m.State == Done, m.Reason == ReasonManifestsLeft:
	case m.Reason == ReasonCanceled:
		return r.end(EndCanceled, "")
	default:
		return r.end(EndManifests, "")
	}
	return r.end("", "")
}

// before is the check before a machine, or a batch of workers, begins:
// every control plane passes its gates, and before a control plane etcd
// passes its own gate, within the settling time (checkSettled). Otherwise the
// machine is skipped and the run stops.
func (r *run) before(ctx context.Context, en *entry) bool {
	why, g, waited := r.checkSettled(ctx, en, func() (Reason, failedGate) { return r.gatesBefore(ctx, en) })
	if why == "" && waited {
		// The wait may have outlasted the run's term: it is asked again,
		// and the gates are read once more after it.
		if !r.begin(ctx, en) {
			return false
		}
		why, g = r.gatesBefore(ctx, en)
	}
	if why != "" {
		r.failedAt(en, g)
		r.skip(en, r.calledOffOr(ctx, why))
		return false
	}
	return true
}

// checkSettled is a check before a change to en: look is one look at it, "" when
// it passes. A first look that passes passes. A look that does not is not
// final: a machine changed before, or a loaded one, can miss one read, and a
// run would stop half-way for it. The check is then read afresh each Poll
// and passes only after Stable looks in a row, within Settle from the first
// one; past it, or when the run is called off, it does not, for the last
// look's word and gate. waited says that it looked more than once.
func (r *run) checkSettled(ctx context.Context, en *entry, look func() (Reason, failedGate)) (why Reason, g failedGate, waited bool) {
	e := r.e
	until := e.cfg.Now().Add(e.cfg.Settle)
	need, passed := 1, 0
	for {
		w, f := look()
		if w == "" {
			if passed++; passed >= need {
				return "", failedGate{}, waited
			}
		} else {
			if need == 1 {
				e.cfg.Log.Info("agent: upgrade: a check before a change did not pass; reading again within the settling time",
					"before", en.addr, "reason", string(w), "gate", f.gate, "machine", f.machine, "settle", e.cfg.Settle)
			}
			need, passed, why, g = e.cfg.Stable, 0, w, f
		}
		if ctx.Err() != nil || !r.live() || !e.cfg.Now().Add(e.cfg.Poll).Before(until) {
			return why, g, waited
		}
		if err := e.cfg.Sleep(ctx, e.cfg.Poll); err != nil {
			return why, g, waited
		}
		waited = true
	}
}

// gatesBefore is one look at the gates before en: the word of the one that
// does not pass and what it read, or "".
func (r *run) gatesBefore(ctx context.Context, en *entry) (Reason, failedGate) {
	t, err := r.e.cfg.Open(ctx)
	if err != nil {
		return ReasonNotHealthy, failedGate{gate: gateUnreachable}
	}
	defer t.Close() //nolint:errcheck // a reader that does not close has nothing to lose
	cps := r.controlPlanes()
	if en.cp {
		if g := r.e.etcdGate(ctx, t, en, cps); g.gate != "" {
			return ReasonEtcd, g
		}
	}
	for _, cp := range cps {
		if g := r.e.check(ctx, t, cp, cps); g.gate != "" {
			return ReasonNotHealthy, g
		}
	}
	return "", failedGate{}
}

// skip ends a machine not begun, and stops the run.
func (r *run) skip(en *entry, why Reason) {
	if why != ReasonCanceled {
		r.e.cfg.Log.Warn("agent: upgrade: a machine was not begun", "machine", en.addr, "reason", string(why))
	}
	r.set(en, func(s *MachineStep) { s.State, s.Reason = Skipped, why })
}

// failedAt says the gate for which en ends now, before its end is said; set
// takes it back from an end that is a call-off.
func (r *run) failedAt(en *entry, g failedGate) {
	if g.gate == "" {
		return
	}
	r.e.cfg.Log.Warn("agent: upgrade: a gate did not pass", "machine", en.addr, "gate", g.gate, "gateMachine", g.machine)
	r.mu.Lock()
	en.step.Gate, en.step.GateMachine = g.gate, g.machine
	r.mu.Unlock()
}

func (r *run) controlPlanes() []*entry {
	var out []*entry
	for _, en := range r.entries {
		if en.cp {
			out = append(out, en)
		}
	}
	return out
}

// batch runs the machines of a batch at the same time, each on its own;
// false when one of them did not end done.
func (r *run) batch(ctx context.Context, group []*entry) bool {
	if len(group) == 1 {
		return r.machine(ctx, group[0]) || r.isHeld(group[0])
	}
	ok := make([]bool, len(group))
	var wg sync.WaitGroup
	for i, en := range group {
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() {
				// machine contains its own panics; this one cannot vouch
				// for the machine either.
				if recover() != nil {
					r.fail(en, Failed, ReasonUnexpected)
				}
			}()
			ok[i] = r.machine(ctx, en) || r.isHeld(en)
		}()
	}
	wg.Wait()
	for _, o := range ok {
		if !o {
			return false
		}
	}
	return true
}

// fail ends a machine in state s for why.
func (r *run) fail(en *entry, s State, why Reason) bool {
	r.e.cfg.Log.Warn("agent: upgrade: a machine's step ended", "machine", en.addr, "state", string(s), "reason", string(why))
	r.set(en, func(st *MachineStep) {
		st.State, st.Reason, st.Ended = s, why, r.e.cfg.Now()
		if st.Started.IsZero() {
			st.Started = st.Ended
		}
	})
	return false
}

// machine is one machine's upgrade, installed from the start: true when it
// ends done, or turns out to run the version already. Up to its reboot a
// call-off ends it where it stands; from the reboot on it runs to its end,
// so that its node is uncordoned when the machine passes its gates.
func (r *run) machine(ctx context.Context, en *entry) (ok bool) {
	if r.req.Kind == KindKubernetes {
		return r.kubeMachine(ctx, en)
	}
	e := r.e
	defer func() {
		if recover() != nil {
			e.cfg.Log.Error("agent: upgrade: a machine's step ended unexpectedly", "machine", en.addr)
			ok = r.fail(en, Failed, ReasonUnexpected)
		}
	}()
	r.set(en, func(s *MachineStep) {
		en.begun = true
		if s.Started.IsZero() {
			s.Started = e.cfg.Now()
		}
		// A node the session taken over cordoned, or may have, keeps its
		// word, so that a next takeover knows it.
		s.Reason = ""
		switch {
		case en.uncordon:
			s.Reason = ReasonCordonedByRun
		case en.kept != "":
			s.Reason = en.kept
		case en.takenCordoning:
			// A cordon whose answer the session taken over did not hear
			// keeps its word up to the drain, which says it kept, so that
			// a takeover before the drain knows it too.
			s.Reason = ReasonCordoning
		}
	})
	// Budgets that hold pods of the node are waited for before anything
	// changes on the machine; a hold still there stops the machine held.
	if r.req.Drain && r.state(en) == Pending && !r.clearHolds(ctx, en) {
		return false
	}
	// A machine this run installed, whose drain a hold stopped, is not
	// installed again when it is tried after the pause; its version is
	// read again, as before an install: the pause has no bound, and the
	// machine may have rebooted into the new version meanwhile.
	if en.installedHere && r.state(en) == Installed {
		if again, ok := r.stillFrom(ctx, en); !again {
			return ok
		}
	} else {
		installed, ok := r.install(ctx, en)
		if !installed {
			return ok
		}
	}
	if r.req.Drain && !r.drain(ctx, en) {
		return false
	}
	if ctx.Err() != nil {
		return r.giveUp(ctx, en, ReasonCanceled)
	}
	if !r.reboot(ctx, en) {
		return false
	}
	// From the reboot on, the machine runs to its end, or to the fence.
	ctx = r.toEnd
	if !r.afterBoot(ctx, en) {
		return false
	}
	return r.finishMachine(ctx, en)
}

// finishMachine uncordons the node when the run cordoned it, and ends the
// machine done.
func (r *run) finishMachine(ctx context.Context, en *entry) bool {
	if en.uncordon && !r.uncordon(ctx, en) {
		return false
	}
	why := Reason("")
	switch {
	case en.kept != "":
		// Its node stays cordoned: the owner gives it back (the log names
		// the command).
		why = en.kept
		r.keptCordon(en)
	case en.onlyNode:
		why = ReasonOnlyNode
	}
	r.set(en, func(s *MachineStep) { s.State, s.Reason, s.Ended = Done, why, r.e.cfg.Now() })
	r.e.cfg.Log.Info("agent: upgrade: a machine runs the version", "machine", en.addr)
	return true
}

// stillFrom reads the version of a machine this run installed and has not
// rebooted: reached says that it still runs the version it ran before, so
// that its drain and reboot go on. One at the target is passed; one at
// another version, or unread, ends the machine as before an install.
func (r *run) stillFrom(ctx context.Context, en *entry) (reached, ok bool) {
	e := r.e
	if ctx.Err() != nil || !r.live() {
		return false, r.giveUp(ctx, en, ReasonCanceled)
	}
	t, err := e.cfg.Open(ctx)
	if err != nil {
		return false, r.fail(en, InstalledNotRebooted, ReasonUnreachable)
	}
	defer t.Close() //nolint:errcheck // a reader that does not close has nothing to lose
	tag, why := e.version(ctx, t, en.addr)
	switch {
	case why != "" && r.calledOffOr(ctx, why) == ReasonCanceled:
		return false, r.giveUp(ctx, en, ReasonCanceled)
	case why != "":
		return false, r.fail(en, InstalledNotRebooted, why)
	case tag == r.req.ToVersion:
		r.set(en, func(s *MachineStep) { s.State, s.Reason, s.Ended = AlreadyAt, "", e.cfg.Now() })
		return false, true
	case tag != en.from:
		return false, r.fail(en, InstalledNotRebooted, ReasonVersionChange)
	}
	return true, true
}

// install has Talos pull the verified installer by its digest and install
// it without a reboot. reached is true when it was installed.
func (r *run) install(ctx context.Context, en *entry) (reached, ok bool) {
	e := r.e
	if ctx.Err() != nil || !r.live() {
		r.skip(en, ReasonCanceled)
		return false, false
	}
	if en.inst == nil {
		// The plan verified every installer it set; none is a refusal.
		return false, r.fail(en, Failed, ReasonUnexpected)
	}
	t, err := e.cfg.Open(ctx)
	if err != nil {
		r.skip(en, ReasonUnreachable)
		return false, false
	}
	defer t.Close() //nolint:errcheck // a reader that does not close has nothing to lose
	// The version is read again now: the plan's reading may be an hour old
	// (a pause, the machines before). A machine at the target is passed; one
	// whose version changed otherwise since the plan is not installed, and
	// the run stops.
	tag, why := e.version(ctx, t, en.addr)
	switch {
	case why != "":
		r.skip(en, r.calledOffOr(ctx, why))
		return false, false
	case tag == r.req.ToVersion:
		r.set(en, func(s *MachineStep) { s.State, s.Reason, s.Ended = AlreadyAt, "", e.cfg.Now() })
		return false, true
	case tag != en.from:
		r.skip(en, ReasonVersionChange)
		return false, false
	}
	if ctx.Err() != nil || !r.live() {
		r.skip(en, ReasonCanceled)
		return false, false
	}
	r.set(en, func(s *MachineStep) { s.State = Installing })
	e.cfg.Log.Info("agent: upgrade: installing the version on a machine", "machine", en.addr, "installer", en.inst.digest)
	ref := en.inst.ref()
	pctx, cancel := context.WithTimeout(ctx, e.cfg.PullTimeout)
	err = t.Pull(pctx, en.addr, ref, false)
	cancel()
	switch {
	case err != nil && (ctx.Err() != nil || !r.live()):
		// Called off during the pull: the pull changed nothing of its
		// boot, as a call-off after it.
		r.set(en, func(s *MachineStep) { s.State, s.Reason, s.Ended = Skipped, ReasonCanceled, e.cfg.Now() })
		return false, false
	case err != nil:
		return false, r.fail(en, Failed, ReasonPull)
	}
	// A call-off after the pull ends the machine before its install: the
	// pull changed nothing of its boot.
	if ctx.Err() != nil || !r.live() {
		r.set(en, func(s *MachineStep) { s.State, s.Reason, s.Ended = Skipped, ReasonCanceled, e.cfg.Now() })
		return false, false
	}
	// The install, once begun, is heard to its end, or to the fence.
	ictx, cancel := context.WithTimeout(r.toEnd, e.cfg.InstallTime)
	err = t.Install(ictx, en.addr, ref)
	cancel()
	switch {
	case errors.Is(err, ErrInstall):
		return false, r.fail(en, Failed, ReasonInstall)
	case err != nil:
		return false, r.fail(en, Failed, ReasonInstallLost)
	}
	r.set(en, func(s *MachineStep) { s.State, s.InstalledDigest = Installed, en.inst.digest })
	en.installedHere = true
	return true, true
}

// drain cordons and drains the machine's node. The node stays cordoned
// when the drain fails: the machine is installed and not rebooted. Budgets
// that hold pods of the node are waited for before the cordon; a hold met
// then, or one that holds the drain to its bound, gives the node back and
// stops the machine held (holds.go): its batch pauses on it once every
// machine of the batch ended, and tries it again after the resume.
func (r *run) drain(ctx context.Context, en *entry) bool {
	e := r.e
	if ctx.Err() != nil || !r.live() {
		return r.giveUp(ctx, en, ReasonCanceled)
	}
	m := Machine{Address: en.addr, Hostname: en.hostname}
	// A node that is the cluster's only Ready, schedulable node has nowhere
	// to send its pods: a drain would leave the cluster's DNS and every
	// workload Pending behind a cordon. It is neither cordoned nor drained,
	// and the machine reboots as in a request without a drain.
	if !en.uncordon {
		actx, cancel := context.WithTimeout(ctx, e.cfg.ReadTimeout)
		alone, err := e.cfg.Nodes.Alone(actx, m)
		cancel()
		if err != nil {
			return r.giveUp(ctx, en, r.calledOffOr(ctx, ReasonCordon))
		}
		if alone {
			en.onlyNode = true
			e.cfg.Log.Info("agent: upgrade: the machine's node is the cluster's only one that takes pods; it is not cordoned or drained", "machine", en.addr)
			why := ReasonOnlyNode
			if en.takenCordoning {
				// The cordon the session taken over asked, whose answer it
				// did not hear, may be on the node: it is not read, and the
				// step says it is kept, so that no pause holds it, also
				// after another takeover.
				r.keep(en, ReasonCordonKept)
				en.unknownCordon = true
			}
			if en.kept != "" {
				why = en.kept
			}
			r.set(en, func(s *MachineStep) { s.Reason = why })
			return true
		}
	}
	// Budgets that hold pods of the node are waited for with the node
	// untouched; a hold still there stops the machine held.
	if !en.uncordon && en.kept == "" && !r.clearHolds(ctx, en) {
		return false
	}
	// Cordoned is said before the call, with the word cordoning: a session
	// that ends during it leaves a report from which the next one cannot
	// tell who cordoned the node, and leaves it cordoned and said kept.
	// The call waits until that report was taken (Control.Taken), as the
	// reboot does: a session whose fence ended after a cordon the hub never
	// heard of would leave the next one a machine still pending, whose
	// cordon it would read as the owner's and never name.
	word := ReasonCordoning
	if en.uncordon {
		// Cordoned by the session taken over: the request's already.
		word = ReasonCordonedByRun
	}
	r.set(en, func(s *MachineStep) { s.State, s.Reason = Cordoned, word })
	if r.ctl.Taken != nil {
		if err := r.ctl.Taken(ctx); err != nil {
			return r.giveUp(ctx, en, ReasonCanceled)
		}
	}
	if ctx.Err() != nil || !r.live() {
		return r.giveUp(ctx, en, ReasonCanceled)
	}
	cctx, cancel := context.WithTimeout(ctx, e.cfg.ReadTimeout)
	already, uid, err := e.cfg.Nodes.Cordon(cctx, m)
	cancel()
	if err != nil {
		// The answer was cut by a call-off, or lost: the patch may have
		// reached the node, and nothing gives it back, unless the node was
		// the run's to give back before.
		if !en.uncordon {
			name := m.Hostname
			if name == "" {
				name = "<the Node at " + en.addr + ">"
			}
			e.cfg.Log.Warn("agent: upgrade: cordoning the machine's node had no good answer; it may stay cordoned: uncordon it by hand once checked", "machine", en.addr,
				"command", "kubectl uncordon "+name)
		}
		return r.giveUp(ctx, en, r.calledOffOr(ctx, ReasonCordon))
	}
	// A node cordoned before the run is left cordoned; one the session
	// taken over said it cordoned (cordonedByRun) is the run's own only
	// when it is the same Node, by its UID. One the run cordons now is the
	// run's, with the UID of the Node it marked.
	who := ReasonCordonedBefore
	en.cordonDecided = true
	switch {
	case !already || (en.takenCordonedByRun && en.nodeUID != "" && uid == en.nodeUID):
		en.uncordon, en.nodeUID, who = true, uid, ReasonCordonedByRun
		r.keep(en, "")
	case en.takenCordonedByRun && en.nodeUID == "":
		en.uncordon, who = false, ReasonCordonKept
		r.keep(en, ReasonCordonKept)
	case en.takenCordonedByRun:
		en.uncordon, who = false, ReasonNodeReplaced
		r.keep(en, ReasonNodeReplaced)
	default:
		en.uncordon = false
		if en.takenCordoning {
			// Cordoned, maybe by the session taken over whose cordon's
			// answer was not heard, maybe by someone before it: left
			// cordoned and said kept (cordonKept), so that no pause holds
			// it, also after another takeover, which reads the word.
			r.keep(en, ReasonCordonKept)
			en.unknownCordon = true
		}
		if en.kept != "" {
			// A cordon a session before this one could not give back keeps
			// its word on every report.
			who = en.kept
		}
	}
	r.set(en, func(s *MachineStep) {
		s.State, s.Reason = Draining, who
		if en.uncordon {
			s.NodeUID = en.nodeUID
		}
	})
	if ctx.Err() != nil || !r.live() {
		return r.giveUp(ctx, en, ReasonCanceled)
	}
	// The drain has its own bound; a call-off ends it. The pods picked to
	// delete are deleted instead of evicted. While budgets refuse
	// evictions, the pods are said on the step with the drain's bound, so
	// that the wait shows what it waits for and until when.
	said := false
	var sayHeld func([]Hold)
	if r.req.DrainHolds && !r.keepsACordon() {
		// Only a drain whose bound pauses the run on its holds says them
		// (heldAfterCordon): a kept cordon ends the machine drainBlocked,
		// and a run that does not pause on held drains reads no budget.
		bound := e.cfg.Now().Add(r.req.DrainTimeout)
		sayHeld = func(holds []Hold) {
			if len(holds) == 0 && !said {
				return
			}
			said = len(holds) > 0
			until := bound
			if len(holds) == 0 || r.keepsACordon() {
				// A cordon kept since the drain began: no pause can
				// come of it any more.
				until = time.Time{}
			}
			r.set(en, func(s *MachineStep) { s.Holds, s.HeldUntil = holds, until })
		}
	}
	err = e.cfg.Nodes.Drain(ctx, m, r.req.DrainTimeout, DrainWait{
		Picks: func() []PodPick { return r.drainPicks(en) }, Held: sayHeld, Deleted: func(p PodPick) { r.sayDeleted(en, p) }})
	if said {
		r.set(en, func(s *MachineStep) { s.Holds, s.HeldUntil = nil, time.Time{} })
	}
	var held *DrainHeld
	switch {
	case errors.As(err, &held) && ctx.Err() == nil:
		return r.heldAfterCordon(ctx, en, held)
	case errors.Is(err, ErrDrainTimeout):
		return r.giveUp(ctx, en, ReasonDrainBlocked)
	case err != nil && ctx.Err() != nil:
		return r.giveUp(ctx, en, ReasonCanceled)
	case err != nil:
		return r.giveUp(ctx, en, ReasonDrain)
	}
	r.clearSaid(en)
	return true
}

// giveUp ends a machine the run installed and did not reboot, after it
// may have cordoned its node, installedNotRebooted with why. The node the
// run cordoned is given back when the run ends (giveBack).
func (r *run) giveUp(_ context.Context, en *entry, why Reason) bool {
	if r.req.Kind == KindKubernetes {
		// A Kubernetes upgrade installs nothing: the machine ends failed,
		// with what its confirmed changes moved.
		return r.fail(en, Failed, why)
	}
	return r.fail(en, InstalledNotRebooted, why)
}

// giveBack uncordons, as the run ends, the node of every machine whose
// cordon is the request's (this run's, or the session's it took over:
// cordonedByRun) and for which no Reboot call was made, or every call was
// refused by Talos, in this run or by the session taken over (a step
// reported rebooting or checking): an
// install skipped or failed, a drain blocked or failed, a cordon that
// failed, a call-off, a stop, a reboot whose report was not taken, and a
// refusal of the request after the cluster's members were read (of the
// takeover, for the machines it read before it refused, or of the plan).
// Such a machine still runs its old version. Nothing is given back after
// the fence, by a refusal before the members were read, or by a run that
// ends at once because the session it took over had ended a machine
// (endedBefore): those nodes stay cordoned, the safe side. A node cordoned
// before the request stays cordoned. The machine keeps its reason; when
// the uncordon fails, the agent's log says so and the node stays
// cordoned.
func (r *run) giveBack() {
	r.mu.Lock()
	var held []*entry
	for _, en := range r.entries {
		if en.uncordon && !en.rebootAsked && !en.another && en.step.State != Done {
			held = append(held, en)
		}
	}
	r.mu.Unlock()
	for _, en := range held {
		switch done := r.uncordonTries(r.toEnd, en); {
		case done:
			en.uncordon = false
			r.e.cfg.Log.Info("agent: upgrade: the machine ended before its reboot, and its node was uncordoned", "machine", en.addr)
		case en.kept != "":
			// Another Node at the address: the machine keeps its own reason,
			// and the log says the cordon stays.
			en.uncordon = false
			r.keptCordon(en)
		default:
			r.e.cfg.Log.Warn("agent: upgrade: the machine ended before its reboot, and its node could not be uncordoned: it stays cordoned", "machine", en.addr)
		}
	}
	// A cordon the session taken over made and did not say the Node of is
	// kept too, and said; so is one it asked and did not hear the answer
	// of (cordoning), on a machine this run ended before its own cordon;
	// also when the machine was asked to reboot and did not end done (a
	// machine done said its own, finishMachine).
	r.mu.Lock()
	var kept []*entry
	for _, en := range r.entries {
		if en.takenCordoning && !en.cordonDecided && en.kept == "" && !en.uncordon {
			en.kept, en.unknownCordon = ReasonCordonKept, true
		}
		if en.kept == ReasonCordonKept && !en.uncordon && en.step.State != Done {
			kept = append(kept, en)
		}
	}
	r.mu.Unlock()
	for _, en := range kept {
		r.keptCordon(en)
	}
	// A machine asked to reboot (a Talos upgrade) or whose kubelet was
	// tried (Kubernetes) and that did not end done keeps its cordon: what
	// it booted, or the kubelet Talos took back or that may still run, is
	// not known to be healthy. So does one at whose address another machine
	// answers. Said, with the command.
	r.mu.Lock()
	type stays struct {
		addr, name, what string
		why              Reason
	}
	var tried []stays
	for _, en := range r.entries {
		if en.uncordon && (en.rebootAsked || en.another) && en.step.State != Done {
			name := en.hostname
			if name == "" {
				name = "<the Node at " + en.addr + ">"
			}
			what := "the machine was asked to reboot"
			switch {
			case en.another:
				what = "another machine answers at the machine's address"
			case r.req.Kind == KindKubernetes:
				what = "the machine's kubelet was tried"
			}
			tried = append(tried, stays{en.addr, name, what, en.step.Reason})
		}
	}
	r.mu.Unlock()
	for _, m := range tried {
		r.e.cfg.Log.Warn("agent: upgrade: "+m.what+" and the machine did not end done; its node stays cordoned; uncordon it by hand once checked", "machine", m.addr,
			"reason", string(m.why), "command", "kubectl uncordon "+m.name)
	}
}

// keptCordon says in the agent's log that the machine's node stays
// cordoned, why, and the command that gives it back once the owner checked
// that it is the Node to give back.
func (r *run) keptCordon(en *entry) {
	name := en.hostname
	if name == "" {
		name = "<the Node at " + en.addr + ">"
	}
	why := "the cordon is not known to be this request's (an earlier session did not say which Node it cordoned, or did not hear its cordon's answer); it is not uncordoned"
	switch {
	case en.unknownCordon:
		why = "the session this run took over did not hear the answer to its cordon, so the run cannot tell who cordoned the node; it is not uncordoned"
	case en.kept == ReasonNodeReplaced:
		why = "the Node at the machine's address is not the one the run cordoned"
	}
	r.e.cfg.Log.Warn("agent: upgrade: the machine's node stays cordoned; uncordon it by hand once checked", "machine", en.addr,
		"reason", string(en.kept), "why", why, "command", "kubectl uncordon "+name)
}

// reboot reboots the machine and waits for a new boot ID. The boot ID is
// read first: a machine whose boot cannot be told apart is not rebooted.
//
// The machine is reported rebooting, and asked to reboot only once that
// report was taken (Control.Taken) and nothing called the run off: a
// session that ends with the machine's reboot (the agent's own) leaves a
// report from which the next one takes the run over, and no machine is
// rebooted while its report says less. Right before each call of Reboot
// the run's call-off and the fence are read again.
func (r *run) reboot(ctx context.Context, en *entry) bool {
	e := r.e
	before, ok := r.bootID(ctx, en)
	if !ok || before == "" {
		return r.giveUp(ctx, en, r.calledOffOr(ctx, ReasonBootID))
	}
	// A control plane is rebooted only on an etcd that holds without it
	// now: the gate before the machine was read before its pull, install
	// and drain, which can take long.
	if en.cp {
		if why := r.beforeReboot(ctx, en); why != "" {
			return r.giveUp(ctx, en, why)
		}
	}
	r.set(en, func(s *MachineStep) { s.State = Rebooting })
	if r.ctl.Taken != nil {
		if err := r.ctl.Taken(ctx); err != nil {
			return r.giveUp(ctx, en, ReasonCanceled)
		}
	}
	if ctx.Err() != nil || !r.live() {
		return r.giveUp(ctx, en, ReasonCanceled)
	}
	// The wait for the hub to take the report can be long: the gates are
	// read again after it, right before the call. A machine given up here
	// was reported rebooting and was asked nothing: it ends
	// installedNotRebooted, and a session that takes the run over from the
	// rebooting report sees no boot since the step began and ends it
	// installedNotRebooted too (rebootNotSeen, after BootWait, its node
	// kept cordoned).
	if en.cp {
		if why := r.beforeReboot(ctx, en); why != "" {
			return r.giveUp(ctx, en, why)
		}
		if ctx.Err() != nil || !r.live() {
			return r.giveUp(ctx, en, ReasonCanceled)
		}
	}
	e.cfg.Log.Info("agent: upgrade: rebooting a machine into the version", "machine", en.addr)
	whole := r.toEnd
	// Its answer decides nothing (the boot ID does). A call Talos refused
	// (ErrRebootRefused), or one that could not be made, is made once more
	// before the wait; a call whose answer was not heard is never made
	// again: the machine may have taken it, and the boot ID says. Right
	// before each call the call-off and the fence are read: a machine
	// asked nothing, or only refused, is given up with its node given
	// back; one whose call was not refused is waited for.
	called, taken := 0, false
	for try := 0; try < 2; try++ {
		t, err := e.cfg.Open(whole)
		if err != nil {
			continue
		}
		if ctx.Err() != nil || !r.live() {
			_ = t.Close()
			if called == 0 {
				return r.giveUp(ctx, en, ReasonCanceled)
			}
			break
		}
		// From the first call on, the machine may reboot: its node is then
		// uncordoned only when it ends done, or when Talos refused every
		// call (below).
		en.rebootAsked = true
		called++
		rctx, cancel := context.WithTimeout(whole, e.cfg.ReadTimeout)
		err = t.Reboot(rctx, en.addr)
		cancel()
		_ = t.Close()
		if err == nil || !errors.Is(err, ErrRebootRefused) {
			taken = true
			break
		}
	}
	if called > 0 && !taken {
		// Talos refused every call: the machine was asked nothing it took,
		// and its node may be given back.
		en.rebootAsked = false
		if ctx.Err() != nil || !r.live() {
			return r.giveUp(ctx, en, ReasonCanceled)
		}
		return r.giveUp(ctx, en, ReasonReboot)
	}
	if called == 0 {
		// The Talos API could not be opened for the call: nothing was
		// asked of the machine.
		return r.giveUp(ctx, en, ReasonReboot)
	}
	ctx = whole
	until := e.cfg.Now().Add(e.cfg.BootWait)
	sawOld := false
	for {
		if id, ok := r.bootID(ctx, en); ok {
			if id != "" && id != before {
				return true
			}
			sawOld = sawOld || id == before
		}
		if !e.cfg.Now().Before(until) {
			if sawOld {
				// It answered, with the boot it had: it did not reboot.
				return r.fail(en, InstalledNotRebooted, ReasonReboot)
			}
			return r.fail(en, Failed, ReasonBootLost)
		}
		if err := e.cfg.Sleep(ctx, e.cfg.Poll); err != nil {
			// The fence ended the wait: this process no longer knows.
			return r.fail(en, Failed, ReasonCanceled)
		}
	}
}

// calledOffOr is canceled when the run was called off or the fence ended
// (a gate read on an ended context fails for that), else why.
func (r *run) calledOffOr(ctx context.Context, why Reason) Reason {
	if ctx.Err() != nil || !r.live() {
		return ReasonCanceled
	}
	return why
}

// beforeReboot is the etcd gate of a control plane and the gates of the
// other control planes, read right before its reboot within the settling
// time (checkSettled): the gate's word when one does not pass, or canceled.
func (r *run) beforeReboot(ctx context.Context, en *entry) Reason {
	why, g, _ := r.checkSettled(ctx, en, func() (Reason, failedGate) { return r.rebootGates(ctx, en) })
	r.failedAt(en, g)
	return r.calledOffOr(ctx, why)
}

func (r *run) rebootGates(ctx context.Context, en *entry) (Reason, failedGate) {
	t, err := r.e.cfg.Open(ctx)
	if err != nil {
		return ReasonEtcd, failedGate{gate: gateUnreachable}
	}
	defer t.Close() //nolint:errcheck // a reader that does not close has nothing to lose
	cps := r.controlPlanes()
	if g := r.e.etcdGate(ctx, t, en, cps); g.gate != "" {
		return ReasonEtcd, g
	}
	for _, cp := range cps {
		if cp == en {
			continue
		}
		if g := r.e.check(ctx, t, cp, cps); g.gate != "" {
			return ReasonNotHealthy, g
		}
	}
	return "", failedGate{}
}

// bootID is one read of the machine's boot ID; ok is false when it was not
// read.
func (r *run) bootID(ctx context.Context, en *entry) (string, bool) {
	e := r.e
	t, err := e.cfg.Open(ctx)
	if err != nil {
		return "", false
	}
	defer t.Close() //nolint:errcheck // a reader that does not close has nothing to lose
	rctx, cancel := context.WithTimeout(ctx, e.cfg.ReadTimeout)
	defer cancel()
	id, err := t.BootID(rctx, en.addr)
	if err != nil {
		return "", false
	}
	return strings.TrimSpace(id), true
}

// afterBoot reads the machine after its boot: its version must be the target
// in full (the previous one is a rollback by Talos, which stops the run),
// then every gate must pass Stable reads in a row within GateWait.
func (r *run) afterBoot(ctx context.Context, en *entry) bool {
	e := r.e
	r.set(en, func(s *MachineStep) { s.State = Checking })
	until := e.cfg.Now().Add(e.cfg.BootWait)
	var tag string
	for {
		t, err := e.cfg.Open(ctx)
		if err == nil {
			tag, _ = e.version(ctx, t, en.addr)
			_ = t.Close()
		}
		if tag != "" {
			break
		}
		if !e.cfg.Now().Before(until) {
			return r.fail(en, Failed, ReasonBootLost)
		}
		if err := e.cfg.Sleep(ctx, e.cfg.Poll); err != nil {
			return r.fail(en, Failed, r.cutBy(ReasonBootLost))
		}
	}
	if tag != r.req.ToVersion {
		return r.notTarget(en, tag)
	}
	return r.gates(ctx, en)
}

// notTarget ends a machine that booted into tag, another version than the
// target: the one it ran before is a rollback by Talos.
func (r *run) notTarget(en *entry, tag string) bool {
	from := en.from
	if from == "" || from == r.req.ToVersion {
		from = en.step.FromVersion
	}
	if from != "" && tag == from {
		r.e.cfg.Log.Warn("agent: upgrade: the machine booted its previous version again", "machine", en.addr)
		return r.fail(en, RolledBackByTalos, ReasonRolledBack)
	}
	return r.fail(en, Failed, ReasonOtherVersion)
}

// gates waits for the machine to pass every gate Stable reads in a row:
// its version still the target's, its own gates, every control plane's, its
// node Ready, and the Kubernetes API answering the agent. The version is
// read in every round: Talos keeps its way back until the machine runs and
// is ready, so one that answered once with the new version may boot the
// previous one, healthy, while the gates are waited for.
func (r *run) gates(ctx context.Context, en *entry) bool {
	e := r.e
	until := e.cfg.Now().Add(e.cfg.GateWait)
	passed := 0
	var last failedGate
	m := Machine{Address: en.addr, Hostname: en.hostname}
	for {
		tag := r.versionNow(ctx, en)
		if tag != "" && tag != r.req.ToVersion {
			return r.notTarget(en, tag)
		}
		g := failedGate{gateUnreachable, en.addr}
		if tag != "" {
			g = r.gatesOnce(ctx, en, m)
		}
		if g.gate == "" {
			passed++
			if passed >= e.cfg.Stable {
				return true
			}
		} else {
			passed, last = 0, g
		}
		if !e.cfg.Now().Add(e.cfg.Poll).Before(until) {
			r.failedAt(en, last)
			return r.fail(en, Failed, r.cutBy(ReasonGates))
		}
		if err := e.cfg.Sleep(ctx, e.cfg.Poll); err != nil {
			return r.fail(en, Failed, r.cutBy(ReasonGates))
		}
	}
}

// versionNow is one read of the machine's version, "" when it was not read.
func (r *run) versionNow(ctx context.Context, en *entry) string {
	t, err := r.e.cfg.Open(ctx)
	if err != nil {
		return ""
	}
	defer t.Close() //nolint:errcheck // a reader that does not close has nothing to lose
	tag, _ := r.e.version(ctx, t, en.addr)
	return tag
}

func (r *run) gatesOnce(ctx context.Context, en *entry, m Machine) failedGate {
	e := r.e
	t, err := e.cfg.Open(ctx)
	if err != nil {
		return failedGate{gate: gateUnreachable}
	}
	defer t.Close() //nolint:errcheck // a reader that does not close has nothing to lose
	if g := r.everyGate(ctx, t, en); g.gate != "" {
		return g
	}
	rctx, cancel := context.WithTimeout(ctx, e.cfg.ReadTimeout)
	defer cancel()
	if ready, err := e.cfg.Nodes.Ready(rctx, m); err != nil || !ready {
		return failedGate{gateNodeReady, en.addr}
	}
	return r.apiGate(rctx)
}

// everyGate is one read of the gates of en and of every control plane.
func (r *run) everyGate(ctx context.Context, t Talos, en *entry) failedGate {
	cps := r.controlPlanes()
	if g := r.e.check(ctx, t, en, cps); g.gate != "" {
		return g
	}
	for _, cp := range cps {
		if cp == en {
			continue
		}
		if g := r.e.check(ctx, t, cp, cps); g.gate != "" {
			return g
		}
	}
	return failedGate{}
}

// apiGate asks whether the Kubernetes API answers the agent.
func (r *run) apiGate(ctx context.Context) failedGate {
	if r.e.cfg.APIAnswers(ctx) != nil {
		return failedGate{gate: gateAPIRefused}
	}
	return failedGate{}
}

// uncordon makes the machine's node schedulable again, a few times when it
// does not answer.
func (r *run) uncordon(ctx context.Context, en *entry) bool {
	if !r.uncordonTries(ctx, en) && en.kept == "" {
		return r.fail(en, Failed, r.cutBy(ReasonUncordon))
	}
	return true
}

// cutBy is the reason of a step that ended for why, or canceled when the
// fence ended it: this process then no longer knows how the step would
// have ended, and the session that takes the run over judges it.
func (r *run) cutBy(why Reason) Reason {
	if !r.live() {
		return ReasonCanceled
	}
	return why
}

// uncordonTries asks Nodes to uncordon the machine's node, the Node of the
// UID the run cordoned, up to UncordonTries times: true when it did. A Node
// of another UID is never asked again: kept says nodeReplaced, and its
// cordon stays.
func (r *run) uncordonTries(ctx context.Context, en *entry) bool {
	e := r.e
	m := Machine{Address: en.addr, Hostname: en.hostname}
	if en.nodeUID == "" {
		// Nothing says which Node the run cordoned: nothing is uncordoned.
		if en.kept == "" {
			r.keep(en, ReasonCordonKept)
		}
		return false
	}
	for i := 0; ; i++ {
		if ctx.Err() != nil || !r.live() {
			return false
		}
		rctx, cancel := context.WithTimeout(ctx, e.cfg.ReadTimeout)
		err := e.cfg.Nodes.Uncordon(rctx, m, en.nodeUID)
		cancel()
		if err == nil {
			return true
		}
		if errors.Is(err, ErrNodeReplaced) {
			r.keep(en, ReasonNodeReplaced)
			return false
		}
		if i+1 >= e.cfg.UncordonTries {
			return false
		}
		if err := e.cfg.Sleep(ctx, e.cfg.Poll); err != nil {
			return false
		}
	}
}
