package wholeimport

import (
	"fmt"
	"slices"
	"strings"

	"go.yaml.in/yaml/v3"

	"github.com/minosfleet/minosd/internal/intent"
	"github.com/minosfleet/minosd/internal/intent/settingsmerge"
	"github.com/minosfleet/minosd/internal/talosbase"
)

// maxOwn bounds the values SettingsOwn writes: a machine that differs in
// more is another machine, and its import is the way. As many as the whole
// form's resolution takes for one machine.
const maxOwn = 2 * intent.MaxPaths

// ErrManyOwn says that a machine differs in more than maxOwn places.
var ErrManyOwn = fmt.Errorf("wholeimport: the machine differs in more than %d places", maxOwn)

// SettingsOwn is the settings text that, set over what an intent of the
// settings form renders for a machine (rendered: Talos's base and the
// parts that reach it, as the agent rendered it), gives what the machine
// holds (machine: its read, in the same form). It is the machine's own
// part when it is taken into the configuration: a value it holds otherwise
// is set, a list or a map whole (!replace), what it does not hold is taken
// out (!remove), and a value that stays on the machine is `!kept`. Of a
// document taken whole, the fields settings never carry
// (intent.SettingsOwned: the images), which the agent takes from the machine
// when it renders, are left out. "" when the machine is as rendered. The
// text is held to its purpose before it is
// given: set over rendered, it leaves nothing that differs; else ErrEdit.
// The two texts are an agent's: the work grows with their length, not with
// its square, and ends at maxOwn values.
func SettingsOwn(rendered, machine string) (string, error) {
	r, err := Render([]Layer{{Text: rendered}})
	if err != nil {
		return "", err
	}
	if differs, err := Compare(r, machine); err != nil {
		return "", err
	} else if len(differs) > maxOwn {
		return "", ErrManyOwn
	}
	diffs, err := CompareValues(r, machine)
	if err != nil || len(diffs) == 0 {
		return "", err
	}
	theirs, err := newHeaders(r.Text)
	if err != nil {
		return "", err
	}
	its, err := newHeaders(machine)
	if err != nil {
		return "", err
	}
	own := &texts{}
	docs := map[string]*yaml.Node{} // the documents of own; nil: taken or set whole
	for _, v := range diffs {
		if v.Path.Path != "" {
			continue
		}
		m, err := theirs.deletion(v.Path.Document)
		if v.Cluster != "" {
			if m, err = oneNode(v.Cluster); err == nil {
				withoutOwned(m)
			}
		}
		if err != nil {
			return "", err
		}
		own.docs = append(own.docs, m)
		docs[v.Path.Document] = nil
	}
	written := map[string]bool{} // the places written, by document and names
	for _, v := range diffs {
		id := v.Path.Document
		m, made := docs[id]
		if v.Path.Path == "" || made && m == nil {
			continue
		}
		names := v.Names
		if len(v.AtNames) > 0 {
			names = v.AtNames
		}
		if underWritten(written, id, names) {
			continue
		}
		value, from := &yaml.Node{Kind: yaml.ScalarNode, Tag: talosbase.RemoveTag}, theirs
		if v.Cluster != "" {
			if value, err = settingOf(v.Cluster, v.Hub != ""); err != nil {
				return "", err
			}
			from = its
		}
		if !made {
			header, err := from.of(id)
			if err != nil {
				return "", err
			}
			m = &yaml.Node{Kind: yaml.MappingNode, Content: header}
			own.docs, docs[id] = append(own.docs, m), m
		}
		setAt(m, names, value)
		written[placeKey(id, names)] = true
	}
	for _, m := range own.docs {
		// A settings text names the machine configuration's document by
		// having no kind.
		if keyIndex(m, "kind") < 0 {
			removeKey(m, "version")
		}
	}
	text, err := own.write()
	if err != nil {
		return "", err
	}
	if !SettingsGive(r.Text, text, machine) {
		return "", ErrEdit
	}
	return text, nil
}

func placeKey(id string, names []string) string {
	return id + "\x00" + strings.Join(names, "\x00")
}

// underWritten says whether names, or a place above it, is written.
func underWritten(written map[string]bool, id string, names []string) bool {
	for i := 1; i <= len(names); i++ {
		if written[placeKey(id, names[:i])] {
			return true
		}
	}
	return false
}

// headers are the header fields of a text's documents, by id.
type headers map[string][]*yaml.Node

func newHeaders(text string) (headers, error) {
	t, err := readTexts(text)
	if err != nil {
		return nil, err
	}
	out, tab := headers{}, newTable(len(t.docs))
	for _, m := range t.docs {
		d, err := tab.docOf(m)
		if err != nil {
			return nil, err
		}
		out[d.id] = d.header
	}
	return out, nil
}

func (h headers) of(id string) ([]*yaml.Node, error) {
	from, ok := h[id]
	if !ok {
		return nil, ErrEdit
	}
	out := make([]*yaml.Node, len(from))
	for i, n := range from {
		c := *n
		out[i] = &c
	}
	return out, nil
}

// deletion is the document id as a settings text takes it out.
func (h headers) deletion(id string) (*yaml.Node, error) {
	header, err := h.of(id)
	if err != nil {
		return nil, err
	}
	return &yaml.Node{Kind: yaml.MappingNode, Content: append(header, scalarKey("$patch"), &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: "delete"})}, nil
}

// ownedOf are the fields of a document that settings never carry.
func ownedOf(m *yaml.Node) [][]string {
	kind := ""
	if i := keyIndex(m, "kind"); i >= 0 {
		kind = m.Content[i+1].Value
	}
	return intent.SettingsOwned(kind)
}

