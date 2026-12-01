package apply

import (
	"context"
	"slices"
	"time"

	"github.com/minosfleet/minosd/internal/agent/observe"
)

// The node metadata class: a change whose every leaf is a label or an
// annotation of the machine's Kubernetes node. Talos sets those on the
// Node itself, through the Kubernetes API, and restarts no kubelet for
// them: there is no NotReady window for the grace-period settle to wait
// out. After the try the engine waits instead until the Node shows the
// change (NodeWait at most), then reads the usual gates.
//
// Taints are node metadata too, and are left out of the class: the
// resource through which the agent reads its Node (Talos's NodeStatus)
// holds no taints, and reading the Node from Kubernetes would need a right
// the agent does not have. A change that touches a taint keeps the settle.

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
// value, or nil for absent.
type nodeExpect struct {
	labels, annotations map[string]*string
}

// emptyMap is how flatten writes an empty map's leaf.
const emptyMap = "{}\n"

// metaChange says whether the change from before to sent is of the node
// metadata class, and what the Node must show then. It is not when any
// changed leaf is outside the label and annotation places, when a taint
// changes, when a key's value in sent cannot be told (two documents give
// it different values), and when either configuration cannot be read:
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
		if place < 0 || metaPlaces[place].what == metaTaint {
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
	exp = nodeExpect{labels: map[string]*string{}, annotations: map[string]*string{}}
	for _, k := range keys {
		// The value the Node takes is the one sent gives the key in any
		// place of its kind; two places that give it different values are
		// not decided here.
		var val *string
		for _, e := range fs {
			for _, p := range metaPlaces {
				if p.what != k.what || e.kind != p.kind || len(e.path) != len(p.path)+1 ||
					!slices.Equal(e.path[:len(p.path)], p.path) || e.path[len(p.path)] != k.name {
					continue
				}
				if !e.str {
					return nodeExpect{}, false
				}
				v := e.text
				if val != nil && *val != v {
					return nodeExpect{}, false
				}
				val = &v
			}
		}
		to := exp.labels
		if k.what == metaAnnotation {
			to = exp.annotations
		}
		to[k.name] = val
	}
	return exp, true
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

// nodeShows waits until the machine's Node shows exp, read through r, at
// most NodeWait after the try. It says whether it did, and how long after
// the try it was seen or given up. A read that fails is read again until
// the bound; what was read is not kept.
func (e *Engine) nodeShows(ctx context.Context, r observe.NodeMetaReader, node string, exp nodeExpect, tried time.Time) (bool, time.Duration) {
	until := tried.Add(e.cfg.NodeWait)
	for {
		rctx, cancel := context.WithTimeout(ctx, e.cfg.ReadTimeout)
		l, a, err := r.NodeMeta(rctx, node)
		cancel()
		if err == nil && exp.shows(l, a) {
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
