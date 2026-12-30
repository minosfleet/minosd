package upgrade

import (
	"context"
	"errors"
	"net/netip"
	"slices"
	"sort"
	"sync"
	"time"

	"github.com/minosfleet/minosd/internal/agent/observe"
)

// entry is one member of the cluster in a run.
type entry struct {
	addr     string
	hostname string
	cp       bool
	chosen   bool
	own      bool
	// guess says that nobody could be told at addr: the machine's node IP
	// was not read, and another machine may answer there.
	guess bool
	// addrs are the member's addresses, as discovery listed them.
	addrs []netip.Addr
	// another says that another machine answers at addr: nothing is
	// written to the machine, nor to its Node.
	another bool
	// putOff says that the run came to a step on the agent's own machine
	// with no standby ready to take the run over: the machine goes after
	// every other, and its row is reported last from then on.
	putOff bool
	// from is the version the machine ran when the run read it, as Talos
	// said it ("" when not read).
	from string
	// inst is the machine's installer, resolved and verified.
	inst *installer
	// resume is Installing for a machine the run installs, "" for one it
	// does not.
	resume State
	// last is the machine's state in the report of the session taken over
	// ("" for a new run).
	last State
	// uncordon says that the run cordoned the node, or the session taken
	// over said it did: it is uncordoned when the machine is done.
	uncordon bool
	// takenCordonedByRun says that the session taken over said, by the
	// word cordonedByRun on the machine's step, that the request cordoned
	// the node. Any other word (cordoning, cordonedBefore, none) leaves it
	// cordoned.
	takenCordonedByRun bool
	// takenCordoning says that the session taken over said cordoning on
	// the machine's step: the answer to its cordon was not heard, so a
	// node found cordoned may be the request's or someone else's.
	takenCordoning bool
	// cordonDecided says that this run's own cordon call answered and
	// decided whose the node's cordon is; a cordoning taken over is then
	// no longer unknown.
	cordonDecided bool
	// unknownCordon says that the run took the node as kept cordoned
	// (cordonKept) after such a step: it leaves it cordoned, and the run
	// pauses with it at no step's boundary.
	unknownCordon bool
	// nodeUID is the UID of the Node the request cordoned (this run's
	// cordon, or the one the session taken over said with cordonedByRun):
	// only a Node of that UID is uncordoned. "" for none.
	nodeUID string
	// kept says why a cordon the request may have made stays: nodeReplaced
	// (the Node at the address has another UID) or cordonKept (the cordon is
	// not known to be the request's: the session taken over did not say
	// which Node it cordoned, or did not hear its cordon's answer). "" for
	// none.
	kept Reason
	// rebootAsked says that the machine was asked to reboot, in this run or
	// by the session taken over (rebooting, checking), and that Talos did
	// not refuse every call: from then on its node is uncordoned only when
	// it ends done.
	rebootAsked bool
	// begun says that this run began the machine.
	begun bool
	// onlyNode says that the machine's node is the cluster's only Ready,
	// schedulable node: it was neither cordoned nor drained.
	onlyNode bool
	// kube are, for a Kubernetes upgrade, the machine's fields to move.
	kube []kubeChange
	// imagesDone says that the control plane's static pods and kube-proxy
	// were moved before any kubelet (kubeFirst), each kept, by this run or
	// by the session taken over: its kubelet is the machine's next step,
	// or the step it is in.
	imagesDone bool
	// apiMoved says, for a control plane of a Kubernetes upgrade whose
	// static pods move before the kubelets (kubeFirst), that its API server
	// is moved and kept (by this run, or found so at a takeover) and that it
	// waits for the other control planes' API servers before the rest of
	// its static pods: it is in no step. Written under the run's mutex while the run goes.
	apiMoved bool
	// clean says, for a Kubernetes upgrade, that the plan read the
	// machine keeping what it runs: no try pending.
	clean bool
	// heldOut says that its holds stopped the machine (clearHolds,
	// heldAfterCordon): its node is not cordoned by the run and it is in no
	// step, so it holds no pause; the run pauses on it once its batch ended
	// (settle).
	heldOut bool
	// takenHeld says that the session taken over said drainHeld on the
	// machine: the run pauses there before anything else (heldTaken).
	takenHeld bool
	// heldAtTarget says that a machine taken over held by its budgets was
	// found on the target by the plan: its owner rebooted or upgraded it
	// during the pause. It keeps its held state until the resume
	// (heldTaken).
	heldAtTarget bool
	// installedHere says that this run installed the version on the
	// machine, on its other boot slot.
	installedHere bool
	step          MachineStep
}

