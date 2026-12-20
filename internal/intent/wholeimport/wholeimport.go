// Package wholeimport proposes a cluster's intent in the whole form from
// the machines' configurations a config import read: each value goes to
// exactly one place for each machine, the text when every machine read
// holds it alike, a role's layer when every machine of that role does, and
// the machine's own layer otherwise. A list is one value, placed whole. A
// value the agent marked `!kept` (it stays on the machine) is a value like
// any other here, so the text says where it is.
//
// Rendering every part that reaches a machine, narrower over broader, gives
// that machine back its own configuration: Propose checks it for every
// machine before it answers.
//
// ProposeSettings places the machines' settings (talosbase's texts) the
// same way, a tag travelling with its value.
package wholeimport

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"

	"go.yaml.in/yaml/v3"

	"github.com/minosfleet/minosd/internal/intent"
	"github.com/minosfleet/minosd/internal/intent/settingsmerge"
)

// KeptTag marks a value that stays on the machine: a field Talos's own
// redaction removes, or the cluster's identity.
const KeptTag = intent.KeptTag

// Role is a machine's role as an intent layer targets it.
type Role string

const (
	ControlPlane Role = "controlplane"
	Worker       Role = "worker"
)

// Machine is one machine's configuration as the agent sent it.
type Machine struct {
	ID   string
	Role Role
	// Text is the machine's configuration documents, redacted by the
	// agent, values that stay on the machine marked KeptTag.
	Text string
	// OwnedByUpgrades are the image fields the agent left out.
	OwnedByUpgrades []intent.Path
}

// TargetKind is which machines a part reaches.
type TargetKind int

const (
	All TargetKind = iota
	OfRole
	OneMachine
)

// Target is the machines a part reaches.
type Target struct {
	Kind      TargetKind
	Role      Role
	MachineID string
}

// Part is the intent's text or one layer.
type Part struct {
	Target   Target
	Text     string
	Paths    int
	Machines int
}

// KeptReason says why a value is not in the text as a value.
type KeptReason string

const (
	Secret          KeptReason = "secret"
	Identity        KeptReason = "identity"
	OwnedByUpgrades KeptReason = "ownedByUpgrades"
)

// Kept is a path whose value stays on the machines, and on how many.
type Kept struct {
	Path     intent.Path
	Reason   KeptReason
	Machines int
}

// Proposal is the parts in the order they take effect (the text, the
// control planes' layer, the workers' layer, the machines' layers by id),
// what stays on the machines, and the machines it covers.
type Proposal struct {
	Parts      []Part
	Kept       []Kept
	MachineIDs []string
}

// MaxLayers is the bound of an intent's layers.
const MaxLayers = 100

// Errors of Propose.
var (
	ErrNoMachine     = errors.New("wholeimport: no machine")
	ErrTooManyLayers = fmt.Errorf("wholeimport: more than %d layers", MaxLayers)
)

// IsIdentity says whether a document's field path is the cluster's
// identity, as opposed to a secret, for a value marked KeptTag.
type IsIdentity func(document string, names []string) bool

// Propose places every value of the machines' configurations. Machines
// are taken in the order of their ids.
func Propose(machines []Machine, identity IsIdentity) (Proposal, error) {
	if len(machines) == 0 {
		return Proposal{}, ErrNoMachine
	}
	ms := slices.Clone(machines)
	slices.SortFunc(ms, func(a, b Machine) int { return strings.Compare(a.ID, b.ID) })
	ids, roles := make([]string, len(ms)), make([]Role, len(ms))
	for i, m := range ms {
		ids[i], roles[i] = m.ID, m.Role
	}
	if err := distinct(ids); err != nil {
		return Proposal{}, err
	}

	t := newTable(len(ms))
	for i, m := range ms {
		if err := t.read(i, m.Text); err != nil {
			return Proposal{}, fmt.Errorf("wholeimport: machine %s: %w", m.ID, err)
		}
	}
	p, err := t.propose(ids, roles)
	if err != nil {
		return Proposal{}, err
	}
	owned := make([][]intent.Path, len(ms))
	for i, m := range ms {
		owned[i] = m.OwnedByUpgrades
	}
	p.Kept = kept(t, owned, identity)
	if err := t.givesBack(p.Parts, ids, roles); err != nil {
		return Proposal{}, err
	}
	return p, nil
}

