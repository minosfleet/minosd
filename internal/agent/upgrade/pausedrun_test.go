package upgrade

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"maps"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/agent/observe"
)

// changingTalos lets a test change the fake cluster at a read of the Talos API.
type changingTalos struct {
	ft
	version func(node string)
}

func (t changingTalos) MachineStatus(ctx context.Context, node string) (observe.MachineStatus, error) {
	if t.version != nil {
		t.version(node)
	}
	return t.ft.MachineStatus(ctx, node)
}

// Talos takes the upgrade back AFTER the machine answered once with the
// new version: the machine boots the target, apid answers, the boot then
// fails (a service that never starts, a panic, a watchdog) and Talos boots
// the previous version again, healthy. The machine must not end done, and
// the next one must not begin.
func TestARollbackDuringTheGatesIsNotDone(t *testing.T) {
	c := newCluster(3, 1)
	first := ""
	reads := 0
	open := func(cfg *Config) {
		cfg.Open = func(context.Context) (Talos, error) {
			return changingTalos{ft: ft{c}, version: func(node string) {
				c.mu.Lock()
				defer c.mu.Unlock()
				m := c.m(node)
				if m.version != target || (first != "" && first != node) {
					return
				}
				first = node
				reads++
				switch {
				case reads < 3:
					m.sick = true // the new version does not come up healthy
				case reads == 3: // Talos falls back to the previous slot
					m.version, m.sick = from, false
					m.boot++
				}
			}}, nil
		}
	}
	rep := engine(t, c, "10.0.1.10", open).Run(context.Background(), req(), Control{})
	st := stepOf(rep, first)
	if c.m(first).version != from {
		t.Fatalf("the scenario did not happen: %s runs %s", first, c.m(first).version)
	}
	if st.State == Done || rep.End != EndRolledBack {
		t.Errorf("%s runs %s and its step says %s/%s; the run ended %q; rebooted: %v",
			first, c.m(first).version, st.State, st.Reason, rep.End, c.written("reboot"))
	}
}

// A try this process could not see to its end (here: the fence ended the
// run during the gates, and another pod of the agent finished the request)
// is over with its window: a later request of the same process, on a
// cluster where nothing is pending, pauses.
func TestATryOfAnEarlierRequestHoldsNoLaterPause(t *testing.T) {
	for _, kind := range []Kind{KindTalos, KindKubernetes} {
		c := newKubeCluster(1, 2, k8sFrom)
		e := kubeEngine(t, c, "10.0.0.10")
		fence, cut := context.WithCancel(context.Background())
		c.onWrite = func(int) {
			if strings.HasPrefix(c.writes[len(c.writes)-1], "try 10.0.1.11 kubelet") {
				cut()
			}
		}
		r := kreq(k8sTo)
		e.Run(fence, r, Control{Fence: fence})
		c.mu.Lock()
		c.onWrite = nil
		// The other pod kept the try and finished the request.
		m := c.m("10.0.1.11")
		if m.kc.prev == nil {
			c.mu.Unlock()
			t.Fatalf("no try was pending on the machine: %v", c.writes)
		}
		m.kc.stored, m.kc.prev = maps.Clone(m.kc.active), nil
		for _, m := range c.machines {
			m.kc.run(m, c.clock)
		}
		c.mu.Unlock()
		// Weeks later: a request in steps, in the same process.
		c.sleep(context.Background(), 14*24*time.Hour) //nolint:errcheck // a fake
		r2 := kreq("v1.37.4")
		if kind == KindTalos {
			r2 = Request{ToVersion: target}
			e.cfg.OpenConfigs = func(context.Context) (Configs, error) { return tc{fc{c}}, nil }
		}
		r2.Pauses = PausesEachStep
		pauses := 0
		rep := e.Run(context.Background(), r2, Control{Resume: func(context.Context) error { pauses++; return nil }})
		if pauses == 0 || rep.End != "" {
			t.Errorf("kind %d: ended %q (refused %q) after %d pauses: %v", kind, rep.End, rep.Refused, pauses, states(rep))
		}
	}
}

