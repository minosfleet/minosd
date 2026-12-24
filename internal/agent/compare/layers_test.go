package compare

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"slices"
	"testing"
	"time"

	"go.yaml.in/yaml/v3"

	"github.com/minosfleet/minosd/internal/agent/observe"
	"github.com/minosfleet/minosd/internal/intent"
	"github.com/minosfleet/minosd/internal/link/linkclient"
)

func label(v string) string {
	return "machine:\n  nodeLabels:\n    minosd.io/layer-test: \"" + v + "\"\n"
}

// parts reads an intent of a text and layers as the hub gives it.
func parts(t *testing.T, text string, layers ...linkclient.Layer) []Part {
	t.Helper()
	p, err := Parts(linkclient.Intent{Contract: "1.13", Patches: text, Version: 2, Layers: layers})
	if err != nil {
		t.Fatalf("the parts: %v", err)
	}
	return p
}

func roleLayer(id, role, text string) linkclient.Layer {
	return linkclient.Layer{ID: id, Rank: linkclient.RankRole, Role: role, Patches: text}
}
func labelsLayer(id string, labels map[string]string, text string) linkclient.Layer {
	return linkclient.Layer{ID: id, Rank: linkclient.RankLabels, Labels: labels, Patches: text}
}
func machineLayer(id, addr, text string) linkclient.Layer {
	return linkclient.Layer{ID: id, Rank: linkclient.RankMachine, Machine: addr, Patches: text}
}

// effectiveAt is the value of the label a machine is held to, and the layer
// it is of ("" for the text, also where no part sets it: then the value is
// "" too).
func effectiveAt(t *testing.T, ps []Part, f Facts) (value, layer string) {
	t.Helper()
	merged, leaves, _, err := MergeSettings(ps, f)
	if err != nil {
		t.Fatalf("MergeSettings: %v", err)
	}
	var m struct {
		Machine struct {
			NodeLabels map[string]string `yaml:"nodeLabels"`
		} `yaml:"machine"`
	}
	if err := yaml.Unmarshal([]byte(merged), &m); err != nil {
		t.Fatal(err)
	}
	return m.Machine.NodeLabels["minosd.io/layer-test"], sourceOf(leaves, intent.Path{Document: "v1alpha1", Path: `machine.nodeLabels."minosd.io/layer-test"`})
}

// On the same field a narrower part wins, whatever order the layers come
// in: the text, then a role, then labels, then one machine; inside a rank
// by position, then by id (two role layers at one position: the later id).
func TestANarrowerLayerWinsOnTheSameField(t *testing.T) {
	ps := parts(t, label("text"),
		machineLayer("ly-m", "10.0.0.2", label("machine")),
		labelsLayer("ly-l", map[string]string{"pool": "a"}, label("labels")),
		roleLayer("ly-r2", "worker", label("role-later")),
		roleLayer("ly-r1", "worker", label("role")),
	)
	worker := func(addr string, labels map[string]string) Facts {
		return Facts{Address: addr, RoleKnown: true, Labels: labels, LabelsKnown: true}
	}
	for _, c := range []struct {
		name      string
		f         Facts
		want, lay string
	}{
		{"a control plane", Facts{Address: "10.0.0.1", ControlPlane: true, RoleKnown: true, LabelsKnown: true}, "text", ""},
		{"a worker", worker("10.0.0.3", nil), "role-later", "ly-r2"},
		{"a worker of the pool", worker("10.0.0.4", map[string]string{"pool": "a", "zone": "x"}), "labels", "ly-l"},
		{"the machine of the machine layer", worker("10.0.0.2", map[string]string{"pool": "a"}), "machine", "ly-m"},
	} {
		if v, layer := effectiveAt(t, ps, c.f); v != c.want || layer != c.lay {
			t.Errorf("%s: held to %q of layer %q, want %q of %q", c.name, v, layer, c.want, c.lay)
		}
	}
}

// A label layer reaches a machine only when every label it names is the
// node's, with the value it names; a machine layer only its machine.
func TestWhatALayerReaches(t *testing.T) {
	ps := parts(t, "", labelsLayer("ly-l", map[string]string{"pool": "a", "zone": "x"}, label("labels")))
	for _, c := range []struct {
		labels map[string]string
		reach  bool
	}{
		{map[string]string{"pool": "a", "zone": "x", "other": "y"}, true},
		{map[string]string{"pool": "a"}, false},
		{map[string]string{"pool": "a", "zone": "y"}, false},
		{nil, false},
	} {
		v, _ := effectiveAt(t, ps, Facts{Address: "10.0.0.1", RoleKnown: true, Labels: c.labels, LabelsKnown: true})
		if (v == "labels") != c.reach {
			t.Errorf("labels %v: held to %q, want it reached: %v", c.labels, v, c.reach)
		}
	}
	ps = parts(t, "", machineLayer("ly-m", "10.0.0.2", label("m")), machineLayer("ly-none", "", label("none")))
	if v, _ := effectiveAt(t, ps, Facts{Address: "10.0.0.1", RoleKnown: true}); v != "" {
		t.Errorf("a machine layer reached another machine: %q", v)
	}
	if v, _ := effectiveAt(t, ps, Facts{Address: "10.0.0.2", RoleKnown: true}); v != "m" {
		t.Errorf("a machine layer did not reach its machine: %q", v)
	}
}

