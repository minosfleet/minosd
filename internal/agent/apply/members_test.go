package apply

import (
	"context"
	"testing"

	"github.com/minosfleet/minosd/internal/agent/compare"
	"github.com/minosfleet/minosd/internal/link/linkclient"
	"github.com/minosfleet/minosd/internal/machinekeys"
)

// membersRun runs the text on the chosen machines of c, of an intent whose
// members are members.
func membersRun(t *testing.T, c *cluster, chosen []string, members ...linkclient.Member) Report {
	t.Helper()
	ps, err := compare.Parts(linkclient.Intent{Patches: set("minosd.io/described", "1"), Version: 5})
	if err != nil {
		t.Fatal(err)
	}
	return c.engine(t, &events{}, nil).RunBatched(context.Background(), ps, chosen, Batch{Members: members}, nil)
}

func member(keys machinekeys.Keys, resolved string) linkclient.Member {
	return linkclient.Member{ID: "wk-b", Keys: keys, Machine: resolved}
}

// An intent of described machines writes a chosen machine only while a
// member's keys give it alone, of the member's role, and the hub resolved
// the member to it; a chosen machine no member holds, a request of every
// machine, keys that give another machine, several, none or a role not
// read, refuse the rollout before any machine is read for a change.
func TestAnIntentOfDescribedMachinesWritesOnlyAMachineAMemberHolds(t *testing.T) {
	resetLabels(t)
	resetSerials(t)
	c := newCluster(t, "1.13", "cp", "worker", "worker")
	b := c.byHost("worker-b")
	r := membersRun(t, c, []string{b.addr}, member(machinekeys.Keys{Hostname: "worker-b", Role: machinekeys.RoleWorker}, b.addr))
	wantOutcome(t, c, r, "cp-a notChosen", "worker-b confirmed", "worker-c notChosen")
	wantApplies(t, c, "worker-b try", "worker-b no-reboot")

	for _, tc := range []struct {
		name   string
		chosen func(c *cluster) []string
		keys   machinekeys.Keys
		plant  map[string]string
		unread bool
	}{
		{"a chosen machine no member holds", func(c *cluster) []string { return []string{c.byHost("worker-b").addr, c.byHost("worker-c").addr} },
			machinekeys.Keys{Hostname: "worker-b", Role: machinekeys.RoleWorker}, nil, false},
		{"every machine", func(*cluster) []string { return nil }, machinekeys.Keys{Hostname: "worker-b", Role: machinekeys.RoleWorker}, nil, false},
		{"the keys give another machine", func(c *cluster) []string { return []string{c.byHost("worker-b").addr} },
			machinekeys.Keys{Hostname: "worker-c", Role: machinekeys.RoleWorker}, nil, false},
		{"the keys give two machines", func(c *cluster) []string { return []string{c.byHost("worker-b").addr} },
			machinekeys.Keys{Serial: "SN-7", Role: machinekeys.RoleWorker}, map[string]string{"worker-b": "SN-7", "worker-c": "SN-7"}, false},
		{"the keys give none", func(c *cluster) []string { return []string{c.byHost("worker-b").addr} },
			machinekeys.Keys{Serial: "SN-8", Role: machinekeys.RoleWorker}, nil, false},
		{"the member is of the other role", func(c *cluster) []string { return []string{c.byHost("worker-b").addr} },
			machinekeys.Keys{Hostname: "worker-b", Role: machinekeys.RoleControlPlane}, nil, false},
		{"the role is not read", func(c *cluster) []string { return []string{c.byHost("worker-b").addr} },
			machinekeys.Keys{Hostname: "worker-b", Role: machinekeys.RoleWorker}, nil, true},
	} {
		resetLabels(t)
		resetSerials(t)
		rolesUnread = tc.unread
		c := newCluster(t, "1.13", "cp", "worker", "worker")
		serialsMu.Lock()
		for host, s := range tc.plant {
			serials[c.byHost(host).addr] = s
		}
		serialsMu.Unlock()
		r := membersRun(t, c, tc.chosen(c), member(tc.keys, c.byHost("worker-b").addr))
		rolesUnread = false
		if r.Refused != ReasonMembers || len(r.Machines) != 0 {
			t.Errorf("%s: %q %+v, want the rollout refused (%s)", tc.name, r.Refused, r.Machines, ReasonMembers)
		}
		wantApplies(t, c)
		for _, n := range c.nodes {
			if n.reads != 0 {
				t.Errorf("%s: %s was read %d times for a change", tc.name, n.hostname, n.reads)
			}
		}
	}
}

// A rollout of every machine is not one of an intent of described
// machines, also when a member holds each machine of the cluster: it is
// refused before any machine is read for a change.
func TestAnIntentOfDescribedMachinesIsNeverRolledOutToEveryMachine(t *testing.T) {
	resetLabels(t)
	resetSerials(t)
	c := newCluster(t, "1.13", "cp", "worker", "worker")
	var members []linkclient.Member
	for _, n := range c.nodes {
		role := machinekeys.RoleWorker
		if n.cp {
			role = machinekeys.RoleControlPlane
		}
		members = append(members, linkclient.Member{ID: n.hostname, Keys: machinekeys.Keys{Hostname: n.hostname, Role: role}, Machine: n.addr})
	}
	r := membersRun(t, c, nil, members...)
	if r.Refused != ReasonMembers || len(r.Machines) != 0 {
		t.Errorf("every machine: %q %+v, want the rollout refused (%s)", r.Refused, r.Machines, ReasonMembers)
	}
	wantApplies(t, c)
	for _, n := range c.nodes {
		if n.reads != 0 {
			t.Errorf("%s was read %d times for a change", n.hostname, n.reads)
		}
	}
}

// A key that moves after the rollout began: at the machine's turn the
// members are matched again on every member of the cluster, and the
// machine is refused when its member no longer holds it; nothing is sent
// to it.
func TestAMemberIsMatchedAgainAtItsMachinesTurn(t *testing.T) {
	resetLabels(t)
	resetSerials(t)
	c := newCluster(t, "1.13", "cp", "worker", "worker")
	b, w := c.byHost("worker-b"), c.byHost("worker-c")
	serialsMu.Lock()
	serials[b.addr] = "SN-7"
	later = map[string]string{b.addr: "SN-7", w.addr: "SN-7"}
	serialsMu.Unlock()
	r := membersRun(t, c, []string{b.addr}, member(machinekeys.Keys{Serial: "SN-7", Role: machinekeys.RoleWorker}, b.addr))
	if r.Refused != "" {
		t.Fatalf("the rollout was refused at its start: %q", r.Refused)
	}
	wantOutcome(t, c, r, "cp-a notChosen", "worker-b refused "+string(ReasonMembers), "worker-c notChosen")
	wantApplies(t, c)
}