// distinct refuses a machine id given twice; ids are sorted.
func distinct(ids []string) error {
	for i := 1; i < len(ids); i++ {
		if ids[i] == ids[i-1] {
			return fmt.Errorf("wholeimport: machine %q twice", ids[i])
		}
	}
	return nil
}

// propose places every leaf the table read once for each machine: the
// text when every machine holds it alike, a role's layer when every
// machine of that role does, else the machine's own layer. ids and roles
// are the table's machines, by index.
func (t *table) propose(ids []string, roles []Role) (Proposal, error) {
	byRole := map[Role][]int{}
	for i, r := range roles {
		byRole[r] = append(byRole[r], i)
	}

	base := part{}
	parts := map[Role]*part{}
	own := make([]part, len(ids))
	for _, key := range t.order {
		l := t.leaves[key]
		if v, ok := l.sameOn(allOf(len(ids))); ok {
			base.add(l, v)
			continue
		}
		covered := make([]bool, len(ids))
		for _, r := range []Role{ControlPlane, Worker} {
			idx := byRole[r]
			if len(idx) == 0 {
				continue
			}
			if v, ok := l.sameOn(idx); ok {
				if parts[r] == nil {
					parts[r] = &part{}
				}
				parts[r].add(l, v)
				for _, i := range idx {
					covered[i] = true
				}
			}
		}
		for i := range ids {
			if !covered[i] && l.values[i] != nil {
				own[i].add(l, l.values[i])
			}
		}
	}

	// A document a machine holds with no field the text writes (its header
	// alone, or only image fields upgrades own, such as a control plane's
	// KubeAPIServerConfig on 1.14) is
	// still the machine's: it is written as its header, in the broadest
	// part whose machines all hold it so, or an apply would remove it.
	for _, id := range t.dorder {
		bare := make([]bool, len(ids))
		for i := range ids {
			bare[i] = t.docs[id].on[i]
		}
		for _, l := range t.leaves {
			if l.doc.id != id {
				continue
			}
			for i, v := range l.values {
				if v != nil {
					bare[i] = false
				}
			}
		}
		if !slices.Contains(bare, true) {
			continue
		}
		if !slices.Contains(bare, false) {
			base.keep(id)
			continue
		}
		for _, r := range []Role{ControlPlane, Worker} {
			idx := byRole[r]
			all := len(idx) > 0
			for _, i := range idx {
				all = all && bare[i]
			}
			if !all {
				continue
			}
			if parts[r] == nil {
				parts[r] = &part{}
			}
			parts[r].keep(id)
			for _, i := range idx {
				bare[i] = false
			}
		}
		for i := range ids {
			if bare[i] {
				own[i].keep(id)
			}
		}
	}

	p := Proposal{MachineIDs: slices.Clone(ids)}
	layers := 0
	if !base.empty() {
		text, err := base.text(t)
		if err != nil {
			return Proposal{}, err
		}
		p.Parts = append(p.Parts, Part{Target: Target{Kind: All}, Text: text, Paths: len(base.leaves), Machines: len(ids)})
	}
	for _, r := range []Role{ControlPlane, Worker} {
		rp := parts[r]
		if rp == nil || rp.empty() {
			continue
		}
		text, err := rp.text(t)
		if err != nil {
			return Proposal{}, err
		}
		layers++
		p.Parts = append(p.Parts, Part{Target: Target{Kind: OfRole, Role: r}, Text: text, Paths: len(rp.leaves), Machines: len(byRole[r])})
	}
	for i, id := range ids {
		if own[i].empty() {
			continue
		}
		text, err := own[i].text(t)
		if err != nil {
			return Proposal{}, err
		}
		layers++
		p.Parts = append(p.Parts, Part{Target: Target{Kind: OneMachine, MachineID: id}, Text: text, Paths: len(own[i].leaves), Machines: 1})
	}
	if layers > MaxLayers {
		return Proposal{}, ErrTooManyLayers
	}
	return p, nil
}