// heldAfterInstall is the report of a run paused on the held drain of a worker
// installed and given back.
func heldAfterInstall() []MachineStep {
	at := time.Date(2026, 12, 4, 9, 0, 0, 0, time.UTC)
	return []MachineStep{
		{Machine: "10.0.0.10", ControlPlane: true, State: Done, FromVersion: from},
		{Machine: "10.0.1.10", State: Installed, Reason: ReasonDrainHeld, Holds: []Hold{held}, FromVersion: from, Started: at, InstalledDigest: digest},
	}
}

// The held worker is the machine the agent's pod ran on and the owner
// reboots it by hand during the pause: it comes up on the new version, and
// the agent's next pod takes the paused request over. The hub refuses every
// report that moves a machine before a person resumed; and a machine that
// ended done must not be paused on, nor end installedNotRebooted at a stop.
func TestAHeldMachineRebootedDuringThePauseIsTakenOver(t *testing.T) {
	for _, stop := range []bool{false, true} {
		c := newCluster(1, 1)
		c.m("10.0.0.10").version = target
		c.m("10.0.1.10").version = target
		r := heldReq()
		r.Last = heldAfterInstall()
		reps := &reports{}
		pausedOn := State("")
		var moved []string
		rep := engine(t, c, "10.0.0.10").Run(context.Background(), r, Control{Report: func(rp Report) {
			if s := stepOf(rp, "10.0.1.10"); pausedOn == "" && rp.Phase == PhaseRunning && s.State != Installed {
				moved = append(moved, string(s.State))
			}
			reps.add(rp)
		}, Resume: func(context.Context) error {
			pausedOn = stepOf(reps.last(), "10.0.1.10").State
			if stop {
				return errors.New("canceled")
			}
			return nil
		}})
		if len(moved) > 0 {
			t.Errorf("stop %v: before any resume the reports moved the held machine: %v", stop, moved)
		}
		if pausedOn == Done {
			t.Errorf("stop %v: the run paused for the held drain of a machine that is done", stop)
		}
		want := Done // it passed the gates on what this request installed
		if stop {
			want = AlreadyAt
		}
		if s := stepOf(rep, "10.0.1.10"); s.State != want || s.Reason != "" {
			t.Errorf("stop %v: the machine runs %s and ended %s/%s, not %s; the run %q", stop, c.m("10.0.1.10").version, s.State, s.Reason, want, rep.End)
		}
	}
}

// twoHeld is a run paused on two workers this request installed, which
// their owner rebooted into the target during the pause, with a third
// worker not begun.
func twoHeld() (*cluster, Request) {
	c := newCluster(1, 3)
	for _, a := range []string{"10.0.0.10", "10.0.1.10", "10.0.1.11"} {
		c.m(a).version = target
	}
	r := heldReq()
	r.Last = heldAfterInstall()
	second := r.Last[1]
	second.Machine = "10.0.1.11"
	r.Last = append(r.Last, second, MachineStep{Machine: "10.0.1.12", State: Pending})
	return c, r
}

// A run called off while it paused on machines that run the target already
// does not say that they were not rebooted, and does not end as one that
// upgraded every machine.
func TestACallOffOfAPauseLeavesMachinesOnTheTargetAsTheyAre(t *testing.T) {
	c, r := twoHeld()
	rep := engine(t, c, "10.0.0.10").Run(context.Background(), r, Control{Resume: func(context.Context) error { return errors.New("canceled") }})
	for _, a := range []string{"10.0.1.10", "10.0.1.11"} {
		if s := stepOf(rep, a); s.State != AlreadyAt || s.Reason != "" {
			t.Errorf("%s ended %s/%s", a, s.State, s.Reason)
		}
	}
	if s := stepOf(rep, "10.0.1.12"); s.State != Skipped || rep.End != EndCanceled {
		t.Errorf("the worker not begun ended %s/%s, the run %q", s.State, s.Reason, rep.End)
	}
}

