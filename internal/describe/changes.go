package describe

import (
	"cmp"
	"regexp"
	"slices"
	"strings"
	"sync"

	"go.yaml.in/yaml/v3"

	"github.com/minosfleet/minosd/internal/agent/allowlist"
	"github.com/minosfleet/minosd/internal/intent"
	"github.com/minosfleet/minosd/internal/intent/settingsmerge"
	"github.com/minosfleet/minosd/internal/link/settingrule"
	"github.com/minosfleet/minosd/internal/talosbase"
)

// FieldChange is a field one description sets otherwise than another, with
// the machines it changes on.
type FieldChange struct {
	// File is the layer file that says it now, or said it when no file of
	// the new description does.
	File           string
	Document, Path string
	// Was and Is are the values as shown (NotShown for one that is not);
	// "" when the field is not set there.
	Was, Is  string
	Machines []string
}

// NotShown stands for a value that is not printed: a job's log is read by
// more people than the files.
const NotShown = "(not shown)"

// Changes are the fields the machines of got take otherwise than they did by
// ref, a field that changes alike on several machines once. A machine ref
// does not list takes every field anew. gone are the machines ref lists and
// got does not. A machine whose layers do not merge is left out: the check
// of the description says so.
func Changes(ref, got *Description) (out []FieldChange, changed, gone []string) {
	type key struct{ file, document, path, was, is, same string }
	at := map[key]int{}
	for _, m := range got.Machines {
		var before map[[2]string]settingsmerge.Leaf
		if i := slices.IndexFunc(ref.Machines, func(x Machine) bool { return x.Name == m.Name }); i >= 0 {
			before = ref.leavesOf(ref.Machines[i])
		}
		now := got.leavesOf(m)
		if now == nil {
			continue
		}
		paths := map[[2]string]bool{}
		for p := range before {
			paths[p] = true
		}
		for p := range now {
			paths[p] = true
		}
		some := false
		for p := range paths {
			b, had := before[p]
			n, has := now[p]
			wasText, isText := valueText(b.Node()), valueText(n.Node())
			if had == has && wasText == isText {
				continue
			}
			some = true
			c := FieldChange{File: n.Layer, Document: p[0], Path: p[1]}
			if !has {
				c.File = b.Layer
			}
			if had {
				c.Was = shown(got.Line(), b)
			}
			if has {
				c.Is = shown(got.Line(), n)
			}
			// Two values that are not shown are one change only when they
			// are the same.
			k := key{c.File, c.Document, c.Path, c.Was, c.Is, wasText + "\x00" + isText}
			i, ok := at[k]
			if !ok {
				i = len(out)
				at[k] = i
				out = append(out, c)
			}
			out[i].Machines = append(out[i].Machines, m.Name)
		}
		if some {
			changed = append(changed, m.Name)
		}
	}
	for _, m := range ref.Machines {
		if !slices.ContainsFunc(got.Machines, func(x Machine) bool { return x.Name == m.Name }) {
			gone = append(gone, m.Name)
		}
	}
	order := func(f string) int {
		return slices.IndexFunc(got.Layers, func(l Layer) bool { return l.File == f })
	}
	slices.SortFunc(out, func(a, b FieldChange) int {
		return cmp.Or(cmp.Compare(uint(order(a.File)), uint(order(b.File))), cmp.Compare(a.File, b.File),
			cmp.Compare(a.Document, b.Document), cmp.Compare(a.Path, b.Path), slices.Compare(a.Machines, b.Machines), cmp.Compare(a.Is, b.Is))
	})
	return out, changed, gone
}

// leavesOf are the settings a machine gets from the layers that reach it, by
// document and path; nil when they do not merge.
func (d *Description) leavesOf(m Machine) map[[2]string]settingsmerge.Leaf {
	r, err := settingsmerge.Merge(d.PartsOf(m))
	if err != nil {
		return nil
	}
	out := map[[2]string]settingsmerge.Leaf{}
	for _, l := range r.Leaves {
		out[[2]string{l.Document, intent.RenderNames(l.Names)}] = l
	}
	return out
}