// Reaches says whether a part's target reaches a machine.
func (t Target) Reaches(id string, role Role) bool {
	switch t.Kind {
	case All:
		return true
	case OfRole:
		return t.Role == role
	case OneMachine:
		return t.MachineID == id
	}
	return false
}

// givesBack holds the parts to the table: every machine gets its own
// leaves and documents back from the parts that reach it.
func (t *table) givesBack(parts []Part, ids []string, roles []Role) error {
	for i, id := range ids {
		n, err := t.differs(i, reach(parts, id, roles[i]))
		if err != nil {
			return fmt.Errorf("wholeimport: render %s: %w", id, err)
		}
		if n != 0 {
			return fmt.Errorf("wholeimport: the parts do not give %s its configuration back", id)
		}
	}
	return nil
}

// reach is the texts of the parts that reach a machine, in their order.
func reach(parts []Part, id string, role Role) []string {
	var out []string
	for _, p := range parts {
		if p.Target.Reaches(id, role) {
			out = append(out, p.Text)
		}
	}
	return out
}

// differs merges texts narrower over broader, as the table reads them,
// and counts the leaves and documents in which the result and machine i
// differ. Settings texts are merged as the agent merges an intent's parts
// (settingsmerge), then read as one text; a merge that empties a map a
// broader part made (the made text) differs from any one text's settings.
func (t *table) differs(i int, texts []string) (int, error) {
	made := 0
	if t.settings {
		ps := make([]settingsmerge.Part, 0, len(texts))
		for _, x := range texts {
			ps = append(ps, settingsmerge.Part{Text: x})
		}
		r, err := settingsmerge.Merge(ps)
		if err != nil {
			return 0, err
		}
		texts = []string{r.Merged}
		if r.Made != "" {
			made = 1
		}
	}
	got, gotDocs, err := leavesIn(texts, t.settings)
	if err != nil {
		return 0, err
	}
	n := made
	for _, key := range t.order {
		v := t.leaves[key].values[i]
		g, ok := got[key]
		switch {
		case v == nil && ok, v != nil && (!ok || g != v.canon):
			n++
		}
		delete(got, key)
	}
	n += len(got)
	for _, id := range t.dorder {
		if t.docs[id].on[i] != gotDocs[id] {
			n++
		}
		delete(gotDocs, id)
	}
	for _, on := range gotDocs {
		if on {
			n++
		}
	}
	return n, nil
}

func allOf(n int) []int {
	idx := make([]int, n)
	for i := range idx {
		idx[i] = i
	}
	return idx
}

// kept lists the paths marked KeptTag and the image fields left out, by
// document and path, with how many machines hold each.
func kept(t *table, owned [][]intent.Path, identity IsIdentity) []Kept {
	var out []Kept
	for _, key := range t.order {
		l := t.leaves[key]
		n := 0
		for _, v := range l.values {
			if v != nil && v.kept {
				n++
			}
		}
		if n == 0 {
			continue
		}
		reason := Secret
		if identity != nil && identity(l.doc.id, l.names) {
			reason = Identity
		}
		out = append(out, Kept{Path: intent.Path{Document: l.doc.id, Path: intent.RenderNames(l.names)}, Reason: reason, Machines: n})
	}
	images := map[intent.Path]int{}
	var order []intent.Path
	for _, ps := range owned {
		for _, p := range ps {
			if images[p] == 0 {
				order = append(order, p)
			}
			images[p]++
		}
	}
	for _, p := range order {
		out = append(out, Kept{Path: p, Reason: OwnedByUpgrades, Machines: images[p]})
	}
	return out
}

