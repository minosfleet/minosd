package compare

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/siderolabs/talos/pkg/machinery/config/machine"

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
	p, err := Parts(linkclient.Intent{Patches: text, Version: 2, Layers: layers})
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

// The one value a machine is held to at a path, and the layer it is of.
func effectiveAt(t *testing.T, ps []Part, f Facts) (value any, layer string, n int) {
	t.Helper()
	leaves, layers, err := Effective(ps, f)
	if err != nil {
		t.Fatalf("Effective: %v", err)
	}
	for i, l := range leaves {
		if l.Path.Path == "machine.nodeLabels.minosd.io/layer-test" || l.Path.Path == `machine.nodeLabels."minosd.io/layer-test"` {
			return l.Value, layers[i], len(leaves)
		}
	}
	return nil, "", len(leaves)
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
		v, layer, n := effectiveAt(t, ps, c.f)
		if v != c.want || layer != c.lay || n != 1 {
			t.Errorf("%s: held to %v of layer %q (%d leaves), want %q of %q", c.name, v, layer, n, c.want, c.lay)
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
		_, _, n := effectiveAt(t, ps, Facts{Address: "10.0.0.1", RoleKnown: true, Labels: c.labels, LabelsKnown: true})
		if (n == 1) != c.reach {
			t.Errorf("labels %v: reached %v, want %v", c.labels, n == 1, c.reach)
		}
	}
	ps = parts(t, "", machineLayer("ly-m", "10.0.0.2", label("m")), machineLayer("ly-none", "", label("none")))
	if _, _, n := effectiveAt(t, ps, Facts{Address: "10.0.0.1", RoleKnown: true}); n != 0 {
		t.Errorf("a machine layer reached another machine (%d leaves)", n)
	}
	if v, _, _ := effectiveAt(t, ps, Facts{Address: "10.0.0.2", RoleKnown: true}); v != "m" {
		t.Errorf("a machine layer did not reach its machine: %v", v)
	}
}

