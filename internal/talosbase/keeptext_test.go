package talosbase

import (
	"bytes"
	"reflect"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
	yaml4 "go.yaml.in/yaml/v4"
)

// texts are contents of a file an owner may well have, the plain ones and
// those whose first character a block of YAML can lose.
var texts = []string{
	"a = 1\nb = 2\n", "\n[plugins]\n  x = true\n", "\n\nkey = 1\n", "  a: 1\n  b: 2\n", "    a: 1\n    b: 2\n", "  hello\n", "    a\nb\n",
	"\n# managed by us\n", "\n# managed by us\nkey = 1\n", " x\n", " x", "x\n\n\n", "x  \ny\n", "\tx\n\ty\n", "\tx", "\n\tx\n", " \tx\n", "a\r\nb\r\n", "\r\na\r\n",
	"a\nb", "\n", "\n\n", " ", "\t", "", "\u00a0x\ny\n", "x\u0085y\nz\n", "\u2028x\ny\n", "# x\ny\n", "- x\n- y\n", "1.10", "null", "true",
}

// A document reads back as it was, by yaml.v3 and by the reader Talos has
// (yaml.v4), whatever its texts start with and wherever they stand, given as
// values or as the nodes of a text that writes them in any way YAML has.
func TestMarshalKeepingTextReadsBackAsItWas(t *testing.T) {
	places := map[string]func(v any) any{
		"a map":           func(v any) any { return map[string]any{"a": v, "b": "x"} },
		"a map in a map":  func(v any) any { return map[string]any{"m": map[string]any{"a": v, "b": "x"}} },
		"a list":          func(v any) any { return map[string]any{"l": []any{v, "x"}} },
		"a map in a list": func(v any) any { return map[string]any{"l": []any{map[string]any{"a": v, "b": "x"}}} },
		"a map in a map in a list": func(v any) any {
			return map[string]any{"l": []any{"x", map[string]any{"m": map[string]any{"a": v, "b": "x"}}}}
		},
		"a list in a list": func(v any) any { return map[string]any{"l": []any{[]any{v, "x"}, "x"}} },
	}
	check := func(where, text string, doc, want any) {
		t.Helper()
		b, err := MarshalKeepingText(doc)
		if err != nil {
			t.Errorf("%s: %q: %v", where, text, err)
			return
		}
		for reader, read := range map[string]func([]byte, any) error{
			"yaml.v3": yaml.Unmarshal,
			"yaml.v4": func(b []byte, v any) error { return yaml4.Unmarshal(b, v) },
		} {
			var got any
			if err := read(b, &got); err != nil || !reflect.DeepEqual(got, want) {
				t.Errorf("%s: %q: %s reads %v (%v) in\n%s", where, text, reader, got, err, b)
			}
		}
	}
	for where, place := range places {
		for _, text := range texts {
			want := place(text)
			check(where, text, want, want)
			for style, s := range map[string]yaml.Style{"as it comes": 0, "literal": yaml.LiteralStyle, "folded": yaml.FoldedStyle, "single": yaml.SingleQuotedStyle, "double": yaml.DoubleQuotedStyle} {
				n := &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Style: s, Value: text}
				check(where+", a node, "+style, text, place(n), want)
				check(where+", all nodes, "+style, text, nodeOf(place(n)), want)
			}
		}
	}
}

// nodeOf is a value's tree of nodes, the maps of one key order.
func nodeOf(v any) *yaml.Node {
	switch x := v.(type) {
	case map[string]any:
		n := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
		for _, k := range []string{"m", "l", "a", "b"} {
			if c, ok := x[k]; ok {
				n.Content = append(n.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: k}, nodeOf(c))
			}
		}
		return n
	case []any:
		n := &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq"}
		for _, c := range x {
			n.Content = append(n.Content, nodeOf(c))
		}
		return n
	case *yaml.Node:
		return x
	}
	return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: v.(string)}
}

// Under a writer that indents by two, a tree KeepText readied reads back as
// it was, and its blocks stay blocks.
func TestKeepTextIsEnoughForAWriterThatIndentsByTwo(t *testing.T) {
	for _, text := range texts {
		for style, s := range map[string]yaml.Style{"as it comes": 0, "literal": yaml.LiteralStyle, "folded": yaml.FoldedStyle, "double": yaml.DoubleQuotedStyle} {
			v := func() any { return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Style: s, Value: text} }
			doc := nodeOf(map[string]any{"m": map[string]any{"a": v(), "b": "x"}, "l": []any{v(), map[string]any{"a": v(), "b": "x"}}})
			KeepText(doc)
			var b bytes.Buffer
			enc := yaml.NewEncoder(&b)
			enc.SetIndent(2)
			if err := enc.Encode(doc); err != nil {
				t.Fatal(err)
			}
			want := map[string]any{"m": map[string]any{"a": text, "b": "x"}, "l": []any{text, map[string]any{"a": text, "b": "x"}}}
			var v3, v4 any
			if err := yaml.Unmarshal(b.Bytes(), &v3); err != nil || !reflect.DeepEqual(v3, want) {
				t.Errorf("%s: %q: yaml.v3 reads %v (%v) in\n%s", style, text, v3, err, b.Bytes())
			}
			if err := yaml4.Unmarshal(b.Bytes(), &v4); err != nil || !reflect.DeepEqual(v4, want) {
				t.Errorf("%s: %q: yaml.v4 reads %v (%v) in\n%s", style, text, v4, err, b.Bytes())
			}
		}
	}
	n := nodeOf(map[string]any{"l": []any{&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Style: yaml.FoldedStyle, Value: "a b\nc\n"}, "\n x\n"}})
	KeepText(n)
	if l := n.Content[1].Content; l[0].Style != yaml.FoldedStyle || l[1].Style != 0 {
		t.Errorf("a text that reads back was given another style: %v %v", l[0].Style, l[1].Style)
	}
}

// A text yaml.Marshal writes right is written as before, a file's content as
// a block a person can read, and what is given is not changed.
func TestMarshalKeepingTextLeavesOtherTextsAsTheyWere(t *testing.T) {
	doc := map[string]any{
		"files": []any{map[string]any{"content": "a = 1\n\nb = 2\n", "path": "/x", "mode": 0o644}},
		"m":     map[string]any{"cert": "\n  first\nsecond\n", "on": true, "n": nil, "e": map[string]any{}},
	}
	want, err := yaml.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := MarshalKeepingText(doc); err != nil || !bytes.Equal(got, want) {
		t.Errorf("%v\n%s\nwant\n%s", err, got, want)
	}
	n := nodeOf(map[string]any{"l": []any{" x\ny\n"}})
	n.HeadComment = "# above"
	if b, err := MarshalKeepingText(n); err != nil || !strings.HasPrefix(string(b), "# above\n") {
		t.Errorf("%v\n%s", err, b)
	}
	if n.Content[1].Content[0].Style != 0 {
		t.Error("the given node was changed")
	}
}
