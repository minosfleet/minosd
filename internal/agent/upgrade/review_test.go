package upgrade

import (
	"context"
	"errors"
	"net/netip"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/agent/observe"
)

// hookNodes is the fake nodes with a hook after each drain.
type hookNodes struct {
	fn
	onDrain func(m Machine)
}

func (h hookNodes) Drain(ctx context.Context, m Machine, d time.Duration, w DrainWait) error {
	if err := h.fn.Drain(ctx, m, d, w); err != nil {
		return err
	}
	if h.onDrain != nil {
		h.onDrain(m)
	}
	return nil
}

// A control plane is rebooted only on an etcd and control planes that hold
// right before its reboot: one that falls ill while it is drained stops
// it installed and not rebooted.
func TestTheGateRightBeforeAControlPlanesReboot(t *testing.T) {
	for _, tc := range []struct {
		name string
		ill  func(m *fm)
		want string
	}{
		{"another member without a leader", func(m *fm) { m.etcdSick = true }, "installedNotRebooted/etcdUnhealthy"},
		{"another control plane not ready", func(m *fm) { m.sick = true }, "installedNotRebooted/notHealthyBefore"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newCluster(3, 1)
			e := engine(t, c, "10.0.1.10", func(cfg *Config) {
				cfg.Nodes = hookNodes{fn: fn{c}, onDrain: func(m Machine) {
					if m.Address == "10.0.0.10" {
						c.mu.Lock()
						tc.ill(c.m("10.0.0.11"))
						c.mu.Unlock()
					}
				}}
			})
			rep := e.Run(context.Background(), req(), Control{})
			if got := states(rep)["10.0.0.10"]; got != tc.want || rep.End != EndGateFailed || len(c.written("reboot")) != 0 {
				t.Errorf("the control plane: %s, ended %q, reboots %v", got, rep.End, c.written("reboot"))
			}
		})
	}
}

// The version is read again before the pull: a machine that reached the
// target meanwhile is passed; one whose version changed otherwise is not
// installed, and the run stops.
func TestTheVersionIsReadAgainBeforeThePull(t *testing.T) {
	for _, tc := range []struct {
		to, want string
		end      End
	}{
		{"v1.14.100", "skipped/versionChanged", EndMachineFailed},
		{target, "alreadyAt/", ""},
	} {
		c := newCluster(1, 3)
		r := req()
		r.PauseAfterFirstWorker = true
		rep := engine(t, c, "10.0.0.10").Run(context.Background(), r, Control{Resume: func(context.Context) error {
			c.mu.Lock()
			c.m("10.0.1.11").version = tc.to
			c.mu.Unlock()
			return nil
		}})
		if got := states(rep)["10.0.1.11"]; got != tc.want || rep.End != tc.end || slices.Contains(c.written("install"), "10.0.1.11") {
			t.Errorf("bumped to %s: %s, ended %q, installs %v", tc.to, got, rep.End, c.written("install"))
		}
	}
}

// A machine reported rebooting that has not gone down yet, then boots the
// target: waited for, checked, done; nothing else is installed on it.
func TestATakeoverWaitsForTheRebootAsked(t *testing.T) {
	c := newCluster(1, 2)
	c.m("10.0.0.10").version = target
	began := c.clock.Add(-10 * time.Minute)
	slept := 0
	e := engine(t, c, "10.0.1.11", func(cfg *Config) {
		cfg.Sleep = func(ctx context.Context, d time.Duration) error {
			if slept++; slept == 3 {
				c.mu.Lock()
				m := c.m("10.0.1.10")
				m.version, m.boot, m.bootAt = target, 2, c.clock
				c.mu.Unlock()
			}
			return c.sleep(ctx, d)
		}
	})
	r := req()
	r.Last = []MachineStep{
		{Machine: "10.0.0.10", ControlPlane: true, State: Done, FromVersion: from},
		{Machine: "10.0.1.10", State: Rebooting, Reason: ReasonCordonedByRun, FromVersion: from, InstalledDigest: digest, Started: began, NodeUID: c.m("10.0.1.10").uid()},
	}
	c.cordoned["10.0.1.10"] = true
	rep := e.Run(context.Background(), r, Control{})
	if got := states(rep)["10.0.1.10"]; got != "done/" || rep.End != "" || slices.Contains(c.written("install"), "10.0.1.10") || c.cordoned["10.0.1.10"] {
		t.Errorf("%s, ended %q, installs %v, cordoned %v", got, rep.End, c.written("install"), c.cordoned["10.0.1.10"])
	}
}

