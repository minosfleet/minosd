package apply

import (
	"bytes"
	"context"
	"sync"
	"testing"

	"go.yaml.in/yaml/v3"

	"github.com/minosfleet/minosd/internal/agent/compare"
	"github.com/minosfleet/minosd/internal/agent/observe"
	"github.com/minosfleet/minosd/internal/link/linkclient"
)

// The node labels of the fake cluster: the labels each machine's active
// configuration sets (as Talos sets them on its Node), and those planted
// by the test as set by someone else; a machine in labelsFail has none
// that can be read. labelReads counts the reads of each machine.
var (
	labelsMu    sync.Mutex
	labelsPlant = map[string]map[string]string{}
	labelsFail  = map[string]bool{}
	labelReads  = map[string]int{}
)

func resetLabels(t *testing.T) {
	t.Helper()
	clear := func() {
		labelsMu.Lock()
		defer labelsMu.Unlock()
		labelsPlant, labelsFail, labelReads = map[string]map[string]string{}, map[string]bool{}, map[string]int{}
	}
	clear()
	t.Cleanup(clear)
}

// nodeLabelsOf are the labels a 1.13 configuration sets.
func nodeLabelsOf(t *testing.T, raw []byte) map[string]string {
	var doc struct {
		Machine struct {
			NodeLabels map[string]string `yaml:"nodeLabels"`
		} `yaml:"machine"`
	}
	dec := yaml.NewDecoder(bytes.NewReader(raw))
	if err := dec.Decode(&doc); err != nil {
		t.Fatalf("the fake's configuration: %v", err)
	}
	return doc.Machine.NodeLabels
}

func (f *fake) NodeLabels(_ context.Context, a string) (map[string]string, error) {
	labelsMu.Lock()
	labelReads[a]++
	labelsMu.Unlock()
	return f.labelsNow(a)
}

// labelsNow is NodeLabels, not counted.
func (f *fake) labelsNow(a string) (map[string]string, error) {
	f.c.mu.Lock()
	n, ok := f.c.nodes[a]
	var active []byte
	if ok {
		active = n.active
	}
	f.c.mu.Unlock()
	labelsMu.Lock()
	defer labelsMu.Unlock()
	if !ok || labelsFail[a] {
		return nil, observe.ErrNodeLabels
	}
	out := map[string]string{}
	for k, v := range nodeLabelsOf(f.c.t, active) {
		out[k] = v
	}
	for k, v := range labelsPlant[a] {
		out[k] = v
	}
	return out, nil
}

func layersRun(t *testing.T, c *cluster, text string, layers ...linkclient.Layer) Report {
	t.Helper()
	ps, err := compare.Parts(linkclient.Intent{Contract: c.line, Patches: text, Version: 5, Layers: layers})
	if err != nil {
		t.Fatalf("the parts: %v", err)
	}
	return c.engine(t, &events{}, nil).rollout(context.Background(), ps, nil, Batch{}, nil)
}

func set(key, v string) string { return "machine:\n  nodeLabels:\n    " + key + ": \"" + v + "\"\n" }

// labelOn is the value of a node label in a machine's active configuration.
func labelOn(t *testing.T, c *cluster, host, key string) string {
	t.Helper()
	return nodeLabelsOf(t, c.byHost(host).active)[key]
}

// Two layers on the same field: the narrower wins on the machine it
// reaches, the broader on the others; a control plane that neither the
// text nor a layer reaches ends "no change" with nothing sent to it.
func TestTwoLayersOnOneFieldTheNarrowerWins(t *testing.T) {
	resetLabels(t)
	c := newCluster(t, "1.13", "cp", "worker", "worker")
	b := c.byHost("worker-b")
	r := layersRun(t, c, "",
		linkclient.Layer{ID: "ly-m", Rank: linkclient.RankMachine, Machine: b.addr, Patches: set("minosd.io/layer", "machine")},
		linkclient.Layer{ID: "ly-r", Rank: linkclient.RankRole, Role: "worker", Patches: set("minosd.io/layer", "role")},
	)
	wantOutcome(t, c, r, "cp-a refused noChange", "worker-b confirmed", "worker-c confirmed")
	wantApplies(t, c, "worker-b try", "worker-b no-reboot", "worker-c try", "worker-c no-reboot")
	if got := labelOn(t, c, "worker-b", "minosd.io/layer"); got != "machine" {
		t.Errorf("worker-b holds %q, want the machine layer's value", got)
	}
	if got := labelOn(t, c, "worker-c", "minosd.io/layer"); got != "role" {
		t.Errorf("worker-c holds %q, want the role layer's value", got)
	}
	if got := labelOn(t, c, "cp-a", "minosd.io/layer"); got != "" {
		t.Errorf("cp-a was given %q", got)
	}
}

