package apply

import (
	"bytes"
	"errors"
	"io"
	"slices"

	"github.com/siderolabs/talos/pkg/machinery/config/configloader"
	"go.yaml.in/yaml/v3"

	"github.com/minosfleet/minosd/internal/agent/compare"
	"github.com/minosfleet/minosd/internal/agent/livelist"
	"github.com/minosfleet/minosd/internal/agent/observe"
	"github.com/minosfleet/minosd/internal/intent"
	"github.com/minosfleet/minosd/internal/intent/wholeimport"
)

// build makes the configuration a machine is to run from its rendering:
// the parts of the intent that reach the machine over Talos's base, which
// is the configuration itself, with each value marked `!kept` taken from
// the machine's active configuration (raw, secrets included) at the same
// path, and left out where the machine has none, and the image fields
// upgrades own taken from the machine likewise. A document the rendering
// does not hold is not in the result: the machine stops running it.
//
// It refuses, in this order: a line the engine does not manage; a
// configuration the machinery cannot read or that holds the redaction
// marker; a machine whose configuration cannot be compared with the
// rendering, and one that already matches it (no change); with shown not
// nil, a machine whose differences from the rendering (wholeimport.Compare)
// are not those whose digest (intent.ShownDigest) shown is, what the
// request was judged on (ReasonChangedCompared); a `!kept` value inside a
// list element the machine holds as another element (the value would move
// to it); an upgrade-owned field written in the rendering; a result that
// holds the redaction marker anywhere, in text or inside an encoded value,
// or that the machinery cannot read; what a result may not change
// (checkChanges); and a result that the comparison does not find equal to
// the rendering.
//
// Neither the configuration nor anything the machinery says about it leaves
// this function: an error of the machinery may quote it.
func build(raw []byte, tag string, r wholeimport.Rendering, ack []livelist.Word, shown *string) (out []byte, why Reason) {
	defer func() {
		if recover() != nil {
			out, why = nil, ReasonUnexpected
		}
	}()
	l, ok := liveFor(tag)
	if !ok {
		return nil, ReasonLine
	}
	classes, _ := livelist.For(tag)
	if r.Text == "" {
		return nil, ReasonNoChange
	}
	if holdsMarker(raw) {
		return nil, ReasonRedaction
	}
	before, err := configloader.NewFromBytes(raw, configloader.WithNoValidation())
	if err != nil {
		return nil, ReasonUnreadable
	}
	if leafHoldsMarker(before) {
		return nil, ReasonRedaction
	}
	diffs, err := differences(raw, r)
	switch {
	case err != nil:
		return nil, ReasonNotJudged
	case len(diffs) == 0:
		return nil, ReasonNoChange
	}
	if shown != nil {
		named := make([]intent.Shown, 0, len(diffs))
		for _, d := range diffs {
			named = append(named, intent.Shown{Document: d.Path.Document, Path: d.Path.Path, State: d.State, Layer: d.Layer})
		}
		if intent.ShownDigest(named) != *shown {
			return nil, ReasonChangedCompared
		}
	}
	out, why = fill(r.Text, raw)
	if why != "" {
		return nil, why
	}
	if why := documentsShown(raw, out, diffs); why != "" {
		return nil, why
	}
	if holdsMarker(out) {
		return nil, ReasonRedaction
	}
	after, err := configloader.NewFromBytes(out, configloader.WithNoValidation())
	if err != nil {
		return nil, ReasonInvalid
	}
	if leafHoldsMarker(after) {
		return nil, ReasonRedaction
	}
	// A document of a kind the machine's Talos does not have, which it would
	// refuse in words of its own.
	for _, d := range after.Documents() {
		if known, decided := intent.KnownTo(d.Kind(), tag); decided && !known {
			return nil, ReasonInvalid
		}
	}
	if why := checkChanges(l, classes, before, after, ack); why != "" {
		return nil, why
	}
	if diffs, err := differences(out, r); err != nil || len(diffs) > 0 {
		return nil, ReasonNotMatched
	}
	return out, ""
}

