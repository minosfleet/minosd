package upgrade

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/upgradetargets"
)

// The hub's checks of an upgrade's target, which the wizard shows and a
// person decides by, and the agent's own judgment before it changes a
// machine are two pieces of code over the same question. Here both are
// asked about the same clusters, every mix of the versions below on a
// control plane and a worker. Where the hub says that a check holds, the
// agent takes the request; where the hub says that it fails, the agent
// refuses it; and an agent that refuses has written nothing. "Unknown" is
// no judgment, and the hub has it only where a machine's version cannot be
// read, and the other machine alone is no reason to refuse: everything else
// of these clusters is known.
func TestTheHubsChecksAndTheAgentJudgeAlike(t *testing.T) {
	const unread = "not a version"
	talos := []string{"v1.12.9", "v1.13.0-alpha.2", "v1.13.0-beta.1", "v1.13.13", "v1.14.0-rc.0", "v1.14.5", "v1.15.0", unread}
	kube := []string{"v1.29.4", "v1.31.9", "v1.34.2", "v1.36.3", "v1.37.2", "v1.38.0"}
	for _, kind := range []server.UpgradeKind{server.UpgradeKindTalos, server.UpgradeKindKubernetes} {
		targets := []string{"v1.12.9", "v1.13.0-beta.1", "v1.13.13", "v1.14.0-rc.0", "v1.14.5", "v1.14.99", "v1.15.0"}
		if kind == server.UpgradeKindKubernetes {
			targets = []string{"v1.30.5", "v1.32.0", "v1.34.2", "v1.35.1", "v1.37.2", "v1.37.3", "v1.38.0"}
		}
		t.Run(string(kind), func(t *testing.T) {
			asked, judged, same := 0, 0, 0
			// One line per disagreement of a sort, with how many and the first.
			apart, first := map[string]int{}, map[string]string{}
			for _, to := range targets {
				for _, cpTalos := range talos {
					for _, wTalos := range talos {
						for _, api := range kube {
							for _, kubelet := range kube {
								asked++
								hub, why := hubJudges(kind, to, cpTalos, wTalos, api, kubelet, true)
								if hidden, how := hubJudges(kind, to, cpTalos, wTalos, api, kubelet, false); hidden == server.UpgradeCheckPass {
									// The agent reads the components itself.
									t.Fatalf("to %s: the hub passes a cluster whose components it does not know: %s", to, how)
								}
								if hub == server.UpgradeCheckUnknown {
									// What the machines whose version is read
									// say by themselves.
									cp, w := cpTalos, wTalos
									if cp == unread {
										cp = w
									}
									if w == unread {
										w = cp
									}
									alone, reason := hubJudges(kind, to, cp, w, api, kubelet, true)
									if cp != unread && (cp == cpTalos && w == wTalos || alone == server.UpgradeCheckFail) {
										sort := fmt.Sprintf("the hub judges nothing (%s) where what it knows is enough (%s)", why, reason)
										apart[sort]++
										if _, ok := first[sort]; !ok {
											first[sort] = fmt.Sprintf("to %s, a control plane on Talos %s with the API server %s, a worker on %s, the kubelets %s", to, cpTalos, api, wTalos, kubelet)
										}
									}
									continue
								}
								judged++
								c := mixedCluster(kind, to, cpTalos, wTalos, api, kubelet)
								r := Request{ToVersion: to}
								if kind == server.UpgradeKindKubernetes {
									r = kreq(to)
								}
								rep := kubeEngine(t, c, "10.0.0.10").Run(context.Background(), r, Control{})
								refused := rep.End == EndRefused || rep.End == EndPathRefused
								if refused && len(c.writes) != 0 {
									t.Fatalf("to %s: refused (%s) after writing %v", to, reasonOf(rep), c.writes)
								}
								if refused == (hub == server.UpgradeCheckFail) {
									continue
								}
								// Meant to differ: a cluster that runs the
								// target on every machine. The agent has
								// nothing to install and ends done; the hub
								// says what Talos's tables say of what runs.
								if kind == server.UpgradeKindTalos && cpTalos == to && wTalos == to && rep.End == "" && len(c.writes) == 0 {
									same++
									continue
								}
								sort := fmt.Sprintf("the hub: %s (%s); the agent: ended %q, %s", hub, why, rep.End, reasonOf(rep))
								apart[sort]++
								if _, ok := first[sort]; !ok {
									first[sort] = fmt.Sprintf("to %s, a control plane on Talos %s with the API server %s, a worker on %s, the kubelets %s", to, cpTalos, api, wTalos, kubelet)
								}
							}
						}
					}
				}
			}
			for _, sort := range slices.Sorted(maps.Keys(apart)) {
				t.Errorf("%d clusters: %s\n  the first: %s", apart[sort], sort, first[sort])
			}
			if judged < asked/10 {
				t.Errorf("the hub judged %d of %d clusters: too few for the comparison to say anything", judged, asked)
			}
			t.Logf("%d clusters, %d judged by the hub, %d with nothing to install", asked, judged, same)
		})
	}
}