// After the resume the held machines on the target are looked at one after
// another. What one of them ended with stands, whatever stops the run at
// the next: a call-off, a version that is another one by then, or no answer.
func TestAHeldMachineThatEndedStaysEnded(t *testing.T) {
	for _, tc := range []struct {
		name   string
		state  State
		reason Reason
	}{
		{"called off", AlreadyAt, ""},
		{"went back", InstalledNotRebooted, ReasonVersionChange},
		{"no answer", Failed, ReasonUnreachable},
		{"sick", Failed, ReasonGates},
	} {
		c, r := twoHeld()
		ctx, cancel := context.WithCancel(context.Background())
		resumed, ended := false, State("")
		silent := false
		rep := engine(t, c, "10.0.0.10", func(cfg *Config) {
			cfg.Open = func(context.Context) (Talos, error) {
				if silent {
					return nil, errors.New("no route")
				}
				return ft{c}, nil
			}
		}).Run(ctx, r, Control{Report: func(rp Report) {
			s := stepOf(rp, "10.0.1.10").State
			if ended != "" && s != ended {
				t.Errorf("%s: a machine that ended %s was moved to %s", tc.name, ended, s)
			}
			if !resumed || ended != "" || !s.final() {
				return
			}
			ended = s
			c.mu.Lock()
			defer c.mu.Unlock()
			switch m := c.m("10.0.1.11"); tc.name {
			case "called off":
				silent = true
				cancel()
			case "went back":
				m.version = from
			case "no answer":
				silent = true
			case "sick":
				m.sick = true
			}
		}, Resume: func(context.Context) error { resumed = true; return nil }})
		cancel()
		if s := stepOf(rep, "10.0.1.11"); ended != Done || s.State != tc.state || (tc.reason != "" && s.Reason != tc.reason) {
			t.Errorf("%s: the first ended %q, the second %s/%s", tc.name, ended, s.State, s.Reason)
		}
		if s := stepOf(rep, "10.0.1.12"); s.State != Skipped || rep.End == "" {
			t.Errorf("%s: the worker not begun ended %s/%s, the run %q", tc.name, s.State, s.Reason, rep.End)
		}
	}
}

// The agent's pod goes away while a held machine passes its gates after the
// resume. What it reported last says that the machine is checked and not
// that it is held, and the next pod finishes the request with it.
func TestAHeldMachineInItsGatesIsTakenOver(t *testing.T) {
	c, r := twoHeld()
	fence, cut := context.WithCancel(context.Background())
	defer cut()
	var left []MachineStep
	engine(t, c, "10.0.0.10").Run(fence, r, Control{Fence: fence, Report: func(rp Report) {
		if s := stepOf(rp, "10.0.1.10"); left == nil && s.State == Checking {
			if s.Reason != "" || len(s.Holds) != 0 || s.Waiting != nil {
				t.Errorf("a machine in its gates is reported %s, held by %v", s.Reason, s.Holds)
			}
			left = append(left, rp.Machines...)
			cut()
		}
	}, Resume: func(context.Context) error { return nil }})
	if left == nil {
		t.Fatal("the held machine was never in its gates")
	}
	r.Last = left
	rep := engine(t, c, "10.0.0.10").Run(context.Background(), r, Control{Resume: func(context.Context) error { return nil }})
	for _, a := range []string{"10.0.1.10", "10.0.1.11"} {
		if s := stepOf(rep, a); s.State != Done || s.Reason != "" || len(s.Holds) != 0 {
			t.Errorf("%s ended %s/%s held by %v, the run %q", a, s.State, s.Reason, s.Holds, rep.End)
		}
	}
}