// ---------------------------------------------------------------------------
// Reading configurations into leaves

// doc is a configuration document's identity: its id as the intent's
// paths name it and the header fields every part that holds one of its
// leaves writes.
type doc struct {
	id     string
	header []*yaml.Node // key, value, key, value...
	// on says which machines hold the document.
	on []bool
}

// value is one leaf's value on one machine.
type value struct {
	node  *yaml.Node
	canon string
	kept  bool
}

// leaf is one path of one document across the machines.
type leaf struct {
	key    string
	doc    *doc
	names  []string
	values []*value // by machine; nil where the machine does not hold it
}

func (l *leaf) sameOn(idx []int) (*value, bool) {
	var v *value
	for _, i := range idx {
		w := l.values[i]
		if w == nil {
			return nil, false
		}
		if v == nil {
			v = w
		} else if v.canon != w.canon {
			return nil, false
		}
	}
	return v, v != nil
}

type table struct {
	n int
	// settings reads settings texts (talosbase): a value tagged !replace,
	// and a map holding `$patch`, is one leaf; a document removed whole
	// (its header and `$patch: delete`) is one leaf at the document; the
	// v1alpha1 document may name no version.
	settings bool
	docs     map[string]*doc
	dorder   []string
	leaves   map[string]*leaf
	order    []string
}

func newTable(n int) *table {
	return &table{n: n, docs: map[string]*doc{}, leaves: map[string]*leaf{}}
}

func newSettingsTable(n int) *table {
	t := newTable(n)
	t.settings = true
	return t
}

// patchKey is the key of a document's `$patch`.
const patchKey = "$patch"

// headerKeys are the fields that name a document rather than set it.
var headerKeys = map[string]bool{"version": true, "apiVersion": true, "kind": true, "name": true}

func (t *table) read(i int, text string) error {
	dec := yaml.NewDecoder(strings.NewReader(text))
	seen := map[string]bool{}
	for {
		var root yaml.Node
		err := dec.Decode(&root)
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		if len(root.Content) == 0 {
			continue
		}
		m := root.Content[0]
		if m.Kind != yaml.MappingNode {
			return errors.New("a document that is not a mapping")
		}
		d, err := t.docOf(m)
		if err != nil {
			return err
		}
		if seen[d.id] {
			return fmt.Errorf("document %s twice", d.id)
		}
		seen[d.id] = true
		d.on[i] = true
		for j := 0; j+1 < len(m.Content); j += 2 {
			k := m.Content[j].Value
			if headerKeys[k] && isHeader(d, k) {
				continue
			}
			if t.settings && k == patchKey {
				// The document removed whole: one value, at the
				// document, so that a narrower part's field of it, or
				// a broader one's, is what it replaces.
				if err := t.put(i, d, d.id, []string{k}, m.Content[j+1]); err != nil {
					return err
				}
				continue
			}
			if err := t.walk(i, d, []string{k}, m.Content[j+1]); err != nil {
				return err
			}
		}
	}
}

func sameHeader(a, b []*yaml.Node) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].Value != b[i].Value {
			return false
		}
	}
	return true
}

func isHeader(d *doc, k string) bool {
	for j := 0; j+1 < len(d.header); j += 2 {
		if d.header[j].Value == k {
			return true
		}
	}
	return false
}