// downTalos fails every read of one machine while down is set.
type downTalos struct {
	ft
	node string
	down *bool
}

func (d downTalos) isDown(node string) bool {
	d.c.mu.Lock()
	defer d.c.mu.Unlock()
	return node == d.node && *d.down
}

func (d downTalos) Version(ctx context.Context, node string) (observe.Version, error) {
	if d.isDown(node) {
		return observe.Version{}, errFake
	}
	return d.ft.Version(ctx, node)
}

func (d downTalos) StaticPodStatuses(ctx context.Context, node string) ([]observe.StaticPodStatus, error) {
	if d.isDown(node) {
		return nil, errFake
	}
	return d.ft.StaticPodStatuses(ctx, node)
}

// A control plane still booting at a takeover is judged before the plan,
// which then reads it up: the plan does not refuse for it.
func TestAControlPlaneBootingAtATakeoverIsJudgedFirst(t *testing.T) {
	c := newCluster(3, 2)
	c.m("10.0.0.10").version, c.m("10.0.0.11").version = target, target
	c.cordoned["10.0.0.11"] = true
	down := true
	slept := 0
	e := engine(t, c, "10.0.1.11", func(cfg *Config) {
		cfg.Open = func(context.Context) (Talos, error) { return downTalos{ft: ft{c}, node: "10.0.0.11", down: &down}, nil }
		cfg.Sleep = func(ctx context.Context, d time.Duration) error {
			if slept++; slept == 4 {
				c.mu.Lock()
				down = false
				c.mu.Unlock()
			}
			return c.sleep(ctx, d)
		}
	})
	r := req()
	r.Last = []MachineStep{
		{Machine: "10.0.0.10", ControlPlane: true, State: Done, FromVersion: from},
		{Machine: "10.0.0.11", ControlPlane: true, State: Rebooting, Reason: ReasonCordonedByRun, FromVersion: from, InstalledDigest: digest, Started: c.clock.Add(-5 * time.Minute), NodeUID: c.m("10.0.0.11").uid()},
	}
	rep := e.Run(context.Background(), r, Control{})
	if rep.End != "" || rep.Refused != "" || states(rep)["10.0.0.11"] != "done/" || c.cordoned["10.0.0.11"] {
		t.Errorf("ended %q, %q: %v", rep.End, rep.Refused, states(rep))
	}
	eq(t, "installs", c.written("install"), []string{"10.0.0.12", "10.0.1.10", "10.0.1.11"})
}

// A refusal of a takeover whose report holds a changed machine is never
// said as a refusal, also when the refusal comes before the members are
// named or the request is read.
func TestATakeoverRefusalAfterAChange(t *testing.T) {
	for _, tc := range []struct {
		name string
		last MachineStep
		why  Reason
		end  End
	}{
		{"a changed machine that is no member", MachineStep{Machine: "10.9.9.9", State: Rebooting, Started: time.Now()}, ReasonMembers, EndMachineFailed},
		{"a from-version not of the hub's form", MachineStep{Machine: "10.0.0.10", ControlPlane: true, State: Done, FromVersion: "v1.13.13-dirty"}, ReasonBadRequest, EndMachineFailed},
		{"a digest not of its form", MachineStep{Machine: "10.0.0.10", ControlPlane: true, State: Installed, InstalledDigest: "sha256:abc"}, ReasonBadRequest, EndMachineFailed},
		{"rebooting without a start", MachineStep{Machine: "10.0.0.10", ControlPlane: true, State: Rebooting}, ReasonBadRequest, EndMachineFailed},
		{"a pending machine that is no member", MachineStep{Machine: "10.9.9.9", State: Pending}, ReasonChosenGone, EndRefused},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newCluster(3, 1)
			r := req()
			r.Last = []MachineStep{tc.last}
			if tc.why == ReasonChosenGone {
				r.Machines = []string{"10.9.9.9"}
			}
			rep := engine(t, c, "10.0.1.10").Run(context.Background(), r, Control{})
			if rep.End != tc.end || rep.Refused != tc.why || len(c.writes) != 0 {
				t.Errorf("ended %q, %q; want %q, %q; wrote %v", rep.End, rep.Refused, tc.end, tc.why, c.writes)
			}
		})
	}
}

