package apply

import (
	"context"
	"errors"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/agent/compare"
	"github.com/minosfleet/minosd/internal/agent/observe"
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
	role := machinekeys.RoleWorker
	if n.cp {
		role = machinekeys.RoleControlPlane
	}
	if rolesUnread {
		role = ""
	}
	return machinekeys.Seen{Name: a, Hostnames: []string{n.hostname}, HostnameKnown: true, MACsKnown: true, Serial: serials[a], SerialKnown: true, Role: role}
}

// rolesUnread, when set, makes every machine's type a failed read.
var rolesUnread bool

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
	ps, err := compare.Parts(linkclient.Intent{Contract: c.line, Version: 5, Layers: []linkclient.Layer{matchLayer(machinekeys.Keys{Serial: "SN-7"}, b.addr)}})
	if err != nil {
		t.Fatal(err)
	}
	if r := c.engine(t, &events{}, nil).rollout(context.Background(), ps, []string{b.addr}, Batch{}, nil); r.Refused != ReasonMembers {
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

// A machine described as a worker that is a control plane: the layer for
// it says the role the description gave, and the agent holds the layer to
// the machine only when the machine's own type is that role. Otherwise
// (another role, or a type it could not read) the rollout is refused
// before any machine is read for a change: the control plane would get
// the control plane's role layers and a worker's own layer, validated for
// a worker.
func TestAMatchLayerIsRefusedOnAMachineOfAnotherRole(t *testing.T) {
	for _, tc := range []struct {
		name   string
		host   string
		role   string
		unread bool
		want   Reason
	}{
		{"described a worker, is a control plane", "cp-a", machinekeys.RoleWorker, false, ReasonMembers},
		{"described a control plane, is a worker", "worker-b", machinekeys.RoleControlPlane, false, ReasonMembers},
		{"its type not read", "worker-b", machinekeys.RoleWorker, true, ReasonMembers},
		{"of the role it is described as", "worker-b", machinekeys.RoleWorker, false, ""},
	} {
		resetLabels(t)
		resetSerials(t)
		rolesUnread = tc.unread
		c := newCluster(t, "1.13", "cp", "worker", "worker")
		r := layersRun(t, c, "", matchLayer(machinekeys.Keys{Hostname: tc.host, Role: tc.role}, c.byHost(tc.host).addr))
		rolesUnread = false
		if r.Refused != tc.want {
			t.Errorf("%s: refused %q %+v, want %q", tc.name, r.Refused, r.Machines, tc.want)
		}
		if tc.want == "" {
			continue
		}
		wantApplies(t, c)
		for _, n := range c.nodes {
			if n.reads != 0 {
				t.Errorf("%s: %s was read %d times for a change", tc.name, n.hostname, n.reads)
			}
		}
	}
}

// The Talos API the agent opens reads the machines' keys through its
// reader, with the Nodes or without: a rollout holds a layer that names its
// machine by keys, and a described machine, to the machine only with them,
// and refuses every one when they are unread. A reader that reads no keys
// gives none.
func TestTheTalosAPIReadsKeysThroughItsReader(t *testing.T) {
	resetSerials(t)
	c := newCluster(t, "1.13", "cp", "worker")
	c.x = newExt()
	for name, w := range map[string]Talos{"without Nodes": wrapTalos(&fake{c: c}, nil), "with Nodes": wrapTalos(&xfake{fake: &fake{c: c}}, nil)} {
		for i, s := range compare.ReadKeys(context.Background(), w, c.order, time.Second) {
			want := (&fake{c: c}).MachineKeys(context.Background(), c.order[i])
			if !reflect.DeepEqual(s, want) || !s.HostnameKnown || s.Role == "" {
				t.Errorf("%s: %s's keys read through the Talos API: %+v, want %+v", name, c.order[i], s, want)
			}
		}
	}
	bare := wrapTalos(struct{ observe.TalosReader }{&fake{c: c}}, nil)
	for _, s := range compare.ReadKeys(context.Background(), bare, c.order, time.Second) {
		if !reflect.DeepEqual(s, machinekeys.Seen{Name: s.Name}) {
			t.Errorf("a reader without keys: %+v, want none known", s)
		}
	}
}
