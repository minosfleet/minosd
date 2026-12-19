package talosbase

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/siderolabs/talos/pkg/machinery/config"
	"go.yaml.in/yaml/v3"
)

// The tags of a settings text. A value tagged ReplaceTag replaces what is
// at its path whole (Talos's merge would append to a list and keep a
// map's keys); a key tagged RemoveTag removes what is at its path. Neither
// is data: a YAML tag cannot be a field's value.
const (
	ReplaceTag = "!replace"
	RemoveTag  = "!remove"
)

// Errors of Compile. None quotes a value of the text.
var (
	// ErrNotSettings: the text is not YAML documents of mappings.
	ErrNotSettings = errors.New("talosbase: the settings are not YAML documents of mappings")
	// ErrTagInList: a tag inside a list element; Talos cannot delete
	// there. The list is replaced whole instead.
	ErrTagInList = errors.New("talosbase: !replace or !remove inside a list element (replace the list whole)")
	// ErrUnknownTag: a local tag other than !replace and !remove.
	ErrUnknownTag = errors.New("talosbase: a tag the settings do not know")
	// ErrRemoveValue: a key tagged !remove has a value.
	ErrRemoveValue = errors.New("talosbase: a key tagged !remove has a value")
)

// Compile turns a settings text into Talos's two patches: the deletions
// its tags ask for, then the values. A hand-written `$patch: delete` stays
// where it is written, in the values: Talos's patcher reads it there.
func Compile(text []byte) (Settings, error) {
	docs, err := decodeNodes(text)
	if err != nil {
		return Settings{}, err
	}
	var dels, sets []*yaml.Node
	for _, d := range docs {
		del, set, err := split(d)
		if err != nil {
			return Settings{}, err
		}
		if del != nil {
			dels = append(dels, del)
		}
		if set != nil {
			sets = append(sets, set)
		}
	}
	d, err := encodeNodes(dels)
	if err != nil {
		return Settings{}, err
	}
	s, err := encodeNodes(sets)
	if err != nil {
		return Settings{}, err
	}
	return Settings{Deletions: d, Sets: s}, nil
}

// header keys are a document's identity, kept in both patches.
func header(k string) bool { return k == "apiVersion" || k == "kind" || k == "name" }

// split is one document's deletions and values: nil for either when it
// holds nothing but the header.
func split(doc *yaml.Node) (del, set *yaml.Node, err error) {
	if doc.Kind != yaml.MappingNode {
		return nil, nil, ErrNotSettings
	}
	del, set = &yaml.Node{Kind: yaml.MappingNode}, &yaml.Node{Kind: yaml.MappingNode}
	delBody, setBody := 0, 0
	for i := 0; i+1 < len(doc.Content); i += 2 {
		k, v := doc.Content[i], doc.Content[i+1]
		if header(k.Value) {
			del.Content = append(del.Content, k, v)
			set.Content = append(set.Content, k, v)
			continue
		}
		dk, sk, err := splitValue(k, v)
		if err != nil {
			return nil, nil, err
		}
		if dk != nil {
			del.Content = append(del.Content, k, dk)
			delBody++
		}
		if sk != nil {
			set.Content = append(set.Content, k, sk)
			setBody++
		}
	}
	if delBody == 0 {
		del = nil
	}
	if setBody == 0 {
		set = nil
	}
	return del, set, nil
}

// deleteNode is `{$patch: delete}`.
func deleteNode() *yaml.Node {
	return &yaml.Node{Kind: yaml.MappingNode, Content: []*yaml.Node{
		{Kind: yaml.ScalarNode, Value: "$patch"}, {Kind: yaml.ScalarNode, Value: "delete"},
	}}
}