// Cordon ownership at a takeover: a node is uncordoned only when the
// report's word says the request cordoned it (cordonedByRun); never when it
// says cordoning (the cordon's answer was not heard), cordonedBefore or
// nothing, nor for a machine the report left installed, nor without drain.
func TestCordonOwnershipAtATakeover(t *testing.T) {
	for _, tc := range []struct {
		last  State
		why   Reason
		drain bool
		stays bool
	}{
		{Installed, "", true, true},
		{Cordoned, ReasonCordonedByRun, true, false},
		{Draining, ReasonCordonedByRun, true, false},
		{Rebooting, ReasonCordonedByRun, true, false},
		{Checking, ReasonCordonedByRun, true, false},
		{Rebooting, ReasonCordonedByRun, false, true},
		{Cordoned, ReasonCordoning, true, true},
		{Draining, ReasonCordonedBefore, true, true},
		{Rebooting, ReasonCordonedBefore, true, true},
		{Checking, "", true, true},
	} {
		c := newCluster(1, 1)
		c.m("10.0.0.10").version, c.m("10.0.1.10").version = target, target
		c.cordoned["10.0.1.10"] = true
		c.m("10.0.1.10").bootAt = c.clock
		r := req()
		r.Drain = tc.drain
		r.Last = []MachineStep{{Machine: "10.0.1.10", State: tc.last, Reason: tc.why, FromVersion: from, Started: c.clock.Add(-time.Hour), NodeUID: c.m("10.0.1.10").uid()}}
		rep := engine(t, c, "10.0.0.10").Run(context.Background(), r, Control{})
		if rep.End != "" || c.cordoned["10.0.1.10"] != tc.stays {
			t.Errorf("last %s/%s, drain %v: ended %q, cordoned %v, want %v", tc.last, tc.why, tc.drain, rep.End, c.cordoned["10.0.1.10"], tc.stays)
		}
	}
	// A fresh run says it cordons before it does.
	c := newCluster(1, 1)
	var saw bool
	engine(t, c, "10.0.0.10").Run(context.Background(), req(), Control{Report: func(rep Report) {
		c.mu.Lock()
		defer c.mu.Unlock()
		if states(rep)["10.0.1.10"] == "cordoned/cordoning" && !c.cordoned["10.0.1.10"] {
			saw = true
		}
	}})
	if !saw {
		t.Error("cordoned was not reported before the cordon")
	}
}

// The verifier is asked for the machine's own installer image.
func TestTheVerifierIsAskedForTheMachinesInstaller(t *testing.T) {
	c := newCluster(1, 1)
	var asked []string
	var mu sync.Mutex
	e := engine(t, c, "10.0.0.10", func(cfg *Config) {
		cfg.Verifier = verifierFunc(func(b []byte, d, image string) string {
			mu.Lock()
			asked = append(asked, image)
			mu.Unlock()
			return fv{c}.Check(b, d, image)
		})
	})
	c.m("10.0.1.10").src.Platform = "aws"
	if rep := e.Run(context.Background(), req(), Control{}); rep.End != "" {
		t.Fatalf("ended %q", rep.End)
	}
	slices.Sort(asked)
	eq(t, "asked", asked, []string{"aws-installer/" + empty, "metal-installer/" + empty})
}

type verifierFunc func(b []byte, d, image string) string

