package talosbase

import (
	"strings"
	"unicode/utf8"

	"go.yaml.in/yaml/v3"
)

// MarshalKeepingText is yaml.Marshal of a document (maps, lists, scalars,
// yaml.v3's nodes) whose values read back as they were; a map's keys are
// written as yaml.Marshal writes them. yaml.v3 writes a
// text of several lines as a block, and such a block reads as another text,
// or not at all, when the text starts with a tab, and inside a list also
// when it starts with a space or a line break: the content of a file whose
// first line is empty, or whose lines are all indented. Those texts are
// written in double quotes. A folded block (`>`) it writes with other line
// breaks is written as a literal one (`|`). Everything else is as
// yaml.Marshal writes it.
func MarshalKeepingText(v any) ([]byte, error) { return yaml.Marshal(quoteStarts(v, false)) }

// KeepText readies n for a writer with an encoder of its own that indents by
// two, where yaml.v3 loses only a text that starts with a tab and a folded
// block: it gives those under n the styles MarshalKeepingText does.
func KeepText(n *yaml.Node) {
	if n.Kind == yaml.ScalarNode {
		n.Style = styleOf(n, false)
	}
	for _, c := range n.Content {
		KeepText(c)
	}
}

// styleOf is the style a scalar is written in: its own where that keeps it.
func styleOf(n *yaml.Node, inList bool) yaml.Style {
	switch {
	case blockLoses(n.Value, inList):
		return n.Style&yaml.TaggedStyle | yaml.DoubleQuotedStyle
	case n.Style&yaml.FoldedStyle != 0 && !foldsBack(n.Value):
		return n.Style&^yaml.FoldedStyle | yaml.LiteralStyle
	}
	return n.Style
}

// foldsBack says whether a text written as a folded block reads back.
func foldsBack(text string) bool {
	b, err := yaml.Marshal([]*yaml.Node{{Kind: yaml.ScalarNode, Tag: "!!str", Style: yaml.FoldedStyle, Value: text}})
	var got []string
	return err == nil && yaml.Unmarshal(b, &got) == nil && len(got) == 1 && got[0] == text
}

// quoteStarts is a copy of v with the texts yaml.v3 would write as another
// text in a style that keeps them; inList says that v lies in a list, at any depth.
func quoteStarts(v any, inList bool) any {
	switch x := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, c := range x {
			out[k] = quoteStarts(c, inList)
		}
		return out
	case map[any]any:
		out := make(map[any]any, len(x))
		for k, c := range x {
			out[k] = quoteStarts(c, inList)
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, c := range x {
			out[i] = quoteStarts(c, true)
		}
		return out
	case string:
		if blockLoses(x, inList) {
			return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Style: yaml.DoubleQuotedStyle, Value: x}
		}
	case *yaml.Node:
		if x == nil {
			return x
		}
		out := *x
		if x.Kind == yaml.ScalarNode {
			out.Style = styleOf(x, inList)
		}
		out.Content = make([]*yaml.Node, len(x.Content))
		for i, c := range x.Content {
			out.Content[i], _ = quoteStarts(c, inList || x.Kind == yaml.SequenceNode).(*yaml.Node)
		}
		return &out
	}
	return v
}

func blockLoses(text string, inList bool) bool {
	first, _ := utf8.DecodeRuneInString(text)
	return first == '\t' || inList && text != "" && strings.ContainsRune(" \r\n\u0085\u2028\u2029", first)
}
