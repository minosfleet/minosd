package apply

import (
	"context"
	"sync"
	"testing"

	"github.com/minosfleet/minosd/internal/link/linkclient"
	"github.com/minosfleet/minosd/internal/machinekeys"
)

// The serial numbers of the fake cluster's machines, by address, as the
// test plants them; a machine with none planted has none.
var (
	serialsMu sync.Mutex
	serials   = map[string]string{}
)

func resetSerials(t *testing.T) {
	t.Helper()
	clear := func() {
		serialsMu.Lock()
		defer serialsMu.Unlock()
		serials = map[string]string{}
	}
	clear()
	t.Cleanup(clear)
}

func (f *fake) MachineKeys(_ context.Context, a string) machinekeys.Seen {
	f.c.mu.Lock()
	n, ok := f.c.nodes[a]
	f.c.mu.Unlock()
	if !ok {
		return machinekeys.Seen{Name: a}
	}
	serialsMu.Lock()
	defer serialsMu.Unlock()
	return machinekeys.Seen{Name: a, Hostnames: []string{n.hostname}, HostnameKnown: true, MACsKnown: true, Serial: serials[a], SerialKnown: true}
}

func matchLayer(keys machinekeys.Keys, resolved string) linkclient.Layer {
	return linkclient.Layer{ID: "ly-k", Rank: linkclient.RankMachine, Match: &keys, Machine: resolved, Patches: set("minosd.io/layer", "keys")}
}

// A layer that names its machine by keys changes the machine the hub
// resolved it to, while the keys, matched on every member read at the
// rollout's start, give that machine alone; when they give another
// machine, or several, the rollout is refused before any machine is read
// for a change.
func TestAMatchLayerChangesOnlyTheMachineItWasResolvedTo(t *testing.T) {
	resetLabels(t)
	resetSerials(t)
	c := newCluster(t, "1.13", "cp", "worker", "worker")
	b := c.byHost("worker-b")
	r := layersRun(t, c, "", matchLayer(machinekeys.Keys{Hostname: "worker-b"}, b.addr))
	wantOutcome(t, c, r, "cp-a refused noChange", "worker-b confirmed", "worker-c refused noChange")
	wantApplies(t, c, "worker-b try", "worker-b no-reboot")
	if got := labelOn(t, c, "worker-b", "minosd.io/layer"); got != "keys" {
		t.Errorf("worker-b holds %q", got)
	}

	for _, tc := range []struct {
		name  string
		keys  machinekeys.Keys
		plant map[string]string
	}{
		{"the keys give another machine now", machinekeys.Keys{Hostname: "worker-c"}, nil},
		{"the keys give two machines", machinekeys.Keys{Serial: "SN-7"}, map[string]string{"worker-b": "SN-7", "worker-c": "SN-7"}},
		{"the keys give none", machinekeys.Keys{Serial: "SN-8"}, nil},
	} {
		resetLabels(t)
		resetSerials(t)
		c := newCluster(t, "1.13", "cp", "worker", "worker")
		serialsMu.Lock()
		for host, s := range tc.plant {
			serials[c.byHost(host).addr] = s
		}
		serialsMu.Unlock()
		r := layersRun(t, c, set("minosd.io/all", "1"), matchLayer(tc.keys, c.byHost("worker-b").addr))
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
