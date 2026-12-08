package upgrade

import (
	"context"
	"errors"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// takenLog is a Control.Taken that writes, into the cluster's log of
// writes, that the report of a machine rebooting was taken: a reboot of a
// machine must follow its own "taken" in that log.
func takenLog(c *cluster, answer func() error) func(context.Context) error {
	return func(context.Context) error {
		c.mu.Lock()
		defer c.mu.Unlock()
		// In a request with a drain, Taken is asked before each cordon too:
		// the wait before a reboot is the one that follows a cordon. The
		// wait before a cordon is logged on its own and always answered.
		last := ""
		for _, w := range c.writes {
			if k := kindOf(w); k == "cordon" || k == "taken" || k == "taken-cordon" {
				last = k
			}
		}
		if last != "cordon" {
			c.write("taken-cordon -")
			return nil
		}
		c.write("taken -")
		if answer != nil {
			return answer()
		}
		return nil
	}
}

// Every machine is asked to reboot only after a report that says it
// reboots was taken: the agent's own machine, whose reboot ends the
// agent's pod, and every other, so that no reboot happens while what the
// hub holds says less.
func TestEveryRebootWaitsForItsReportToBeTaken(t *testing.T) {
	c := newCluster(3, 3)
	own := "10.0.0.11" // a control plane: last of all
	var mu sync.Mutex
	var rebootingSeen []string
	r := &reports{}
	ctl := Control{
		Report: func(rep Report) {
			r.add(rep)
			mu.Lock()
			defer mu.Unlock()
			for _, m := range rep.Machines {
				if m.State == Rebooting && !slices.Contains(rebootingSeen, m.Machine) {
					rebootingSeen = append(rebootingSeen, m.Machine)
				}
			}
		},
		Taken: takenLog(c, nil),
	}
	rep := engine(t, c, own).Run(context.Background(), req(), ctl)
	if rep.End != "" {
		t.Fatalf("the run ended %q: %v", rep.End, states(rep))
	}
	reboots := c.written("reboot")
	if len(reboots) != 6 || reboots[5] != own {
		t.Fatalf("reboots: %v", reboots)
	}
	// In the log of writes, every reboot follows a "taken" that came after
	// the machine before it was rebooted.
	pending := 0
	for _, w := range c.writes {
		switch kindOf(w) {
		case "taken":
			pending++
		case "reboot":
			if pending == 0 {
				t.Errorf("a reboot without a taken report before it: %v", c.writes)
			}
			pending = 0
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if len(rebootingSeen) != 6 {
		t.Errorf("machines reported rebooting: %v", rebootingSeen)
	}
}

// A report of rebooting that is not taken (the hub cannot follow, or its
// answer is a stop) leaves the machine not rebooted: installed and not
// rebooted, its node given back, the run stopped there.
func TestARebootWhoseReportIsNotTakenIsNotAsked(t *testing.T) {
	for name, answer := range map[string]func() error{
		"refused":  func() error { return errors.New("the run was called off") },
		"canceled": func() error { return context.Canceled },
	} {
		t.Run(name, func(t *testing.T) {
			c := newCluster(1, 2)
			own := "10.0.1.11"
			rep := engine(t, c, own).Run(context.Background(), req(), Control{Taken: takenLog(c, answer)})
			if got := c.written("reboot"); len(got) != 0 {
				t.Fatalf("rebooted: %v", got)
			}
			if got := states(rep)["10.0.0.10"]; got != "installedNotRebooted/canceled" {
				t.Errorf("the control plane: %s", got)
			}
			// The cordon was the run's, and the machine did not reboot: its
			// node is given back.
			eq(t, "uncordoned", c.written("uncordon"), []string{"10.0.0.10"})
			if rep.End != EndCanceled {
				t.Errorf("the run ended %q", rep.End)
			}
		})
	}
}

// A call-off that lands while the report of rebooting waits to be taken
// is read again right before the reboot: no reboot.
func TestACallOffRightBeforeTheRebootIsHeard(t *testing.T) {
	c := newCluster(1, 1)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ctl := Control{Taken: func(context.Context) error {
		// The report of rebooting taken (the wait before the cordon passes),
		// and the run called off at once after.
		if len(c.written("cordon")) > 0 {
			cancel()
		}
		return nil
	}}
	rep := engine(t, c, "10.0.1.10").Run(ctx, req(), ctl)
	if got := c.written("reboot"); len(got) != 0 {
		t.Fatalf("rebooted after a call-off: %v", got)
	}
	if got := states(rep)["10.0.0.10"]; got != "installedNotRebooted/canceled" {
		t.Errorf("the control plane: %s", got)
	}
}

// A refused reboot is asked once more, but not after a call-off.
func TestARefusedRebootIsNotAskedAgainAfterACallOff(t *testing.T) {
	c := newCluster(1, 1)
	c.m("10.0.0.10").rebootFails = 1
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	e := engine(t, c, "10.0.1.10", func(cfg *Config) {
		cfg.BootWait = time.Minute
		// The call-off lands with the first, refused, reboot.
		open := cfg.Open
		cfg.Open = func(ctx context.Context) (Talos, error) {
			c.mu.Lock()
			n := len(c.writes)
			rebooted := n > 0 && kindOf(c.writes[n-1]) == "reboot"
			c.mu.Unlock()
			if rebooted {
				cancel()
			}
			return open(ctx)
		}
	})
	e.Run(ctx, req(), Control{})
	if got := c.written("reboot"); len(got) != 1 {
		t.Fatalf("reboots asked: %v", got)
	}
}

// The fence ends what the run otherwise takes to its end: after it, no
// call that changes a machine or a node begins: no reboot, no uncordon,
// no give-back.
func TestNothingChangesAfterTheFence(t *testing.T) {
	t.Run("while the report of rebooting waits", func(t *testing.T) {
		c := newCluster(1, 1)
		fence, cut := context.WithCancel(context.Background())
		ctx, cancel := context.WithCancel(fence)
		defer cancel()
		ctl := Control{Fence: fence, Taken: takenLog(c, func() error {
			cut()
			return errors.New("fenced")
		})}
		engine(t, c, "10.0.1.10").Run(ctx, req(), ctl)
		if got := c.written("cordon"); len(got) != 1 {
			t.Fatalf("the fence was not cut after the cordon: cordons %v", got)
		}
		if got := c.written("reboot"); len(got) != 0 {
			t.Errorf("rebooted after the fence: %v", got)
		}
		// The node stays cordoned: the session that takes the run over
		// reads the cordon as the request's from the report.
		if got := c.written("uncordon"); len(got) != 0 {
			t.Errorf("uncordoned after the fence: %v", got)
		}
	})
	t.Run("while the gates are waited for after the reboot", func(t *testing.T) {
		c := newCluster(1, 1)
		c.m("10.0.0.10").sickAfter = true
		fence, cut := context.WithCancel(context.Background())
		ctx, cancel := context.WithCancel(fence)
		defer cancel()
		e := engine(t, c, "10.0.1.10", func(cfg *Config) {
			sleep := cfg.Sleep
			cfg.Sleep = func(ctx context.Context, d time.Duration) error {
				c.mu.Lock()
				rebooted := slices.ContainsFunc(c.writes, func(w string) bool { return kindOf(w) == "reboot" })
				c.mu.Unlock()
				if rebooted {
					cut()
				}
				return sleep(ctx, d)
			}
		})
		rep := e.Run(ctx, req(), Control{Fence: fence})
		if got := c.written("reboot"); len(got) != 1 {
			t.Fatalf("reboots: %v", got)
		}
		if got := c.written("uncordon"); len(got) != 0 {
			t.Errorf("uncordoned after the fence: %v", got)
		}
		if got := states(rep)["10.0.0.10"]; got != "failed/canceled" {
			t.Errorf("the control plane: %s", got)
		}
	})
	t.Run("between the pull and the install", func(t *testing.T) {
		c := newCluster(1, 1)
		fence, cut := context.WithCancel(context.Background())
		ctx, cancel := context.WithCancel(fence)
		defer cancel()
		e := engine(t, c, "10.0.1.10", func(cfg *Config) {
			open := cfg.Open
			cfg.Open = func(ctx context.Context) (Talos, error) { return pullCuts{ft: ft{c}, cut: cut}, nil }
			_ = open
		})
		rep := e.Run(ctx, req(), Control{Fence: fence})
		if got := c.written("install"); len(got) != 0 {
			t.Errorf("installed after the fence: %v", got)
		}
		if got := states(rep)["10.0.0.10"]; got != "skipped/canceled" {
			t.Errorf("the control plane: %s", got)
		}
	})
}

// pullCuts is the fake Talos API whose pull ends the fence.
type pullCuts struct {
	ft
	cut func()
}

func (p pullCuts) Pull(ctx context.Context, node, ref string, cri bool) error {
	err := p.ft.Pull(ctx, node, ref, cri)
	p.cut()
	return err
}

// A machine whose node is the cluster's only one that takes pods is
// neither cordoned nor drained, and says so; one where that cannot be read
// is not rebooted.
func TestTheOnlyNodeIsNotDrained(t *testing.T) {
	c := newCluster(1, 0)
	c.alone = map[string]bool{"10.0.0.10": true}
	rep := engine(t, c, "10.0.0.10").Run(context.Background(), req(), Control{})
	if rep.End != "" || states(rep)["10.0.0.10"] != "done/notDrainedOnlyNode" {
		t.Fatalf("the one node: %q %v", rep.End, states(rep))
	}
	if got := append(c.written("cordon"), c.written("drain")...); len(got) != 0 {
		t.Errorf("the only node was cordoned or drained: %v", got)
	}
	if got := c.written("reboot"); len(got) != 1 {
		t.Errorf("reboots: %v", got)
	}

	c = newCluster(1, 0)
	c.aloneFails = true
	rep = engine(t, c, "10.0.0.10").Run(context.Background(), req(), Control{})
	if got := states(rep)["10.0.0.10"]; got != "installedNotRebooted/cordonFailed" {
		t.Errorf("unread: %s", got)
	}
	if got := append(c.written("cordon"), c.written("reboot")...); len(got) != 0 {
		t.Errorf("a machine whose node could not be read was cordoned or rebooted: %v", got)
	}
}

// Live is read before every change: a deadline passed by the clock ends
// the run's changes, also before the fence's timer cut it.
func TestLiveIsReadBeforeEveryChange(t *testing.T) {
	c := newCluster(1, 1)
	var live atomic.Bool
	live.Store(true)
	ctl := Control{Live: live.Load, Taken: takenLog(c, func() error { live.Store(false); return nil })}
	engine(t, c, "10.0.1.10").Run(context.Background(), req(), ctl)
	if got := c.written("cordon"); len(got) != 1 {
		t.Fatalf("the deadline passed before the cordon: cordons %v", got)
	}
	if got := c.written("reboot"); len(got) != 0 {
		t.Errorf("rebooted past the deadline: %v", got)
	}
	if got := c.written("uncordon"); len(got) != 0 {
		t.Errorf("uncordoned past the deadline: %v", got)
	}
}

// A reboot that could not be asked (the Talos API did not open) leaves the
// machine as it was: its node is given back. The first opening after the
// report was taken is the control plane's gates, read again; the two
// after it are the reboot's.
func TestARebootNeverAskedGivesTheNodeBack(t *testing.T) {
	c := newCluster(1, 1)
	opens := 0
	e := engine(t, c, "10.0.1.10", func(cfg *Config) {
		open := cfg.Open
		cfg.Open = func(ctx context.Context) (Talos, error) {
			c.mu.Lock()
			rebooting := false
			for _, w := range c.writes {
				rebooting = rebooting || kindOf(w) == "taken"
			}
			c.mu.Unlock()
			if rebooting {
				opens++
				if opens > 1 {
					return nil, errFake
				}
			}
			return open(ctx)
		}
	})
	rep := e.Run(context.Background(), req(), Control{Taken: takenLog(c, nil)})
	if got := states(rep)["10.0.0.10"]; got != "installedNotRebooted/rebootNotSeen" {
		t.Errorf("the control plane: %s", got)
	}
	eq(t, "uncordoned", c.written("uncordon"), []string{"10.0.0.10"})
	if opens != 3 {
		t.Errorf("the Talos API was opened %d times after the report was taken, want 3 (the gates, two reboot tries)", opens)
	}
}
