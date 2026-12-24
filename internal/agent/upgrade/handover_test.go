package upgrade

import (
	"context"
	"errors"
	"sync"
	"testing"
)

// standby is a fake Standby: ready or not, and how many times it was asked.
type standby struct {
	mu    sync.Mutex
	ready bool
	err   error
	asked int
	// readyAt, when not 0, makes it ready from that ask on.
	readyAt int
	// rolling is how many first asks find the Deployment rolling; -1: all.
	rolling int
}

func (s *standby) Ready(context.Context) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.asked++
	if s.rolling < 0 || s.asked <= s.rolling {
		return false, ErrStandbyRolling
	}
	if s.readyAt > 0 {
		return s.asked >= s.readyAt, nil
	}
	return s.ready, s.err
}

// handOvers counts the run's HandOver calls and answers them with err.
type handOvers struct {
	mu  sync.Mutex
	n   int
	err error
}

func (h *handOvers) call(context.Context) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.n++
	return h.err
}

func (h *handOvers) count() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.n
}

func withStandby(s *standby) func(*Config) { return func(cfg *Config) { cfg.Standby = s } }

// twoCPs is req on a cluster of two control planes, which a run refuses
// unless allowed.
func twoCPs() Request {
	r := req()
	r.AllowTwoControlPlanes = true
	return r
}

func order(rep Report) []string {
	var out []string
	for _, m := range rep.Machines {
		out = append(out, m.Machine)
	}
	return out
}

// lastOf is the takeover of a run that ended handed over: its last report.
func lastOf(r Request, rep Report) Request {
	r.Last = append([]MachineStep(nil), rep.Machines...)
	return r
}

// With a standby ready, the run is handed over at the boundary before the
// agent's own machine, in the natural order: the control plane before it
// is done, nothing of its own machine or after it has begun, the run has
// no end, and its report keeps the natural order. The standby's session
// takes it over from that report: the earlier own machine is an ordinary
// control plane to it, in its place, and its own machine, with no standby
// ready, goes last.
func TestTheOwnMachineIsHandedToAReadyStandby(t *testing.T) {
	c := newCluster(3, 2)
	s := &standby{ready: true}
	var h handOvers
	r := req()
	r.ID = "up-1"
	rep := engine(t, c, "10.0.0.11", withStandby(s)).Run(context.Background(), r, Control{HandOver: h.call})
	if !rep.HandedOver || rep.End != "" || rep.Phase == PhaseEnded {
		t.Fatalf("handed %v, end %q, phase %v: %v", rep.HandedOver, rep.End, rep.Phase, states(rep))
	}
	if h.count() != 1 {
		t.Errorf("HandOver asked %d times", h.count())
	}
	eq(t, "installs", c.written("install"), []string{"10.0.0.10"})
	eq(t, "order", order(rep), []string{"10.0.0.10", "10.0.0.11", "10.0.0.12", "10.0.1.10", "10.0.1.11"})
	got := states(rep)
	for addr, want := range map[string]string{"10.0.0.10": "done/", "10.0.0.11": "pending/", "10.0.0.12": "pending/", "10.0.1.10": "pending/", "10.0.1.11": "pending/"} {
		if got[addr] != want {
			t.Errorf("%s: %s, want %s", addr, got[addr], want)
		}
	}
	// The standby's session, on 10.0.0.12, with no standby of its own.
	next := engine(t, c, "10.0.0.12", withStandby(&standby{}))
	rep = next.Run(context.Background(), lastOf(r, rep), Control{HandOver: h.call})
	if rep.End != "" || rep.HandedOver {
		t.Fatalf("takeover: end %q, handed %v: %v", rep.End, rep.HandedOver, states(rep))
	}
	eq(t, "installs", c.written("install"), []string{"10.0.0.10", "10.0.0.11", "10.0.1.10", "10.0.1.11", "10.0.0.12"})
	eq(t, "put off by the takeover", putOffIn(rep), []string{"10.0.0.12"})
	eq(t, "the takeover's order", order(rep), []string{"10.0.0.10", "10.0.0.11", "10.0.1.10", "10.0.1.11", "10.0.0.12"})
}

