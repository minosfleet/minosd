package apply

import (
	"bytes"
	"context"
	"slices"
	"strings"
	"testing"
)

// chosenRun runs the 1.13 label change on the machines named by addrs.
func chosenRun(t *testing.T, c *cluster, addrs ...string) Report {
	t.Helper()
	return c.engine(t, &events{}, nil).runChosen(context.Background(), labels["1.13"], addrs, nil)
}

// A rollout limited to chosen machines changes them, in the usual order,
// and no other: the others are not chosen. A worker not chosen is not even
// read; a control plane's configuration is read once for the cluster's
// secrets and once before each chosen machine's try, for the controller
// manager's node monitor, and never for a change.
func TestARolloutOfChosenMachinesChangesOnlyThem(t *testing.T) {
	c := newCluster(t, "1.13", "cp", "worker", "worker", "worker")
	r := chosenRun(t, c, c.byHost("worker-d").addr, c.byHost("worker-b").addr)
	wantOutcome(t, c, r, "cp-a notChosen", "worker-b confirmed", "worker-c notChosen", "worker-d confirmed")
	wantApplies(t, c, "worker-b try", "worker-b no-reboot", "worker-d try", "worker-d no-reboot")
	if n := c.byHost("worker-c"); n.reads != 0 {
		t.Errorf("worker-c was not chosen and its configuration was read %d times", n.reads)
	}
	if n := c.byHost("cp-a"); n.reads != 3 {
		t.Errorf("cp-a was not chosen and its configuration was read %d times, want once for the cluster's secrets and once for each of the 2 chosen machines", n.reads)
	}
}

// Choosing a worker does not weaken the gates: every control plane of the
// cluster is still gated before the worker is begun, chosen or not.
func TestAChosenWorkerWaitsForEveryControlPlane(t *testing.T) {
	c := newCluster(t, "1.13", "cp", "cp", "worker")
	c.byHost("cp-b").sickBefore = true
	r := chosenRun(t, c, c.byHost("worker-c").addr)
	wantOutcome(t, c, r, "cp-a notChosen", "cp-b notChosen", "worker-c skipped controlPlanesUnhealthy")
	wantApplies(t, c)
}

// A chosen control plane is gated as in a rollout of every machine: every
// control plane of the cluster, chosen or not, before it; it is kept when
// they all pass, and refused when one that is not chosen does not.
func TestAChosenControlPlaneWaitsForTheOthers(t *testing.T) {
	c := newCluster(t, "1.13", "cp", "cp", "worker")
	r := chosenRun(t, c, c.byHost("cp-b").addr)
	wantOutcome(t, c, r, "cp-a notChosen", "cp-b confirmed", "worker-c notChosen")
	wantApplies(t, c, "cp-b try", "cp-b no-reboot")

	c = newCluster(t, "1.13", "cp", "cp", "worker")
	c.byHost("cp-a").sickBefore = true
	r = chosenRun(t, c, c.byHost("cp-b").addr)
	wantOutcome(t, c, r, "cp-a notChosen", "cp-b refused notHealthyBefore", "worker-c notChosen")
	wantApplies(t, c)
}

// A chosen machine that is no member by that name refuses the rollout
// before any machine is read for a change: the owner chose it, and the
// machines that are left are not what was confirmed.
func TestAChosenMachineThatIsGoneRefusesTheRollout(t *testing.T) {
	c := newCluster(t, "1.13", "cp", "worker")
	r := chosenRun(t, c, c.byHost("worker-b").addr, "10.99.0.99")
	if r.Refused != ReasonChosenGone || len(r.Machines) != 0 {
		t.Errorf("a chosen machine that is gone: %q %+v", r.Refused, r.Machines)
	}
	wantApplies(t, c)
	for _, n := range c.nodes {
		if n.reads != 0 {
			t.Errorf("%s was read for a change in a refused rollout", n.hostname)
		}
	}
}

// A machine on two networks is named and read at its node IP, as the
// agent's snapshots name it, not at the first address Talos lists; a
// choice of its other address names no machine.
func TestAMachineIsNamedByItsNodeIP(t *testing.T) {
	c := newCluster(t, "1.13", "cp", "worker")
	w := c.byHost("worker-b")
	w.lower = "10.7.0.2"
	r := chosenRun(t, c, w.addr)
	wantOutcome(t, c, r, "cp-a notChosen", "worker-b confirmed")
	if w.nodeIPs == 0 {
		t.Error("the worker's node IP was not read")
	}

	c = newCluster(t, "1.13", "cp", "worker")
	c.byHost("worker-b").lower = "10.7.0.2"
	if r := chosenRun(t, c, "10.7.0.2"); r.Refused != ReasonChosenGone {
		t.Errorf("a machine chosen by an address it is not named by: %q", r.Refused)
	}
	wantApplies(t, c)
}

