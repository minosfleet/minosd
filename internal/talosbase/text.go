package talosbase

import (
	"bytes"
	"errors"
	"fmt"
	"io"

	"github.com/siderolabs/talos/pkg/machinery/config"
	"github.com/siderolabs/talos/pkg/machinery/constants"
	"go.yaml.in/yaml/v3"
)

// The tags of a settings text, written on a value, never on a key or a
// document. A value tagged ReplaceTag replaces what is at its path whole
// (Talos's merge would append to a list and keep a map's keys); an empty
// value tagged RemoveTag removes what is at its path. Neither is data: a
// YAML tag cannot be a field's value. Talos itself ignores both, so such a
// text is not a plain talosctl patch.
//
// A value tagged KeptTag, empty, stays on the machine: a value Talos
// redacts that the owner wrote (a registry password, a WireGuard key). In
// the patches Compile gives it is Talos's redaction marker, which an apply
// fills from the machine and which no machine's configuration holds.
const (
	ReplaceTag = "!replace"
	RemoveTag  = "!remove"
	KeptTag    = "!kept"
)

// Marker is what a kept value is in the patches: Talos's redaction marker.
const Marker = constants.Redacted

// Errors of Compile. None quotes a value of the text.
var (
	// ErrNotSettings: the text is not YAML documents of mappings.
	ErrNotSettings = errors.New("talosbase: the settings are not YAML documents of mappings")
	// ErrTagInList: a tag inside a list element; Talos cannot delete
	// there. The list is replaced whole instead.
	ErrTagInList = errors.New("talosbase: !replace or !remove inside a list element (replace the list whole)")
	// ErrUnknownTag: a tag the settings do not take: one other than
	// !replace, !remove and YAML's core tags, or any tag on a key, a
	// document or a header value.
	ErrUnknownTag = errors.New("talosbase: a tag the settings do not know")
	// ErrRemoveValue: a value tagged !remove is not empty.
	ErrRemoveValue = errors.New("talosbase: a value tagged !remove is not empty")
	// ErrNotPlain: an alias, an anchor or a merge key. Two YAML parsers
	// read the text (this package's and Talos's): it is kept to the YAML
	// both read alike.
	ErrNotPlain = errors.New("talosbase: the settings use an alias, an anchor or a merge key")
	// ErrKept: a value tagged !kept is not an empty scalar, or the marker
	// is written as a value of its own (it is written !kept).
	ErrKept = errors.New("talosbase: !kept is an empty value, and the marker is written !kept")
	// ErrRepeated: a key twice in one mapping, or a document twice.
	ErrRepeated = errors.New("talosbase: a key or a document is written twice")
)

// dataTags are the YAML tags a value may carry; !!binary is not one: a scan
// of the text would see what Talos decodes differently.
var dataTags = map[string]bool{"!!str": true, "!!int": true, "!!bool": true, "!!float": true, "!!null": true, "!!map": true, "!!seq": true}

