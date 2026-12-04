package upgrade

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/agent/observe"
)

// takeover is a request taken over with one worker reported rebooting
// since a step that began ten minutes ago, the control plane done.
func takeover(c *cluster) Request {
	c.m("10.0.0.10").version = target
	r := req()
	r.Last = []MachineStep{
		{Machine: "10.0.0.10", ControlPlane: true, State: Done, FromVersion: from},
		{Machine: "10.0.1.10", State: Rebooting, FromVersion: from, InstalledDigest: digest, Started: c.clock.Add(-10 * time.Minute)},
	}
	return r
}

// A takeover reports before it asks Proceed for anything.
func TestATakeoverReportsBeforeItProceeds(t *testing.T) {
	c := newCluster(1, 2)
	c.m("10.0.1.10").version = target
	var mu sync.Mutex
	reported, before := false, true
	engine(t, c, "10.0.1.11").Run(context.Background(), takeover(c), Control{
		Report: func(Report) { mu.Lock(); reported = true; mu.Unlock() },
		Proceed: func(context.Context) error {
			mu.Lock()
			before = before && reported
			mu.Unlock()
			return nil
		},
	})
	if !before {
		t.Error("Proceed was asked before the session's first report")
	}
}

// The wait for a reboot at a takeover: a machine that goes down and never
// answers again is not back (not "not rebooted"); a new boot ID ends the
// wait whatever the clocks say; so does the target.
func TestTheTakeoversWaitForTheBoot(t *testing.T) {
	for _, tc := range []struct {
		name  string
		after func(c *cluster, down *bool) // at the second sleep
		want  string
		end   End
	}{
		{"down and never back", func(_ *cluster, down *bool) { *down = true }, "failed/machineNotBack", EndMachineFailed},
		{"a new boot ID, the old version, a boot time the clocks put before the step", func(c *cluster, _ *bool) {
			c.m("10.0.1.10").boot++
		}, "rolledBackByTalos/rolledBackByTalos", EndRolledBack},
		{"the target, with a boot time the clocks put before the step", func(c *cluster, _ *bool) {
			c.m("10.0.1.10").version = target
		}, "done/", ""},
		{"still up on its old boot", func(*cluster, *bool) {}, "installedNotRebooted/rebootNotSeen", EndMachineFailed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newCluster(1, 2)
			down := false
			slept := 0
			e := engine(t, c, "10.0.1.11", func(cfg *Config) {
				cfg.Open = func(context.Context) (Talos, error) { return wholeDown{ft: ft{c}, node: "10.0.1.10", down: &down}, nil }
				cfg.Sleep = func(ctx context.Context, d time.Duration) error {
					if slept++; slept == 2 {
						c.mu.Lock()
						tc.after(c, &down)
						c.mu.Unlock()
					}
					return c.sleep(ctx, d)
				}
			})
			rep := e.Run(context.Background(), takeover(c), Control{})
			if got := states(rep)["10.0.1.10"]; got != tc.want || rep.End != tc.end {
				t.Errorf("%s, ended %q; want %s, %q", got, rep.End, tc.want, tc.end)
			}
		})
	}
}

// wholeDown fails every read of one machine while down is set.
type wholeDown struct {
	ft
	node string
	down *bool
}

func (w wholeDown) is(node string) bool {
	w.c.mu.Lock()
	defer w.c.mu.Unlock()
	return node == w.node && *w.down
}

func (w wholeDown) Version(ctx context.Context, node string) (observe.Version, error) {
	if w.is(node) {
		return observe.Version{}, errFake
	}
	return w.ft.Version(ctx, node)
}

func (w wholeDown) BootID(ctx context.Context, node string) (string, error) {
	if w.is(node) {
		return "", errFake
	}
	return w.ft.BootID(ctx, node)
}

func (w wholeDown) BootTime(ctx context.Context, node string) (time.Time, error) {
	if w.is(node) {
		return time.Time{}, errFake
	}
	return w.ft.BootTime(ctx, node)
}

// A call-off is heard while a takeover waits for a machine's boot.
func TestAStopDuringTheTakeoversWait(t *testing.T) {
	c := newCluster(1, 2)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	slept := 0
	e := engine(t, c, "10.0.1.11", func(cfg *Config) {
		cfg.Sleep = func(sctx context.Context, d time.Duration) error {
			if slept++; slept == 2 {
				cancel()
			}
			return c.sleep(sctx, d)
		}
	})
	rep := e.Run(ctx, takeover(c), Control{})
	if got := states(rep)["10.0.1.10"]; got != "failed/canceled" || rep.End != EndCanceled || slept > 3 {
		t.Errorf("%s, ended %q after %d sleeps", got, rep.End, slept)
	}
}

// A worker found at the target when its install begins is not the first
// worker: the next one still goes alone, and the pause comes after it.
func TestAWorkerAtTheTargetIsNotTheFirstWorker(t *testing.T) {
	c := newCluster(1, 4)
	r := req()
	r.PauseAfterFirstWorker = true
	r.BatchCount = 3
	n := 0
	installsAtPause := -1
	rep := engine(t, c, "10.0.0.10").Run(context.Background(), r, Control{
		Proceed: func(context.Context) error {
			if n++; n == 1 {
				c.mu.Lock()
				c.m("10.0.1.10").version = target
				c.mu.Unlock()
			}
			return nil
		},
		Resume: func(context.Context) error { installsAtPause = len(c.written("install")); return nil },
	})
	if rep.End != "" || states(rep)["10.0.1.10"] != "alreadyAt/" || installsAtPause != 1 {
		t.Errorf("ended %q, %v; installs at the pause %d, want 1 (the next worker, alone)", rep.End, states(rep), installsAtPause)
	}
}

// expiring is a client that stops answering once the clock passed its
// credential's end.
type expiring struct {
	ft
	until time.Time
}

func (x expiring) ok() bool { return x.c.now().Before(x.until) }

func (x expiring) KubeletImage(ctx context.Context, node string) (string, error) {
	if !x.ok() {
		return "", errFake
	}
	return x.ft.KubeletImage(ctx, node)
}

func (x expiring) Version(ctx context.Context, node string) (observe.Version, error) {
	if !x.ok() {
		return observe.Version{}, errFake
	}
	return x.ft.Version(ctx, node)
}

// The plan reads through a client opened after the takeover's wait, not
// the one opened before it, whose credential may have ended meanwhile.
func TestThePlanOpensItsOwnClient(t *testing.T) {
	c := newCluster(1, 2)
	c.m("10.0.1.10").version = target
	r := takeover(c)
	r.Last[1].State = Checking
	slept := 0
	e := engine(t, c, "10.0.1.11", func(cfg *Config) {
		cfg.Open = func(context.Context) (Talos, error) {
			return expiring{ft: ft{c}, until: c.now().Add(time.Minute)}, nil
		}
		cfg.Sleep = func(ctx context.Context, d time.Duration) error { slept++; return c.sleep(ctx, d+time.Minute) }
	})
	rep := e.Run(context.Background(), r, Control{})
	if rep.End != "" || slept == 0 {
		t.Errorf("ended %q, %q after %d sleeps: %v", rep.End, rep.Refused, slept, states(rep))
	}
}