// mixedCluster is a control plane whose three components are of the version
// api, and a worker; both machines run the kubelet.
func mixedCluster(kind server.UpgradeKind, to, cpTalos, wTalos, api, kubelet string) *cluster {
	c := newKubeCluster(1, 1, api)
	cp, w := c.m("10.0.0.10"), c.m("10.0.1.10")
	cp.version, w.version = cpTalos, wTalos
	for _, m := range c.machines {
		m.kc.active["kubelet"] = "ghcr.io/siderolabs/kubelet:" + kubelet
		m.kc.stored = maps.Clone(m.kc.active)
		m.kc.run(m, c.clock)
		if kind == server.UpgradeKindTalos {
			// The engine of a Talos upgrade reads a plain configuration.
			m.kc, m.bootsTo = nil, to
		}
	}
	return c
}

// hubJudges is what the hub's checks of the target's path and of its
// Kubernetes say of that cluster together: a fail before an unknown. known
// is false for a view that does not tell the components' versions.
func hubJudges(kind server.UpgradeKind, to, cpTalos, wTalos, api, kubelet string, known bool) (server.UpgradeCheckResult, string) {
	c := upgradetargets.Cluster{ViewCurrent: true, ComponentsKnown: known, ControlPlaneVersions: []string{api, api, api},
		Machines: []upgradetargets.Machine{{ID: "cp", ControlPlane: true, Talos: cpTalos, Kubelet: kubelet}, {ID: "w", Talos: wTalos, Kubelet: kubelet}}}
	checks := []server.UpgradeCheck{upgradetargets.PathCheck(to, c), upgradetargets.KubernetesCheck(to, c)}
	if kind == server.UpgradeKindKubernetes {
		checks = []server.UpgradeCheck{upgradetargets.KubernetesPathCheck(to, c), upgradetargets.TalosSupportsCheck(to, c)}
	}
	said := make([]string, len(checks))
	result := server.UpgradeCheckPass
	for i, ch := range checks {
		said[i] = string(ch.Result) + "/" + string(ch.Reason)
		switch {
		case ch.Result == server.UpgradeCheckFail:
			result = ch.Result
		case ch.Result == server.UpgradeCheckUnknown && result != server.UpgradeCheckFail:
			result = ch.Result
		}
	}
	return result, strings.Join(said, ", ")
}

// reasonOf is the request's own reason, or the first of a machine.
func reasonOf(rep Report) string {
	if rep.Refused != "" {
		return string(rep.Refused)
	}
	for _, m := range rep.Machines {
		if m.Reason != "" {
			return string(m.Reason)
		}
	}
	return "no reason"
}