func (t *table) docOf(m *yaml.Node) (*doc, error) {
	get := func(k string) *yaml.Node {
		for j := 0; j+1 < len(m.Content); j += 2 {
			if m.Content[j].Value == k {
				return m.Content[j+1]
			}
		}
		return nil
	}
	var id string
	var header []*yaml.Node
	str := func(k, v string) []*yaml.Node {
		return []*yaml.Node{{Kind: yaml.ScalarNode, Tag: "!!str", Value: k}, {Kind: yaml.ScalarNode, Tag: "!!str", Value: v}}
	}
	if kind := get("kind"); kind != nil {
		api := get("apiVersion")
		if api == nil || api.Kind != yaml.ScalarNode || kind.Kind != yaml.ScalarNode {
			return nil, errors.New("a document without apiVersion and kind")
		}
		id = kind.Value
		header = append(str("apiVersion", api.Value), str("kind", kind.Value)...)
		if name := get("name"); name != nil && name.Kind == yaml.ScalarNode {
			if name.Value != "" {
				// An empty name names nothing: the id is the kind's, as
				// the hub's checker and the agent name the document.
				id += "/" + name.Value
			}
			header = append(header, str("name", name.Value)...)
		}
	} else if v := get("version"); v != nil && v.Kind == yaml.ScalarNode {
		id = "v1alpha1"
		header = str("version", v.Value)
	} else if t.settings {
		// A settings text writes the v1alpha1 document without its
		// version, as Talos's patches do.
		id = "v1alpha1"
	} else {
		return nil, errors.New("a document that names no kind")
	}
	d := t.docs[id]
	if d == nil {
		d = &doc{id: id, header: header, on: make([]bool, t.n)}
		t.docs[id] = d
		t.dorder = append(t.dorder, id)
	} else if !sameHeader(d.header, header) {
		// One document written with another apiVersion, version or name
		// spelling on another machine: the parts could give only one of
		// them back.
		return nil, fmt.Errorf("document %s with another header", id)
	}
	return d, nil
}

func (t *table) walk(i int, d *doc, names []string, n *yaml.Node) error {
	if n.Kind == yaml.AliasNode || n.Anchor != "" {
		return errors.New("an anchor or alias")
	}
	if n.Kind == yaml.MappingNode && len(n.Content) > 0 && !t.whole(n) {
		for j := 0; j+1 < len(n.Content); j += 2 {
			k := n.Content[j]
			if k.Kind != yaml.ScalarNode {
				return errors.New("a key that is not a scalar")
			}
			if err := t.walk(i, d, append(slices.Clone(names), k.Value), n.Content[j+1]); err != nil {
				return err
			}
		}
		return nil
	}
	return t.put(i, d, d.id+"\x00"+strings.Join(names, "\x00"), names, n)
}

// whole says whether a map is one value: in a settings text, one tagged
// (!replace) or one holding `$patch` (Talos's delete, written by hand).
func (t *table) whole(n *yaml.Node) bool {
	if !t.settings {
		return false
	}
	if n.Tag != "" && n.Tag != "!!map" {
		return true
	}
	for j := 0; j+1 < len(n.Content); j += 2 {
		if n.Content[j].Value == patchKey {
			return true
		}
	}
	return false
}

// put keeps machine i's value of a leaf.
func (t *table) put(i int, d *doc, key string, names []string, n *yaml.Node) error {
	if n.Kind == yaml.AliasNode || n.Anchor != "" {
		return errors.New("an anchor or alias")
	}
	canon, err := canonical(n)
	if err != nil {
		return err
	}
	l := t.leaves[key]
	if l == nil {
		l = &leaf{key: key, doc: d, names: names, values: make([]*value, t.n)}
		t.leaves[key] = l
		t.order = append(t.order, key)
	}
	l.values[i] = &value{node: n, canon: canon, kept: n.Kind == yaml.ScalarNode && n.Tag == KeptTag}
	return nil
}

func canonical(n *yaml.Node) (string, error) {
	c := *n
	c.HeadComment, c.LineComment, c.FootComment = "", "", ""
	c.Style = 0
	b, err := yaml.Marshal(&c)
	if err != nil {
		return "", err
	}
	return string(b), nil
}

// ---------------------------------------------------------------------------
// Writing parts

type part struct {
	leaves []placed
	// docs are documents written even when they hold no leaf (Render: a
	// document of its header alone).
	docs map[string]bool
}

type placed struct {
	l *leaf
	v *value
}

func (p *part) add(l *leaf, v *value) { p.leaves = append(p.leaves, placed{l, v}) }
func (p *part) empty() bool           { return len(p.leaves) == 0 && len(p.docs) == 0 }

