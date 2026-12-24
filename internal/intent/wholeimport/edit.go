package wholeimport

import (
	"bytes"
	"errors"
	"io"
	"strings"

	"go.yaml.in/yaml/v3"

	"github.com/minosfleet/minosd/internal/talosbase"
)

// ErrEdit says that a text's documents are not mappings: it cannot be
// edited.
var ErrEdit = errors.New("wholeimport: the edit cannot be made")

// texts are a text's documents, read whole to be edited and written again
// in the form a proposal writes its parts (two spaces, no comments kept).
type texts struct {
	docs []*yaml.Node // the mapping of each document, in order
}

func readTexts(text string) (*texts, error) {
	out := &texts{}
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
		if root.Content[0].Kind != yaml.MappingNode {
			return nil, ErrEdit
		}
		out.docs = append(out.docs, root.Content[0])
	}
}

// find is the index of the document of id, -1 where there is none.
func (t *texts) find(id string) (int, error) {
	tab := newTable(len(t.docs))
	for i, m := range t.docs {
		d, err := tab.docOf(m)
		if err != nil {
			return -1, err
		}
		if d.id == id {
			return i, nil
		}
	}
	return -1, nil
}

func (t *texts) write() (string, error) {
	var docs []string
	for _, m := range t.docs {
		var b bytes.Buffer
		enc := yaml.NewEncoder(&b)
		enc.SetIndent(2)
		root := cleanCopy(m)
		talosbase.KeepText(root)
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

// doc is the mapping of the document of id in t, made from header at the
// end when there is none.
func (t *texts) doc(id string, header []*yaml.Node) (*yaml.Node, error) {
	i, err := t.find(id)
	if err != nil {
		return nil, err
	}
	if i >= 0 {
		return t.docs[i], nil
	}
	m := &yaml.Node{Kind: yaml.MappingNode, Content: header}
	t.docs = append(t.docs, m)
	return m, nil
}

func scalarKey(name string) *yaml.Node {
	return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: name}
}

// keyIndex is the index of a key in a map's content, -1 where there is
// none (the last, where it is written twice).
func keyIndex(m *yaml.Node, name string) int {
	at := -1
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == name {
			at = i
		}
	}
	return at
}

// setAt puts v at the field names under m, making the maps on the way; a
// removal (`$patch: delete`) of a map on the way is taken out.
func setAt(m *yaml.Node, names []string, v *yaml.Node) {
	removeKey(m, "$patch")
	for k, name := range names {
		i := keyIndex(m, name)
		if k == len(names)-1 {
			if i < 0 {
				m.Content = append(m.Content, scalarKey(name), v)
			} else {
				m.Content[i+1] = v
			}
			return
		}
		if i < 0 {
			next := &yaml.Node{Kind: yaml.MappingNode}
			m.Content = append(m.Content, scalarKey(name), next)
			m = next
			continue
		}
		if m.Content[i+1].Kind != yaml.MappingNode {
			m.Content[i+1] = &yaml.Node{Kind: yaml.MappingNode}
		}
		m = m.Content[i+1]
		removeKey(m, "$patch")
	}
}

func removeKey(m *yaml.Node, name string) bool {
	out := m.Content[:0]
	gone := false
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == name {
			gone = true
			continue
		}
		out = append(out, m.Content[i], m.Content[i+1])
	}
	m.Content = out
	return gone
}
