package apply

import (
	"bytes"
	"context"
	"crypto/sha256"
	"maps"
	"slices"
	"sync"
	"testing"

	"github.com/siderolabs/talos/pkg/machinery/config/generate"
	"github.com/siderolabs/talos/pkg/machinery/config/machine"

	"github.com/minosfleet/minosd/internal/agent/compare"
	"github.com/minosfleet/minosd/internal/agent/livelist"
	"github.com/minosfleet/minosd/internal/intent"
	"github.com/minosfleet/minosd/internal/link/linkclient"
	"github.com/minosfleet/minosd/internal/talostest"
)

// The machines the tests make are of one cluster per line, each exactly
// Talos's base of its role unless a test says otherwise: an intent changes
// on them what its text says, and nothing else.

var (
	inputMu sync.Mutex
	inputs  = map[string]*generate.Input{}
)

// lineInput is the cluster of a line, made once per test binary.
func lineInput(t *testing.T, line string) *generate.Input {
	t.Helper()
	inputMu.Lock()
	defer inputMu.Unlock()
	if in := inputs[line]; in != nil {
		return in
	}
	in, err := talostest.NewInput("minosd-apply", "https://10.255.0.1:6443", talostest.Kubernetes, contracts[line])
	if err != nil {
		t.Fatal(err)
	}
	inputs[line] = in
	return in
}

// parts are an intent of one text for every machine, over the base of the
// line.
func parts(t *testing.T, line, text string) []compare.Part {
	t.Helper()
	ps, err := compare.Parts(linkclient.Intent{Contract: line, Patches: text})
	if err != nil {
		t.Fatalf("the intent is refused by the hub's checks: %q", text)
	}
	return ps
}

// withMachine are the parts of one text for every machine and another for
// one machine.
func withMachine(t *testing.T, line, text, addr, own string) []compare.Part {
	t.Helper()
	ps, err := compare.Parts(linkclient.Intent{Contract: line, Patches: text,
		Layers: []linkclient.Layer{{ID: "ly-own", Rank: linkclient.RankMachine, Machine: addr, Patches: own}}})
	if err != nil {
		t.Fatalf("the intent is refused by the hub's checks: %q, %q", text, own)
	}
	return ps
}

// unchecked are the parts of a text the hub's checks may refuse: the
// engine must refuse it on its own.
func unchecked(t *testing.T, line, text string) []compare.Part {
	t.Helper()
	ps := parts(t, line, "")
	ps[0].Text = text
	return ps
}

// wantFor is what a machine of the line's cluster is to hold by the parts,
// its role read from its configuration as a member would say it.
func wantFor(t *testing.T, line string, ps []compare.Part, raw []byte) want {
	t.Helper()
	c, err := compare.ClusterOf(ps, genConfig(t, line, true))
	if err != nil {
		t.Fatal(err)
	}
	cp := bytes.Contains(raw, []byte("type: controlplane")) || bytes.Contains(raw, []byte(`type: "init"`))
	w, err := wantOf(ps, compare.Facts{Address: "10.0.0.9", ControlPlane: cp, RoleKnown: true}, c)
	if err != nil {
		t.Fatalf("the parts do not merge: %v", err)
	}
	return w
}

// buildText is the engine's build of a text on a machine of the line's
// cluster that runs the Talos of tag.
func buildText(t *testing.T, line string, raw []byte, tag, text string, ack []livelist.Word) ([]byte, Reason) {
	t.Helper()
	return wantFor(t, line, parts(t, line, text), raw).build(raw, tag, ack)
}

// shownOf is the digest of what a comparison of the parts names on a
// machine, "" where it cannot compare it.
func shownOf(ps []compare.Part, f compare.Facts, c *compare.Cluster, raw []byte) string {
	w, err := wantOf(ps, f, c)
	if err != nil {
		return ""
	}
	r, why := w.rendering(raw)
	if why != "" {
		return ""
	}
	diffs, err := differences(raw, *r)
	if err != nil {
		return ""
	}
	named := make([]intent.Shown, 0, len(diffs))
	for _, d := range diffs {
		named = append(named, intent.Shown{Document: d.Path.Document, Path: d.Path.Path, State: d.State, Layer: d.Layer})
	}
	return intent.ShownDigest(named)
}

// shownKey is one machine's comparison: tests make the same one many times.
type shownKey struct {
	raw   [sha256.Size]byte
	parts string
	facts string
}

var shownCache sync.Map