func (f verifierFunc) Check(b []byte, d, image string) string { return f(b, d, image) }

// Reports come in order: no machine's state goes back from one report to
// the next, also in a batch whose machines report at once.
func TestReportsComeInOrder(t *testing.T) {
	rank := map[State]int{Pending: 0, Installing: 1, Installed: 2, Cordoned: 3, Draining: 4, Rebooting: 5, Checking: 6, Done: 7}
	c := newCluster(1, 7)
	var mu sync.Mutex
	last := map[string]int{}
	back := 0
	r := req()
	r.BatchCount = 3
	rep := engine(t, c, "10.0.0.10").Run(context.Background(), r, Control{Report: func(rep Report) {
		time.Sleep(200 * time.Microsecond)
		mu.Lock()
		defer mu.Unlock()
		for _, m := range rep.Machines {
			if k, ok := rank[m.State]; ok {
				if k < last[m.Machine] {
					back++
				}
				last[m.Machine] = k
			}
		}
	}})
	if rep.End != "" || back != 0 {
		t.Errorf("ended %q; %d states went back", rep.End, back)
	}
}

// A batch of three: the first worker alone, then three at once, then the
// rest.
func TestABatchOfThree(t *testing.T) {
	c := newCluster(1, 6)
	r := req()
	r.BatchCount = 3
	if rep := engine(t, c, "10.0.0.10").Run(context.Background(), r, Control{}); rep.End != "" {
		t.Fatalf("ended %q", rep.End)
	}
	installs := c.written("install")
	eq(t, "the first worker", installs[:1], []string{"10.0.1.10"})
	b1, b2 := slices.Sorted(slices.Values(installs[1:4])), slices.Sorted(slices.Values(installs[4:6]))
	eq(t, "the first batch", b1, []string{"10.0.1.11", "10.0.1.12", "10.0.1.13"})
	eq(t, "the second batch", b2, []string{"10.0.1.14", "10.0.1.15"})
	eq(t, "the agent's own machine last", installs[6:], []string{"10.0.0.10"})
}

// slowInstall calls the run off when one machine's install ends, and holds
// every other install of the batch until then: no machine of the batch
// goes past its install before the call-off.
type slowInstall struct {
	ft
	node    string
	cancel  context.CancelFunc
	release chan struct{}
}

func (s slowInstall) Install(ctx context.Context, node, ref string) error {
	err := s.ft.Install(ctx, node, ref)
	switch node {
	case "10.0.1.10":
	case s.node:
		s.cancel()
		close(s.release)
	default:
		<-s.release
	}
	return err
}

// A call-off inside a batch: no machine of the batch is rebooted; each
// ends where it stood (installed and not rebooted, or not begun when it
// came to its install after the call-off), and the run ends canceled.
func TestACallOffInsideABatch(t *testing.T) {
	for _, drain := range []bool{true, false} {
		c := newCluster(1, 4)
		ctx, cancel := context.WithCancel(context.Background())
		release := make(chan struct{})
		e := engine(t, c, "10.0.0.10", func(cfg *Config) {
			cfg.Open = func(context.Context) (Talos, error) {
				return slowInstall{ft: ft{c}, node: "10.0.1.11", cancel: cancel, release: release}, nil
			}
		})
		r := req()
		r.BatchCount, r.Drain = 3, drain
		rep := e.Run(ctx, r, Control{})
		cancel()
		if rep.End != EndCanceled {
			t.Errorf("drain %v: ended %q; %v", drain, rep.End, states(rep))
		}
		if got := states(rep)["10.0.1.11"]; got != "installedNotRebooted/canceled" {
			t.Errorf("drain %v: the machine whose install ended with the call-off: %s", drain, got)
		}
		for _, a := range []string{"10.0.1.12", "10.0.1.13"} {
			switch got := states(rep)[a]; got {
			case "installedNotRebooted/canceled", "skipped/canceled":
			default:
				t.Errorf("drain %v: %s: %s", drain, a, got)
			}
		}
		eq(t, "reboots", c.written("reboot"), []string{"10.0.1.10"})
		if got := states(rep)["10.0.0.10"]; got != "skipped/canceled" && got != "skipped/halted" {
			t.Errorf("drain %v: own: %s", drain, got)
		}
	}
}

