package apply

import (
	"context"
	"slices"
	"time"

	talabels "github.com/siderolabs/talos/pkg/machinery/labels"

	"github.com/minosfleet/minosd/internal/agent/observe"
)

// The node metadata class: a change whose every leaf is a label, an
// annotation or a taint of the machine's Kubernetes node. Talos sets those
// on the Node itself, through the Kubernetes API, in one update, and
// restarts no kubelet for them: there is no NotReady window for the
// grace-period settle to wait out. After the try the engine waits instead
// until the Node shows the change (NodeWait at most), then reads the usual
// gates. A Node that does not show it fails the gates, and Talos takes the
// try back: Talos's own controller only logs a refused update.
//
// Labels and annotations are read as Talos holds them (its NodeStatus);
// taints, which NodeStatus does not hold, from the Node in Kubernetes
// (Config.Taints, the manage mode's right to list Nodes). A change of a
// taint with no Config.Taints keeps the settle.

type metaKind int

const (
	metaLabel metaKind = iota + 1
	metaAnnotation
	metaTaint
)

// metaPlaces are the six places of node metadata in a configuration: the
// machine configuration's nodeLabels, nodeAnnotations and nodeTaints, and
// the KubeNodeConfig document's labels, annotations and taints.
var metaPlaces = []struct {
	field
	what metaKind
}{
	{f(legacy, "machine", "nodeLabels"), metaLabel},
	{f(legacy, "machine", "nodeAnnotations"), metaAnnotation},
	{f(legacy, "machine", "nodeTaints"), metaTaint},
	{f("KubeNodeConfig", "labels"), metaLabel},
	{f("KubeNodeConfig", "annotations"), metaAnnotation},
	{f("KubeNodeConfig", "taints"), metaTaint},
}

// nodeExpect is what the machine's Node must show after a change of the
// class: for each label and annotation the change sets or removes, its
// value, or nil for absent; for each taint key the change sets, its value
// and effect as Talos parses them (labels.ParseTaint); for each it
// removes, the taint it had. Talos removes only a taint it set itself: a
// taint of the same key set by someone else with another value stays, and
// is not waited for.
type nodeExpect struct {
	labels, annotations map[string]*string
	taints              map[string]Taint
	taintsGone          map[string]Taint
}

// Taint is a taint of a Node: its value and effect.
type Taint struct{ Value, Effect string }

// TaintReader reads the taints of the Node whose InternalIP is addr, by
// key. No such Node, or a read that fails, is an error.
type TaintReader func(ctx context.Context, addr string) (map[string][]Taint, error)

// emptyMap is how flatten writes an empty map's leaf.
const emptyMap = "{}\n"

// metaChange says whether the change from before to sent is of the node
// metadata class, and what the Node must show then. It is not when any
// changed leaf is outside the label, annotation and taint places, when a
// key's value in sent cannot be told (two documents give it different
// values), and when either configuration cannot be read:
// the change then keeps the settle. Nothing of either configuration is
// kept or logged.
func metaChange(before, sent []byte) (exp nodeExpect, ok bool) {
	defer func() {
		if recover() != nil {
			exp, ok = nodeExpect{}, false
		}
	}()
	pb, err := loadQuiet(before)
	if err != nil {
		return nodeExpect{}, false
	}
	ps, err := loadQuiet(sent)
	if err != nil {
		return nodeExpect{}, false
	}
	fb, err := flatten(pb)
	if err != nil {
		return nodeExpect{}, false
	}
	fs, err := flatten(ps)
	if err != nil {
		return nodeExpect{}, false
	}
	changed := changes(fb, fs)
	if len(changed) == 0 {
		return nodeExpect{}, false
	}
	type key struct {
		what metaKind
		name string
	}
	var keys []key
	for _, k := range changed {
		x, inS := fs[k]
		y, inB := fb[k]
		e := x
		if !inS {
			e = y
		}
		place := -1
		for i, p := range metaPlaces {
			if e.kind == p.kind && len(e.path) >= len(p.path) && slices.Equal(e.path[:len(p.path)], p.path) {
				place = i
			}
		}
		if place < 0 {
			return nodeExpect{}, false
		}
		p := metaPlaces[place]
		switch len(e.path) {
		case len(p.path):
			// The place itself as an empty map, on one side: no key.
			if (inS && x.value != emptyMap) || (inB && y.value != emptyMap) {
				return nodeExpect{}, false
			}
		case len(p.path) + 1:
			keys = append(keys, key{p.what, e.path[len(p.path)]})
		default:
			return nodeExpect{}, false
		}
	}
	exp = nodeExpect{labels: map[string]*string{}, annotations: map[string]*string{}, taints: map[string]Taint{}, taintsGone: map[string]Taint{}}
	for _, k := range keys {
		// The value the Node takes is the one sent gives the key in any
		// place of its kind; two places that give it different values are
		// not decided here.
		val, ok := metaValue(fs, k.what, k.name)
		if !ok {
			return nodeExpect{}, false
		}
		switch k.what {
		case metaTaint:
			if val != nil {
				v, eff := talabels.ParseTaint(*val)
				exp.taints[k.name] = Taint{Value: v, Effect: eff}
				continue
			}
			old, ok := metaValue(fb, k.what, k.name)
			if !ok || old == nil {
				return nodeExpect{}, false
			}
			v, eff := talabels.ParseTaint(*old)
			exp.taintsGone[k.name] = Taint{Value: v, Effect: eff}
		case metaAnnotation:
			exp.annotations[k.name] = val
		default:
			exp.labels[k.name] = val
		}
	}
	return exp, true
}