// installer is an installer image, by its digest, whose signature passed.
type installer struct {
	repo   string
	digest string
}

func (i *installer) ref() string { return i.repo + "@" + i.digest }

// run is one request's run.
type run struct {
	e   *Engine
	req Request
	ctl Control
	// toEnd is the context of what the run takes to its end whatever a
	// call-off says: it ends only with the fence (Control.Fence).
	toEnd context.Context

	// out orders the reports: a report is made and given under it, so an
	// older one never follows a newer one.
	out     sync.Mutex
	mu      sync.Mutex
	entries []*entry
	phase   Phase
	// next is, while the run is paused, the step that waits; pausedFor
	// why.
	next      *Step
	pausedFor PausedFor
	// manifests is a Kubernetes upgrade's last step (msync.go).
	manifests ManifestsStep
	// look says that the run is a check (Engine.Check): it ends with its
	// plan, and what the target removes is told in findings and refuses
	// nothing.
	look     bool
	findings []Finding
	// stepped says that a step ended done before the next one, in this run
	// or in the session taken over: in the step mode the run pauses before
	// the next. firstDue says that the pause after the first worker is due
	// before the next step. Used by the run's goroutine only.
	stepped, firstDue bool
	// rolloutWaited is how long the run waited for the agent's rollout
	// (standbyReady). Used by the run's goroutine only.
	rolloutWaited time.Duration
	// word is where the run pauses as it was read at the last boundary
	// (hold); heard says that Proceed returned there, after which nothing
	// waited. Used by the run's goroutine only.
	word  Pauses
	heard bool
	// checked holds the images of a Kubernetes request whose signatures
	// this run checked (kubeimages.go); set by the plan, read only after.
	checked map[string]bool
	// proxies are the kube-proxy images among checked: the only ones the
	// manifests sync applies.
	proxies []string
}