// cutVersion is a machine whose version is being read when the run is
// called off, once armed.
type cutVersion struct {
	ft
	node   string
	armed  *atomic.Bool
	cancel context.CancelFunc
}

func (c cutVersion) Version(ctx context.Context, node string) (observe.Version, error) {
	if node == c.node && c.armed.Load() {
		c.cancel()
	}
	if ctx.Err() != nil {
		return observe.Version{}, ctx.Err() // as the client
	}
	return c.ft.Version(ctx, node)
}

// The same at the read of the version right before a machine's install: it
// was not reached, and the run was stopped, not failed.
func TestACallOffWhileTheVersionIsReadBeforeTheInstallEndsCanceled(t *testing.T) {
	c := newCluster(1, 2)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var armed atomic.Bool
	e := engine(t, c, "10.0.0.10", func(cfg *Config) {
		cfg.Open = func(context.Context) (Talos, error) {
			return cutVersion{ft: ft{c}, node: "10.0.1.11", armed: &armed, cancel: cancel}, nil
		}
	})
	rq := req()
	rq.Drain = false
	rep := e.Run(ctx, rq, Control{Report: func(rep Report) {
		for _, m := range rep.Machines {
			if m.Machine == "10.0.1.11" && !m.Started.IsZero() && m.State == Pending {
				armed.Store(true)
			}
		}
	}})
	if got := states(rep)["10.0.1.11"]; got != "skipped/canceled" || rep.End != EndCanceled {
		t.Errorf("%s, ended %q; want skipped/canceled, ended %q", got, rep.End, EndCanceled)
	}
}

// And at the read of the version of a machine installed before a pause: it
// stays installed and not rebooted, its node given back, the run stopped.
func TestACallOffWhileAnInstalledMachineIsReadAgainEndsCanceled(t *testing.T) {
	for name, fenced := range map[string]bool{"a person's stop": false, "the fence": true} {
		t.Run(name, func(t *testing.T) {
			c := newCluster(1, 1)
			c.m("10.0.1.10").holds, c.m("10.0.1.10").holdsHidden = []Hold{held}, true
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			var armed atomic.Bool
			p := &pick{}
			e := engine(t, c, "10.0.0.10", func(cfg *Config) {
				cfg.Open = func(context.Context) (Talos, error) {
					return cutVersion{ft: ft{c}, node: "10.0.1.10", armed: &armed, cancel: cancel}, nil
				}
			})
			ctl := Control{Picks: p.read, Resume: func(context.Context) error {
				p.uids = []PodPick{{Namespace: held.Namespace, Name: held.Name, UID: held.UID}}
				armed.Store(true)
				return nil
			}}
			if fenced {
				ctl.Fence = ctx
			}
			rep := e.Run(ctx, heldReq(), ctl)
			if got := states(rep)["10.0.1.10"]; got != "installedNotRebooted/canceled" || rep.End != EndCanceled {
				t.Errorf("%s, ended %q; want installedNotRebooted/canceled, ended %q", got, rep.End, EndCanceled)
			}
			if n := len(c.written("install")); n != 1 || slices.Contains(c.written("reboot"), "10.0.1.10") {
				t.Errorf("%d installs, reboots %v", n, c.written("reboot"))
			}
		})
	}
}

// cutBootID is a machine whose boot ID is being read when the run is
// called off.
type cutBootID struct {
	ft
	node   string
	cancel context.CancelFunc
}

func (c cutBootID) BootID(ctx context.Context, node string) (string, error) {
	if node == c.node {
		c.cancel()
	}
	return c.ft.BootID(ctx, node)
}