// With no standby ready the agent's own machine is put off: its row stays
// in the natural order until the run comes to it, then goes last, and the
// machine is asked about once more at the end before it runs there.
func TestWithoutAStandbyTheOwnMachineIsPutOff(t *testing.T) {
	c := newCluster(3, 2)
	s := &standby{}
	var h handOvers
	var reps reports
	rep := engine(t, c, "10.0.0.11", withStandby(s)).Run(context.Background(), req(), Control{HandOver: h.call, Report: reps.add})
	if rep.End != "" || rep.HandedOver {
		t.Fatalf("end %q, handed %v: %v", rep.End, rep.HandedOver, states(rep))
	}
	eq(t, "installs", c.written("install"), []string{"10.0.0.10", "10.0.0.12", "10.0.1.10", "10.0.1.11", "10.0.0.11"})
	eq(t, "the first report's order", order(reps.all[0]), []string{"10.0.0.10", "10.0.0.11", "10.0.0.12", "10.0.1.10", "10.0.1.11"})
	eq(t, "the last report's order", order(rep), []string{"10.0.0.10", "10.0.0.12", "10.0.1.10", "10.0.1.11", "10.0.0.11"})
	eq(t, "put off in the first report", putOffIn(reps.all[0]), nil)
	eq(t, "put off in the last report", putOffIn(rep), []string{"10.0.0.11"})
	if s.asked != 2 || h.count() != 0 {
		t.Errorf("the standby asked %d times, HandOver %d", s.asked, h.count())
	}
}

// putOffIn names the machines the report says are put off, as the hub is told.
func putOffIn(rep Report) []string {
	var out []string
	for _, m := range ProgressOf("ur-1", rep).Machines {
		if m.PutOff {
			out = append(out, m.Machine)
		}
	}
	return out
}

// While the agent's Deployment rolls, the run waits at the boundary of its
// own machine with nothing begun there, tells the hub of itself meanwhile,
// and is handed over in the natural order once the rollout is over: handed
// over, or its pod ended, before, a pod that only observes could take the
// Lease.
func TestTheOwnMachineWaitsForTheAgentsRollout(t *testing.T) {
	c := newCluster(3, 2)
	s := &standby{ready: true, rolling: 6}
	var h handOvers
	proceeds, atBegin := 0, c.now()
	rep := engine(t, c, "10.0.0.10", withStandby(s)).Run(context.Background(), req(), Control{HandOver: h.call,
		Proceed: func(context.Context) error { proceeds++; return nil }})
	if !rep.HandedOver || h.count() != 1 || s.asked != 7 {
		t.Fatalf("handed %v, HandOver %d, asked %d: %v", rep.HandedOver, h.count(), s.asked, states(rep))
	}
	if n := len(c.written("install")); n != 0 {
		t.Errorf("%d installs before the hand-over", n)
	}
	if proceeds < 6 {
		t.Errorf("the hub heard of the waiting run %d times", proceeds)
	}
	if w := c.now().Sub(atBegin); w < 6*DefaultPoll || w > DefaultRolloutWait {
		t.Errorf("waited %s", w)
	}
}

// The agent's own machine alone in the request waits too: put off, it would
// be next at once, and its reboot would give the Lease to the older pod. A
// rollout that does not end is waited for a bounded time in the whole run,
// asked about once more at the end, then the machine is run as without a
// standby.
func TestTheOnlyMachineWaitsForTheAgentsRolloutForABoundedTime(t *testing.T) {
	one := req()
	one.Machines = []string{"10.0.0.10"}
	c := newCluster(3, 0)
	s := &standby{rolling: 4}
	began := c.now()
	rep := engine(t, c, "10.0.0.10", withStandby(s)).Run(context.Background(), one, Control{HandOver: (&handOvers{}).call})
	if rep.End != "" || states(rep)["10.0.0.10"] != "done/" || s.asked != 6 {
		t.Fatalf("end %q, asked %d: %v", rep.End, s.asked, states(rep))
	}
	if w := c.now().Sub(began); w < 4*DefaultPoll {
		t.Errorf("the run took %s, less than the rollout", w)
	}
	c = newCluster(3, 0)
	s = &standby{rolling: -1}
	rep = engine(t, c, "10.0.0.10", withStandby(s)).Run(context.Background(), one, Control{HandOver: (&handOvers{}).call})
	if want := int(DefaultRolloutWait/DefaultPoll) + 2; rep.End != "" || states(rep)["10.0.0.10"] != "done/" || s.asked != want {
		t.Fatalf("a rollout without an end: end %q, asked %d, want %d: %v", rep.End, s.asked, want, states(rep))
	}
}