// splitValue is what a key's value gives to the deletions and to the
// values: nil where it gives nothing.
func splitValue(k, v *yaml.Node) (del, set *yaml.Node, err error) {
	switch v.Tag {
	case ReplaceTag:
		if err := noTags(v, false); err != nil {
			return nil, nil, err
		}
		// The tag goes; the style stays, so a quoted value stays a string.
		c := *v
		c.Tag = ""
		return deleteNode(), &c, nil
	case RemoveTag:
		if !(v.Kind == yaml.ScalarNode && v.Value == "") {
			return nil, nil, ErrRemoveValue
		}
		return deleteNode(), nil, nil
	}
	if err := knownTag(v.Tag); err != nil {
		return nil, nil, err
	}
	switch v.Kind {
	case yaml.MappingNode:
		d, s := &yaml.Node{Kind: yaml.MappingNode, Tag: v.Tag, Style: v.Style}, &yaml.Node{Kind: yaml.MappingNode, Tag: v.Tag, Style: v.Style}
		for i := 0; i+1 < len(v.Content); i += 2 {
			ck, cv := v.Content[i], v.Content[i+1]
			cd, cs, err := splitValue(ck, cv)
			if err != nil {
				return nil, nil, err
			}
			if cd != nil {
				d.Content = append(d.Content, ck, cd)
			}
			if cs != nil {
				s.Content = append(s.Content, ck, cs)
			}
		}
		if len(d.Content) == 0 {
			d = nil
		}
		// A map whose keys were all removed gives no value; an empty map
		// written as such stays.
		if len(s.Content) == 0 && len(v.Content) > 0 {
			s = nil
		}
		return d, s, nil
	case yaml.SequenceNode:
		if err := noTags(v, true); err != nil {
			return nil, nil, err
		}
		return nil, v, nil
	default:
		return nil, v, nil
	}
}

// knownTag refuses a local tag (one starting with a single "!") the
// settings do not know; YAML's own tags ("!!str") are data's.
func knownTag(tag string) error {
	if strings.HasPrefix(tag, "!") && !strings.HasPrefix(tag, "!!") {
		return ErrUnknownTag
	}
	return nil
}

// noTags refuses !replace and !remove under n (inside a list element when
// inList), and any unknown local tag.
func noTags(n *yaml.Node, inList bool) error {
	for _, c := range n.Content {
		switch {
		case c.Tag == ReplaceTag || c.Tag == RemoveTag:
			if inList {
				return ErrTagInList
			}
			return ErrUnknownTag
		case knownTag(c.Tag) != nil:
			return ErrUnknownTag
		}
		if err := noTags(c, inList || n.Kind == yaml.SequenceNode); err != nil {
			return err
		}
	}
	return nil
}

func decodeNodes(text []byte) ([]*yaml.Node, error) {
	var out []*yaml.Node
	dec := yaml.NewDecoder(bytes.NewReader(text))
	for {
		var n yaml.Node
		err := dec.Decode(&n)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, ErrNotSettings
		}
		if len(n.Content) == 0 {
			continue
		}
		root := n.Content[0]
		if root.Kind != yaml.MappingNode {
			return nil, ErrNotSettings
		}
		out = append(out, root)
	}
	return out, nil
}

func encodeNodes(ns []*yaml.Node) ([]byte, error) {
	var buf bytes.Buffer
	for i, n := range ns {
		if i > 0 {
			buf.WriteString("---\n")
		}
		b, err := yaml.Marshal(n)
		if err != nil {
			return nil, ErrUnreadable
		}
		buf.Write(b)
	}
	return buf.Bytes(), nil
}

// Text writes settings as one text: each deletion the values state again
// becomes the value tagged !replace, each other deletion a key tagged
// !remove (a whole document stays Talos's `$patch: delete` beside its
// header). Compile of the text gives settings that render alike.
func Text(s Settings) ([]byte, error) {
	dels, err := decodeNodes(s.Deletions)
	if err != nil {
		return nil, err
	}
	sets, err := decodeNodes(s.Sets)
	if err != nil {
		return nil, err
	}
	byID := map[string]*yaml.Node{}
	var out []*yaml.Node
	for _, d := range sets {
		id := nodeID(d)
		if _, dup := byID[id]; dup {
			return nil, ErrNotSettings
		}
		byID[id] = d
		out = append(out, d)
	}
	for _, d := range dels {
		if wholeDelete(d) {
			out = append(out, d)
			continue
		}
		target, ok := byID[nodeID(d)]
		if !ok {
			target = &yaml.Node{Kind: yaml.MappingNode}
			for i := 0; i+1 < len(d.Content); i += 2 {
				if header(d.Content[i].Value) {
					target.Content = append(target.Content, d.Content[i], d.Content[i+1])
				}
			}
			byID[nodeID(d)] = target
			out = append(out, target)
		}
		if err := tag(d, target); err != nil {
			return nil, err
		}
	}
	return encodeNodes(out)
}

