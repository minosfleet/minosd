package apply

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/minosfleet/minosd/internal/agent/compare"
	"github.com/minosfleet/minosd/internal/link/linkclient"
	"github.com/minosfleet/minosd/internal/machinekeys"
)

// The serial numbers of the fake cluster's machines, by address, as the
// test plants them; a machine with none planted has none.
var (
	serialsMu sync.Mutex
	serials   = map[string]string{}
	// later, when not nil, replaces serials once every machine was read
	// once: a key that moves after the rollout began.
	later    map[string]string
	keyReads int
)

func resetSerials(t *testing.T) {
	t.Helper()
	clear := func() {
		serialsMu.Lock()
		defer serialsMu.Unlock()
		serials, later, keyReads = map[string]string{}, nil, 0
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
	if keyReads++; later != nil && keyReads > len(f.c.nodes) {
		serials, later = later, nil
	}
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

// A key that moves after the rollout began: at the turn of the machine the
// layer reaches, the keys are matched again on every member, and the
// machine is refused when they no longer give it alone; nothing is sent
// to it.
func TestAMatchLayerIsMatchedAgainAtItsMachinesTurn(t *testing.T) {
	resetLabels(t)
	resetSerials(t)
	c := newCluster(t, "1.13", "cp", "worker", "worker")
	b, w := c.byHost("worker-b"), c.byHost("worker-c")
	serialsMu.Lock()
	serials[b.addr] = "SN-7"
	later = map[string]string{b.addr: "SN-7", w.addr: "SN-7"}
	serialsMu.Unlock()
	r := layersRun(t, c, "", matchLayer(machinekeys.Keys{Serial: "SN-7"}, b.addr))
	if r.Refused != "" {
		t.Fatalf("the rollout was refused at its start: %q", r.Refused)
	}
	wantOutcome(t, c, r, "cp-a refused noChange", "worker-b refused "+string(ReasonMembers), "worker-c refused noChange")
	wantApplies(t, c)
}

// The keys are matched on every member, chosen or not: a second machine
// with them outside the chosen ones refuses the rollout. A Talos API that
// cannot be opened for the match refuses it too, never lets it through.
func TestAMatchLayerIsHeldOnEveryMemberAndRefusedUnread(t *testing.T) {
	resetLabels(t)
	resetSerials(t)
	c := newCluster(t, "1.13", "cp", "worker", "worker")
	b, w := c.byHost("worker-b"), c.byHost("worker-c")
	serialsMu.Lock()
	serials[b.addr], serials[w.addr] = "SN-7", "SN-7"
	serialsMu.Unlock()
	ps, err := compare.Parts(linkclient.Intent{Version: 5, Layers: []linkclient.Layer{matchLayer(machinekeys.Keys{Serial: "SN-7"}, b.addr)}})
	if err != nil {
		t.Fatal(err)
	}
	if r := c.engine(t, &events{}, nil).RunParts(context.Background(), ps, []string{b.addr}, nil); r.Refused != ReasonMembers {
		t.Errorf("a second holder not chosen: %q %+v", r.Refused, r.Machines)
	}
	wantApplies(t, c)

	resetSerials(t)
	d := newCluster(t, "1.13", "cp", "worker", "worker")
	d.openErr, d.opensLeft = errors.New("gone"), 1
	r := layersRun(t, d, "", matchLayer(machinekeys.Keys{Hostname: "worker-b"}, d.byHost("worker-b").addr))
	if r.Refused != ReasonUnreachable {
		t.Errorf("the API gone at the match: %q %+v", r.Refused, r.Machines)
	}
	wantApplies(t, d)
}