// Run runs the request on the machines of the cluster and returns the
// run's end: every machine as it ended, and why the run ended.
func (e *Engine) Run(ctx context.Context, req Request, ctl Control) (rep Report) {
	select {
	case e.running <- struct{}{}:
	default:
		e.cfg.Log.Warn("agent: upgrade: a request was asked for while another runs; refused")
		return Report{Phase: PhaseEnded, End: EndRefused, Refused: ReasonBusy}
	}
	defer func() { <-e.running }()
	// What runs to its end whatever a call-off says ends with the fence,
	// and with this run.
	toEnd, endAll := context.WithCancel(context.WithoutCancel(ctx))
	defer endAll()
	if ctl.Fence != nil {
		defer context.AfterFunc(ctl.Fence, endAll)()
	}
	r := &run{e: e, req: req, ctl: ctl, phase: PhaseRunning, toEnd: toEnd, manifests: ManifestsStep{State: Pending}}
	defer func() {
		// A panic is contained; its value is never printed. A machine in a
		// step is failed, every one not begun skipped.
		if recover() != nil {
			e.cfg.Log.Error("agent: upgrade: the run ended unexpectedly")
			r.mu.Lock()
			for _, en := range r.entries {
				switch {
				case en.step.State == Pending:
					en.step.State, en.step.Reason = Skipped, ReasonUnexpected
				case !en.step.State.final():
					en.step.State, en.step.Reason, en.step.Ended = Failed, ReasonUnexpected, e.cfg.Now()
				}
			}
			switch r.manifests.State {
			case Pending:
				r.manifests.State, r.manifests.Reason = Skipped, ReasonUnexpected
			case SyncingManifests:
				r.manifests.State, r.manifests.Reason, r.manifests.Ended = Failed, ReasonUnexpected, e.cfg.Now()
			}
			r.mu.Unlock()
			rep = r.end(EndMachineFailed, "")
		}
	}()

	if !req.valid() {
		return r.refuse(nil, ReasonBadRequest)
	}
	// Before any read, also of a run taken over: no release has begun one
	// to that line from this form.
	if e.formMoves(req) {
		return r.refuse(nil, ReasonFormMove)
	}
	t, err := e.open(ctx)
	if err != nil {
		return r.refuse(nil, r.calledOffOr(ctx, ReasonUnreachable))
	}
	defer t.Close() //nolint:errcheck // a reader that does not close has nothing to lose

	// Read again while a machine is not named: one listed from a Node that
	// missed one ask has no name at all.
	var entries []*entry
	if why := e.reread(ctx, func() (why Reason) {
		entries, why = e.members(ctx, t, req.Machines)
		return why
	}, ReasonMembers); why != "" {
		return r.refuse(nil, r.calledOffOr(ctx, why))
	}
	r.entries = entries
	if en, why := r.takeover(); why != "" {
		return r.refuse(en, why)
	}
	if end, ok := r.endedBefore(); ok {
		return r.end(end, "")
	}
	// The session's first report comes before anything is asked of the
	// caller: Proceed is asked for each machine judged below.
	r.report()
	// Machines the session taken over left in a step are judged before
	// anything is planned: a control plane still booting is not read for
	// the plan.
	if r.req.Kind == KindTalos && !r.inflight(ctx) {
		return r.finish()
	}
	// No machine is written to at an address that did not say whose it is.
	// Each is asked again, as any read is; one not begun that still does not
	// answer is refused.
	for _, en := range r.entries {
		switch {
		case !en.chosen || !en.guess || en.step.State.final():
			continue
		case en.step.State == Pending:
			if !r.named(ctx, en) {
				return r.refuse(en, r.calledOffOr(ctx, ReasonUnreachable))
			}
			continue
		}
		if !r.itself(ctx, en, e.cfg.Now().Add(e.cfg.ReadRetry)) {
			en.begun = true
			r.fail(en, Failed, r.calledOffOr(ctx, ReasonUnreachable))
			return r.finish()
		}
	}
	// The plan reads through a client opened now: the wait above can be
	// long, and the credential is renewed by the cluster.
	pt, err := e.open(ctx)
	if err != nil {
		return r.refuse(nil, r.calledOffOr(ctx, ReasonUnreachable))
	}
	defer pt.Close() //nolint:errcheck // a reader that does not close has nothing to lose
	if en, why := r.plan(ctx, pt); why != "" {
		// A read ended by a call-off says so, whichever read it was.
		return r.refuse(en, r.calledOffOr(ctx, why))
	}
	r.report()
	return r.execute(ctx)
}

// open opens a reader of the machines, again for up to ReadRetry while it
// fails: a run taken over may have a try pending.
func (e *Engine) open(ctx context.Context) (t Talos, err error) {
	err = e.retried(ctx, func(context.Context) error {
		t, err = e.cfg.Open(ctx)
		return err
	})
	return t, err
}