// A pause asked while the run waits for the rollout, its own machine further
// in a batch of workers, comes before anything of that batch.
func TestAPauseAskedDuringTheRolloutWaitComesBeforeTheBatch(t *testing.T) {
	c := newCluster(3, 4)
	s := &standby{rolling: 3}
	r := req()
	r.BatchCount = 3
	resumes := 0
	var atPause []string
	rep := engine(t, c, "10.0.1.12", withStandby(s)).Run(context.Background(), r, Control{HandOver: (&handOvers{}).call,
		Proceed: func(context.Context) error { return nil },
		Pauses: func() Pauses {
			s.mu.Lock()
			defer s.mu.Unlock()
			if s.asked >= 2 {
				return PausesEachStep
			}
			return PausesAsAsked
		},
		Resume: func(context.Context) error {
			if resumes++; resumes == 1 {
				atPause = c.written("install")
			}
			return nil
		}})
	eq(t, "installed at the first pause", atPause, []string{"10.0.0.10", "10.0.0.11", "10.0.0.12", "10.0.1.10"})
	eq(t, "installs", c.written("install"), []string{"10.0.0.10", "10.0.0.11", "10.0.0.12", "10.0.1.10", "10.0.1.11", "10.0.1.13", "10.0.1.12"})
	if rep.End != "" || resumes != 3 {
		t.Errorf("end %q, %d pauses: %v", rep.End, resumes, states(rep))
	}
}

// A machine the run was handed over at before, and that this pod has back,
// waits for a rollout too before its step here.
func TestAMachineHandedOverBeforeWaitsForTheRollout(t *testing.T) {
	c := newCluster(3, 0)
	s := &standby{ready: true}
	var h handOvers
	e := engine(t, c, "10.0.0.10", withStandby(s))
	r := req()
	r.ID = "up-1"
	rep := e.Run(context.Background(), r, Control{HandOver: h.call})
	if !rep.HandedOver {
		t.Fatalf("not handed over: %v", states(rep))
	}
	s.asked, s.rolling = 0, 5
	began := c.now()
	sawInstall := false
	rep = e.Run(context.Background(), lastOf(r, rep), Control{HandOver: h.call, Proceed: func(context.Context) error {
		sawInstall = sawInstall || c.now().Sub(began) < 5*DefaultPoll && len(c.written("install")) > 0
		return nil
	}})
	if rep.End != "" || rep.HandedOver || s.asked < 6 || sawInstall {
		t.Fatalf("end %q, handed %v, asked %d, installed during the rollout %v: %v", rep.End, rep.HandedOver, s.asked, sawInstall, states(rep))
	}
}

// The wait ends with the run's context, not at its bound.
func TestTheRolloutWaitEndsWithTheRun(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	c := newCluster(3, 0)
	s := &standby{rolling: -1}
	n := 0
	rep := engine(t, c, "10.0.0.10", withStandby(s)).Run(ctx, req(), Control{HandOver: (&handOvers{}).call,
		Proceed: func(context.Context) error {
			if n++; n == 2 {
				cancel()
			}
			return nil
		}})
	if s.asked > 4 || len(c.written("install")) != 0 {
		t.Fatalf("asked %d times, installs %v: %v", s.asked, c.written("install"), states(rep))
	}
}

// A run called off while it waits for the rollout ends there, with nothing
// begun.
func TestARunCalledOffWhileTheAgentRollsEnds(t *testing.T) {
	c := newCluster(3, 0)
	var h handOvers
	n := 0
	rep := engine(t, c, "10.0.0.10", withStandby(&standby{ready: true, rolling: -1})).Run(context.Background(), req(), Control{HandOver: h.call,
		Proceed: func(context.Context) error {
			if n++; n == 2 {
				return errors.New("called off")
			}
			return nil
		}})
	if rep.HandedOver || h.count() != 0 || len(c.written("install")) != 0 || states(rep)["10.0.0.10"] != "skipped/canceled" {
		t.Fatalf("handed %v, HandOver %d, installs %v: %v", rep.HandedOver, h.count(), c.written("install"), states(rep))
	}
}

// A standby that becomes ready while the run goes on takes the put-off
// machine at the end.
func TestAStandbyReadyByTheEndTakesThePutOffMachine(t *testing.T) {
	c := newCluster(2, 1)
	s := &standby{readyAt: 2}
	var h handOvers
	rep := engine(t, c, "10.0.0.10", withStandby(s)).Run(context.Background(), twoCPs(), Control{HandOver: h.call})
	if !rep.HandedOver {
		t.Fatalf("not handed over: end %q, %v", rep.End, states(rep))
	}
	eq(t, "installs", c.written("install"), []string{"10.0.0.11", "10.0.1.10"})
	eq(t, "order", order(rep), []string{"10.0.0.11", "10.0.1.10", "10.0.0.10"})
}