// withoutOwned takes the fields settings never carry out of a document, and
// a map left empty by that with them.
func withoutOwned(m *yaml.Node) {
	var take func(m *yaml.Node, names []string)
	take = func(m *yaml.Node, names []string) {
		i := keyIndex(m, names[0])
		switch {
		case i < 0:
		case len(names) == 1:
			removeKey(m, names[0])
		case m.Content[i+1].Kind == yaml.MappingNode:
			if take(m.Content[i+1], names[1:]); len(m.Content[i+1].Content) == 0 {
				removeKey(m, names[0])
			}
		}
	}
	for _, names := range ownedOf(m) {
		take(m, names)
	}
}

// takeOwned is text with the fields settings never carry that it lacks, as
// the machine holds them, in each document both hold: the agent takes them so
// when it renders (talosbase.Own). One that text holds stays: the rendering
// gave it, or settings that a save refuses (intent.CheckSettings) and that
// must not pass for the machine's.
func takeOwned(text, machine string) (string, error) {
	t, err := readTexts(text)
	if err != nil {
		return "", err
	}
	its, err := readTexts(machine)
	if err != nil {
		return "", err
	}
	for _, from := range its.docs {
		id, _ := settingsmerge.DocID(from)
		i, err := t.find(id)
		if err != nil {
			return "", err
		}
		if i < 0 {
			continue
		}
		for _, names := range ownedOf(from) {
			if v := nodeAt(from, names); v != nil && v.Tag != "!!null" && v.Kind != yaml.MappingNode && nodeAt(t.docs[i], names) == nil {
				setAt(t.docs[i], names, v)
			}
		}
	}
	return t.write()
}

// nodeAt is the value at names in a document, nil for none.
func nodeAt(m *yaml.Node, names []string) *yaml.Node {
	for _, name := range names {
		if m.Kind != yaml.MappingNode {
			return nil
		}
		i := keyIndex(m, name)
		if i < 0 {
			return nil
		}
		m = m.Content[i+1]
	}
	return m
}

// SettingsGive says whether settings set over a machine's rendering give
// what the machine holds: nothing then differs.
func SettingsGive(rendered, settings, machine string) bool {
	got, err := setOver(rendered, settings)
	if err != nil {
		return false
	}
	if got, err = takeOwned(got, machine); err != nil {
		return false
	}
	r, err := Render([]Layer{{Text: got}})
	if err != nil {
		return false
	}
	left, err := Compare(r, machine)
	if err != nil || len(left) == 0 {
		return err == nil
	}
	if len(left) > maxOwn {
		return false
	}
	// An argument set to nothing: Talos writes it as a null.
	values, err := CompareValues(r, machine)
	return err == nil && !slices.ContainsFunc(values, func(v Valued) bool { return v.Hub != "\"\"\n" || v.Cluster != "null\n" })
}

func oneNode(value string) (*yaml.Node, error) {
	var d yaml.Node
	if err := yaml.Unmarshal([]byte(value), &d); err != nil || len(d.Content) != 1 {
		return nil, ErrEdit
	}
	return d.Content[0], nil
}

// settingOf writes a value as a setting. A list or a map replaces what is
// there whole, where Talos would add to it; so does a value that is Talos's
// nothing (0, false, "") over one that is there (over), which Talos's merge
// would leave.
func settingOf(value string, over bool) (*yaml.Node, error) {
	n, err := oneNode(value)
	if err != nil {
		return nil, err
	}
	switch {
	case n.Kind == yaml.MappingNode || n.Kind == yaml.SequenceNode:
		n.Tag = talosbase.ReplaceTag
	case over && isZero(n):
		if n.Tag == "!!null" {
			// Talos writes an argument with an empty value as a null.
			n.Value, n.Style = "", yaml.DoubleQuotedStyle
		}
		n.Tag = talosbase.ReplaceTag
	}
	return n, nil
}

// isZero says whether a scalar is what Talos's merge takes for no value.
func isZero(n *yaml.Node) bool {
	switch n.Tag {
	case "!!null":
		return true
	case "!!str":
		return n.Value == ""
	case "!!int", "!!float", "!!bool":
		var v any
		return n.Decode(&v) == nil && (v == 0 || v == 0.0 || v == false)
	}
	return false
}

// setOver is text with settings set over it, node by node: what SettingsOwn
// holds its result to.
func setOver(text, settings string) (string, error) {
	t, err := readTexts(text)
	if err != nil {
		return "", err
	}
	s, err := readTexts(settings)
	if err != nil {
		return "", err
	}
	for _, from := range s.docs {
		id, _ := settingsmerge.DocID(from)
		i, err := t.find(id)
		switch {
		case err != nil:
			return "", err
		case keyIndex(from, "$patch") >= 0:
			if i >= 0 {
				t.docs = slices.Delete(t.docs, i, i+1)
			}
		case i < 0:
			t.docs = append(t.docs, from)
		default:
			setNode(t.docs[i], from)
		}
	}
	return t.write()
}

func setNode(m, from *yaml.Node) {
	for i := 0; i+1 < len(from.Content); i += 2 {
		k, v := from.Content[i], from.Content[i+1]
		at := keyIndex(m, k.Value)
		switch {
		case v.Tag == talosbase.RemoveTag:
			removeKey(m, k.Value)
		case v.Kind == yaml.MappingNode && v.Tag != talosbase.ReplaceTag && at >= 0 && m.Content[at+1].Kind == yaml.MappingNode:
			setNode(m.Content[at+1], v)
		default:
			c := *v
			if c.Tag == talosbase.ReplaceTag {
				c.Tag = ""
			}
			if at >= 0 {
				m.Content[at+1] = &c
			} else {
				m.Content = append(m.Content, scalarKey(k.Value), &c)
			}
		}
	}
}
