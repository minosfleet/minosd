package upgrade

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/link/linkclient"
)

// One missed read of a health gate does not stop an upgrade half-way: the
// gate is read again within the settling time and the run goes on. Before
// the first machine, before a batch of workers, and at both looks before a
// control plane's reboot.
func TestOneMissedGateDoesNotStopTheUpgrade(t *testing.T) {
	missed := func(c *cluster) { c.m("10.0.0.11").sickReads = 1 }
	for _, tc := range []struct {
		name string
		arm  func(c *cluster) Control
	}{
		{"before the first control plane", func(c *cluster) Control { missed(c); return Control{} }},
		{"at the second machine's turn", func(c *cluster) Control {
			n := 0
			return Control{Proceed: func(context.Context) error {
				if n++; n == 2 {
					c.mu.Lock()
					defer c.mu.Unlock()
					missed(c)
				}
				return nil
			}}
		}},
		{"right before the reboot", func(c *cluster) Control {
			var once sync.Once
			return Control{Taken: takenLog(c, func() error { once.Do(func() { missed(c) }); return nil })}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newCluster(3, 1)
			rep := engine(t, c, "10.0.1.10").Run(context.Background(), req(), tc.arm(c))
			for addr, s := range states(rep) {
				if s != "done/" {
					t.Errorf("%s: %s", addr, s)
				}
			}
			if rep.End != "" {
				t.Errorf("ended %q", rep.End)
			}
			for _, m := range rep.Machines {
				if m.Gate != "" || m.GateMachine != "" {
					t.Errorf("%s ended done and names a gate: %s of %s", m.Machine, m.Gate, m.GateMachine)
				}
			}
			if left := c.m("10.0.0.11").sickReads; left != 0 {
				t.Errorf("the failing read was never taken: %d left", left)
			}
		})
	}
}

// A gate that does not pass for the whole settling time stops the run
// within it, and the machine names the gate and the machine it read.
func TestALastingGateStopsTheUpgradeAndIsNamed(t *testing.T) {
	c := newCluster(3, 1)
	c.m("10.0.0.11").sick = true
	began := c.now()
	rep := engine(t, c, "10.0.1.10").Run(context.Background(), req(), Control{})
	if took := c.now().Sub(began); took < DefaultSettle-2*DefaultPoll || took > DefaultSettle {
		t.Errorf("the gate waited %s, want within %s and close to it", took, DefaultSettle)
	}
	m := stepOf(rep, "10.0.0.10")
	if rep.End != EndGateFailed || m.State != Skipped || m.Reason != ReasonNotHealthy || m.Gate != gateNodeReady || m.GateMachine != "10.0.0.11" {
		t.Errorf("ended %q: %+v", rep.End, m)
	}
	if len(c.writes) != 0 {
		t.Errorf("wrote %v", c.writes)
	}
	if l := stepOfLink(ProgressOf("ur-1", rep), "10.0.0.10"); l.Gate != "kubeletNotReady" || l.GateMachine != "10.0.0.11" {
		t.Errorf("on the link: %+v", l)
	}

	// An etcd member without a leader: the member, not the machine asked.
	c = newCluster(3, 1)
	c.m("10.0.0.12").etcdSick = true
	rep = engine(t, c, "10.0.1.10").Run(context.Background(), req(), Control{})
	if m := stepOf(rep, "10.0.0.10"); m.Reason != ReasonEtcd || m.Gate != gateEtcdMember || m.GateMachine != "10.0.0.12" {
		t.Errorf("etcd: %+v", m)
	}

	// At the look right before a control plane's reboot.
	c = newCluster(3, 1)
	var once sync.Once
	rep = engine(t, c, "10.0.1.10").Run(context.Background(), req(), Control{Taken: takenLog(c, func() error {
		once.Do(func() { c.m("10.0.0.11").sick = true })
		return nil
	})})
	if m := stepOf(rep, "10.0.0.10"); m.State != InstalledNotRebooted || m.Reason != ReasonNotHealthy || m.Gate != gateNodeReady || m.GateMachine != "10.0.0.11" {
		t.Errorf("before the reboot: %+v", m)
	}

	// The machine's own gates after its reboot.
	c = newCluster(1, 1)
	c.m("10.0.0.10").sickAfter = true
	rep = engine(t, c, "10.0.1.10").Run(context.Background(), req(), Control{})
	if m := stepOf(rep, "10.0.0.10"); m.State != Failed || m.Reason != ReasonGates || m.Gate != gateNodeReady || m.GateMachine != "10.0.0.10" {
		t.Errorf("after the reboot: %+v", m)
	}
}

// After a missed read one good read is not enough: a control plane that
// passes every other read never passes Stable reads in a row, and the one
// about to reboot is not rebooted beside it.
func TestAFlappingGateHoldsTheReboot(t *testing.T) {
	c := newCluster(3, 1)
	var once sync.Once
	rep := engine(t, c, "10.0.1.10").Run(context.Background(), req(), Control{Taken: takenLog(c, func() error {
		once.Do(func() { c.m("10.0.0.11").flaps = true })
		return nil
	})})
	if m := stepOf(rep, "10.0.0.10"); rep.End != EndGateFailed || m.State != InstalledNotRebooted || len(c.written("reboot")) != 0 {
		t.Errorf("ended %q: %+v, rebooted %v", rep.End, m, c.written("reboot"))
	}
}