// Nothing is sent to a machine no part reaches that is already at its base:
// a layer for one machine changes that machine alone.
func TestAMachineNothingReachesIsNotChanged(t *testing.T) {
	resetLabels(t)
	c := newCluster(t, "1.13", "cp", "worker", "worker")
	b, before := c.byHost("worker-b"), c.byHost("worker-c").stored
	r := layersRun(t, c, "", linkclient.Layer{ID: "ly-m", Rank: linkclient.RankMachine, Machine: b.addr, Patches: set("minosd.io/layer", "one")})
	wantOutcome(t, c, r, "cp-a refused noChange", "worker-b confirmed", "worker-c refused noChange")
	wantApplies(t, c, "worker-b try", "worker-b no-reboot")
	if n := c.byHost("worker-c"); !bytes.Equal(n.stored, before) {
		t.Error("worker-c, which no part reaches, was changed")
	}
	// A machine layer whose machine the hub could not resolve refuses the
	// rollout instead: TestAMachineLayerThatNamesNoMemberRefuses.
}

// A label layer selects machines by the labels read before the rollout
// began, once each: a label the same rollout sets (here by the text, on
// every machine) selects no more machines in it.
func TestALabelLayerSelectsByTheLabelsReadBefore(t *testing.T) {
	resetLabels(t)
	c := newCluster(t, "1.13", "cp", "worker", "worker")
	b := c.byHost("worker-b")
	labelsMu.Lock()
	labelsPlant[b.addr] = map[string]string{"minosd.io/pool": "a"}
	labelsMu.Unlock()
	r := layersRun(t, c, set("minosd.io/pool", "a"),
		linkclient.Layer{ID: "ly-l", Rank: linkclient.RankLabels, Labels: map[string]string{"minosd.io/pool": "a"}, Patches: set("minosd.io/layer", "pool")})
	wantOutcome(t, c, r, "cp-a confirmed", "worker-b confirmed", "worker-c confirmed")
	for _, h := range []string{"cp-a", "worker-b", "worker-c"} {
		if got := labelOn(t, c, h, "minosd.io/pool"); got != "a" {
			t.Errorf("%s did not get the text's label: %q", h, got)
		}
	}
	if got := labelOn(t, c, "worker-b", "minosd.io/layer"); got != "pool" {
		t.Errorf("worker-b, of the pool before the rollout, holds %q", got)
	}
	for _, h := range []string{"cp-a", "worker-c"} {
		if got := labelOn(t, c, h, "minosd.io/layer"); got != "" {
			t.Errorf("%s was selected by a label the rollout set: %q", h, got)
		}
	}
	labelsMu.Lock()
	defer labelsMu.Unlock()
	for _, n := range c.nodes {
		if labelReads[n.addr] != 1 {
			t.Errorf("the labels of %s were read %d times, want once", n.hostname, labelReads[n.addr])
		}
	}
}

// A chosen machine whose labels cannot be read, while a layer selects by
// labels, refuses the rollout before anything is changed.
func TestUnreadableLabelsChangeNoMachine(t *testing.T) {
	resetLabels(t)
	c := newCluster(t, "1.13", "cp", "worker", "worker")
	labelsMu.Lock()
	labelsFail[c.byHost("worker-c").addr] = true
	labelsMu.Unlock()
	r := layersRun(t, c, set("minosd.io/all", "1"),
		linkclient.Layer{ID: "ly-l", Rank: linkclient.RankLabels, Labels: map[string]string{"minosd.io/pool": "a"}, Patches: set("minosd.io/layer", "pool")})
	wantOutcome(t, c, r, "cp-a skipped halted", "worker-b skipped halted", "worker-c refused labelsUnknown")
	wantApplies(t, c)
	for _, n := range c.nodes {
		if n.reads != 0 {
			t.Errorf("%s was read %d times for a change", n.hostname, n.reads)
		}
	}
}