// A machine whose node the run cordoned is found on the target, and the
// agent's pod goes away again while it passes its gates: the word of the
// cordon is in the report, and the third pod gives the node back by it.
func TestACordonOfTheRunOutlivesTwoTakeovers(t *testing.T) {
	c := newCluster(1, 1)
	c.m("10.0.0.10").version, c.m("10.0.1.10").version = target, target
	c.cordoned["10.0.1.10"] = true
	r := heldReq()
	r.Last = []MachineStep{
		{Machine: "10.0.0.10", ControlPlane: true, State: Done, FromVersion: from},
		{Machine: "10.0.1.10", State: Rebooting, Reason: ReasonCordonedByRun, FromVersion: from, InstalledDigest: digest, Started: c.now(), NodeUID: c.m("10.0.1.10").uid()},
	}
	fence, cut := context.WithCancel(context.Background())
	defer cut()
	var left []MachineStep
	engine(t, c, "10.0.0.10").Run(fence, r, Control{Fence: fence, Report: func(rp Report) {
		if left == nil && stepOf(rp, "10.0.1.10").State == Checking {
			left = append(left, rp.Machines...)
			cut()
		}
	}})
	if left == nil {
		t.Fatal("the machine was never in its gates")
	}
	if !c.cordoned["10.0.1.10"] {
		t.Fatal("the fenced session gave the node back")
	}
	r.Last = left
	rep := engine(t, c, "10.0.0.10").Run(context.Background(), r, Control{})
	if s := stepOf(rep, "10.0.1.10"); s.State != Done || c.cordoned["10.0.1.10"] {
		t.Errorf("the worker ended %s/%s, its node cordoned: %v; the run %q", s.State, s.Reason, c.cordoned["10.0.1.10"], rep.End)
	}
}

// The same with a worker held before its install that the owner
// upgraded by hand during the pause.
func TestAHeldMachineUpgradedByHandIsPassedAfterTheResume(t *testing.T) {
	{
		c := newCluster(1, 2)
		c.m("10.0.0.10").version = target
		c.m("10.0.1.10").version = target
		r := heldReq()
		r.Last = []MachineStep{
			{Machine: "10.0.0.10", ControlPlane: true, State: Done, FromVersion: from},
			{Machine: "10.0.1.10", State: Pending, Reason: ReasonDrainHeld, Holds: []Hold{held}},
			{Machine: "10.0.1.11", State: Pending},
		}
		reps := &reports{}
		on := State("")
		rep := engine(t, c, "10.0.0.10").Run(context.Background(), r, Control{Report: reps.add, Resume: func(context.Context) error {
			on = stepOf(reps.last(), "10.0.1.10").State
			return nil
		}})
		if on == AlreadyAt || rep.End != "" {
			t.Errorf("paused on a machine %q; ended %q %v", on, rep.End, states(rep))
		}
	}
}

// A machine its owner rebooted during a held pause, on the old version: its
// step begins again at the resume, so that a session that takes the run over
// after it was asked to reboot does not read that older boot as Talos's
// rollback (bootSeen).
func TestAHeldMachinesStepBeginsAgainAtTheResume(t *testing.T) {
	c := newCluster(1, 1)
	c.m("10.0.0.10").version = target
	r := heldReq()
	r.Last = heldAfterInstall()
	r.Last[1].Started = c.clock.Add(-3 * time.Hour)
	reps := &reports{}
	var resumed time.Time
	engine(t, c, "10.0.0.10").Run(context.Background(), r, Control{Report: func(rp Report) {
		if s := stepOf(rp, "10.0.1.10"); !resumed.IsZero() && s.State == Rebooting && s.Started.Before(resumed) {
			t.Errorf("rebooting, its step begun %v before the resume", resumed.Sub(s.Started))
		}
		reps.add(rp)
	}, Resume: func(context.Context) error {
		resumed = c.now()
		return nil
	}})
	if s := stepOf(reps.last(), "10.0.1.10"); resumed.IsZero() || s.State != Done {
		t.Fatalf("resumed at %v; the machine ended %s/%s", resumed, s.State, s.Reason)
	}
}