// members reads the cluster's members, each named as the agent's snapshots
// name it (its node IP), control planes first, then workers, by host name
// and address; marks the chosen ones and the agent's own machine.
func (e *Engine) members(ctx context.Context, t Talos, chosen []string) ([]*entry, Reason) {
	rctx, cancel := context.WithTimeout(ctx, e.cfg.ReadTimeout)
	members, err := t.Members(rctx)
	cancel()
	if err != nil || len(members) == 0 {
		return nil, ReasonMembers
	}
	if len(members) > e.cfg.MaxMachines {
		return nil, ReasonTooMany
	}
	ownAddr, _ := netip.ParseAddr(e.cfg.Own)
	var out []*entry
	seen := map[string]bool{}
	owns := 0
	for _, m := range members {
		addr, decided, addrs := e.nodeAddress(ctx, t, m.Addresses, m.FromNode)
		if addr == "" || seen[addr] {
			return nil, ReasonMembers
		}
		seen[addr] = true
		en := &entry{addr: addr, hostname: m.Hostname, cp: m.ControlPlane, guess: !decided, addrs: addrs, chosen: len(chosen) == 0 || slices.Contains(chosen, addr)}
		if !decided && len(addrs) > 1 {
			// The member is named by a guess: it may be a chosen machine,
			// or the agent's own, under another of its addresses.
			for _, a := range addrs {
				if a.String() != addr && slices.Contains(chosen, a.String()) {
					return nil, ReasonMembers
				}
			}
		}
		// The agent's machine is the member whose addresses hold the
		// pod's node IP: the node IP names it, and so may another address.
		if addr == e.cfg.Own || slices.Contains(addrs, ownAddr) {
			en.own = true
			owns++
		}
		en.step = MachineStep{Machine: addr, ControlPlane: en.cp, State: Pending}
		if !en.chosen {
			en.step.State = NotChosen
		}
		out = append(out, en)
	}
	for _, a := range chosen {
		if !seen[a] {
			return nil, ReasonChosenGone
		}
	}
	switch {
	case owns > 1:
		return nil, ReasonMembers
	case owns == 0:
		return nil, ReasonOwnUnknown
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].cp != out[j].cp {
			return out[i].cp
		}
		if out[i].hostname != out[j].hostname {
			return out[i].hostname < out[j].hostname
		}
		a, _ := netip.ParseAddr(out[i].addr)
		b, _ := netip.ParseAddr(out[j].addr)
		return a.Less(b)
	})
	return out, ""
}

// memberAddresses is how many of a member's addresses can name it.
const memberAddresses = 32

// nodeAddress names a member as the agent's snapshots do: by the first
// address of its node IP that is one of the member's own addresses, asked
// at its addresses in turn until the machine that answers is not another
// one (observe.AskNodeIP). A member of discovery whose machine answers with
// none of them is named by the address that answered; one that does not
// answer, by the address that did not (decided false). A member that
// another machine answers for at every address, and one listed without
// discovery (fromNode) that no node IP names, are named by nothing, which
// the caller refuses.
func (e *Engine) nodeAddress(ctx context.Context, t Talos, all []netip.Addr, fromNode bool) (addr string, decided bool, own []netip.Addr) {
	for _, a := range all {
		if a.IsValid() && a.Zone() == "" {
			own = append(own, a)
			if len(own) == memberAddresses {
				break
			}
		}
	}
	if len(own) == 0 {
		return "", false, nil
	}
	rctx, cancel := context.WithTimeout(ctx, e.cfg.ReadTimeout)
	defer cancel()
	at, ip, err := observe.AskNodeIP(rctx, t.NodeIP, own, all)
	switch {
	case ip.IsValid():
		return ip.String(), true, own
	case fromNode, errors.Is(err, observe.ErrAnotherMachine):
		return "", false, own
	}
	return at.String(), err == nil, own
}

// named asks a machine that did not say whose it is once more, for up to
// ReadRetry, and says whether its answer names it as the list did.
func (r *run) named(ctx context.Context, en *entry) bool {
	e := r.e
	_ = e.retried(ctx, func(context.Context) error {
		t, err := e.cfg.Open(ctx)
		if err != nil {
			return err
		}
		defer t.Close() //nolint:errcheck // a reader that does not close has nothing to lose
		addr, decided, _ := e.nodeAddress(ctx, t, en.addrs, false)
		if !decided && addr != "" {
			return errNotRead
		}
		en.guess = !decided || addr != en.addr
		return nil
	})
	return !en.guess
}