// shown is what a comparison said of every machine before the request was
// made, as the hub binds it: of the configuration each stores.
func (c *cluster) shown(ps []compare.Part) map[string]string {
	var secrets *compare.Cluster
	for _, a := range c.order {
		if n := c.nodes[a]; n.cp && secrets == nil {
			secrets, _ = compare.ClusterOf(ps, ownersPart(n.stored))
		}
	}
	out := map[string]string{}
	if secrets == nil {
		return out
	}
	text := ""
	for _, p := range ps {
		text += p.Layer + "\x00" + p.Text + "\x00"
	}
	for a, n := range c.nodes {
		f := compare.Facts{Address: a, ControlPlane: n.cp, RoleKnown: true}
		if compare.NeedsLabels(ps) {
			l, err := (&fake{c: c}).labelsNow(a)
			if err != nil {
				continue
			}
			f.Labels, f.LabelsKnown = l, true
		}
		layered := len(ps) > 1
		// What the hub was shown is the agent's comparison, which reads
		// the owner's part only.
		seen := ownersPart(n.stored)
		key := shownKey{raw: sha256.Sum256(seen), parts: text}
		if n.cp {
			key.facts = "cp"
		}
		if d, ok := shownCache.Load(key); ok && !layered {
			out[a] = d.(string)
			continue
		}
		d := shownOf(ps, f, secrets, seen)
		if !layered {
			shownCache.Store(key, d)
		}
		if d != "" {
			out[a] = d
		}
	}
	return out
}

// of is the cluster each engine of a test was made for.
var of sync.Map

// rollout is RunBatched as the hub asks for it: bound to what a comparison
// showed of each machine, unless the test says what was shown.
func (e *Engine) rollout(ctx context.Context, ps []compare.Part, chosen []string, b Batch, proceed func(context.Context) error) Report {
	v, ok := of.Load(e)
	if !ok {
		return e.RunBatched(ctx, ps, chosen, b, proceed)
	}
	c := v.(*cluster)
	if b.Shown == nil {
		b.Shown = c.shownFirst(ps)
	}
	if len(chosen) == 0 {
		chosen = c.listed()
	}
	return c.told(e.RunBatched(ctx, ps, chosen, b, proceed))
}

// listed are the machines to choose where the test chooses none: nil,
// every machine, unless one is unlisted.
func (c *cluster) listed() []string {
	var out []string
	unlisted := false
	for _, a := range c.order {
		if c.nodes[a].unlisted {
			unlisted = true
			continue
		}
		out = append(out, a)
	}
	if !unlisted {
		return nil
	}
	return out
}

// told is a report without the unlisted control plane, which no run
// changes.
func (c *cluster) told(r Report) Report {
	r.Machines = slices.DeleteFunc(r.Machines, func(m MachineResult) bool {
		n := c.nodes[m.Machine]
		return n != nil && n.unlisted && m.State == NotChosen
	})
	return r
}

// shownFirst is shown, kept as it was when the parts were first applied: a
// takeover's request is the one the first run had.
func (c *cluster) shownFirst(ps []compare.Part) map[string]string {
	text := ""
	for _, p := range ps {
		text += p.Layer + "\x00" + p.Text + "\x00"
	}
	c.mu.Lock()
	kept := c.judged[text]
	c.mu.Unlock()
	if kept == nil {
		kept = c.shown(ps)
		c.mu.Lock()
		if c.judged == nil {
			c.judged = map[string]map[string]string{}
		}
		c.judged[text] = kept
		c.mu.Unlock()
	}
	return maps.Clone(kept)
}

// run is a rollout of one text to every machine of the engine's cluster;
// runChosen one to the machines chosen, with proceed asked.
func (e *Engine) run(ctx context.Context, text string) Report {
	return e.runChosen(ctx, text, nil, nil)
}

func (e *Engine) runChosen(ctx context.Context, text string, chosen []string, proceed func(context.Context) error) Report {
	v, ok := of.Load(e)
	if !ok {
		panic("an engine of no test cluster")
	}
	c := v.(*cluster)
	return e.rollout(ctx, parts(c.t, c.line, text), chosen, Batch{}, proceed)
}

// confBase is a machine of the line's cluster of a role, exactly Talos's
// base of it.
func confBase(t *testing.T, line string, mt machine.Type) []byte {
	t.Helper()
	p, err := lineInput(t, line).Config(mt)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := p.EncodeBytes()
	if err != nil {
		t.Fatal(err)
	}
	return raw
}