// What cannot be told is not guessed: a label layer on a machine whose
// labels are unknown, a role layer on a machine whose role is unknown, and
// a path of one part under a path of another.
func TestWhatCannotBeToldIsNotGuessed(t *testing.T) {
	if _, _, err := Effective(parts(t, "", labelsLayer("ly-l", map[string]string{"pool": "a"}, label("x"))), Facts{Address: "10.0.0.1", RoleKnown: true}); !errors.Is(err, ErrUnknownFacts) {
		t.Errorf("unknown labels: %v", err)
	}
	if _, _, err := Effective(parts(t, "", roleLayer("ly-r", "worker", label("x"))), Facts{Address: "10.0.0.1", LabelsKnown: true}); !errors.Is(err, ErrUnknownFacts) {
		t.Errorf("an unknown role: %v", err)
	}
	ps := parts(t, "machine:\n  nodeLabels: {}\n", roleLayer("ly-r", "worker", label("x")))
	if _, _, err := Effective(ps, Facts{Address: "10.0.0.1", RoleKnown: true}); !errors.Is(err, ErrUndecided) {
		t.Errorf("a path under another part's path: %v", err)
	}
	// The same parts on a machine the layer does not reach are no conflict.
	if leaves, _, err := Effective(ps, Facts{Address: "10.0.0.1", ControlPlane: true, RoleKnown: true}); err != nil || len(leaves) != 1 {
		t.Errorf("the text alone: %d leaves, %v", len(leaves), err)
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
// layer of each path, and reports a machine that nothing reaches, or whose
// labels a label layer needs and cannot be read, as not compared. The
// labels are read only when a layer selects by them.
func TestAPassComparesEachMachineOnWhatReachesIt(t *testing.T) {
	cp := node(t, "1.13", machine.TypeControlPlane, label("role"))
	worker := node(t, "1.13", machine.TypeWorker, label("role"))
	r := &labelReader{
		reader: &reader{tags: map[string]string{"10.0.0.1": "v1.13.12", "10.0.0.2": "v1.13.12", "10.0.0.3": "v1.13.12", "10.0.0.4": "v1.13.12"},
			configs: map[string][]byte{"10.0.0.1": cp, "10.0.0.2": worker, "10.0.0.3": worker, "10.0.0.4": worker}},
		labels: map[string]map[string]string{"10.0.0.1": {}, "10.0.0.2": {"pool": "a"}, "10.0.0.3": {}},
	}
	var logged bytes.Buffer
	t.Cleanup(func() {
		if t.Failed() {
			t.Log(logged.String())
		}
	})
	p := &Pass{Open: func(context.Context) (observe.TalosReader, error) { return r, nil }, MachineTimeout: time.Second,
		Log: slog.New(slog.NewTextHandler(&logged, nil))}
	in := linkclient.Intent{Version: 4, Digest: intent.Digest("set"), Layers: []linkclient.Layer{
		roleLayer("ly-r", "worker", label("role")),
		labelsLayer("ly-l", map[string]string{"pool": "a"}, label("pool")),
	}}
	got := p.Compare(context.Background(), in, []string{"10.0.0.1", "10.0.0.2", "10.0.0.3", "10.0.0.4"})
	if len(got) != 4 {
		t.Fatalf("%d reports", len(got))
	}
	if !got[0].NotCompared || got[0].Why != linkclient.NothingReaches {
		t.Errorf("a control plane no layer reaches: %+v", got[0])
	}
	if p := got[1].Paths; got[1].NotCompared || len(p) != 1 || p[0].Layer != "ly-l" || p[0].State != linkclient.Differs {
		t.Errorf("the worker of the pool: %+v", got[1])
	}
	if p := got[2].Paths; got[2].NotCompared || len(p) != 1 || p[0].Layer != "ly-r" || p[0].State != linkclient.Matches {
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

// An intent of the text alone is compared as before: every path of the
// text, named by no layer.
func TestAnIntentOfTheTextAloneNamesNoLayer(t *testing.T) {
	worker := node(t, "1.13", machine.TypeWorker, label("text"))
	r := &reader{tags: map[string]string{"10.0.0.2": "v1.13.12"}, configs: map[string][]byte{"10.0.0.2": worker}}
	p := &Pass{Open: func(context.Context) (observe.TalosReader, error) { return r, nil }, MachineTimeout: time.Second,
		Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	text := label("text")
	got := p.Compare(context.Background(), linkclient.Intent{Patches: text, Version: 1, Digest: intent.Digest(text)}, []string{"10.0.0.2"})
	if len(got) != 1 || got[0].NotCompared || len(got[0].Paths) != 1 || got[0].Paths[0].Layer != "" || got[0].Paths[0].State != linkclient.Matches {
		t.Errorf("the text alone: %+v", got)
	}
}

// leafAt is the leaf at a path and its layer; found is false for none.
func leafAt(t *testing.T, ps []Part, path string) (intent.Leaf, string, bool) {
	t.Helper()
	leaves, layers, err := Effective(ps, Facts{Address: "10.0.0.2", RoleKnown: true, LabelsKnown: true})
	if err != nil {
		t.Fatalf("Effective: %v", err)
	}
	for i, l := range leaves {
		if l.Path.Path == path {
			return l, layers[i], true
		}
	}
	return intent.Leaf{}, "", false
}

// The merge follows Talos's patcher applied part after part: an appended
// list holds every part's elements, in order, a value twice included; a
// list Talos replaces whole holds the last part's; a field under a value
// Talos replaces whole is the last part's, and what an earlier part set
// under it is gone, siblings included.
func TestTheMergeFollowsTalos(t *testing.T) {
	ps := parts(t, "machine:\n  certSANs:\n    - a.example\n    - b.example\n",
		roleLayer("ly-r", "worker", "machine:\n  certSANs:\n    - b.example\n    - c.example\n"))
	l, layer, ok := leafAt(t, ps, "machine.certSANs")
	if want := []any{"a.example", "b.example", "b.example", "c.example"}; !ok || layer != "ly-r" || !equalAny(l.Value, want) {
		t.Errorf("an appended list: %v of %q, want %v", l.Value, layer, want)
	}

	ps = parts(t, "cluster:\n  network:\n    podSubnets:\n      - 10.244.0.0/16\n",
		roleLayer("ly-r", "worker", "cluster:\n  network:\n    podSubnets:\n      - 10.32.0.0/16\n"))
	l, layer, ok = leafAt(t, ps, "cluster.network.podSubnets")
	if want := []any{"10.32.0.0/16"}; !ok || layer != "ly-r" || !equalAny(l.Value, want) {
		t.Errorf("a list replaced whole: %v of %q, want %v", l.Value, layer, want)
	}

	audit := func(rules string) string {
		return "cluster:\n  apiServer:\n    auditPolicy:\n      rules:\n        - level: " + rules + "\n"
	}
	ps = parts(t, audit("Metadata")+"      omitStages:\n        - RequestReceived\n", roleLayer("ly-r", "worker", audit("None")))
	l, layer, ok = leafAt(t, ps, "cluster.apiServer.auditPolicy.rules")
	if want := []any{map[string]any{"level": "None"}}; !ok || layer != "ly-r" || !equalAny(l.Value, want) {
		t.Errorf("a list under a field replaced whole: %v of %q, want %v", l.Value, layer, want)
	}
	if _, _, ok := leafAt(t, ps, "cluster.apiServer.auditPolicy.omitStages"); ok {
		t.Error("an earlier part's sibling under a field replaced whole was kept")
	}
	// A part that names nothing under the replaced field keeps it.
	ps = parts(t, audit("Metadata"), roleLayer("ly-r", "worker", "cluster:\n  apiServer:\n    certSANs:\n      - x.example\n"))
	if _, layer, ok := leafAt(t, ps, "cluster.apiServer.auditPolicy.rules"); !ok || layer != "" {
		t.Errorf("a replaced field no later part names: kept %v, of %q", ok, layer)
	}
}

func equalAny(a any, b []any) bool {
	l, ok := a.([]any)
	if !ok || len(l) != len(b) {
		return false
	}
	for i := range l {
		if fmt.Sprint(l[i]) != fmt.Sprint(b[i]) {
			return false
		}
	}
	return true
}