// documentsShown refuses a result that adds or removes a document the
// comparison does not name as a document (its Path "": absent for one the
// result adds, extra for one it removes), so that no document comes or
// goes unshown. A document that holds an image upgrades own on the machine
// is never removed: the machine would fall back to its release's default
// image.
func documentsShown(raw, out []byte, diffs []wholeimport.Difference) Reason {
	before, err := documentList(raw)
	if err != nil {
		return ReasonUnreadable
	}
	after, err := documentList(out)
	if err != nil {
		return ReasonInvalid
	}
	named := map[[2]string]bool{}
	for _, d := range diffs {
		if d.Path.Path == "" {
			named[[2]string{d.Path.Document, d.State}] = true
		}
	}
	in := func(ds []*document, key string) bool {
		return slices.ContainsFunc(ds, func(d *document) bool { return d.key == key })
	}
	for _, d := range before {
		if in(after, d.key) {
			continue
		}
		for _, f := range intent.UpgradeOwned(d.kind) {
			if nodeAt(d.root, f) != nil {
				return ReasonNotLive
			}
		}
		if !named[[2]string{d.id(), wholeimport.Extra}] {
			return ReasonDocumentNotShown
		}
	}
	for _, d := range after {
		if !in(before, d.key) && !named[[2]string{d.id(), wholeimport.Absent}] {
			return ReasonDocumentNotShown
		}
	}
	return ""
}

// id is the document's id as a path of the comparison names it.
func (d *document) id() string {
	if d.kind == "" {
		return "v1alpha1"
	}
	if name := scalar(d.root, "name"); name != "" {
		return d.kind + "/" + name
	}
	return d.kind
}

// differences compares a configuration with a rendering as the
// comparison does: the configuration read as an import
// reads it, Talos's redaction first.
func differences(raw []byte, r wholeimport.Rendering) ([]wholeimport.Difference, error) {
	text, _, err := intent.ReadWhole(raw)
	if err != nil {
		return nil, err
	}
	return wholeimport.Compare(r, text)
}

// errKeptMoved says that a `!kept` value lies in a list element the
// machine holds as another element.
var errKeptMoved = errors.New("apply: a kept value would move to another list element")

// fill is the rendering's text with its `!kept` values and the
// upgrade-owned fields taken from the machine's configuration raw, written
// in the machine's order: its documents first as the machine holds them,
// then the ones it does not, and each document's keys as the machine's
// same document runs (wholeimport.OrderNodeLike). The order says nothing
// to Talos; kept, a document or a field no longer moves where a value does
// not change. The text is still written anew: comments, quoting styles and
// the writing of lists are the rendering's.
func fill(text string, raw []byte) ([]byte, Reason) {
	order, err := documentList(raw)
	if err != nil {
		return nil, ReasonUnreadable
	}
	machine := make(map[string]*document, len(order))
	rank := make(map[string]int, len(order))
	for i, d := range order {
		// The machine's values are copied into another text: without its
		// aliases, whose anchors stay behind.
		d.root = deepCopy(d.root)
		machine[d.key] = d
		rank[d.key] = i
	}
	docs, err := documentList([]byte(text))
	if err != nil {
		return nil, ReasonInvalid
	}
	slices.SortStableFunc(docs, func(a, b *document) int {
		ra, ok := rank[a.key]
		if !ok {
			ra = len(order)
		}
		rb, ok := rank[b.key]
		if !ok {
			rb = len(order)
		}
		return ra - rb
	})
	var out bytes.Buffer
	for i, d := range docs {
		m := machine[d.key]
		var from *yaml.Node
		if m != nil {
			from = m.root
		}
		switch err := fillKept(d.root, from); {
		case errors.Is(err, errKeptMoved):
			return nil, ReasonKeptMoved
		case err != nil:
			return nil, ReasonInvalid
		}
		for _, f := range intent.UpgradeOwned(d.kind) {
			if nodeAt(d.root, f) != nil {
				return nil, ReasonInvalid
			}
			if from == nil {
				continue
			}
			if v := nodeAt(from, f); v != nil {
				setAt(d.root, f, deepCopy(v))
			}
		}
		wholeimport.OrderNodeLike(d.root, from)
		if i > 0 {
			out.WriteString("---\n")
		}
		enc := yaml.NewEncoder(&out)
		enc.SetIndent(2)
		if err := enc.Encode(d.root); err != nil {
			return nil, ReasonInvalid
		}
		if err := enc.Close(); err != nil {
			return nil, ReasonInvalid
		}
	}
	return out.Bytes(), ""
}

