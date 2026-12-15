package wholeimport

import (
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/minosfleet/minosd/internal/intent"
	"go.yaml.in/yaml/v3"
)

// Valued is a difference with what each side holds at its path, as YAML:
// the subtree under a field, or the whole document for a path of the
// document alone; "" where the side holds nothing there. The values are
// the texts' own: the rendering's from the intent's parts, the machine's
// from the text it was given (an import's read, after Talos's redaction,
// with `!kept` where a value stays on the machine).
type Valued struct {
	Difference
	Hub     string
	Cluster string
}

// CompareValues compares as Compare does and gives each difference the
// values on both sides.
func CompareValues(r Rendering, machine string) ([]Valued, error) {
	diffs, err := Compare(r, machine)
	if err != nil {
		return nil, err
	}
	want, err := documents(r.Text)
	if err != nil {
		return nil, err
	}
	have, err := documents(machine)
	if err != nil {
		return nil, err
	}
	// The field names of each path either text holds, as Compare renders
	// them, its ancestors included: a path is found by its names, never by
	// reading its rendered form back.
	named := map[intent.Path][]string{}
	for _, text := range []string{r.Text, machine} {
		t := newTable(1)
		if err := t.read(0, text); err != nil {
			return nil, err
		}
		for _, key := range t.order {
			l := t.leaves[key]
			for i := 1; i <= len(l.names); i++ {
				named[intent.Path{Document: l.doc.id, Path: intent.RenderNames(l.names[:i])}] = l.names[:i]
			}
		}
	}
	out := make([]Valued, 0, len(diffs))
	for _, d := range diffs {
		v := Valued{Difference: d}
		w, h := want[d.Path.Document], have[d.Path.Document]
		if d.Path.Path != "" {
			names, ok := named[d.Path]
			if !ok {
				return nil, fmt.Errorf("wholeimport: a difference at %s %s that neither text names", d.Path.Document, d.Path.Path)
			}
			w, h = under(w, names), under(h, names)
		}
		if v.Hub, err = yamlOf(w); err != nil {
			return nil, err
		}
		if v.Cluster, err = yamlOf(h); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, nil
}

// documents are a text's documents by their ids, as Compare names them.
func documents(text string) (map[string]*yaml.Node, error) {
	t := newTable(1)
	out := map[string]*yaml.Node{}
	dec := yaml.NewDecoder(strings.NewReader(text))
	for {
		var root yaml.Node
		err := dec.Decode(&root)
		if errors.Is(err, io.EOF) {
			return out, nil
		}
		if err != nil {
			return nil, err
		}
		if len(root.Content) == 0 {
			continue
		}
		m := root.Content[0]
		if m.Kind != yaml.MappingNode {
			return nil, errors.New("a document that is not a mapping")
		}
		d, err := t.docOf(m)
		if err != nil {
			return nil, err
		}
		out[d.id] = m
	}
}

// under is the value at the field names in a document; nil where the
// document, or a map on the way, does not hold it.
func under(n *yaml.Node, names []string) *yaml.Node {
	for _, name := range names {
		if n == nil || n.Kind != yaml.MappingNode {
			return nil
		}
		n = valueAt(n, name)
	}
	return n
}

// yamlOf writes a value as YAML without comments; "" for none.
func yamlOf(n *yaml.Node) (string, error) {
	if n == nil {
		return "", nil
	}
	b, err := yaml.Marshal(cleanCopy(n))
	if err != nil {
		return "", err
	}
	return string(b), nil
}