// A process that handed a request over at a step and is given it back
// there (the standby never took it) does not hand it over again: the
// machine is put off, and the run ends as without a standby.
func TestARunTakenBackIsNotHandedOverTwiceAtOneStep(t *testing.T) {
	c := newCluster(3, 1)
	s := &standby{ready: true}
	var h handOvers
	r := req()
	r.ID = "up-2"
	e := engine(t, c, "10.0.0.11", withStandby(s))
	rep := e.Run(context.Background(), r, Control{HandOver: h.call})
	if !rep.HandedOver {
		t.Fatalf("not handed over: %v", states(rep))
	}
	rep = e.Run(context.Background(), lastOf(r, rep), Control{HandOver: h.call})
	if rep.End != "" || rep.HandedOver {
		t.Fatalf("taken back: end %q, handed %v: %v", rep.End, rep.HandedOver, states(rep))
	}
	if h.count() != 1 {
		t.Errorf("HandOver asked %d times", h.count())
	}
	eq(t, "installs", c.written("install"), []string{"10.0.0.10", "10.0.0.12", "10.0.1.10", "10.0.0.11"})
}

// A HandOver that fails (the run was called off or fenced at the
// boundary) stops the run there: nothing more changes, and the run is not
// handed over.
func TestAFailedHandOverStopsTheRun(t *testing.T) {
	c := newCluster(3, 1)
	h := handOvers{err: errors.New("fenced")}
	rep := engine(t, c, "10.0.0.11", withStandby(&standby{ready: true})).Run(context.Background(), req(), Control{HandOver: h.call})
	if rep.HandedOver || rep.End != EndCanceled {
		t.Fatalf("handed %v, end %q: %v", rep.HandedOver, rep.End, states(rep))
	}
	eq(t, "installs", c.written("install"), []string{"10.0.0.10"})
	if got := states(rep)["10.0.0.11"]; got != "skipped/canceled" {
		t.Errorf("own machine: %s", got)
	}
}

// Nothing is handed over without the loop's HandOver, nor when the
// standby's read fails: the own machine goes last.
func TestNoHandOverWithoutTheLoopOrAReadStandby(t *testing.T) {
	for name, ctl := range map[string]func(*handOvers) Control{
		"no HandOver":       func(*handOvers) Control { return Control{} },
		"a failed read":     func(h *handOvers) Control { return Control{HandOver: h.call} },
		"standby not ready": func(h *handOvers) Control { return Control{HandOver: h.call} },
	} {
		t.Run(name, func(t *testing.T) {
			c := newCluster(2, 1)
			s := &standby{ready: name == "no HandOver"}
			if name == "a failed read" {
				s.ready, s.err = true, errors.New("forbidden")
			}
			var h handOvers
			rep := engine(t, c, "10.0.0.10", withStandby(s)).Run(context.Background(), twoCPs(), ctl(&h))
			if rep.End != "" || rep.HandedOver || h.count() != 0 {
				t.Fatalf("end %q, handed %v, HandOver %d", rep.End, rep.HandedOver, h.count())
			}
			eq(t, "installs", c.written("install"), []string{"10.0.0.11", "10.0.1.10", "10.0.0.10"})
		})
	}
}

// The agent's own worker inside a batch: nothing of the batch has begun
// when the run is handed over there.
func TestTheOwnWorkerInABatchIsHandedOverBeforeTheBatch(t *testing.T) {
	c := newCluster(1, 4)
	r := req()
	r.BatchCount = 3
	var h handOvers
	rep := engine(t, c, "10.0.1.12", withStandby(&standby{ready: true})).Run(context.Background(), r, Control{HandOver: h.call})
	if !rep.HandedOver {
		t.Fatalf("not handed over: end %q, %v", rep.End, states(rep))
	}
	// The control plane, then the first worker alone; the next batch
	// (10.0.1.11-13) holds the own machine and has not begun.
	eq(t, "installs", c.written("install"), []string{"10.0.0.10", "10.0.1.10"})
}

// Kubernetes: the run is handed over before the static pods of the agent's
// own control plane, after the control plane before it; the standby's
// session moves the rest, every API server before any kubelet.
func TestKubernetesHandsOverBeforeTheOwnStaticPods(t *testing.T) {
	c := newKubeCluster(3, 1, "v1.36.5")
	r := kreq("v1.37.3")
	r.ID = "up-3"
	var h handOvers
	rep := kubeEngine(t, c, "10.0.0.11", withStandby(&standby{ready: true})).Run(context.Background(), r, Control{HandOver: h.call})
	if !rep.HandedOver {
		t.Fatalf("not handed over: end %q (%q), %v", rep.End, rep.Refused, states(rep))
	}
	for _, try := range c.tries() {
		if kindOf(try) != "10.0.0.10" {
			t.Fatalf("a machine after the first control plane was tried: %v", c.tries())
		}
	}
	rep = kubeEngine(t, c, "10.0.0.12", withStandby(&standby{})).Run(context.Background(), lastOf(r, rep), Control{HandOver: h.call})
	if rep.End != "" {
		t.Fatalf("takeover: end %q (%q), %v", rep.End, rep.Refused, states(rep))
	}
	got := c.tries()
	firstKubelet := -1
	for i, s := range got {
		if s[len(s)-7:] == "kubelet" && firstKubelet < 0 {
			firstKubelet = i
		}
		if s[len(s)-9:] == "apiServer" && firstKubelet >= 0 {
			t.Fatalf("an API server moved after a kubelet: %v", got)
		}
	}
}