// takeover takes the last report of a run another session began: each
// machine goes on from its state. A machine the report names that is not
// a member now, or whose choice differs from the request's, refuses.
func (r *run) takeover() (*entry, Reason) {
	for _, s := range r.req.Last {
		i := slices.IndexFunc(r.entries, func(en *entry) bool { return en.addr == s.Machine })
		if i < 0 {
			if s.State == Pending || s.State == NotChosen {
				continue
			}
			return nil, ReasonMembers
		}
		en := r.entries[i]
		if (s.State == NotChosen) != !en.chosen {
			return en, ReasonBadRequest
		}
		if !en.chosen {
			continue
		}
		en.step.State, en.step.Reason, en.last = s.State, s.Reason, s.State
		en.takenCordonedByRun = s.Reason == ReasonCordonedByRun
		en.takenCordoning = s.Reason == ReasonCordoning
		en.takenHeld = s.Reason == ReasonDrainHeld
		if s.Reason == ReasonDrainHeld || s.State == Pending {
			// Holds said at a pause, or foreseen; those of a drain that
			// waited are the session's that waited, and go with it.
			en.step.Holds = slices.Clone(s.Holds)
		}
		en.step.Waiting = slices.Clone(s.Waiting)
		en.rebootAsked = s.State == Rebooting || s.State == Checking
		if r.req.Kind == KindKubernetes {
			// A kubelet change may have been sent: its node's cordon is
			// given back only when the machine ends done.
			en.rebootAsked = s.State == UpgradingKubelet
		}
		// The node the session taken over cordoned is the run's, when it
		// said which Node it was: given back when the machine ends before
		// its reboot, uncordoned when it ends done, each only while the
		// Node at the address has that UID. A cordon it said without the
		// Node's UID (an agent of an earlier release) is kept.
		en.nodeUID = s.NodeUID
		en.uncordon = r.req.Drain && en.takenCordonedByRun && !s.State.final() && en.nodeUID != ""
		switch {
		case r.req.Drain && en.takenCordonedByRun && !s.State.final() && en.nodeUID == "":
			en.kept = ReasonCordonKept
		case s.Reason == ReasonNodeReplaced || s.Reason == ReasonCordonKept:
			en.kept = s.Reason
		}
		en.step.FromVersion, en.step.Started, en.step.Ended, en.step.InstalledDigest = s.FromVersion, s.Started, s.Ended, s.InstalledDigest
		en.step.NodeUID = s.NodeUID
		en.step.ProxyOff = s.ProxyOff
		if s.State.final() {
			// The gate that stopped it; one not ended is read again.
			en.step.Gate, en.step.GateMachine = s.Gate, s.GateMachine
		}
	}
	return nil, ""
}

// endedBefore says whether the run another session began had ended on a
// machine already (a failure it could not report as the run's end): the run
// ends now, as then, with nothing changed.
func (r *run) endedBefore() (End, bool) {
	for _, en := range r.entries {
		switch en.step.State {
		case RolledBackByTalos:
			return EndRolledBack, true
		case InstalledNotRebooted:
			if en.step.Reason == ReasonDrainBlocked {
				return EndDrainBlocked, true
			}
			return EndMachineFailed, true
		case Failed, Skipped:
			return EndMachineFailed, true
		}
	}
	return "", false
}