// metaValue is the value f gives the key name in the places of kind
// what, or nil when none gives one; not ok when a place gives it a value
// that is not a string, or two places give it two values.
func metaValue(f map[string]entry, what metaKind, name string) (*string, bool) {
	var val *string
	for _, e := range f {
		for _, p := range metaPlaces {
			if p.what != what || e.kind != p.kind || len(e.path) != len(p.path)+1 ||
				!slices.Equal(e.path[:len(p.path)], p.path) || e.path[len(p.path)] != name {
				continue
			}
			if !e.str {
				return nil, false
			}
			v := e.text
			if val != nil && *val != v {
				return nil, false
			}
			val = &v
		}
	}
	return val, true
}

// showsTaints says whether the node's taints are what exp says: a key set
// has a taint of its value and effect, a key removed no longer has the
// taint it had.
func (exp nodeExpect) showsTaints(have map[string][]Taint) bool {
	for k, want := range exp.taints {
		if !slices.Contains(have[k], want) {
			return false
		}
	}
	for k, gone := range exp.taintsGone {
		if slices.Contains(have[k], gone) {
			return false
		}
	}
	return true
}

// shows says whether the node's labels and annotations are what exp says.
func (exp nodeExpect) shows(labels, annotations map[string]string) bool {
	for _, pair := range []struct {
		want map[string]*string
		have map[string]string
	}{{exp.labels, labels}, {exp.annotations, annotations}} {
		for k, v := range pair.want {
			got, has := pair.have[k]
			if v == nil && has || v != nil && (!has || got != *v) {
				return false
			}
		}
	}
	return true
}

// The node metadata wait.
const (
	// DefaultNodeWait is the longest the engine waits after a try of the
	// class for the Node to show it: Talos's own controller sets it at
	// once and retries its write for ten seconds.
	DefaultNodeWait = 30 * time.Second
	// DefaultNodePoll is the time between two reads of the Node.
	DefaultNodePoll = time.Second
)

// nodeShowsNow reads the node once, its taints too when exp names any,
// and says whether it shows exp. A read that fails is a no.
func (e *Engine) nodeShowsNow(ctx context.Context, nw *metaWait, node string) bool {
	rctx, cancel := context.WithTimeout(ctx, e.cfg.ReadTimeout)
	defer cancel()
	l, a, err := nw.r.NodeMeta(rctx, node)
	if err != nil || !nw.exp.shows(l, a) {
		return false
	}
	if len(nw.exp.taints) == 0 && len(nw.exp.taintsGone) == 0 {
		return true
	}
	if nw.taints == nil {
		return false
	}
	have, err := nw.taints(rctx, node)
	return err == nil && nw.exp.showsTaints(have)
}

// metaWaitOf is the wait for the Node of a change from before to sent, or
// nil when the change is not of the node metadata class or its Node
// cannot be read: the change then keeps the settle.
func (e *Engine) metaWaitOf(t Talos, before, sent []byte) *metaWait {
	exp, ok := metaChange(before, sent)
	if !ok {
		return nil
	}
	r, reads := t.(observe.NodeMetaReader)
	if !reads {
		return nil
	}
	nw := &metaWait{r: r, exp: exp}
	if len(exp.taints) > 0 || len(exp.taintsGone) > 0 {
		if nw.taints = e.cfg.Taints; nw.taints == nil {
			return nil
		}
	}
	return nw
}

// nodeShows waits until the machine's Node shows exp, read through r, at
// most NodeWait after the try. It says whether it did, and how long after
// the try it was seen or given up. A read that fails is read again until
// the bound; what was read is not kept.
func (e *Engine) nodeShows(ctx context.Context, nw *metaWait, node string, tried time.Time) (bool, time.Duration) {
	until := tried.Add(e.cfg.NodeWait)
	for {
		if e.nodeShowsNow(ctx, nw, node) {
			return true, e.cfg.Now().Sub(tried)
		}
		now := e.cfg.Now()
		if !now.Before(until) {
			return false, now.Sub(tried)
		}
		if err := e.cfg.Sleep(ctx, min(e.cfg.NodePoll, until.Sub(now))); err != nil {
			return false, e.cfg.Now().Sub(tried)
		}
	}
}