// The agent hears of a call-off in the answer to its report that a machine
// is installed, so it falls on the read that comes next, that of the boot
// ID. The machine and the run end canceled, not failed for a boot ID
// nobody could read.
func TestACallOffWhileTheBootIDIsReadEndsCanceled(t *testing.T) {
	c := newCluster(1, 2)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	e := engine(t, c, "10.0.0.10", func(cfg *Config) {
		cfg.Open = func(context.Context) (Talos, error) {
			return cutBootID{ft: ft{c}, node: "10.0.1.11", cancel: cancel}, nil
		}
	})
	rep := e.Run(ctx, req(), Control{})
	if got := states(rep)["10.0.1.11"]; got != "installedNotRebooted/canceled" || rep.End != EndCanceled {
		t.Errorf("%s, ended %q; want installedNotRebooted/canceled, ended %q", got, rep.End, EndCanceled)
	}
	eq(t, "reboots", c.written("reboot"), []string{"10.0.1.10"})
}

// More of a machine's failures.
func TestMoreFailures(t *testing.T) {
	for _, tc := range []struct {
		name  string
		set   func(m *fm)
		state string
		end   End
	}{
		{"it boots a third version", func(m *fm) { m.bootsTo = "v1.14.6" }, "failed/versionUnexpected", EndMachineFailed},
		{"its boot ID is not read", func(m *fm) { m.bootIDFails = true }, "installedNotRebooted/bootIDUnread", EndMachineFailed},
		{"its node is not cordoned", func(m *fm) { m.cordonFails = true }, "installedNotRebooted/cordonFailed", EndMachineFailed},
		{"its node is not uncordoned", func(m *fm) { m.uncordonFails = true }, "failed/uncordonFailed", EndMachineFailed},
		{"its reboot is refused once", func(m *fm) { m.rebootFails = 1 }, "done/", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newCluster(1, 2)
			tc.set(c.m("10.0.1.10"))
			rep := engine(t, c, "10.0.0.10").Run(context.Background(), req(), Control{})
			if got := states(rep)["10.0.1.10"]; got != tc.state || rep.End != tc.end {
				t.Errorf("%s, ended %q", got, rep.End)
			}
		})
	}
	c := newCluster(1, 1)
	c.m("10.0.1.10").rebootFails = 1
	engine(t, c, "10.0.0.10").Run(context.Background(), req(), Control{})
	if n := len(c.written("reboot")); n != 3 {
		t.Errorf("%d reboot calls: one refused, asked again, one for the control plane", n)
	}
}