// Without a label layer no label is read.
func TestNoLabelIsReadWithoutALabelLayer(t *testing.T) {
	resetLabels(t)
	c := newCluster(t, "1.13", "cp", "worker")
	layersRun(t, c, set("minosd.io/all", "1"), linkclient.Layer{ID: "ly-r", Rank: linkclient.RankRole, Role: "controlplane", Patches: set("minosd.io/cp", "1")})
	labelsMu.Lock()
	defer labelsMu.Unlock()
	if len(labelReads) != 0 {
		t.Errorf("labels were read: %v", labelReads)
	}
	if got := labelOn(t, c, "cp-a", "minosd.io/cp"); got != "1" {
		t.Errorf("the control plane's role layer: %q", got)
	}
	if got := labelOn(t, c, "worker-b", "minosd.io/cp"); got != "" {
		t.Errorf("the worker got the control plane's layer: %q", got)
	}
}

// A layer for one machine names it by its node IP: a member with several
// addresses whose node IP could not be read could be that machine, so a
// rollout of the whole cluster is refused before anything is read for a
// change, as a rollout of chosen machines is.
func TestAMachineLayerRefusesAMemberWhoseNameIsAGuess(t *testing.T) {
	resetLabels(t)
	c := newCluster(t, "1.13", "worker", "worker")
	a := c.byHost("worker-a")
	a.lower, a.nodeIPErr = "10.7.0.1", true
	r := layersRun(t, c, "", linkclient.Layer{ID: "ly-m", Rank: linkclient.RankMachine, Machine: a.addr, Patches: set("minosd.io/layer", "one")})
	if r.Refused != ReasonMembers || len(r.Machines) != 0 {
		t.Errorf("a machine layer with a member named by a guess: %q %+v", r.Refused, r.Machines)
	}
	wantApplies(t, c)
	for _, n := range c.nodes {
		if n.reads != 0 {
			t.Errorf("%s was read %d times for a change", n.hostname, n.reads)
		}
	}
	// Without a machine layer the same member is named by its first
	// address.
	c = newCluster(t, "1.13", "cp", "worker")
	a = c.byHost("worker-b")
	a.lower, a.nodeIPErr = "10.7.0.1", true
	if r := layersRun(t, c, set("minosd.io/all", "1")); r.Refused != "" {
		t.Errorf("a rollout of the text alone: %q", r.Refused)
	}
}

// A machine layer whose address is empty (the hub could not resolve it) or
// names no member read now (the machine's address changed since the hub's
// view) refuses the rollout before anything is read for a change: the
// machine it is for would otherwise be written without it.
func TestAMachineLayerThatNamesNoMemberRefuses(t *testing.T) {
	type run struct {
		name   string
		text   string
		chosen bool
	}
	for _, rn := range []run{{"the whole cluster", set("minosd.io/all", "1"), false}, {"chosen machines", set("minosd.io/all", "1"), true}, {"layers only", "", false}} {
		for _, addr := range []string{"", "10.99.0.9"} {
			resetLabels(t)
			c := newCluster(t, "1.13", "worker", "worker")
			ps, err := compare.Parts(linkclient.Intent{Contract: c.line, Patches: rn.text, Version: 5, Layers: []linkclient.Layer{
				{ID: "ly-m", Rank: linkclient.RankMachine, Machine: addr, Patches: set("minosd.io/all", "2")}}})
			if err != nil {
				t.Fatalf("the parts: %v", err)
			}
			var chosen []string
			if rn.chosen {
				chosen = []string{c.byHost("worker-b").addr}
			}
			r := c.engine(t, &events{}, nil).rollout(context.Background(), ps, chosen, Batch{}, nil)
			addr := rn.name + ", address " + addr
			if r.Refused != ReasonMembers || len(r.Machines) != 0 {
				t.Errorf("%s: %q %+v, want the rollout refused (%s)", addr, r.Refused, r.Machines, ReasonMembers)
			}
			wantApplies(t, c)
			for _, n := range c.nodes {
				if n.reads != 0 {
					t.Errorf("%s: %s was read %d times for a change", addr, n.hostname, n.reads)
				}
			}
		}
	}
}