// A run called off while a gate is read again ends at once, canceled, and
// names no gate.
func TestACallOffEndsTheWaitForAGate(t *testing.T) {
	c := newCluster(3, 1)
	c.m("10.0.0.11").sick = true
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	began := c.now()
	rep := engine(t, c, "10.0.1.10", func(cfg *Config) {
		cfg.Sleep = func(ctx context.Context, d time.Duration) error { cancel(); return c.sleep(ctx, d) }
	}).Run(ctx, req(), Control{})
	m := stepOf(rep, "10.0.0.10")
	if m.State != Skipped || m.Reason != ReasonCanceled || m.Gate != "" || m.GateMachine != "" {
		t.Errorf("%+v", m)
	}
	if took := c.now().Sub(began); took > DefaultPoll {
		t.Errorf("the call-off took %s", took)
	}
}

// After a wait the run's term is asked again: a run whose term ended
// meanwhile begins nothing.
func TestAWaitForAGateAsksTheTermAgain(t *testing.T) {
	c := newCluster(3, 1)
	c.m("10.0.0.11").sickReads = 1
	n := 0
	rep := engine(t, c, "10.0.1.10").Run(context.Background(), req(), Control{Proceed: func(context.Context) error {
		if n++; n == 2 {
			return context.Canceled
		}
		return nil
	}})
	if len(c.writes) != 0 || stepOf(rep, "10.0.0.10").State != Skipped {
		t.Errorf("wrote %v after the term ended: %v", c.writes, states(rep))
	}
}

// The read of the kubelet's heartbeat before its try may miss once.
func TestOneMissedReadOfTheKubeletDoesNotStopTheUpgrade(t *testing.T) {
	c := newKubeCluster(1, 1, k8sFrom)
	c.m("10.0.1.10").mute = 1
	rep := kubeEngine(t, c, "10.0.0.10").Run(context.Background(), kreq(k8sTo), Control{})
	if rep.End != "" || states(rep)["10.0.1.10"] != "done/" {
		t.Errorf("ended %q: %v", rep.End, states(rep))
	}
	c = newKubeCluster(1, 1, k8sFrom)
	c.m("10.0.1.10").mute = 1 << 20
	rep = kubeEngine(t, c, "10.0.0.10").Run(context.Background(), kreq(k8sTo), Control{})
	if m := stepOf(rep, "10.0.1.10"); m.State != Failed || m.Reason != ReasonNotHealthy || m.Gate != gateAPIRefused {
		t.Errorf("%+v", m)
	}
}

// The gates read again after a pause for a held drain settle the same way:
// one missed read goes on, a lasting one ends the held machine with its
// gate named, and the run's term is asked again after a wait.
func TestTheGatesAfterAHeldPauseSettle(t *testing.T) {
	run := func(after func(c *cluster), refuse bool) (*cluster, Report) {
		c := newCluster(1, 1)
		c.m("10.0.1.10").holds = []Hold{held}
		p, resumed := &pick{}, false
		rep := engine(t, c, "10.0.0.10").Run(context.Background(), heldReq(), Control{Picks: p.read,
			Proceed: func(context.Context) error {
				if resumed && refuse && c.m("10.0.0.10").sickReads == 0 {
					return context.Canceled
				}
				return nil
			},
			Resume: func(context.Context) error {
				p.uids = []PodPick{{Namespace: held.Namespace, Name: held.Name, UID: held.UID}}
				c.mu.Lock()
				defer c.mu.Unlock()
				after(c)
				resumed = true
				return nil
			}})
		return c, rep
	}
	once := func(c *cluster) { c.m("10.0.0.10").sickReads = 1 }
	c, rep := run(once, false)
	if rep.End != "" || states(rep)["10.0.1.10"] != "done/" || c.m("10.0.0.10").sickReads != 0 {
		t.Errorf("one missed read: ended %q, %v", rep.End, states(rep))
	}
	_, rep = run(func(c *cluster) { c.m("10.0.0.10").sick = true }, false)
	if m := stepOf(rep, "10.0.1.10"); rep.End != EndGateFailed || m.Reason != ReasonNotHealthy || m.Gate != gateNodeReady || m.GateMachine != "10.0.0.10" {
		t.Errorf("a lasting one: ended %q, %+v", rep.End, m)
	}
	c, rep = run(once, true)
	if m := stepOf(rep, "10.0.1.10"); m.State == Done || m.Reason != ReasonCanceled || m.Gate != "" || len(c.kindsOf("10.0.1.10")) != 0 {
		t.Errorf("the term ended in the wait: %+v, wrote %v", m, c.kindsOf("10.0.1.10"))
	}
}