// A node IP that is none of the member's addresses is another machine's: a
// member that answers so at every address is not named, and the rollout is
// refused rather than sent to the machine that answers there. A node IP
// that cannot be read names the member by a guess: it cannot be told apart
// from a chosen machine at another of its addresses, and the rollout is
// refused too.
func TestANodeIPNotReadIsNotAGuessForAChoice(t *testing.T) {
	c := newCluster(t, "1.13", "worker", "worker")
	a := c.byHost("worker-a")
	a.lower, a.nodeIPNone = "10.7.0.1", true
	if r := chosenRun(t, c, "10.7.0.1"); r.Refused != ReasonMembers {
		t.Errorf("another machine answers at every address of a chosen member: %q %+v", r.Refused, r.Machines)
	}
	wantApplies(t, c)

	c = newCluster(t, "1.13", "worker", "worker")
	a = c.byHost("worker-a")
	a.lower, a.nodeIPErr = "10.7.0.1", true
	if r := chosenRun(t, c, a.addr); r.Refused != ReasonMembers {
		t.Errorf("a chosen address of a member whose node IP was not read: %q", r.Refused)
	}
	wantApplies(t, c)

	// A member whose node IP was not read and that none of the choice
	// could name does not hold the rollout of another; the read that
	// failed is said in one line.
	c = newCluster(t, "1.13", "worker", "worker")
	c.byHost("worker-a").nodeIPErr = true
	var log bytes.Buffer
	r := c.engine(t, &events{}, &log).runChosen(context.Background(), labels["1.13"], []string{c.byHost("worker-b").addr}, nil)
	wantOutcome(t, c, r, "worker-a notChosen", "worker-b confirmed")
	if n := strings.Count(log.String(), `"msg":"agent: apply: naming the machines by their node IP"`); n != 1 || !strings.Contains(log.String(), `"notRead":1`) {
		t.Errorf("the naming pass with a read that failed was said %d times:\n%s", n, log.String())
	}
}

// The control plane that held the cluster's virtual IP is switched off and
// another one holds it now; discovery lists the gone one with it still,
// first. The gone machine is itself, at its own address, and not a second
// reading of the holder: the rollout stops for it as for any control plane
// that does not answer, and nothing is applied.
func TestADeadHolderOfTheVirtualIPIsItself(t *testing.T) {
	for name, chosen := range map[string]string{"every machine": "", "one worker": "worker-d"} {
		t.Run(name, func(t *testing.T) {
			c := newCluster(t, "1.13", "cp", "cp", "cp", "worker")
			dead, holder := c.byHost("cp-a"), c.byHost("cp-b")
			dead.lower, dead.gone, holder.lower = "10.0.0.1", true, "10.0.0.1"
			var addrs []string
			if chosen != "" {
				addrs = append(addrs, c.byHost(chosen).addr)
			}
			r := chosenRun(t, c, addrs...)
			var named []string
			for _, m := range r.Machines {
				named = append(named, m.Machine)
				if m.State == Confirmed {
					t.Errorf("%s was changed", m.Machine)
				}
			}
			if r.Refused != "" || !slices.Equal(named, c.order) {
				t.Errorf("refused %q, the machines are %v; want %v", r.Refused, named, c.order)
			}
			if chosen != "" {
				wantOutcome(t, c, r, "cp-a notChosen", "cp-b notChosen", "cp-c notChosen", "worker-d skipped controlPlanesUnhealthy")
			}
			wantApplies(t, c)
		})
	}
}

// Two workers share an address, listed first for both; the one that held
// it before is switched off, and the read of the node IP there fails once.
// Nobody can be told at that address: a rollout of every machine refuses
// the gone worker as one that does not answer, and writes nothing there,
// where the other worker would take it.
func TestAnAddressThatDoesNotSayWhoseItIsIsNotWrittenTo(t *testing.T) {
	c := newCluster(t, "1.13", "cp", "worker", "worker")
	dead, holder := c.byHost("worker-b"), c.byHost("worker-c")
	dead.lower, dead.gone = "10.7.0.1", true
	holder.lower, holder.nodeIPErrs = "10.7.0.1", 1
	r := chosenRun(t, c)
	if r.Refused != "" || len(r.Machines) != 3 {
		t.Fatalf("refused %q: %+v", r.Refused, r.Machines)
	}
	if m := r.Machines[1]; m.Machine != "10.7.0.1" || m.State != Refused || m.Reason != ReasonUnreachable {
		t.Errorf("the gone worker is %s, %s %s; want refused as one that does not answer", m.Machine, m.State, m.Reason)
	}
	if len(c.applies) != 0 {
		t.Errorf("written: %v", c.applies)
	}
}