type document struct {
	key, kind string
	root      *yaml.Node
}

// documentList are the documents of a configuration in order, keyed by
// kind and name; the machine configuration's kind is "". A document that
// is not a mapping, or two with one key, make it unreadable; an empty one is
// skipped.
func documentList(b []byte) ([]*document, error) {
	var out []*document
	seen := map[string]bool{}
	dec := yaml.NewDecoder(bytes.NewReader(b))
	for {
		var doc yaml.Node
		err := dec.Decode(&doc)
		if errors.Is(err, io.EOF) {
			break
		}
		if err == nil && len(doc.Content) == 1 && doc.Content[0].Kind == yaml.ScalarNode && doc.Content[0].Tag == "!!null" {
			// An empty document, as a text ending with "---" has: Talos
			// skips it.
			continue
		}
		if err != nil || doc.Kind != yaml.DocumentNode || len(doc.Content) != 1 || doc.Content[0].Kind != yaml.MappingNode {
			return nil, errors.New("apply: a document cannot be read")
		}
		root := doc.Content[0]
		kind, name := scalar(root, "kind"), scalar(root, "name")
		key := kind + "\x00" + name
		if seen[key] {
			return nil, errors.New("apply: two documents of one kind and name")
		}
		seen[key] = true
		out = append(out, &document{key: key, kind: kind, root: root})
	}
	return out, nil
}

// scalar is the value of a mapping's scalar key, or "".
func scalar(m *yaml.Node, key string) string {
	if v := child(m, key); v != nil && v.Kind == yaml.ScalarNode {
		return v.Value
	}
	return ""
}

// child is a mapping's value at a key, or nil.
func child(m *yaml.Node, key string) *yaml.Node {
	if m == nil || m.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == key {
			return m.Content[i+1]
		}
	}
	return nil
}

// nodeAt is the value at a path of field names, or nil.
func nodeAt(n *yaml.Node, path []string) *yaml.Node {
	for _, k := range path {
		if n = child(n, k); n == nil {
			return nil
		}
	}
	return n
}

// setAt puts v at a path of field names, making the mappings on the way.
func setAt(n *yaml.Node, path []string, v *yaml.Node) {
	for i, k := range path {
		next := child(n, k)
		if i == len(path)-1 {
			if next != nil {
				*next = *v
				return
			}
			n.Content = append(n.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: k}, v)
			return
		}
		if next == nil || next.Kind != yaml.MappingNode {
			next = &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
			if old := child(n, k); old != nil {
				*old = *next
				next = old
			} else {
				n.Content = append(n.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: k}, next)
			}
		}
		n = next
	}
}

// deepCopy is a copy of a value of the machine's configuration with every
// alias in it written out as the value it names. An alias that holds
// itself never comes here: the machinery has read the configuration.
func deepCopy(n *yaml.Node) *yaml.Node {
	if n.Kind == yaml.AliasNode {
		n = n.Alias
	}
	c := *n
	c.Content, c.Anchor = nil, ""
	for _, x := range n.Content {
		c.Content = append(c.Content, deepCopy(x))
	}
	return &c
}