// PartsOf are the layers that reach a machine, each named by its file, in
// the order they take effect.
func (d *Description) PartsOf(m Machine) []settingsmerge.Part {
	var out []settingsmerge.Part
	for _, i := range d.reaching(m) {
		out = append(out, settingsmerge.Part{Layer: d.Layers[i].File, Text: d.Layers[i].Text})
	}
	return out
}

// valueText is a value as text, its tag included and its comments and style
// not: what two values are compared by.
func valueText(n *yaml.Node) string {
	if n == nil {
		return ""
	}
	var b strings.Builder
	var walk func(*yaml.Node)
	walk = func(n *yaml.Node) {
		b.WriteString(n.Tag + "\x01" + n.Value + "\x02")
		for _, c := range n.Content {
			walk(c)
		}
		b.WriteByte(3)
	}
	walk(n)
	return b.String()
}

var (
	// quantity is a number, alone or with a unit: it is no text of the
	// owner's.
	quantity = regexp.MustCompile(`^-?[0-9]{1,20}(\.[0-9]{1,9})?([a-zA-Z%]{1,3})?$`)
	reviewed sync.Map // line -> *lineTemplates
)

// maxShown bounds a value shown.
const maxShown = 64

// shown is a value as a job's log may show it: a removal and a kept value by
// their words, a yes or no and a number, a node's label and taint in
// Kubernetes' form, and what the reviewed list of the line's fields lets
// stand in clear. Everything else is NotShown.
func shown(line string, l settingsmerge.Leaf) string {
	n := l.Node()
	if n == nil {
		return NotShown
	}
	switch n.Tag {
	case talosbase.RemoveTag:
		return "removed"
	case talosbase.KeptTag:
		return "kept on the machine"
	}
	kind, _, _ := strings.Cut(l.Document, "/")
	t := templatesOf(line).of(kind, l.Names)
	one := func(v, template string) (string, bool) {
		switch {
		case strings.ContainsAny(v, "\n\r\t "), len(v) > maxShown, settingrule.HasKeyMaterial(v):
			return "", false
		case v == "true", v == "false", quantity.MatchString(v):
			return v, true
		case settingrule.NodeLabelOrTaint(kind, l.Names, v):
			return v, true
		case templatesOf(line).clear(kind, template):
			return v, v != ""
		}
		return "", false
	}
	// A map in a field named for a secret has leaves of other names.
	if slices.ContainsFunc(l.Names, settingrule.NamesSecret) {
		return NotShown
	}
	switch n.Kind {
	case yaml.ScalarNode:
		if n.Value == "" {
			return `""`
		}
		if v, ok := one(n.Value, t); ok {
			return v
		}
	case yaml.SequenceNode:
		vs := make([]string, 0, len(n.Content))
		for _, c := range n.Content {
			v, ok := one(c.Value, t+"[]")
			if c.Kind != yaml.ScalarNode || !ok {
				return NotShown
			}
			vs = append(vs, v)
		}
		if s := "[" + strings.Join(vs, ", ") + "]"; len(s) <= maxShown {
			return s
		}
	}
	return NotShown
}

// lineTemplates are the paths of a line's fields as the reviewed list writes
// them, and the list.
type lineTemplates struct {
	list   *allowlist.List
	fields map[[2]string]bool // a field's path, or the start of one
}

func templatesOf(line string) *lineTemplates {
	if t, ok := reviewed.Load(line); ok {
		return t.(*lineTemplates)
	}
	t := &lineTemplates{fields: map[[2]string]bool{}}
	if l, err := allowlist.Load(line); err == nil {
		t.list = l
		for _, e := range l.Entries() {
			for i, c := range e.Path + "." {
				if c == '.' || c == '[' || c == '{' {
					t.fields[[2]string{e.Kind, e.Path[:i]}] = true
				}
			}
		}
	}
	reviewed.Store(line, t)
	return t
}

// of is a path as the list writes it: a map's key is "{}" there.
func (t *lineTemplates) of(kind string, names []string) string {
	at := ""
	for _, n := range names {
		next := strings.TrimPrefix(at+"."+n, ".")
		if !t.fields[[2]string{kind, next}] {
			next = at + "{}"
		}
		at = next
	}
	return at
}

func (t *lineTemplates) clear(kind, template string) bool {
	e, ok := t.list.Lookup(kind, template)
	return ok && e.Class == allowlist.Clear
}