// changed says whether a machine of the run was changed, in this run or
// by the session it took over from: its report counts as it was given,
// also for a machine this run cannot name.
func (r *run) changed() bool {
	untouched := func(s State) bool { return s == Pending || s == NotChosen || s == AlreadyAt || s == Skipped }
	for _, s := range r.req.Last {
		if !untouched(s.State) {
			return true
		}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, en := range r.entries {
		if !untouched(en.step.State) {
			return true
		}
	}
	return false
}

// refuse ends the run before any machine changed in it, for why, decided
// on en (nil for none). A run that took over machines already changed
// ends machineFailed: the contract's refusals say that nothing was. A
// call-off ends canceled.
func (r *run) refuse(en *entry, why Reason) Report {
	what := "the request was refused before any machine changed"
	if r.changed() {
		what = "the rest of the request was refused; a machine changed before"
	}
	r.e.cfg.Log.Warn("agent: upgrade: "+what, "reason", string(why))
	r.mu.Lock()
	if en != nil && en.step.State == Pending {
		en.step.State, en.step.Reason = Skipped, why
	}
	r.mu.Unlock()
	r.stopAll(ReasonHalted)
	r.giveBack()
	if why == ReasonCanceled {
		// A call-off seen by the images' check or its configuration
		// reads ends canceled, as any call-off.
		return r.end(EndCanceled, "")
	}
	end := endOf(why)
	if !end.refusal() {
		end = EndRefused
	}
	if r.changed() {
		end = EndMachineFailed
	}
	rep := r.end(end, why)
	rep.Refused = why
	return rep
}

// end skips every machine not begun, as halted, and gives the run's last
// report.
func (r *run) end(end End, refused Reason) Report {
	r.mu.Lock()
	for _, en := range r.entries {
		if en.step.State == Pending {
			en.step.State, en.step.Reason = Skipped, ReasonHalted
		}
	}
	if r.manifests.State == Pending {
		r.manifests.State, r.manifests.Reason = Skipped, ReasonHalted
	}
	r.phase = PhaseEnded
	r.mu.Unlock()
	return r.give(func(rep *Report) { rep.End, rep.Refused = end, refused })
}

// give makes a report of the run as it stands, completed by edit, and
// gives it, in order.
func (r *run) give(edit func(*Report)) Report {
	r.out.Lock()
	defer r.out.Unlock()
	r.mu.Lock()
	rep := r.snapshot()
	r.mu.Unlock()
	if edit != nil {
		edit(&rep)
	}
	if r.ctl.Report != nil {
		r.ctl.Report(rep)
	}
	return rep
}

// snapshot is the run as it stands, in the order of the run. Called with
// mu held.
func (r *run) snapshot() Report {
	rep := Report{Phase: r.phase}
	if r.phase == PhasePaused && r.next != nil {
		n := *r.next
		rep.Next = &n
		rep.PausedFor = r.pausedFor
	}
	// The machines in the order they run: a machine put off goes last.
	var later []MachineStep
	for _, en := range r.entries {
		s := en.step
		if s.Reason != ReasonDrainHeld {
			// Whatever changed the step, the waiting pods go with drainHeld:
			// the hub takes them with that word only.
			s.Waiting = nil
		}
		if r.phase != PhaseRunning || en.heldOut || (s.Reason != ReasonDrainHeld && s.State != Draining) {
			// The end of a wait is said only while the run waits. Both
			// ends of a wait zero it at the source too; this is the
			// second line.
			s.HeldUntil = time.Time{}
		}
		s.PutOff = en.putOff
		if en.putOff {
			later = append(later, s)
			continue
		}
		rep.Machines = append(rep.Machines, s)
	}
	rep.Machines = append(rep.Machines, later...)
	if r.req.Kind == KindKubernetes {
		m := r.manifests
		rep.Manifests = &m
	}
	return rep
}

// report gives the run as it stands.
func (r *run) report() { r.give(nil) }

// set changes a machine's step and reports the run. The change and its
// report are one step under out: a report never shows a change older than
// the one before it.
func (r *run) set(en *entry, change func(s *MachineStep)) {
	r.out.Lock()
	defer r.out.Unlock()
	r.mu.Lock()
	change(&en.step)
	if en.step.Reason != ReasonDrainHeld {
		// The pods a held drain left waiting are said only with its word.
		en.step.Waiting = nil
	}
	if en.step.State == Done || en.step.Reason == ReasonCanceled {
		// A gate is said only of a machine it stopped.
		en.step.Gate, en.step.GateMachine = "", ""
	}
	rep := r.snapshot()
	r.mu.Unlock()
	if r.ctl.Report != nil {
		r.ctl.Report(rep)
	}
}

// live says whether this process may still change a machine or a node:
// the fence has not ended. Every call that changes one is asked after it,
// right before the call, so that none begins after the fence (the fakes of
// the tests, like a client whose context ended, are not trusted to refuse).
func (r *run) live() bool {
	if r.ctl.Fence != nil && r.ctl.Fence.Err() != nil {
		return false
	}
	if r.ctl.Live != nil && !r.ctl.Live() {
		return false
	}
	return r.toEnd.Err() == nil
}

// state reads a machine's state.
func (r *run) state(en *entry) State {
	r.mu.Lock()
	defer r.mu.Unlock()
	return en.step.State
}