// fillKept replaces each `!kept` value under n with a copy of the
// machine's value m at the same place, or takes the key out where the
// machine has none. A list element that holds a `!kept` value is matched
// with the machine's element at its index only when the two are the same
// element (sameElement).
func fillKept(n, m *yaml.Node) error {
	switch n.Kind {
	case yaml.MappingNode:
		for i := 0; i+1 < len(n.Content); {
			k, v := n.Content[i], n.Content[i+1]
			mv := child(m, k.Value)
			if isKept(v) {
				if mv == nil {
					n.Content = slices.Delete(n.Content, i, i+2)
					continue
				}
				n.Content[i+1] = deepCopy(mv)
				i += 2
				continue
			}
			if err := fillKept(v, mv); err != nil {
				return err
			}
			i += 2
		}
	case yaml.SequenceNode:
		for i, e := range n.Content {
			if !holdsKept(e) {
				continue
			}
			var me *yaml.Node
			if m != nil && m.Kind == yaml.SequenceNode && i < len(m.Content) {
				me = m.Content[i]
			}
			if me != nil && !sameElement(e, me) {
				return errKeptMoved
			}
			if isKept(e) {
				if me == nil {
					return errKeptMoved
				}
				n.Content[i] = deepCopy(me)
				continue
			}
			if err := fillKept(e, me); err != nil {
				return err
			}
		}
	}
	return nil
}

func isKept(n *yaml.Node) bool { return n.Kind == yaml.ScalarNode && n.Tag == intent.KeptTag }

func holdsKept(n *yaml.Node) bool {
	return isKept(n) || slices.ContainsFunc(n.Content, holdsKept)
}

// elementKeys name the element of a list Talos keeps secrets in: a link by
// its name or its selector, a VLAN by its id, a WireGuard peer by its
// public key.
var elementKeys = []string{"interface", "deviceSelector", "vlanId", "publicKey"}

// sameElement says whether a list element of the rendering is the
// machine's element at its index: equal at every key of elementKeys either
// holds, with at least one such key; for elements without one, equal at
// every value but the `!kept` ones.
func sameElement(e, m *yaml.Node) bool {
	if e.Kind != yaml.MappingNode || m.Kind != yaml.MappingNode {
		return isKept(e) || equalNodes(e, m)
	}
	named := false
	for _, k := range elementKeys {
		a, b := child(e, k), child(m, k)
		if a == nil && b == nil {
			continue
		}
		if a == nil || b == nil || isKept(a) || !equalNodes(a, b) {
			return false
		}
		named = true
	}
	return named || equalNodes(e, m)
}

// equalNodes compares two values, a `!kept` value on the rendering's side
// equal to anything.
func equalNodes(a, b *yaml.Node) bool {
	if isKept(a) {
		return true
	}
	if a.Kind == yaml.AliasNode || b.Kind == yaml.AliasNode {
		return false
	}
	if a.Kind != b.Kind {
		return false
	}
	switch a.Kind {
	case yaml.ScalarNode:
		return a.Value == b.Value
	case yaml.SequenceNode:
		if len(a.Content) != len(b.Content) {
			return false
		}
		for i := range a.Content {
			if !equalNodes(a.Content[i], b.Content[i]) {
				return false
			}
		}
		return true
	case yaml.MappingNode:
		if len(a.Content) != len(b.Content) {
			return false
		}
		for i := 0; i+1 < len(a.Content); i += 2 {
			if v := child(b, a.Content[i].Value); v == nil || !equalNodes(a.Content[i+1], v) {
				return false
			}
		}
		return true
	}
	return false
}

// want is what a machine is to hold: the parts of the intent, of which
// those that reach a machine of the facts are rendered for the cluster. The
// rendering depends on the machine's own configuration (its inputs to
// Talos's base), so it is made from the configuration each build reads
// (rendering).
type want struct {
	parts   []compare.Part
	facts   compare.Facts
	cluster *compare.Cluster
	// bound says that the machine's differences must
	// be those of shown, the digest the request was judged on (the engine
	// always binds; a want not bound is a test's).
	bound bool
	shown string
	// values, when not nil, binds the machine to the values it held at the
	// paths that did not match (Batch.Values).
	values *valuesBound
}

// valuesBound is a machine's binding to the values it was compared with.
type valuesBound struct {
	addr, digest string
	key          *observe.Key
}

// holds says whether the machine, whose configuration now is raw, holds at
// the paths that do not match what it held when it was bound.
func (b *valuesBound) holds(raw []byte, w want) bool {
	if b.key == nil || b.digest == "" {
		return false
	}
	hs, err := w.held(raw)
	return err == nil && compare.ValuesDigest(b.key, b.addr, hs) == b.digest
}