// More of the refusals before any change.
func TestMoreRefusals(t *testing.T) {
	for _, tc := range []struct {
		name  string
		setup func(c *cluster, cfg *Config, r *Request)
		end   End
		why   Reason
	}{
		{"an etcd member more than the control planes", func(c *cluster, _ *Config, _ *Request) { c.m("10.0.0.11").etcdExtra = true }, EndGateFailed, ReasonEtcd},
		{"an etcd member fewer than the control planes", func(c *cluster, _ *Config, _ *Request) { c.m("10.0.0.11").etcdMissing = true }, EndGateFailed, ReasonEtcd},
		{"an etcd member not started", func(c *cluster, _ *Config, _ *Request) { c.m("10.0.0.11").etcdUnstarted = true }, EndGateFailed, ReasonEtcd},
		{"no scheduler pod", func(c *cluster, _ *Config, _ *Request) { c.m("10.0.0.12").noScheduler = true }, EndRefused, ReasonK8sUnknown},
		{"a member named twice", func(c *cluster, _ *Config, _ *Request) { c.twice = true }, EndRefused, ReasonMembers},
		{"a member named by a guess that may be a chosen machine", func(c *cluster, _ *Config, r *Request) {
			m := c.m("10.0.1.11")
			m.nodeIPFails, m.more = true, []netip.Addr{netip.MustParseAddr("10.0.2.1")}
			r.Machines = []string{"10.0.2.1"}
		}, EndRefused, ReasonMembers},
		{"two members hold the agent's address", func(c *cluster, _ *Config, _ *Request) {
			c.m("10.0.1.11").more = []netip.Addr{netip.MustParseAddr("10.0.1.10")}
		}, EndRefused, ReasonMembers},
		{"a machine listed from a Node whose node IP is none of its addresses", func(c *cluster, _ *Config, _ *Request) {
			m := c.m("10.0.1.11")
			m.fromNode, m.nodeIPElse = true, true
		}, EndRefused, ReasonMembers},
		{"a machine whose node IP is not read", func(c *cluster, _ *Config, _ *Request) { c.m("10.0.1.11").nodeIPFails = true }, EndRefused, ReasonUnreachable},
		{"a member at whose address another machine answers", func(c *cluster, _ *Config, _ *Request) { c.m("10.0.1.11").nodeIPElse = true }, EndRefused, ReasonMembers},
		{"a machine listed from a Node whose node IP cannot be read", func(c *cluster, _ *Config, _ *Request) {
			m := c.m("10.0.1.11")
			m.fromNode, m.nodeIPFails = true, true
		}, EndRefused, ReasonMembers},
		{"too many machines", func(_ *cluster, cfg *Config, _ *Request) { cfg.MaxMachines = 4 }, EndRefused, ReasonTooMany},
		{"a machine that does not name its factory", func(c *cluster, _ *Config, _ *Request) { c.m("10.0.1.11").src.Factory = "" }, EndRefused, ReasonNotFactory},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newCluster(3, 2)
			r := req()
			var cfg Config
			tc.setup(c, &cfg, &r)
			e := engine(t, c, "10.0.1.10", func(x *Config) {
				if cfg.MaxMachines != 0 {
					x.MaxMachines = cfg.MaxMachines
				}
			})
			rep := e.Run(context.Background(), r, Control{})
			if rep.End != tc.end || (rep.Refused != tc.why && states(rep)["10.0.0.10"] != "skipped/"+string(tc.why)) || len(c.writes) != 0 {
				t.Errorf("ended %q, %q; want %q, %q; %v; wrote %v", rep.End, rep.Refused, tc.end, tc.why, states(rep), c.writes)
			}
		})
	}
}

// The adapters' parsing, which needs no machine.
func TestTheAdaptersParsing(t *testing.T) {
	for author, want := range map[string]string{
		"Image Factory (https://factory.talos.dev)":     "https://factory.talos.dev",
		"Image Factory (https://factory.example.test/)": "https://factory.example.test/",
		"My (Own) Factory (https://f.example.test)":     "https://f.example.test",
		"Image Factory": "",
		"Image Factory (https://factory.talos.dev": "",
		"": "",
		"Image Factory (https://factory.talos.dev) trailing": "",
	} {
		if got := factoryOfAuthor(author); got != want {
			t.Errorf("%q: %q, want %q", author, got, want)
		}
	}
	for text, want := range map[string]string{
		"version: v1alpha1\nmachine:\n  type: worker\n  kubelet:\n    image: ghcr.io/siderolabs/kubelet:v1.34.2\ncluster: {}\n": "ghcr.io/siderolabs/kubelet:v1.34.2",
		"version: v1alpha1\nmachine:\n  type: worker\ncluster: {}\n":                                                            "",
		"not: [a config": "",
		"":               "",
		"version: v1alpha1\nmachine:\n  kubelet: {}\n": "",
	} {
		if got := configuredKubelet([]byte(text)); got != want {
			t.Errorf("%q: %q, want %q", text, got, want)
		}
	}
}

// The word on the step from the cordon to the machine's end says who
// cordoned the node: cordonedByRun when the run did, cordonedBefore when it
// was cordoned before; a drain that fails gives back the node the run
// cordoned and leaves the other cordoned.
func TestTheStepSaysWhoCordoned(t *testing.T) {
	for _, before := range []bool{false, true} {
		c := newCluster(1, 1)
		c.m("10.0.1.10").cordonedYet = before
		seen := map[string]bool{}
		engine(t, c, "10.0.0.10").Run(context.Background(), req(), Control{Report: func(rep Report) {
			seen[states(rep)["10.0.1.10"]] = true
		}})
		who := "cordonedByRun"
		if before {
			who = "cordonedBefore"
		}
		for _, s := range []string{"draining/" + who, "rebooting/" + who, "checking/" + who} {
			if !seen[s] {
				t.Errorf("cordoned before %v: %s was never reported: %v", before, s, seen)
			}
		}
	}
	for _, before := range []bool{false, true} {
		c := newCluster(1, 1)
		c.m("10.0.1.10").cordonedYet = before
		c.m("10.0.1.10").drainFails = true
		engine(t, c, "10.0.0.10").Run(context.Background(), req(), Control{})
		gaveBack := slices.Contains(c.written("uncordon"), "10.0.1.10")
		if gaveBack == before {
			t.Errorf("cordoned before %v, the drain failed: uncordoned %v", before, gaveBack)
		}
	}
}

