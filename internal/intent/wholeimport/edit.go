package wholeimport

import (
	"bytes"
	"errors"
	"io"
	"strings"

	"go.yaml.in/yaml/v3"

	"github.com/minosfleet/minosd/internal/talosbase"
)

// Edits of a part's text, as a resolution of differences makes them: a
// value put at a path, a path taken out, a removal of what broader parts
// set (`$patch: delete`), a document added or taken out. Each reads the
// text whole and writes it again in the form a proposal writes its parts
// (two spaces, no comments kept); the caller checks the result as any
// saved text and judges it by rendering it.

// ErrEdit says that an edit cannot be made on the text as it is.
var ErrEdit = errors.New("wholeimport: the edit cannot be made")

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

// headerOf is a document's header fields, as the text of from writes them.
func headerOf(from string, id string) ([]*yaml.Node, error) {
	t, err := readTexts(from)
	if err != nil {
		return nil, err
	}
	i, err := t.find(id)
	if err != nil || i < 0 {
		return nil, errors.Join(ErrEdit, err)
	}
	d, err := newTable(1).docOf(t.docs[i])
	if err != nil {
		return nil, err
	}
	out := make([]*yaml.Node, len(d.header))
	for j, h := range d.header {
		c := *h
		out[j] = &c
	}
	return out, nil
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

// SetField puts value (YAML of one node) at the field names of the
// document id in text: maps on the way are made, and a value that is not a
// map on the way, or a removal there, is replaced by one. The document is
// made with the header source gives it where text has none.
func SetField(text, id string, names []string, value, source string) (string, error) {
	if len(names) == 0 {
		return "", ErrEdit
	}
	var v yaml.Node
	if err := yaml.Unmarshal([]byte(value), &v); err != nil || len(v.Content) != 1 {
		return "", errors.Join(ErrEdit, err)
	}
	t, err := readTexts(text)
	if err != nil {
		return "", err
	}
	header, err := headerOf(source, id)
	if err != nil {
		return "", err
	}
	m, err := t.doc(id, header)
	if err != nil {
		return "", err
	}
	setAt(m, names, v.Content[0])
	return t.write()
}

// setAt puts v at the field names under m, as SetField says.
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

// RemoveField takes the field names of the document id out of text, and
// the maps on the way that are left empty, and the document where it is
// left with its header alone; ok is false where text does not hold it.
func RemoveField(text, id string, names []string) (out string, ok bool, err error) {
	if len(names) == 0 {
		return "", false, ErrEdit
	}
	t, err := readTexts(text)
	if err != nil {
		return "", false, err
	}
	i, err := t.find(id)
	if err != nil || i < 0 {
		return text, false, err
	}
	var walk func(m *yaml.Node, names []string) bool
	walk = func(m *yaml.Node, names []string) bool {
		k := keyIndex(m, names[0])
		if k < 0 {
			return false
		}
		if len(names) == 1 {
			return removeKey(m, names[0])
		}
		next := m.Content[k+1]
		if next.Kind != yaml.MappingNode || !walk(next, names[1:]) {
			return false
		}
		if len(next.Content) == 0 {
			removeKey(m, names[0])
		}
		return true
	}
	if !walk(t.docs[i], names) {
		return text, false, nil
	}
	d, err := newTable(1).docOf(t.docs[i])
	if err != nil {
		return "", false, err
	}
	if len(t.docs[i].Content) == len(d.header) {
		t.docs = append(t.docs[:i], t.docs[i+1:]...)
	}
	out, err = t.write()
	return out, true, err
}

// DeleteField writes, in text, the removal of what broader parts set at
// the field names of the document id: `$patch: delete` in place of the
// value. The document is made with the header source gives it.
func DeleteField(text, id string, names []string, source string) (string, error) {
	return SetField(text, id, names, "$patch: delete\n", source)
}

// AddDocument puts the document doc (YAML of one document) in text, in
// place of one of the same id or of its removal.
func AddDocument(text, doc string) (string, error) {
	add, err := readTexts(doc)
	if err != nil || len(add.docs) != 1 {
		return "", errors.Join(ErrEdit, err)
	}
	d, err := newTable(1).docOf(add.docs[0])
	if err != nil {
		return "", err
	}
	t, err := readTexts(text)
	if err != nil {
		return "", err
	}
	i, err := t.find(d.id)
	if err != nil {
		return "", err
	}
	if i >= 0 {
		t.docs[i] = add.docs[0]
	} else {
		t.docs = append(t.docs, add.docs[0])
	}
	return t.write()
}

// RemoveDocument takes the document id out of text; ok is false where
// text does not hold it.
func RemoveDocument(text, id string) (out string, ok bool, err error) {
	t, err := readTexts(text)
	if err != nil {
		return "", false, err
	}
	i, err := t.find(id)
	if err != nil || i < 0 {
		return text, false, err
	}
	t.docs = append(t.docs[:i], t.docs[i+1:]...)
	out, err = t.write()
	return out, true, err
}

// DeleteDocument writes, in text, the removal of the document id that
// broader parts set: its header and `$patch: delete` alone, in place of
// what text held of it. The header is the one source gives it.
func DeleteDocument(text, id, source string) (string, error) {
	t, err := readTexts(text)
	if err != nil {
		return "", err
	}
	header, err := headerOf(source, id)
	if err != nil {
		return "", err
	}
	m := &yaml.Node{Kind: yaml.MappingNode, Content: append(header, scalarKey("$patch"), &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: "delete"})}
	i, err := t.find(id)
	if err != nil {
		return "", err
	}
	if i >= 0 {
		t.docs[i] = m
	} else {
		t.docs = append(t.docs, m)
	}
	return t.write()
}