// bindValues binds a machine to what it holds now, with a key of the
// binding's own: it is compared with nothing that leaves this process.
func bindValues(addr string, raw []byte, w want) (*valuesBound, error) {
	k, err := observe.NewKey()
	if err != nil {
		return nil, err
	}
	hs, err := w.held(raw)
	if err != nil {
		return nil, err
	}
	return &valuesBound{addr: addr, digest: compare.ValuesDigest(k, addr, hs), key: k}, nil
}

// held is what the machine holds at the paths that do not match, as its
// comparison digests it.
func (w want) held(raw []byte) ([]compare.Held, error) {
	r, why := w.rendering(raw)
	if why != "" {
		return nil, errNotRendered
	}
	text, _, err := intent.ReadWhole(raw)
	if err != nil {
		return nil, err
	}
	diffs, held, err := wholeimport.CompareHeld(*r, text)
	return compare.HeldWhole(diffs, held), err
}

var errNotRendered = errors.New("apply: the machine's rendering could not be made")

// wantOf is what a machine of facts f is held to by an intent's parts, for
// the cluster: every machine is held to it, the base reaching every one.
// Which parts reach it is told now, before anything is read.
func wantOf(parts []compare.Part, f compare.Facts, cluster *compare.Cluster) (want, error) {
	if cluster == nil {
		return want{}, compare.ErrNoCluster
	}
	if _, _, _, err := compare.MergeSettings(parts, f); err != nil {
		return want{}, err
	}
	return want{parts: parts, facts: f, cluster: cluster}, nil
}

// rendering is the machine's rendering, made from raw, the configuration
// the build reads.
func (w want) rendering(raw []byte) (*wholeimport.Rendering, Reason) {
	r, _, err := compare.RenderSettings(w.parts, w.facts, w.cluster, raw)
	if err != nil {
		if _, lerr := configloader.NewFromBytes(raw, configloader.WithNoValidation()); lerr != nil {
			return nil, ReasonUnreadable
		}
		return nil, ReasonNotJudged
	}
	return &r, ""
}

// build is the machine's configuration with the change made (build),
// unless the machine holds other values than it was bound to
// (ReasonChangedCompared). One that needs no change is said so first: a
// takeover finds the request's own change that way.
func (w want) build(raw []byte, tag string, ack []livelist.Word) ([]byte, Reason) {
	r, why := w.rendering(raw)
	if why != "" {
		return nil, why
	}
	var shown *string
	if w.bound {
		shown = &w.shown
	}
	out, why := build(raw, tag, *r, ack, shown)
	if why == "" && w.values != nil && !w.values.holds(raw, w) {
		return nil, ReasonChangedCompared
	}
	return out, why
}

// touched is the paths a change built on raw touches: the rendering's field
// paths the machine does not hold as rendered. A document the rendering
// adds is named by its fields: the link takes a step's paths as field paths
// only, and refuses a report that names a document alone. A path only the
// machine holds is one the change takes back to Talos's base: it is a name
// of the machine's own configuration, named only when namesExtra, as the
// comparison names it to the hub (the owner allows config imports), so that
// the log says what went back to a default.
func (w want) touched(raw []byte, namesExtra bool) []PathName {
	out := []PathName{}
	r, why := w.rendering(raw)
	if why != "" {
		return out
	}
	diffs, err := differences(raw, *r)
	if err != nil {
		for _, s := range r.Sources {
			// A guard: a rendering's sources are field paths, and no
			// source of the document alone is known to come here; a path
			// "" would make the link refuse the report.
			if s.Path.Path != "" {
				out = append(out, PathName{Document: s.Path.Document, Path: s.Path.Path})
			}
		}
		return out
	}
	for _, d := range diffs {
		if d.Path.Path == "" || (d.State == wholeimport.Extra && !namesExtra) {
			continue
		}
		out = append(out, PathName{Document: d.Path.Document, Path: d.Path.Path})
	}
	return out
}