// A machine taken over with its node cordoned by the request
// (cordonedByRun) that ends before its reboot, by any path, has its node
// given back when the run ends; the word is kept while the plan begins the
// machine again. A node cordoned before stays cordoned.
func TestATakenOverCordonIsGivenBack(t *testing.T) {
	taken := func(c *cluster, why Reason) Request {
		c.cordoned["10.0.1.10"] = true
		r := req()
		r.Last = []MachineStep{{Machine: "10.0.1.10", State: Draining, Reason: why, FromVersion: from, InstalledDigest: digest, NodeUID: c.m("10.0.1.10").uid()}}
		return r
	}
	for _, tc := range []struct {
		name  string
		why   Reason
		set   func(c *cluster, r *Request, ctl *Control)
		stays bool
	}{
		{"the install fails", ReasonCordonedByRun, func(c *cluster, _ *Request, _ *Control) { c.m("10.0.1.10").installExit = 1 }, false},
		{"the pull fails", ReasonCordonedByRun, func(c *cluster, _ *Request, _ *Control) { c.m("10.0.1.10").pullFails = true }, false},
		{"the cordon fails", ReasonCordonedByRun, func(c *cluster, _ *Request, _ *Control) { c.m("10.0.1.10").cordonFails = true }, false},
		{"the drain is blocked", ReasonCordonedByRun, func(c *cluster, _ *Request, _ *Control) { c.m("10.0.1.10").drainTimeout = true }, false},
		{"a stop before the machine", ReasonCordonedByRun, func(_ *cluster, _ *Request, ctl *Control) {
			ctl.Proceed = func(context.Context) error { return errors.New("stop") }
		}, false},
		{"a refused takeover", ReasonCordonedByRun, func(_ *cluster, r *Request, _ *Control) {
			r.Last = append(r.Last, MachineStep{Machine: "10.9.9.9", State: Rebooting, Started: time.Now()})
		}, false},
		{"cordoned before, the install fails", ReasonCordonedBefore, func(c *cluster, _ *Request, _ *Control) { c.m("10.0.1.10").installExit = 1 }, true},
		{"cordoning, the install fails", ReasonCordoning, func(c *cluster, _ *Request, _ *Control) { c.m("10.0.1.10").installExit = 1 }, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newCluster(1, 1)
			c.m("10.0.0.10").version = target
			r := taken(c, tc.why)
			r.Last = append([]MachineStep{{Machine: "10.0.0.10", ControlPlane: true, State: Done, FromVersion: from}}, r.Last...)
			var ctl Control
			tc.set(c, &r, &ctl)
			seen := map[string]bool{}
			ctl.Report = func(rep Report) { seen[states(rep)["10.0.1.10"]] = true }
			rep := engine(t, c, "10.0.0.10").Run(context.Background(), r, ctl)
			if rep.End == "" {
				t.Fatalf("the run ended done: %v", states(rep))
			}
			if c.cordoned["10.0.1.10"] != tc.stays {
				t.Errorf("ended %q, %v: cordoned %v, want %v", rep.End, states(rep), c.cordoned["10.0.1.10"], tc.stays)
			}
			if tc.why == ReasonCordonedByRun && (seen["installing/"] || seen["installed/"]) {
				t.Errorf("the word was lost while the machine began again: %v", seen)
			}
		})
	}
}
