package upgrade

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/agent/signature"
)

// blankBoot is the fake Talos API of a machine that answers its boot ID
// with nothing while blank says so.
type blankBoot struct {
	ft
	blank func() bool
}

func (b blankBoot) BootID(ctx context.Context, node string) (string, error) {
	if b.blank() {
		return " ", nil
	}
	return b.ft.BootID(ctx, node)
}

// A machine that answers an empty boot ID is not rebooted: whether it
// rebooted could not be told afterwards.
func TestAMachineWithoutABootIDIsNotRebooted(t *testing.T) {
	c := newCluster(1, 1)
	rep := engine(t, c, "10.0.1.10", func(cfg *Config) {
		cfg.Open = func(context.Context) (Talos, error) { return blankBoot{ft{c}, func() bool { return true }}, nil }
	}).Run(context.Background(), req(), Control{})
	if m := stepOf(rep, "10.0.0.10"); m.State != InstalledNotRebooted || m.Reason != ReasonBootID || len(c.written("reboot")) != 0 {
		t.Errorf("%s/%s, rebooted %v", m.State, m.Reason, c.written("reboot"))
	}
}

// An empty boot ID after the reboot is no new boot: the machine is not
// taken as rebooted, nor as rolled back by Talos.
func TestAnEmptyBootIDIsNoReboot(t *testing.T) {
	c := newCluster(1, 1)
	c.m("10.0.0.10").ignoresBoot = true
	rep := engine(t, c, "10.0.1.10", func(cfg *Config) {
		cfg.Open = func(context.Context) (Talos, error) {
			return blankBoot{ft{c}, func() bool { return len(c.written("reboot")) != 0 }}, nil
		}
	}).Run(context.Background(), req(), Control{})
	if m := stepOf(rep, "10.0.0.10"); m.State != Failed || m.Reason != ReasonBootLost {
		t.Errorf("%s/%s, want failed/%s", m.State, m.Reason, ReasonBootLost)
	}
}

// The agent's own machine put off to the end, and the machine an earlier
// session left in a step, are begun only while every control plane passes
// its gates, as any other machine.
func TestThePutOffAndTheLeftMachineWaitForTheGatesToo(t *testing.T) {
	t.Run("put off", func(t *testing.T) {
		c := newCluster(3, 1)
		rep := engine(t, c, "10.0.0.11", withStandby(&standby{})).Run(context.Background(), req(), Control{Report: func(rp Report) {
			// Every other machine is done.
			if stepOf(rp, "10.0.1.10").State == Done {
				c.mu.Lock()
				defer c.mu.Unlock()
				c.m("10.0.0.12").sick = true
			}
		}})
		if stepOf(rep, "10.0.1.10").State != Done || rep.End != EndGateFailed || slices.Contains(c.written("install"), "10.0.0.11") {
			t.Errorf("ended %q: %v, installed %v", rep.End, states(rep), c.written("install"))
		}
	})
	t.Run("left in a step", func(t *testing.T) {
		c := newCluster(3, 1)
		c.m("10.0.0.12").sick = true
		c.cordoned["10.0.0.11"] = true
		r := req()
		r.Last = []MachineStep{
			{Machine: "10.0.0.11", ControlPlane: true, State: Draining, Reason: ReasonCordonedByRun, NodeUID: c.m("10.0.0.11").uid(), FromVersion: from, Started: c.now()},
			{Machine: "10.0.0.10", ControlPlane: true, State: Pending},
			{Machine: "10.0.0.12", ControlPlane: true, State: Pending},
			{Machine: "10.0.1.10", State: Pending},
		}
		rep := engine(t, c, "10.0.1.10").Run(context.Background(), r, Control{})
		if rep.End != EndGateFailed || len(c.written("install")) != 0 || len(c.written("reboot")) != 0 {
			t.Errorf("ended %q: %v, installed %v, rebooted %v", rep.End, states(rep), c.written("install"), c.written("reboot"))
		}
	})
}

// A machine installed by the run whose drain waited for a person is not
// rebooted when it runs yet another version after the pause: someone else
// upgraded it, and the slot the run installed is no longer the next one.
func TestAVersionChangedDuringThePauseEndsTheMachine(t *testing.T) {
	c := newCluster(1, 1)
	m := c.m("10.0.1.10")
	m.holds, m.holdsHidden = []Hold{held}, true
	paused := false
	rep := engine(t, c, "10.0.0.10").Run(context.Background(), heldReq(), Control{Resume: func(context.Context) error {
		c.mu.Lock()
		defer c.mu.Unlock()
		paused = true
		m.holds, m.version = nil, "v1.13.0"
		return nil
	}})
	if s := stepOf(rep, "10.0.1.10"); !paused || s.State != InstalledNotRebooted || s.Reason != ReasonVersionChange || slices.Contains(c.written("reboot"), "10.0.1.10") {
		t.Errorf("paused %v: %s/%s, rebooted %v", paused, s.State, s.Reason, c.written("reboot"))
	}
}

// A kubelet's change on a machine that passes every other read of its
// gates never passes them in a row: the try is not kept.
func TestAFlappingGateDoesNotKeepAKubernetesTry(t *testing.T) {
	c := newKubeCluster(1, 1, k8sFrom)
	rep := kubeEngine(t, c, "10.0.0.10", func(cfg *Config) {
		cfg.Sleep = func(ctx context.Context, d time.Duration) error {
			if slices.ContainsFunc(c.tries(), func(s string) bool { return strings.HasPrefix(s, "10.0.1.10 ") }) {
				c.mu.Lock()
				c.m("10.0.1.10").flaps = true
				c.mu.Unlock()
			}
			return c.sleep(ctx, d)
		}
	}).Run(context.Background(), kreq(k8sTo), Control{})
	if s := stepOf(rep, "10.0.1.10"); rep.End != EndGateFailed || s.State != Failed || !c.m("10.0.1.10").flapped && !c.m("10.0.1.10").flaps {
		t.Errorf("ended %q: %s/%s", rep.End, s.State, s.Reason)
	}
}

// partly is a registry that gives the bundles it read and says that
// another could not be read.
type partly struct{ *fkr }

func (p partly) TagBundles(ctx context.Context, repo, digest string, n int) ([][]byte, error) {
	b, err := p.fkr.TagBundles(ctx, repo, digest, n)
	if err != nil {
		return b, err
	}
	return b, ErrRegistryUnreachable
}

// A good signature already read is enough when the registry fails at
// another one; a bad one is not.
func TestAGoodBundleBesideARegistryErrorIsEnough(t *testing.T) {
	v, err := signature.NewKube()
	if err != nil {
		t.Fatal(err)
	}
	const image = "ghcr.io/siderolabs/kubelet:v1.37.3"
	reg := realRegistry(t)
	k := &kubeImages{reg: partly{reg}, v: v, maxBundles: DefaultMaxBundles}
	if d, why := k.Check(context.Background(), image); why != "" || d != realKubelet {
		t.Errorf("a good bundle beside an error: %q %q", d, why)
	}
	reg.bundles[realKubelet] = [][]byte{[]byte("{}")}
	if _, why := k.Check(context.Background(), image); why == "" {
		t.Error("a bad bundle beside an error passes")
	}
}
