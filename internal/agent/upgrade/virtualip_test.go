package upgrade

import (
	"context"
	"net/netip"
	"slices"
	"testing"

	"github.com/minosfleet/minosd/internal/agent/observe"
)

// vipTalos is the fake cluster's Talos API when the control planes share a
// virtual IP: discovery lists it first on the machine that held it before
// and on the one that holds it now, and the one that holds it answers.
type vipTalos struct {
	ft
	vip           netip.Addr
	before, holds string
}

func (v vipTalos) Members(ctx context.Context) ([]observe.Member, error) {
	ms, err := v.ft.Members(ctx)
	for i := range ms {
		if a := ms[i].Addresses[0].String(); a == v.before || a == v.holds {
			ms[i].Addresses = append([]netip.Addr{v.vip}, ms[i].Addresses...)
		}
	}
	return ms, err
}

func (v vipTalos) NodeIP(ctx context.Context, node string) ([]netip.Addr, error) {
	switch node {
	case v.vip.String():
		node = v.holds
	case v.before:
		return nil, errFake
	}
	return v.ft.NodeIP(ctx, node)
}

// The control plane that held the cluster's virtual IP is switched off and
// another one holds it now; discovery lists the gone one with it still. The
// gone machine is itself, at its own address, and not a second reading of
// the holder: the run stops for it as for any control plane that does not
// answer, and nothing is written.
func TestADeadHolderOfTheVirtualIPIsItself(t *testing.T) {
	for name, chosen := range map[string][]string{"every machine": nil, "one worker": {"10.0.1.10"}, "the gone machine": {"10.0.0.10"}} {
		t.Run(name, func(t *testing.T) {
			c := newCluster(3, 1)
			dead := c.m("10.0.0.10")
			dead.neverBack, dead.boot = true, 2
			r := req()
			r.Machines = chosen
			rep := engine(t, c, "10.0.1.10", func(cfg *Config) {
				cfg.Open = func(context.Context) (Talos, error) {
					return vipTalos{ft: ft{c}, vip: netip.MustParseAddr("10.0.0.2"), before: dead.addr, holds: "10.0.0.11"}, nil
				}
			}).Run(context.Background(), r, Control{})
			var named []string
			for _, m := range rep.Machines {
				named = append(named, m.Machine)
			}
			if want := []string{"10.0.0.10", "10.0.0.11", "10.0.0.12", "10.0.1.10"}; !slices.Equal(named, want) {
				t.Errorf("the machines are %v, want %v (refused %q)", named, want, rep.Refused)
			}
			if rep.End == "" || len(c.writes) != 0 {
				t.Errorf("ended %q, %q; %v; wrote %v; want a stop before anything is written", rep.End, rep.Refused, states(rep), c.writes)
			}
			t.Logf("ended %q, %q: %v", rep.End, rep.Refused, states(rep))
		})
	}
}

// A control plane that is gone, not chosen, and named by the virtual IP
// because its node IP could not be read there: the machine that holds the
// address answers every Talos read for it, but no Node has that address, so
// the API server gate does not pass. No worker is upgraded with a control
// plane down.
func TestAGoneControlPlaneDoesNotPassTheGatesByTheHoldersHealth(t *testing.T) {
	c := newCluster(3, 1)
	dead, holder := c.m("10.0.0.10"), c.m("10.0.0.11")
	dead.neverBack, dead.boot = true, 2
	holder.vip, holder.nodeIPErrs = "10.0.0.2", 1
	r := req()
	r.Machines = []string{"10.0.1.10"}
	rep := engine(t, c, "10.0.1.10", func(cfg *Config) {
		cfg.Open = func(context.Context) (Talos, error) {
			return vipTalos{ft: ft{c}, vip: netip.MustParseAddr(holder.vip), before: dead.addr, holds: holder.addr}, nil
		}
	}).Run(context.Background(), r, Control{})
	if len(rep.Machines) != 4 || rep.Machines[0].Machine != holder.vip {
		t.Fatalf("the gone machine is not named by the virtual IP: %v, refused %q", states(rep), rep.Refused)
	}
	if rep.End == "" || len(c.writes) != 0 {
		t.Errorf("ended %q: %v; wrote %v; want nothing written", rep.End, states(rep), c.writes)
	}
}