// keep marks a document written even when the part holds no leaf of it.
func (p *part) keep(id string) {
	if p.docs == nil {
		p.docs = map[string]bool{}
	}
	p.docs[id] = true
}

// text writes the part's leaves, documents in the order the machines
// first held them, fields in the order they were first read.
func (p *part) text(t *table) (string, error) {
	byDoc := map[string][]placed{}
	for _, pl := range p.leaves {
		byDoc[pl.l.doc.id] = append(byDoc[pl.l.doc.id], pl)
	}
	var docs []string
	for _, id := range t.dorder {
		ls := byDoc[id]
		if len(ls) == 0 && !p.docs[id] {
			continue
		}
		d := t.docs[id]
		root := &yaml.Node{Kind: yaml.MappingNode}
		for _, h := range d.header {
			c := *h
			root.Content = append(root.Content, &c)
		}
		// The keys of each map built, as the first of a name in its
		// content is found: a wide map is not read again at every key.
		keys := map[*yaml.Node]map[string]*yaml.Node{}
		child := func(n *yaml.Node, name string) *yaml.Node {
			ks := keys[n]
			if ks == nil {
				ks = map[string]*yaml.Node{}
				for j := 0; j+1 < len(n.Content); j += 2 {
					if _, seen := ks[n.Content[j].Value]; !seen {
						ks[n.Content[j].Value] = n.Content[j+1]
					}
				}
				keys[n] = ks
			}
			return ks[name]
		}
		for _, pl := range ls {
			at := root
			for k, name := range pl.l.names {
				last := k == len(pl.l.names)-1
				next := child(at, name)
				if next == nil {
					if last {
						next = cleanCopy(pl.v.node)
					} else {
						next = &yaml.Node{Kind: yaml.MappingNode}
					}
					at.Content = append(at.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: name}, next)
					keys[at][name] = next
				} else if last || next.Kind != yaml.MappingNode {
					return "", fmt.Errorf("wholeimport: %s %s is both a value and a map", id, intent.RenderNames(pl.l.names))
				}
				at = next
			}
		}
		var b bytes.Buffer
		enc := yaml.NewEncoder(&b)
		enc.SetIndent(2)
		if err := enc.Encode(root); err != nil {
			return "", err
		}
		if err := enc.Close(); err != nil {
			return "", err
		}
		docs = append(docs, b.String())
	}
	return strings.Join(docs, "---\n"), nil
}

func cleanCopy(n *yaml.Node) *yaml.Node {
	c := *n
	c.HeadComment, c.LineComment, c.FootComment = "", "", ""
	c.Line, c.Column = 0, 0
	c.Style &^= yaml.FlowStyle
	if len(n.Content) > 0 {
		c.Content = make([]*yaml.Node, len(n.Content))
		for i, k := range n.Content {
			c.Content[i] = cleanCopy(k)
		}
	}
	return &c
}

// leavesOf renders texts narrower over broader, a later text's value
// replacing an earlier one's at the same path (a list whole), and gives
// each leaf's canonical value by its key.
func leavesOf(texts []string) (map[string]string, map[string]bool, error) {
	return leavesIn(texts, false)
}

// leavesIn is leavesOf for texts read as settings when settings is set.
func leavesIn(texts []string, settings bool) (map[string]string, map[string]bool, error) {
	out := map[string]string{}
	docs := map[string]bool{}
	for _, text := range texts {
		t := newTable(1)
		t.settings = settings
		if err := t.read(0, text); err != nil {
			return nil, nil, err
		}
		for _, id := range t.dorder {
			docs[id] = true
		}
		for _, key := range t.order {
			// A narrower value replaces what a broader part held at the
			// path or under it.
			for k := range out {
				if k == key || strings.HasPrefix(k, key+"\x00") || strings.HasPrefix(key, k+"\x00") {
					delete(out, k)
				}
			}
			out[key] = t.leaves[key].values[0].canon
		}
	}
	return out, docs, nil
}