// The gates are read once more after the term was asked again: what turned
// sick while the hub was asked stops the machine, before the first one and
// after a pause for a held drain alike.
func TestTheGatesAreReadAfterTheTerm(t *testing.T) {
	c := newCluster(3, 1)
	c.m("10.0.0.11").sickReads = 1
	n := 0
	rep := engine(t, c, "10.0.1.10").Run(context.Background(), req(), Control{Proceed: func(context.Context) error {
		if n++; n == 2 {
			c.mu.Lock()
			defer c.mu.Unlock()
			c.m("10.0.0.11").sick = true
		}
		return nil
	}})
	if m := stepOf(rep, "10.0.0.10"); m.State != Skipped || m.Reason != ReasonNotHealthy || m.Gate != gateNodeReady || len(c.writes) != 0 {
		t.Errorf("before the first machine: %+v, wrote %v", m, c.writes)
	}

	c = newCluster(1, 1)
	c.m("10.0.1.10").holds = []Hold{held}
	p, resumed := &pick{}, false
	rep = engine(t, c, "10.0.0.10").Run(context.Background(), heldReq(), Control{Picks: p.read,
		Proceed: func(context.Context) error {
			c.mu.Lock()
			defer c.mu.Unlock()
			if m := c.m("10.0.0.10"); resumed && m.sickReads == 0 {
				m.sick = true
			}
			return nil
		},
		Resume: func(context.Context) error {
			p.uids = []PodPick{{Namespace: held.Namespace, Name: held.Name, UID: held.UID}}
			c.mu.Lock()
			defer c.mu.Unlock()
			c.m("10.0.0.10").sickReads = 1
			resumed = true
			return nil
		}})
	if m := stepOf(rep, "10.0.1.10"); m.Reason != ReasonNotHealthy || m.Gate != gateNodeReady || m.GateMachine != "10.0.0.10" || len(c.kindsOf("10.0.1.10")) != 0 {
		t.Errorf("after a held pause: %+v, wrote %v", m, c.kindsOf("10.0.1.10"))
	}
}

// A session that is not the run's any more stops waiting for a gate at
// once, says the call-off and names no gate: before the first machine,
// before a control plane's reboot, and after it.
func TestALostSessionEndsTheWaitForAGate(t *testing.T) {
	for _, tc := range []struct {
		name string
		sick func(c *cluster) Control
		want State
	}{
		{"before the first machine", func(c *cluster) Control { c.m("10.0.0.11").sick = true; return Control{} }, Skipped},
		{"before the reboot", func(c *cluster) Control {
			var once sync.Once
			return Control{Taken: takenLog(c, func() error { once.Do(func() { c.m("10.0.0.11").sick = true }); return nil })}
		}, InstalledNotRebooted},
		{"after the reboot", func(c *cluster) Control { c.m("10.0.0.10").sickAfter = true; return Control{} }, Failed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newCluster(3, 1)
			ctl := tc.sick(c)
			var lost atomic.Bool
			ctl.Live = func() bool { return !lost.Load() }
			waits := 0
			rep := engine(t, c, "10.0.1.10", func(cfg *Config) {
				cfg.Sleep = func(ctx context.Context, d time.Duration) error {
					c.mu.Lock()
					sick := c.m("10.0.0.11").sick || (c.m("10.0.0.10").sickAfter && c.m("10.0.0.10").boot > 1)
					c.mu.Unlock()
					if sick {
						waits++
						lost.Store(true)
					}
					return c.sleep(ctx, d)
				}
			}).Run(context.Background(), req(), ctl)
			m := stepOf(rep, "10.0.0.10")
			if m.State != tc.want || m.Reason != ReasonCanceled || m.Gate != "" || m.GateMachine != "" {
				t.Errorf("%+v", m)
			}
			if tc.want != Failed && waits != 1 {
				t.Errorf("waited %d times after the session was lost", waits-1)
			}
		})
	}
}

// The gate that stopped a machine stays said when another session takes the
// run over.
func TestATakeoverKeepsTheGateOfAStoppedMachine(t *testing.T) {
	c := newCluster(1, 2)
	r := req()
	r.Last = []MachineStep{
		{Machine: "10.0.0.10", ControlPlane: true, State: Done, FromVersion: from},
		{Machine: "10.0.1.10", State: Failed, Reason: ReasonGates, FromVersion: from, Gate: gateNodeReady, GateMachine: "10.0.1.10"},
		{Machine: "10.0.1.11", State: Pending},
	}
	c.m("10.0.0.10").version = r.ToVersion
	rep := engine(t, c, "10.0.1.11").Run(context.Background(), r, Control{})
	if m := stepOf(rep, "10.0.1.10"); m.State != Failed || m.Gate != gateNodeReady || m.GateMachine != "10.0.1.10" {
		t.Errorf("%+v", m)
	}
	// And it crosses the link's offer.
	o := linkclient.UpgradeOffer{Takeover: true, Last: []linkclient.UpgradeMachineStep{{Machine: "10.0.1.10", State: "failed", Gate: gateNodeReady, GateMachine: "10.0.1.10"}}}
	if l := RequestOf(o).Last; len(l) != 1 || l[0].Gate != gateNodeReady || l[0].GateMachine != "10.0.1.10" {
		t.Errorf("of the offer: %+v", l)
	}
}