// The same machine left mid-way by the session taken over: its change is
// neither kept nor made again at an address where another machine may
// answer, whether the rollout goes on or had stopped at another machine.
// It ends as one whose configuration cannot be read.
func TestATakeoverWritesToNoAddressThatDoesNotSayWhoseItIs(t *testing.T) {
	for name, stopped := range map[string]bool{"goes on": false, "had stopped": true} {
		t.Run(name, func(t *testing.T) {
			c := newCluster(t, "1.13", "cp", "worker", "worker")
			dead, holder := c.byHost("worker-b"), c.byHost("worker-c")
			dead.lower, dead.gone = "10.7.0.1", true
			holder.lower, holder.nodeIPErrs = "10.7.0.1", 1
			last := []MachineResult{{Machine: "10.7.0.1", State: Applying}}
			if stopped {
				last = append(last, MachineResult{Machine: holder.addr, State: RolledBack, Reason: ReasonGates})
				// The change runs there under a try: a judged one is kept.
				holder.active = patched(t, holder.active, labels["1.13"])
			}
			r := takenOver(t, c, last)
			i := slices.IndexFunc(r.Machines, func(m MachineResult) bool { return m.Machine == "10.7.0.1" })
			if r.Refused != "" || i < 0 {
				t.Fatalf("refused %q: %+v", r.Refused, r.Machines)
			}
			if m := r.Machines[i]; m.State != Failed || m.Reason != ReasonUnreachable {
				t.Errorf("the gone worker is %s, %s; want failed as one that does not answer", m.State, m.Reason)
			}
			// The control plane, which answers for itself, may go first.
			if slices.ContainsFunc(c.applies, func(a string) bool { return strings.HasPrefix(a, "10.7.0.1 ") }) {
				t.Errorf("written: %v", c.applies)
			}
		})
	}
}

// A control plane that is gone, not chosen, and named by a virtual IP
// because its node IP could not be read there: the machine that holds the
// address answers every Talos read for it, but no Node has that address, so
// the API server gate does not pass and no worker is rolled with a control
// plane down. A healthy one whose node IP was not read once, at its own
// address, holds nothing.
func TestAGoneControlPlaneDoesNotPassTheGatesByTheHoldersHealth(t *testing.T) {
	for name, gone := range map[string]bool{"gone": true, "not read once": false} {
		t.Run(name, func(t *testing.T) {
			c := newCluster(t, "1.13", "cp", "cp", "cp", "worker")
			b, holder, w := c.byHost("cp-b"), c.byHost("cp-c"), c.byHost("worker-d")
			if gone {
				b.lower, b.gone = "10.7.0.1", true
				holder.lower, holder.nodeIPErrs = "10.7.0.1", 1
			} else {
				b.nodeIPErrs = 1
			}
			r := chosenRun(t, c, w.addr)
			got := r.Machines[len(r.Machines)-1]
			if r.Refused != "" || got.Machine != w.addr {
				t.Fatalf("refused %q: %+v", r.Refused, r.Machines)
			}
			if gone && (got.State == Confirmed || len(c.applies) != 0) {
				t.Errorf("the worker is %s, %s; written: %v; want nothing written with a control plane down", got.State, got.Reason, c.applies)
			}
			if !gone && got.State != Confirmed {
				t.Errorf("the worker is %s, %s; want confirmed", got.State, got.Reason)
			}
		})
	}
}

// A rollout of every machine still takes every machine: nothing is not
// chosen.
func TestARolloutOfEveryMachineHasNoneNotChosen(t *testing.T) {
	c := newCluster(t, "1.13", "cp", "worker")
	r := chosenRun(t, c)
	wantOutcome(t, c, r, "cp-a confirmed", "worker-b confirmed")
}

// A machine listed from a Kubernetes Node is named only by a node IP it
// gives itself that is one of its Node's addresses: a Node may name
// another machine's address (a control plane's), and a guess would apply
// to that machine under this one's role. Refused, nothing applied.
func TestANodeListedMachineIsNamedOnlyByItsOwnWord(t *testing.T) {
	for name, set := range map[string]func(n *fnode){
		"its node IP is none of its addresses": func(n *fnode) { n.nodeIPNone = true },
		"its node IP cannot be read":           func(n *fnode) { n.nodeIPErr = true },
	} {
		t.Run(name, func(t *testing.T) {
			c := newCluster(t, "1.13", "worker", "worker")
			a := c.byHost("worker-a")
			a.fromNode = true
			set(a)
			if r := chosenRun(t, c, c.byHost("worker-b").addr); r.Refused != ReasonMembers {
				t.Errorf("refused %q, want %q", r.Refused, ReasonMembers)
			}
			wantApplies(t, c)
		})
	}
}
