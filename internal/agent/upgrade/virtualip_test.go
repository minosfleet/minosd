package upgrade

import (
	"bytes"
	"context"
	"log/slog"
	"net/netip"
	"slices"
	"strings"
	"testing"
	"time"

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

// A machine the session before left in a step is written to only once the
// machine at its address said again that the address is its own: its node
// is not given back on another machine's health, and nothing is installed
// or applied there. One that comes back from its reboot goes on.
func TestATakenOverMachineIsAskedAgainWhoseItsAddressIs(t *testing.T) {
	const w = "10.0.1.10"
	at := func(s State) MachineStep {
		return MachineStep{Machine: w, State: s, Reason: ReasonCordonedByRun, FromVersion: from}
	}
	for _, tc := range []struct {
		name    string
		kind    Kind
		step    MachineStep
		version string
		another bool
		want    string
	}{
		{"rebooting, another machine at the version", KindTalos, at(Rebooting), target, true, "failed/unreachable"},
		{"draining, another machine", KindTalos, at(Draining), from, true, "failed/unreachable"},
		{"installing, another machine", KindTalos, at(Installing), from, true, "failed/unreachable"},
		{"rebooting, itself after a while", KindTalos, at(Rebooting), target, false, "done/"},
		{"draining, itself after a while", KindTalos, at(Draining), from, false, "done/"},
		{"a kubelet's change, another machine", KindKubernetes, at(UpgradingKubelet), "", true, "failed/unreachable"},
		{"pulling images, another machine", KindKubernetes, at(PullingImages), "", true, "failed/unreachable"},
		{"pulling images, itself after a while", KindKubernetes, at(PullingImages), "", false, "done/"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, r, own := newCluster(1, 1), req(), "10.0.0.10"
			if tc.kind == KindKubernetes {
				c, r = newKubeCluster(1, 1, k8sFrom), kreq(k8sTo)
			}
			m := c.m(w)
			if tc.version != "" {
				m.version = tc.version
			}
			m.nodeIPErrs, m.nodeIPElse = 2, tc.another
			c.cordoned[w] = true
			tc.step.NodeUID, tc.step.Started = m.uid(), c.clock.Add(-time.Minute)
			r.Drain, r.DrainTimeout = true, 5*time.Minute
			r.Machines = []string{w}
			r.Last = []MachineStep{{Machine: own, ControlPlane: true, State: NotChosen}, tc.step}
			if tc.kind == KindKubernetes {
				// The control plane goes with it, before it.
				atVersion(c, own, k8sTo, true, true)
				r.Machines, r.Last[0].State, r.Last[0].FromVersion = nil, Done, k8sFrom
				tc.step.FromVersion = k8sFrom
				r.Last[1] = tc.step
			}
			var log bytes.Buffer
			edit := func(cfg *Config) { cfg.Log = slog.New(slog.NewTextHandler(&log, nil)) }
			e := engine(t, c, own, edit)
			if tc.kind == KindKubernetes {
				e = kubeEngine(t, c, own, edit)
			}
			rep := e.Run(context.Background(), r, Control{})
			if got := states(rep)[w]; got != tc.want {
				t.Errorf("the machine is %s, want %s (ended %q, refused %q)", got, tc.want, rep.End, rep.Refused)
			}
			if !tc.another {
				return
			}
			if len(c.writes) != 0 || !c.cordoned[w] {
				t.Errorf("wrote %v", c.writes)
			}
			if rep.End != EndMachineFailed {
				t.Errorf("ended %q, want %q", rep.End, EndMachineFailed)
			}
			if s := log.String(); !strings.Contains(s, "another machine answers at the machine's address") || !strings.Contains(s, "kubectl uncordon w-01") {
				t.Errorf("the log does not say the cordon that stays:\n%s", s)
			}
		})
	}
}

// The log says that a request was refused before any machine changed only
// when that is so: not for a run taken over from a session that changed one.
func TestTheLogSaysWhetherAMachineChangedBeforeARefusal(t *testing.T) {
	const untouched = "refused before any machine changed"
	for name, last := range map[string][]MachineStep{
		"a new run":  nil,
		"taken over": {{Machine: "10.0.0.10", ControlPlane: true, State: Done, FromVersion: from}},
	} {
		t.Run(name, func(t *testing.T) {
			c := newCluster(1, 1)
			c.m("10.0.1.10").src.Factory = ""
			r := req()
			r.Last = last
			var log bytes.Buffer
			rep := engine(t, c, "10.0.0.10", func(cfg *Config) { cfg.Log = slog.New(slog.NewTextHandler(&log, nil)) }).Run(context.Background(), r, Control{})
			if rep.Refused != ReasonNotFactory {
				t.Fatalf("refused %q", rep.Refused)
			}
			if got := strings.Contains(log.String(), untouched); got != (last == nil) || !strings.Contains(log.String(), string(ReasonNotFactory)) {
				t.Errorf("the log:\n%s", log.String())
			}
		})
	}
}