// A takeover that finds the agent's own machine in a step runs that step
// to its end first, standby or not: a step in flight is never handed over.
func TestAnOwnMachineInAStepIsNotHandedOver(t *testing.T) {
	c := newCluster(3, 1)
	c.cordoned["10.0.0.11"] = true
	s := &standby{ready: true}
	var h handOvers
	r := req()
	r.ID = "up-1"
	r.Last = []MachineStep{
		{Machine: "10.0.0.11", ControlPlane: true, State: Draining, Reason: ReasonCordonedByRun, NodeUID: c.m("10.0.0.11").uid(), FromVersion: from, Started: c.now()},
		{Machine: "10.0.0.10", ControlPlane: true, State: Pending},
		{Machine: "10.0.0.12", ControlPlane: true, State: Pending},
		{Machine: "10.0.1.10", State: Pending},
	}
	rep := engine(t, c, "10.0.0.11", withStandby(s)).Run(context.Background(), r, Control{HandOver: h.call})
	if h.count() != 0 || rep.HandedOver {
		t.Fatalf("handed over %d times with the own machine in a step: %v", h.count(), states(rep))
	}
	if w := c.written("install"); len(w) == 0 || w[0] != "10.0.0.11" {
		t.Errorf("installs %v, want the own machine's step first", w)
	}
	if rep.End != "" {
		t.Errorf("ended %q: %v", rep.End, states(rep))
	}
}

// A run that keeps a cordon it cannot give back (a machine taken over
// with its cordon kept) is not handed over: the own machine is put off.
func TestARunThatKeepsACordonIsNotHandedOver(t *testing.T) {
	c := newCluster(3, 1)
	s := &standby{ready: true}
	var h handOvers
	r := req()
	r.ID = "up-1"
	r.Last = []MachineStep{
		{Machine: "10.0.0.10", ControlPlane: true, State: Done, Reason: ReasonCordonKept, FromVersion: from, Started: c.now(), Ended: c.now()},
		{Machine: "10.0.0.11", ControlPlane: true, State: Pending},
		{Machine: "10.0.0.12", ControlPlane: true, State: Pending},
		{Machine: "10.0.1.10", State: Pending},
	}
	rep := engine(t, c, "10.0.0.11", withStandby(s)).Run(context.Background(), r, Control{HandOver: h.call})
	if h.count() != 0 || rep.HandedOver {
		t.Fatalf("handed over %d times while a cordon was kept: %v", h.count(), states(rep))
	}
	if o := order(rep); len(o) == 0 || o[len(o)-1] != "10.0.0.11" {
		t.Errorf("order %v, want the own machine put off to the end", o)
	}
}

// A Kubernetes takeover that finds the agent's own control plane in its
// static pods' step goes on with it: it is not handed over or put off.
func TestKubernetesOwnControlPlaneInItsStaticPodsGoesOn(t *testing.T) {
	c := newKubeCluster(3, 1, "v1.36.5")
	r := kreq("v1.37.3")
	r.ID = "up-4"
	r.Last = []MachineStep{
		{Machine: "10.0.0.10", ControlPlane: true, State: UpgradingAPIServer, Started: c.clock},
		{Machine: "10.0.0.11", ControlPlane: true, State: Pending},
		{Machine: "10.0.0.12", ControlPlane: true, State: Pending},
		{Machine: "10.0.1.10", State: Pending},
	}
	var h handOvers
	rep := kubeEngine(t, c, "10.0.0.10", withStandby(&standby{ready: true})).Run(context.Background(), r, Control{HandOver: h.call})
	if got := c.tries(); len(got) == 0 || kindOf(got[0]) != "10.0.0.10" {
		t.Errorf("tries %v, want the own control plane's step first", got)
	}
	if o := order(rep); len(o) > 0 && o[len(o)-1] == "10.0.0.10" {
		t.Errorf("order %v: the own control plane in a step was put off", o)
	}
}