// The hub's check of etcd and the gate the agent holds before it touches a
// control plane, over every mix of members of one to three control planes.
// The hub reads the last report and the agent asks etcd itself, so this is
// about the rule and not the moment: over what the hub calls unsound no
// control plane is changed, and what it lets by the agent upgrades.
func TestTheHubsCheckOfEtcdAndTheAgentsGateAgree(t *testing.T) {
	yes, no := true, false
	states := []struct {
		name  string
		agent func(*fm)
		hub   []server.EtcdMember
	}{
		{"healthy", func(*fm) {}, []server.EtcdMember{{Healthy: &yes}}},
		{"without a leader", func(m *fm) { m.etcdSick = true }, []server.EtcdMember{{Healthy: &no}}},
		{"a learner", func(m *fm) { m.learner = true }, []server.EtcdMember{{Healthy: &yes, Learner: true}}},
		{"beside a member of no control plane", func(m *fm) { m.etcdExtra = true }, []server.EtcdMember{{Healthy: &yes}, {Healthy: &yes}}},
	}
	var mixes [][]int
	for a := range states {
		mixes = append(mixes, []int{a})
		for b := range states {
			mixes = append(mixes, []int{a, b})
			for d := range states {
				mixes = append(mixes, []int{a, b, d})
			}
		}
	}
	for _, mix := range mixes {
		c := newCluster(len(mix), 0)
		hub := upgradetargets.Cluster{ViewCurrent: true}
		var names []string
		for i, s := range mix {
			states[s].agent(c.machines[i])
			hub.Machines = append(hub.Machines, upgradetargets.Machine{ControlPlane: true})
			hub.Etcd = append(hub.Etcd, states[s].hub...)
			names = append(names, states[s].name)
		}
		said := upgradetargets.EtcdCheck(hub)
		// The hub warns of two control planes, and a person says yes to it.
		r := Request{ToVersion: target, AllowTwoControlPlanes: said.Reason == server.UpgradeCheckReasonTwoControlPlanes}
		rep := engine(t, c, c.machines[0].addr).Run(context.Background(), r, Control{})
		passes := said.Result == server.UpgradeCheckPass || said.Result == server.UpgradeCheckWarn
		if changed := len(c.writes) != 0; changed != passes {
			t.Errorf("%q: the hub: %s (%s); the agent: ended %q, %s, wrote %d", names, said.Result, said.Reason, rep.End, reasonOf(rep), len(c.writes))
		}
	}
}

// A request that names some machines: the hub's rule for taking it
// (upgradetargets.KubernetesRule) and the agent's plan, over every Talos on
// the control plane and on a worker the request does not name.
func TestTheHubsRuleOfAKubernetesRequestAndTheAgentAgree(t *testing.T) {
	talos := []string{"v1.12.9", "v1.13.13", "v1.14.5", "v1.15.0"}
	// Talos 1.12 supports the first target by its tables, and the agent does
	// not upgrade Kubernetes on it.
	for _, step := range []struct{ runs, to string }{{"v1.34.2", "v1.35.1"}, {"v1.36.3", "v1.36.7"}, {"v1.36.3", "v1.37.2"}} {
		runs, to := step.runs, step.to
		for _, cp := range talos {
			for _, w := range talos {
				for _, whole := range []bool{true, false} {
					c := mixedCluster(server.UpgradeKindKubernetes, to, cp, w, runs, runs)
					hub := upgradetargets.Cluster{ViewCurrent: true, ComponentsKnown: true, ControlPlaneVersions: []string{runs},
						Machines: []upgradetargets.Machine{{ID: "cp", ControlPlane: true, Talos: cp, Kubelet: runs}, {ID: "w", Talos: w, Kubelet: runs}}}
					var chosen []string
					r := kreq(to)
					if !whole {
						chosen, r.Machines = []string{"cp"}, []string{"10.0.0.10"}
					}
					rule := upgradetargets.KubernetesRule(to, hub, chosen)
					rep := kubeEngine(t, c, "10.0.0.10").Run(context.Background(), r, Control{})
					if refused := rep.End == EndRefused || rep.End == EndPathRefused; refused != (rule != "") {
						t.Errorf("to %s, a control plane on Talos %s, a worker on %s, the whole cluster %v: the hub's rule %q; the agent: ended %q, %s",
							to, cp, w, whole, rule, rep.End, reasonOf(rep))
					}
				}
			}
		}
	}
}