// Compile turns a settings text into Talos's two patches: the deletions
// its tags ask for, then the values. A hand-written `$patch: delete` stays
// where it is written, in the values: Talos's patcher reads it there.
// HoldsSecret is never set: whether the text holds a secret is for the
// caller to judge, on the parsed values.
func Compile(text []byte) (_ Settings, err error) {
	defer func() {
		if recover() != nil {
			err = ErrInternal
		}
	}()
	docs, err := decodeNodes(text)
	if err != nil {
		return Settings{}, err
	}
	var dels, sets []*yaml.Node
	seen := map[string]bool{}
	for _, d := range docs {
		if err := plain(d); err != nil {
			return Settings{}, err
		}
		id := nodeID(d)
		if seen[id] {
			return Settings{}, ErrRepeated
		}
		seen[id] = true
		if err := kept(d, true); err != nil {
			return Settings{}, err
		}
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

// Split is one document of a settings text, for a check that keeps the
// lines of its nodes: the patch of what it removes (nil when nothing), and
// its values (nil when it gives none), with the stand-in in place of every
// value the machine keeps, or without those values when the stand-in is
// empty. root is not changed. A document removed whole is its removal, and
// gives no value.
func Split(root *yaml.Node, standIn string) (removes []byte, values *yaml.Node, err error) {
	defer func() {
		if recover() != nil {
			err = ErrInternal
		}
	}()
	if err := plain(root); err != nil {
		return nil, nil, err
	}
	for i := 0; i+1 < len(root.Content); i += 2 {
		if root.Content[i].Value == "$patch" {
			removes, err = encodeNodes([]*yaml.Node{root})
			return removes, nil, err
		}
	}
	del, set, err := split(withoutKept(root, standIn))
	if err != nil {
		return nil, nil, err
	}
	if del != nil {
		if removes, err = encodeNodes([]*yaml.Node{del}); err != nil {
			return nil, nil, err
		}
	}
	return removes, set, nil
}

// withoutKept is a copy of n with the stand-in in place of each value the
// machine keeps; with an empty one, without those values and without a map
// that held nothing else.
func withoutKept(n *yaml.Node, standIn string) *yaml.Node {
	c := *n
	c.Content = nil
	if n.Kind != yaml.MappingNode {
		for _, e := range n.Content {
			c.Content = append(c.Content, withoutKept(e, standIn))
		}
		return &c
	}
	for i := 0; i+1 < len(n.Content); i += 2 {
		v := n.Content[i+1]
		if v.Tag == KeptTag {
			if standIn != "" {
				c.Content = append(c.Content, n.Content[i],
					&yaml.Node{Kind: yaml.ScalarNode, Value: standIn, Style: yaml.DoubleQuotedStyle, Line: v.Line, Column: v.Column})
			}
			continue
		}
		w := withoutKept(v, standIn)
		if v.Kind == yaml.MappingNode && len(v.Content) > 0 && len(w.Content) == 0 {
			continue
		}
		c.Content = append(c.Content, n.Content[i], w)
	}
	return &c
}

// Remove takes from a configuration what a patch of removals names, as
// Render does: a path the configuration lacks is no error.
func Remove(raw, removes []byte) ([]byte, error) {
	c, err := Load(raw)
	if err != nil {
		return nil, err
	}
	out, err := Render(c, Settings{Deletions: removes})
	if err != nil {
		return nil, err
	}
	return out.Bytes()
}

// kept turns each value tagged !kept under a document's top into the
// marker. A key, a header and a list element are never kept.
func kept(n *yaml.Node, top bool) error {
	switch n.Kind {
	case yaml.MappingNode:
		for i := 0; i+1 < len(n.Content); i += 2 {
			k, v := n.Content[i], n.Content[i+1]
			if v.Tag == KeptTag {
				if top && header(k.Value) {
					return ErrKept
				}
				*v = yaml.Node{Kind: yaml.ScalarNode, Value: Marker, Style: yaml.DoubleQuotedStyle}
				continue
			}
			if err := kept(v, false); err != nil {
				return err
			}
		}
	case yaml.SequenceNode:
		for _, e := range n.Content {
			if e.Tag == KeptTag {
				return ErrKept
			}
			if err := kept(e, false); err != nil {
				return err
			}
		}
	}
	return nil
}

// unkept is kept undone: the marker as a mapping's value becomes !kept.
func unkept(n *yaml.Node, top bool) error {
	switch n.Kind {
	case yaml.MappingNode:
		for i := 0; i+1 < len(n.Content); i += 2 {
			k, v := n.Content[i], n.Content[i+1]
			if v.Kind == yaml.ScalarNode && v.Value == Marker {
				if top && header(k.Value) {
					return ErrKept
				}
				*v = yaml.Node{Kind: yaml.ScalarNode, Tag: KeptTag}
				continue
			}
			if err := unkept(v, false); err != nil {
				return err
			}
		}
	case yaml.SequenceNode:
		for _, e := range n.Content {
			if e.Kind == yaml.ScalarNode && e.Value == Marker {
				return ErrKept
			}
			if err := unkept(e, false); err != nil {
				return err
			}
		}
	}
	return nil
}

// header keys are a document's identity, kept in both patches; only at
// the top of a document.
func header(k string) bool { return k == "apiVersion" || k == "kind" || k == "name" }

// plain refuses what the settings do not take anywhere under n: aliases,
// anchors, merge keys, repeated keys, a tag on a key, and a tag other than
// the settings' two and dataTags.
func plain(n *yaml.Node) error {
	if n.Kind == yaml.AliasNode || n.Anchor != "" {
		return ErrNotPlain
	}
	if n.Style&yaml.TaggedStyle != 0 && !dataTags[n.Tag] && n.Tag != ReplaceTag && n.Tag != RemoveTag && n.Tag != KeptTag {
		return ErrUnknownTag
	}
	if n.Tag == KeptTag && !(n.Kind == yaml.ScalarNode && n.Value == "") {
		return ErrKept
	}
	if n.Kind == yaml.ScalarNode && n.Value == Marker && n.Tag != KeptTag {
		return ErrKept
	}
	if n.Kind != yaml.MappingNode {
		for _, c := range n.Content {
			if err := plain(c); err != nil {
				return err
			}
		}
		return nil
	}
	seen := map[string]bool{}
	for i := 0; i+1 < len(n.Content); i += 2 {
		k := n.Content[i]
		switch {
		case k.Kind == yaml.AliasNode || k.Anchor != "" || k.Tag == "!!merge":
			return ErrNotPlain
		case k.Kind != yaml.ScalarNode:
			return ErrNotSettings
		case k.Style&yaml.TaggedStyle != 0:
			return ErrUnknownTag
		case seen[k.Value]:
			return ErrRepeated
		}
		seen[k.Value] = true
		if err := plain(n.Content[i+1]); err != nil {
			return err
		}
	}
	return nil
}

// split is one document's deletions and values: nil for either when it
// gives nothing; a document of its header alone gives its header as the
// values.
func split(doc *yaml.Node) (del, set *yaml.Node, err error) {
	if doc.Kind != yaml.MappingNode {
		return nil, nil, ErrNotSettings
	}
	if doc.Style&yaml.TaggedStyle != 0 {
		return nil, nil, ErrUnknownTag
	}
	del, set = &yaml.Node{Kind: yaml.MappingNode}, &yaml.Node{Kind: yaml.MappingNode}
	delBody, setBody := 0, 0
	for i := 0; i+1 < len(doc.Content); i += 2 {
		k, v := doc.Content[i], doc.Content[i+1]
		if header(k.Value) {
			if v.Kind != yaml.ScalarNode {
				return nil, nil, ErrNotSettings
			}
			if v.Style&yaml.TaggedStyle != 0 {
				return nil, nil, ErrUnknownTag
			}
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
	// A document of its header alone states that the machine holds it,
	// with Talos's defaults: it is a value, kept in the values. A document
	// with only removals is the base's, and gives none.
	if setBody == 0 && (delBody > 0 || !namesKind(doc)) {
		set = nil
	}
	return del, set, nil
}

// namesKind says whether a document's header names its kind: a document
// other than the machine configuration.
func namesKind(doc *yaml.Node) bool {
	for i := 0; i+1 < len(doc.Content); i += 2 {
		if doc.Content[i].Value == "kind" {
			return true
		}
	}
	return false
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

// noTags refuses !replace and !remove under n (inside a list element when
// inList); plain has refused every other tag.
func noTags(n *yaml.Node, inList bool) error {
	for _, c := range n.Content {
		if c.Tag == ReplaceTag || c.Tag == RemoveTag {
			if inList {
				return ErrTagInList
			}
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
		// An empty document, as a text ending with "---" has.
		if root.Kind == yaml.ScalarNode && root.Tag == "!!null" && root.Value == "" && root.Style&yaml.TaggedStyle == 0 {
			continue
		}
		if root.Kind != yaml.MappingNode {
			return nil, ErrNotSettings
		}
		// Comments are no part of settings: nothing written from them
		// keeps one.
		uncomment(root)
		out = append(out, root)
	}
	return out, nil
}

// uncomment drops the comments of n and of every node below it.
func uncomment(n *yaml.Node) {
	n.HeadComment, n.LineComment, n.FootComment = "", "", ""
	for _, c := range n.Content {
		uncomment(c)
	}
}

func encodeNodes(ns []*yaml.Node) ([]byte, error) {
	var buf bytes.Buffer
	for i, n := range ns {
		if i > 0 {
			buf.WriteString("---\n")
		}
		b, err := MarshalKeepingText(n)
		if err != nil {
			return nil, ErrUnreadable
		}
		buf.Write(b)
	}
	return buf.Bytes(), nil
}

// Text writes settings as one text: each deletion the values state again
// becomes the value tagged !replace, each other deletion a key with the
// value !remove (a whole document stays Talos's `$patch: delete` beside
// its header). Compile of the text gives settings that render alike. A
// document deleted whole and stated again is not expressible in one text,
// and Text refuses it (Difference never gives one).
// HoldsSecret is not looked at: settings that hold a secret are written
// like any other, so the caller decides before it asks.
func Text(s Settings) (_ []byte, err error) {
	defer func() {
		if recover() != nil {
			err = ErrInternal
		}
	}()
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
			if _, dup := byID[nodeID(d)]; dup {
				return nil, ErrRepeated
			}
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
		if err := tag(d, target, true); err != nil {
			return nil, err
		}
	}
	for _, d := range out {
		if err := unkept(d, true); err != nil {
			return nil, err
		}
	}
	return encodeNodes(out)
}

// tag marks in target each `{$patch: delete}` of del: the value target
// holds there becomes !replace, a missing one a !remove key. top is the
// top of a document, where the header is.
func tag(del, target *yaml.Node, top bool) error {
	for i := 0; i+1 < len(del.Content); i += 2 {
		k, v := del.Content[i], del.Content[i+1]
		if top && header(k.Value) {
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
		if err := tag(v, at, false); err != nil {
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
	// An empty kind is none: Talos reads such a document as v1alpha1.
	if k == nil || k.Value == "" {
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
		if keepPresent(d, body, true) {
			out = append(out, d)
		}
	}
	return encodeNodes(out)
}

// keepPresent keeps in del only the deletions whose path body holds, and
// says whether any is left. top is the top of a document, where the header
// is.
func keepPresent(del *yaml.Node, body map[string]any, top bool) bool {
	var kept []*yaml.Node
	left := false
	for i := 0; i+1 < len(del.Content); i += 2 {
		k, v := del.Content[i], del.Content[i+1]
		if top && header(k.Value) {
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
		if keepPresent(v, sub, false) {
			kept = append(kept, k, v)
			left = true
		}
	}
	del.Content = kept
	return left
}