// tag marks in target each `{$patch: delete}` of del: the value target
// holds there becomes !replace, a missing one a !remove key.
func tag(del, target *yaml.Node) error {
	for i := 0; i+1 < len(del.Content); i += 2 {
		k, v := del.Content[i], del.Content[i+1]
		if header(k.Value) {
			continue
		}
		at := valueOf(target, k.Value)
		if isDelete(v) {
			if at != nil {
				at.Tag = ReplaceTag
				continue
			}
			target.Content = append(target.Content, k, &yaml.Node{Kind: yaml.ScalarNode, Tag: RemoveTag})
			continue
		}
		if v.Kind != yaml.MappingNode {
			return ErrNotSettings
		}
		if at == nil {
			at = &yaml.Node{Kind: yaml.MappingNode}
			target.Content = append(target.Content, k, at)
		}
		if at.Kind != yaml.MappingNode {
			return ErrNotSettings
		}
		if err := tag(v, at); err != nil {
			return err
		}
	}
	return nil
}

func valueOf(m *yaml.Node, key string) *yaml.Node {
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == key {
			return m.Content[i+1]
		}
	}
	return nil
}

func isDelete(n *yaml.Node) bool {
	return n.Kind == yaml.MappingNode && len(n.Content) == 2 && n.Content[0].Value == "$patch" && n.Content[1].Value == "delete"
}

// wholeDelete is a document that deletes itself: its header and
// `$patch: delete`.
func wholeDelete(d *yaml.Node) bool {
	p := valueOf(d, "$patch")
	return p != nil && p.Value == "delete"
}

// nodeID is a patch document's identity: "v1alpha1" for one without a
// kind, "kind/name" otherwise.
func nodeID(d *yaml.Node) string {
	k := valueOf(d, "kind")
	if k == nil {
		return v1alpha1ID
	}
	n := ""
	if v := valueOf(d, "name"); v != nil {
		n = v.Value
	}
	return k.Value + "/" + n
}

// prune drops from a deletions text each `{$patch: delete}` whose path the
// configuration does not hold: replacing or removing what is not there is
// nothing to delete, while Talos's patcher refuses a delete it cannot find.
func prune(deletions []byte, cfg config.Provider) ([]byte, error) {
	if len(deletions) == 0 {
		return nil, nil
	}
	have, _, err := documents(cfg)
	if err != nil {
		return nil, err
	}
	byID := map[string]map[string]any{}
	for _, d := range have {
		key := v1alpha1ID
		if k, ok := d.head["kind"]; ok {
			key = fmt.Sprintf("%v/", k)
			if n, ok := d.head["name"]; ok {
				key += fmt.Sprint(n)
			}
		}
		byID[key] = d.body
	}
	docs, err := decodeNodes(deletions)
	if err != nil {
		return nil, err
	}
	var out []*yaml.Node
	for _, d := range docs {
		if wholeDelete(d) {
			out = append(out, d)
			continue
		}
		body, ok := byID[nodeID(d)]
		if !ok {
			continue
		}
		if keepPresent(d, body) {
			out = append(out, d)
		}
	}
	return encodeNodes(out)
}

// keepPresent keeps in del only the deletions whose path body holds, and
// says whether any is left.
func keepPresent(del *yaml.Node, body map[string]any) bool {
	var kept []*yaml.Node
	left := false
	for i := 0; i+1 < len(del.Content); i += 2 {
		k, v := del.Content[i], del.Content[i+1]
		if header(k.Value) {
			kept = append(kept, k, v)
			continue
		}
		val, ok := body[k.Value]
		if !ok {
			continue
		}
		if isDelete(v) {
			kept = append(kept, k, v)
			left = true
			continue
		}
		sub, isMap := val.(map[string]any)
		if !isMap || v.Kind != yaml.MappingNode {
			continue
		}
		if keepPresent(v, sub) {
			kept = append(kept, k, v)
			left = true
		}
	}
	del.Content = kept
	return left
}