// A worker's held pause has no bound: the control planes' gates read
// before it may be days old at the resume. They are read again, and with a
// control plane sick the worker is neither drained nor rebooted.
func TestTheGatesAreReadAgainAfterAHeldPause(t *testing.T) {
	c := newCluster(3, 2)
	c.m("10.0.1.10").holds = []Hold{held}
	at := -1
	rep := engine(t, c, "10.0.1.11").Run(context.Background(), heldReq(), Control{Resume: func(context.Context) error {
		c.mu.Lock()
		defer c.mu.Unlock()
		at = len(c.writes)
		c.m("10.0.1.10").holds = nil
		c.m("10.0.0.11").sick, c.m("10.0.0.11").etcdSick = true, true
		return nil
	}})
	if at < 0 {
		t.Fatal("no pause")
	}
	for _, w := range c.writes[at:] {
		if k := kindOf(w); k == "install" || k == "cordon" || k == "reboot" {
			t.Errorf("after the resume, with a control plane and its etcd member down: %s (ended %q, %v)", w, rep.End, states(rep)["10.0.1.10"])
		}
	}
}

// deafNodes loses the answer of the first cordon: the API server took the
// patch, and the client's time ended.
type deafNodes struct{ fn }

func (n deafNodes) Cordon(ctx context.Context, m Machine) (bool, string, error) {
	_, _, _ = n.fn.Cordon(ctx, m)
	return false, "", errors.New("nodes: the Kubernetes API refused the change of the node")
}

// A cordon whose answer is lost leaves the node cordoned: the run gives
// it back, or says that it may stay cordoned.
func TestACordonWhoseAnswerWasLostIsSaid(t *testing.T) {
	c := newCluster(1, 1)
	var b bytes.Buffer
	var mu sync.Mutex
	rep := engine(t, c, "10.0.1.10", func(cfg *Config) {
		cfg.Nodes = deafNodes{fn{c}}
		cfg.Log = slog.New(slog.NewTextHandler(&lockedWriter{w: &b, mu: &mu}, nil))
	}).Run(context.Background(), req(), Control{})
	s := stepOf(rep, "10.0.0.10")
	if c.cordoned["10.0.0.10"] && !saysCordoned(logText(&b, &mu), "10.0.0.10") {
		t.Errorf("the node stays cordoned; the step says %s/%s and nothing says that it is cordoned:\n%s", s.State, s.Reason, logText(&b, &mu))
	}
}

// A tried change may be pending until its window and the wait for Talos's
// rollback are both over; no pause begins before that.
func TestATryIsOpenUntilItsRollbackWasWaitedFor(t *testing.T) {
	c := newCluster(1, 1)
	e := engine(t, c, "10.0.0.10")
	at := c.now()
	e.remember("10.0.1.10", &tried{field: "kubelet", at: at, window: time.Minute})
	for _, tc := range []struct {
		after time.Duration
		open  bool
	}{{0, true}, {time.Minute + e.cfg.RollbackWait, true}, {time.Minute + e.cfg.RollbackWait + time.Second, false}} {
		c.mu.Lock()
		c.clock = at.Add(tc.after)
		c.mu.Unlock()
		if got := e.tryOpen("10.0.1.10"); got != tc.open {
			t.Errorf("%v after the try it is open: %v", tc.after, got)
		}
	}
}

// A held machine on the target that the run did not reach after the
// resume, since it stopped at the one before, is said as the plan found it.
func TestAHeldMachineNotReachedIsOnTheTarget(t *testing.T) {
	c, r := twoHeld()
	rep := engine(t, c, "10.0.0.10").Run(context.Background(), r, Control{Resume: func(context.Context) error {
		c.mu.Lock()
		defer c.mu.Unlock()
		c.m("10.0.1.10").sick = true
		return nil
	}})
	if s := stepOf(rep, "10.0.1.10"); s.State != Failed || s.Reason != ReasonGates || rep.End == "" {
		t.Errorf("the sick machine ended %s/%s, the run %q", s.State, s.Reason, rep.End)
	}
	if s := stepOf(rep, "10.0.1.11"); s.State != AlreadyAt || s.Reason != "" {
		t.Errorf("the machine not reached ended %s/%s", s.State, s.Reason)
	}
}