// What cannot be told is not guessed: a label layer on a machine whose
// labels are unknown, a role layer on a machine whose role is unknown.
func TestWhatCannotBeToldIsNotGuessed(t *testing.T) {
	for name, c := range map[string]struct {
		layer linkclient.Layer
		f     Facts
	}{
		"unknown labels":  {labelsLayer("ly-l", map[string]string{"pool": "a"}, label("x")), Facts{Address: "10.0.0.1", RoleKnown: true}},
		"an unknown role": {roleLayer("ly-r", "worker", label("x")), Facts{Address: "10.0.0.1", LabelsKnown: true}},
	} {
		if _, _, _, err := MergeSettings(parts(t, "", c.layer), c.f); !errors.Is(err, ErrUnknownFacts) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// labelReader is the pass's reader with the labels of each node.
type labelReader struct {
	*reader
	labels map[string]map[string]string
	reads  []string
}

func (r *labelReader) NodeLabels(_ context.Context, n string) (map[string]string, error) {
	r.reads = append(r.reads, n)
	l, ok := r.labels[n]
	if !ok {
		return nil, observe.ErrNodeLabels
	}
	return l, nil
}

// A pass compares each machine with the parts that reach it, names the
// layer of each path, and reports a machine whose labels a label layer
// needs and cannot be read as not compared. The labels are read only when
// a layer selects by them.
func TestAPassComparesEachMachineOnWhatReachesIt(t *testing.T) {
	machines := lineCluster(t, "1.13", "", label("role"))
	r := &labelReader{
		reader: &reader{tags: map[string]string{"10.0.0.1": "v1.13.12", "10.0.0.2": "v1.13.12", "10.0.0.3": "v1.13.12", "10.0.0.4": "v1.13.12"},
			configs: map[string][]byte{"10.0.0.1": machines[0], "10.0.0.2": machines[1], "10.0.0.3": machines[1], "10.0.0.4": machines[1]}},
		labels: map[string]map[string]string{"10.0.0.1": {}, "10.0.0.2": {"pool": "a"}, "10.0.0.3": {}},
	}
	p := &Pass{Open: func(context.Context) (observe.TalosReader, error) { return r, nil }, MachineTimeout: 5 * time.Second,
		Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	in := linkclient.Intent{Contract: "1.13", Version: 4, Digest: intent.Digest("set"), Layers: []linkclient.Layer{
		roleLayer("ly-r", "worker", label("role")),
		labelsLayer("ly-l", map[string]string{"pool": "a"}, label("pool")),
	}}
	got := p.Compare(context.Background(), in, []string{"10.0.0.1", "10.0.0.2", "10.0.0.3", "10.0.0.4"})
	if len(got) != 4 {
		t.Fatalf("%d reports", len(got))
	}
	if got[0].NotCompared || len(got[0].Paths) != 0 || len(got[0].Reached) != 0 {
		t.Errorf("a control plane no layer reaches is held to the base: %+v", got[0])
	}
	if p := got[1].Paths; got[1].NotCompared || len(p) != 1 || p[0].Layer != "ly-l" || p[0].State != linkclient.Differs || !slices.Equal(got[1].Reached, []string{"ly-r", "ly-l"}) {
		t.Errorf("the worker of the pool: %+v", got[1])
	}
	if got[2].NotCompared || len(got[2].Paths) != 0 || !slices.Equal(got[2].Reached, []string{"ly-r"}) {
		t.Errorf("a worker of the role layer only: %+v", got[2])
	}
	if !got[3].NotCompared || got[3].Why != linkclient.NotRead {
		t.Errorf("a worker whose labels cannot be read: %+v", got[3])
	}
	for _, rep := range got {
		if rep.IntentVersion != 4 || rep.IntentDigest != in.Digest {
			t.Errorf("a report not of the set: %+v", rep)
		}
	}
	if len(r.reads) != 4 {
		t.Errorf("the labels were read %d times, want once per machine", len(r.reads))
	}

	// No label layer: no label is read.
	r.reads = nil
	in.Layers = in.Layers[:1]
	p.Compare(context.Background(), in, []string{"10.0.0.1", "10.0.0.2"})
	if len(r.reads) != 0 {
		t.Errorf("labels were read for an intent that selects by none: %v", r.reads)
	}
}
