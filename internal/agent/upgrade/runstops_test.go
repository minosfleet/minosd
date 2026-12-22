package upgrade

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// silentEtcd is the fake with an etcd member that does not answer.
type silentEtcd struct {
	Talos
	silent string
}

func (n silentEtcd) EtcdMemberHealthy(ctx context.Context, a string) (bool, error) {
	if a == n.silent {
		return false, errors.New("the member did not answer")
	}
	return n.Talos.EtcdMemberHealthy(ctx, a)
}

// An etcd member that does not answer is no healthy member: no control plane
// is rebooted over it. With two of three members away etcd has no majority,
// and the cluster no Kubernetes API.
func TestNoControlPlaneIsRebootedOverASilentEtcdMember(t *testing.T) {
	c := newCluster(3, 1)
	e := engine(t, c, "10.0.0.10", func(cfg *Config) {
		cfg.Open = func(context.Context) (Talos, error) { return silentEtcd{ft{c}, "10.0.0.12"}, nil }
	})
	rep := e.Run(context.Background(), req(), Control{})
	if got := c.written("reboot"); len(got) != 0 {
		t.Errorf("rebooted %v over an etcd member that did not answer (%v)", got, states(rep))
	}
}

// kubeSays says a machine's node is not Ready after its reboot, whatever
// Talos says of the machine.
type kubeSays struct {
	fn
	sick func(m *fm) bool
}

func (n kubeSays) Ready(_ context.Context, m Machine) (bool, error) {
	n.c.mu.Lock()
	defer n.c.mu.Unlock()
	return !n.sick(n.c.m(m.Address)), nil
}

// Talos says the first worker is well after its reboot, and Kubernetes does
// not: its node is not Ready, or goes in and out of Ready, or the API does
// not answer. The machine ends failed and no other worker is begun: a
// release that breaks the nodes breaks one of them, not all.
func TestAnUpgradeStopsAtANodeKubernetesDoesNotSeeReady(t *testing.T) {
	booted := func(c *cluster) bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		return c.m("10.0.1.10").boot > 1
	}
	for _, tc := range []struct {
		name string
		edit func(c *cluster) func(*Config)
	}{
		{"the node is not Ready", func(c *cluster) func(*Config) {
			return func(cfg *Config) { cfg.Nodes = kubeSays{fn{c}, func(m *fm) bool { return !m.cp && m.boot > 1 }} }
		}},
		{"the API does not answer", func(c *cluster) func(*Config) {
			return func(cfg *Config) {
				cfg.APIAnswers = func(context.Context) error {
					if booted(c) {
						return errors.New("no answer")
					}
					return nil
				}
			}
		}},
		{"the node flaps", func(c *cluster) func(*Config) {
			reads := 0
			return func(cfg *Config) {
				cfg.Nodes = kubeSays{fn{c}, func(m *fm) bool {
					if m.cp || m.boot == 1 {
						return false
					}
					reads++
					return reads%2 == 0
				}}
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newCluster(3, 3)
			rep := engine(t, c, "10.0.0.10", tc.edit(c)).Run(context.Background(), req(), Control{})
			if got := states(rep)["10.0.1.10"]; got != "failed/gatesFailed" {
				t.Errorf("the first worker: %s, want failed/gatesFailed", got)
			}
			for _, a := range c.written("reboot") {
				if a == "10.0.1.11" || a == "10.0.1.12" {
					t.Errorf("%s was rebooted after the first worker failed its gates", a)
				}
			}
		})
	}
}

// A control plane goes bad while a worker is upgraded: the run stops there.
// The machines still to come would be taken from a cluster that is losing
// its control plane.
func TestAnUpgradeStopsWhenAControlPlaneGoesBad(t *testing.T) {
	c := newCluster(3, 2)
	c.onWrite = func(n int) {
		if strings.HasPrefix(c.writes[n-1], "reboot 10.0.1.10") {
			c.m("10.0.0.11").sick = true
		}
	}
	rep := engine(t, c, "10.0.0.10").Run(context.Background(), req(), Control{})
	if got := states(rep)["10.0.1.10"]; got != "failed/gatesFailed" {
		t.Errorf("the worker: %s, want failed/gatesFailed", got)
	}
	for _, a := range c.written("reboot") {
		if a == "10.0.1.11" {
			t.Errorf("%s was rebooted after a control plane went bad", a)
		}
	}
}

// One worker of a batch fails its gates: no worker of a later batch is
// begun, so a bad release costs the owner one batch of machines at most.
func TestAFailedMachineStopsTheLaterBatches(t *testing.T) {
	c := newCluster(3, 5)
	c.m("10.0.1.12").sickAfter = true
	r := req()
	r.BatchCount = 2
	rep := engine(t, c, "10.0.0.10").Run(context.Background(), r, Control{})
	for _, a := range c.written("reboot") {
		if a == "10.0.1.13" || a == "10.0.1.14" {
			t.Errorf("%s, of the batch after the failed one, was rebooted (%v)", a, states(rep))
		}
	}
	if rep.End != EndGateFailed {
		t.Errorf("the run ended %q, want %q", rep.End, EndGateFailed)
	}
}
