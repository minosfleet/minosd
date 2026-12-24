// Package format lays out an intent's text, orders its fields as Talos
// declares them, and rewrites the fields Talos 1.14 moved to the
// KubeNodeConfig document. It works on the text's YAML node tree, so that the
// owner's comments, key order and scalar values stay as written; Talos's own
// encoder is never run on the text (it drops comments, sorts maps and adds
// empty fields).
//
// Every result is checked against the text it came from before it is
// returned: the data the two decode to is the same (for a rewrite: the same
// once the moved fields are moved back in plain data, by separate code), and
// every comment of the text is still in the result (for a layout, in each
// document and in the same order). A result that fails the check is not
// returned: the call is refused instead. Nothing is kept.
//
// Each document of the text is read alone, between the lines that separate
// documents: the YAML library loses a comment above a separator when the next
// document opens with two blocks of comments (yaml/go-yaml#416), and it does
// not when each document is parsed on its own.
package format

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"go.yaml.in/yaml/v3"
)

// Action is what a call does to the text.
type Action string

const (
	// Layout sets two-space indentation, one quoting style, "---" between
	// documents and no line folding; key order and comments stay as written.
	Layout Action = "layout"
	// SchemaOrder also orders fields as Talos's types declare them.
	SchemaOrder Action = "schemaOrder"
	// Rewrite moves the fields Talos 1.14 took to KubeNodeConfig, and lays
	// the text out as Layout does.
	Rewrite Action = "rewrite"
)

// ChangeKind is what one change of a result is.
type ChangeKind string

const (
	ChangeLayout         ChangeKind = "layout"
	ChangeLineEnds       ChangeKind = "lineEnds"
	ChangeFieldOrdered   ChangeKind = "fieldOrdered"
	ChangeCommentMoved   ChangeKind = "commentMoved"
	ChangeFieldMoved     ChangeKind = "fieldMoved"
	ChangeDocumentAdded  ChangeKind = "documentAdded"
	ChangeEmptiedRemoved ChangeKind = "emptiedRemoved"
)

// Change is one change of a result, said in words.
type Change struct {
	Kind ChangeKind
	// Document is the document as the intent's paths name it ("v1alpha1",
	// a kind, "kind/name"), Path a field path in it, Line the line of the
	// text sent; each empty or 0 when it does not apply.
	Document, Path string
	Line           int
	Message        string
}

// Reason is why a call is refused.
type Reason string

const (
	// LostComment: the result would not hold every comment of the text.
	LostComment Reason = "lostComment"
	// DataChanged: the result would not decode to the same data.
	DataChanged Reason = "dataChanged"
	// NotFormattable: a part of the text the formatter does not read.
	NotFormattable Reason = "notFormattable"
	// ChangesMeaning: a field whose new form is not a move.
	ChangesMeaning Reason = "changesMeaning"
	// Aliased: an anchor, an alias or a merge key over a moved field.
	Aliased Reason = "aliased"
	// ConflictingValues: a field set one way in its old place and another
	// in its new one.
	ConflictingValues Reason = "conflictingValues"
)

// Refusal is why a call is refused.
type Refusal struct {
	Reason         Reason
	Document, Path string
	Line           int
	Message        string
}

// Result is what a call gives: the new text and its changes, or refusals.
type Result struct {
	// Text is the result; empty when refused.
	Text     string
	Changes  []Change
	Refusals []Refusal
}

// Bound of the changes a result lists, the rest said in one line.
const MaxChanges = 200

// Do runs an action on a text the hub accepts (package intent's Check
// refuses nothing in it).
func Do(text string, a Action) Result {
	f := &formatter{action: a}
	return f.run(text)
}

type formatter struct {
	action   Action
	changes  []Change
	refusals []Refusal
}

func (f *formatter) change(c Change) { f.changes = append(f.changes, c) }

func (f *formatter) refuse(r Refusal) { f.refusals = append(f.refusals, r) }

// chunk is one document of the text: a parsed document, or the comments of
// a part that holds no data.
type chunk struct {
	doc      *yaml.Node // the DocumentNode; nil for comments only
	comments []string   // the comment lines of a part without data
}

func (f *formatter) run(text string) Result {
	in := text
	crlf := strings.Contains(text, "\r\n")
	text = strings.ReplaceAll(text, "\r\n", "\n")
	chunks, ok := f.split(text)
	if !ok {
		return Result{Refusals: f.refusals}
	}
	f.commentsAfterTags(text, chunks)
	if len(f.refusals) > 0 {
		return Result{Refusals: f.refusals}
	}
	for _, c := range chunks {
		if c.doc != nil {
			restyle(c.doc)
		}
	}
	switch f.action {
	case SchemaOrder:
		for _, c := range chunks {
			if c.doc != nil && len(c.doc.Content) == 1 {
				f.order(c.doc.Content[0])
			}
		}
	case Rewrite:
		chunks = f.rewrite(chunks)
		if len(f.refusals) > 0 {
			return Result{Refusals: f.refusals}
		}
	}
	out, err := encode(chunks)
	if err != nil {
		f.refuse(Refusal{Reason: NotFormattable, Message: "the text could not be written again: " + err.Error()})
		return Result{Refusals: f.refusals}
	}
	f.verify(text, out)
	if len(f.refusals) > 0 {
		return Result{Refusals: f.refusals}
	}
	if crlf {
		f.changes = append([]Change{{Kind: ChangeLineEnds, Message: "lines end with LF, not CRLF"}}, f.changes...)
	}
	// Whether laying out alone changes the text: said once, first for a
	// format, last for a rewrite.
	laidOut := out != text
	if f.action != Layout {
		laid := Do(in, Layout)
		laidOut = laid.Text != "" && laid.Text != text
	}
	switch {
	case !laidOut:
	case f.action == Rewrite && len(f.changes) > 0:
		f.change(Change{Kind: ChangeLayout, Message: "the rest of the text is laid out as Format lays it out"})
	case f.action != Rewrite:
		f.changes = append([]Change{{Kind: ChangeLayout, Message: "indentation, quoting and document separators are set as Format sets them"}}, f.changes...)
	}
	if out == in {
		f.changes = nil
	}
	if len(f.changes) > MaxChanges {
		more := len(f.changes) - MaxChanges + 1
		f.changes = append(f.changes[:MaxChanges-1], Change{Kind: f.changes[MaxChanges-1].Kind, Message: fmt.Sprintf("and %d more changes", more)})
	}
	return Result{Text: out, Changes: f.changes}
}

// A line that separates documents: "---" or "...", alone or with a
// comment. One that starts so and holds more is not read here.
var (
	separator    = regexp.MustCompile(`^(?:---|\.\.\.)(?:[ \t]+(#.*))?[ \t]*$`)
	separatorish = regexp.MustCompile(`^(?:---|\.\.\.)(?:[ \t]|$)`)
)

// split cuts the text into its documents and parses each alone. The lines
// of each are the text's lines: what comes before is left blank.
func (f *formatter) split(text string) ([]chunk, bool) {
	lines := strings.SplitAfter(text, "\n")
	var out []chunk
	start, head := 0, ""
	flush := func(end int) bool {
		var b strings.Builder
		if start > 0 {
			b.WriteString(strings.Repeat("\n", start-1))
			b.WriteString(head + "\n")
		}
		b.WriteString(strings.Join(lines[start:end], ""))
		src := b.String()
		var n yaml.Node
		if err := yaml.Unmarshal([]byte(src), &n); err != nil {
			f.refuse(Refusal{Reason: NotFormattable, Line: start + 1, Message: "a document the formatter cannot read"})
			return false
		}
		if n.Kind == yaml.DocumentNode && len(n.Content) == 1 {
			out = append(out, chunk{doc: &n})
			return true
		}
		if cs := commentLines(src); len(cs) > 0 {
			out = append(out, chunk{comments: cs})
		}
		return true
	}
	for i, l := range lines {
		l = strings.TrimSuffix(l, "\n")
		if !separatorish.MatchString(l) {
			continue
		}
		m := separator.FindStringSubmatch(l)
		if m == nil {
			f.refuse(Refusal{Reason: NotFormattable, Line: i + 1, Message: "a document separator with more on its line"})
			return nil, false
		}
		if !flush(i) {
			return nil, false
		}
		start, head = i+1, m[1]
	}
	if !flush(len(lines)) {
		return nil, false
	}
	return out, true
}

// encode writes the documents with two-space indentation, "---" between
// them.
func encode(chunks []chunk) (string, error) {
	var parts []string
	for _, c := range chunks {
		if c.doc == nil {
			parts = append(parts, strings.Join(c.comments, "\n")+"\n")
			continue
		}
		var b bytes.Buffer
		enc := yaml.NewEncoder(&b)
		enc.SetIndent(2)
		if err := enc.Encode(c.doc); err != nil {
			return "", err
		}
		if err := enc.Close(); err != nil {
			return "", err
		}
		parts = append(parts, b.String())
	}
	return strings.Join(parts, "---\n"), nil
}

// ---------------------------------------------------------------------------
// Quoting

// restyle gives every string one quoting style: plain where the value reads
// back as the same string in YAML 1.2 and 1.1 alike, double quotes
// otherwise. Block scalars, flow collections and explicit tags stay.
func restyle(n *yaml.Node) {
	if n.Kind == yaml.ScalarNode && n.ShortTag() == "!!str" && n.Style&(yaml.LiteralStyle|yaml.FoldedStyle|yaml.TaggedStyle) == 0 {
		quoted := yaml.SingleQuotedStyle | yaml.DoubleQuotedStyle
		if plainOK(n.Value) {
			n.Style &^= quoted
		} else {
			n.Style = n.Style&^quoted | yaml.DoubleQuotedStyle
		}
	}
	for _, c := range n.Content {
		restyle(c)
	}
}

// yaml11 are plain words YAML 1.1 reads as booleans or null, and the start
// of what it may read as a number: they keep their quotes for readers of
// that version (Kubernetes tools among them).
var (
	yaml11Words  = []string{"y", "yes", "n", "no", "true", "false", "on", "off", "null", "~"}
	yaml11Number = regexp.MustCompile(`^[-+.]?[0-9]`)
)

func plainOK(v string) bool {
	if v == "" || slices.Contains(yaml11Words, strings.ToLower(v)) || yaml11Number.MatchString(v) || strings.HasPrefix(strings.ToLower(v), ".inf") || strings.ToLower(v) == ".nan" {
		return false
	}
	b, err := yaml.Marshal(&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: v})
	return err == nil && string(b) == v+"\n"
}

// ---------------------------------------------------------------------------
// The check of a result against its text

// tagged says whether a node carries a tag of the settings (!replace,
// !remove, !kept) or any other tag that is not one of YAML's own.
func tagged(n *yaml.Node) bool {
	return strings.HasPrefix(n.Tag, "!") && !strings.HasPrefix(n.Tag, "!!")
}

// holdsTag says whether a tag stands on a node or anywhere under it.
func holdsTag(n *yaml.Node) bool {
	return n != nil && (tagged(n) || slices.ContainsFunc(n.Content, holdsTag))
}

// commentsAfterTags refuses a text with a comment right after a tag
// ("a: !remove # why"): the parser gives such a comment to the next field,
// so it would come out beside another value than the one it is about.
func (f *formatter) commentsAfterTags(text string, chunks []chunk) {
	lines := strings.Split(text, "\n")
	var walk func(*yaml.Node)
	walk = func(n *yaml.Node) {
		if tagged(n) && n.Line >= 1 && n.Line <= len(lines) {
			if l := []rune(lines[n.Line-1]); n.Column >= 1 && n.Column <= len(l) {
				rest, ok := strings.CutPrefix(string(l[n.Column-1:]), n.Tag)
				if ok && strings.HasPrefix(strings.TrimLeft(rest, " \t"), "#") {
					f.refuse(Refusal{Reason: LostComment, Line: n.Line, Message: "the comment after " + n.Tag + " would move to another field: put it on a line of its own above, then format"})
				}
			}
		}
		for _, c := range n.Content {
			walk(c)
		}
	}
	for _, c := range chunks {
		if c.doc != nil {
			walk(c.doc)
		}
	}
}

// tagsOf are the tags of a text that are not YAML's own, each with the
// document and the path it stands at, sorted: decoded data does not show
// them, and one that moved or went would change what the text removes.
func tagsOf(text string) ([]string, error) {
	dec := yaml.NewDecoder(strings.NewReader(text))
	var out []string
	var walk func(n *yaml.Node, path string)
	walk = func(n *yaml.Node, path string) {
		if tagged(n) {
			out = append(out, path+" "+n.Tag)
		}
		switch n.Kind {
		case yaml.MappingNode:
			for i := 0; i+1 < len(n.Content); i += 2 {
				walk(n.Content[i], path+"\x00?")
				walk(n.Content[i+1], path+"\x00"+n.Content[i].Value)
			}
		default:
			for i, c := range n.Content {
				walk(c, path+"\x00"+strconv.Itoa(i))
			}
		}
	}
	for {
		var n yaml.Node
		err := dec.Decode(&n)
		if errors.Is(err, io.EOF) {
			slices.Sort(out)
			return out, nil
		}
		if err != nil {
			return nil, err
		}
		if len(n.Content) != 1 {
			continue
		}
		var v any
		if err := n.Decode(&v); err != nil {
			return nil, err
		}
		walk(n.Content[0], docID(v))
	}
}

// verify refuses a result whose data, tags or comments are not those of the
// text.
func (f *formatter) verify(text, out string) {
	was, err := tagsOf(text)
	if err != nil {
		f.refuse(Refusal{Reason: NotFormattable, Message: "the text does not decode: " + err.Error()})
		return
	}
	if is, err := tagsOf(out); err != nil || !slices.Equal(was, is) {
		f.refuse(Refusal{Reason: DataChanged, Message: "the result would not hold the same tags as the text; the text is left as it is"})
		return
	}
	want, err := decodeDocs(text)
	if err != nil {
		f.refuse(Refusal{Reason: NotFormattable, Message: "the text does not decode: " + err.Error()})
		return
	}
	got, err := decodeDocs(out)
	if err != nil {
		f.refuse(Refusal{Reason: DataChanged, Message: "the result does not decode; the text is left as it is"})
		return
	}
	if f.action == Rewrite {
		if want, err = rewriteData(want); err != nil {
			f.refuse(Refusal{Reason: DataChanged, Message: "the rewrite could not be checked: " + err.Error()})
			return
		}
		sortDocs(want)
		sortDocs(got)
	}
	if !reflect.DeepEqual(want, got) {
		f.refuse(Refusal{Reason: DataChanged, Message: "the result would not hold the same data as the text; the text is left as it is"})
		return
	}
	in, res := commentsByDocument(text), commentsByDocument(out)
	switch f.action {
	case Layout:
		if !slices.EqualFunc(in, res, slices.Equal[[]string]) {
			f.lost(flat(in), flat(res))
			if len(f.refusals) == 0 {
				f.refuse(Refusal{Reason: LostComment, Message: "cannot lay the text out without moving a comment; the text is left as it is"})
			}
		}
	case SchemaOrder:
		if len(in) != len(res) {
			f.lost(flat(in), flat(res))
			return
		}
		for i := range in {
			a, b := slices.Clone(in[i]), slices.Clone(res[i])
			slices.Sort(a)
			slices.Sort(b)
			if !slices.Equal(a, b) {
				f.lost(flat(in), flat(res))
				return
			}
		}
	case Rewrite:
		f.lost(flat(in), flat(res))
	}
}

// lost refuses when a comment of in is not in out as often.
func (f *formatter) lost(in, out []string) {
	have := map[string]int{}
	for _, c := range out {
		have[c]++
	}
	for _, c := range in {
		if have[c] == 0 {
			f.refuse(Refusal{Reason: LostComment, Message: "cannot format without losing a comment, or moving one where Layout keeps it; the text is left as it is"})
			return
		}
		have[c]--
	}
	if f.action == Layout {
		for _, n := range have {
			if n != 0 {
				f.refuse(Refusal{Reason: LostComment, Message: "cannot format without moving a comment; the text is left as it is"})
				return
			}
		}
	}
}

func flat(xs [][]string) []string {
	var out []string
	for _, x := range xs {
		out = append(out, x...)
	}
	return out
}

// decodeDocs decodes every document of a text that holds data, in order.
func decodeDocs(text string) ([]any, error) {
	dec := yaml.NewDecoder(strings.NewReader(text))
	var out []any
	for {
		var v any
		err := dec.Decode(&v)
		if errors.Is(err, io.EOF) {
			return out, nil
		}
		if err != nil {
			return nil, err
		}
		if v != nil {
			out = append(out, v)
		}
	}
}

// docID names a decoded document as the intent's paths do.
func docID(d any) string {
	m, ok := d.(map[string]any)
	if !ok {
		return ""
	}
	kind, _ := m["kind"].(string)
	if kind == "" {
		return "v1alpha1"
	}
	if name, _ := m["name"].(string); name != "" {
		return kind + "/" + name
	}
	return kind
}

// sortDocs orders documents by their names: a rewrite may put the document
// it adds elsewhere than plain data would.
func sortDocs(docs []any) {
	slices.SortStableFunc(docs, func(a, b any) int { return strings.Compare(docID(a), docID(b)) })
}

// ---------------------------------------------------------------------------
// Comments, read from the text itself

// commentsByDocument is the text of every comment of a text, per part
// between separator lines, in order; the comment on a separator line opens
// the part after it. It reads the text's lines, not a parser's tree, so that
// a comment a parser drops is still counted.
func commentsByDocument(text string) [][]string {
	var out [][]string
	var cur []string
	s := &scanState{block: -1}
	for _, l := range strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n") {
		if m := separator.FindStringSubmatch(l); m != nil {
			out = append(out, cur)
			cur, s = nil, &scanState{block: -1}
			if m[1] != "" {
				cur = append(cur, strings.TrimSpace(m[1][1:]))
			}
			continue
		}
		cur = append(cur, scanLine(s, l)...)
	}
	return append(out, cur)
}

// commentLines are the comment lines of a part that holds no data.
func commentLines(src string) []string {
	var out []string
	for _, c := range flat(commentsByDocument(src)) {
		out = append(out, "# "+c)
	}
	return out
}

type scanState struct {
	// block is the column a block scalar's content must be deeper than,
	// while in one; -1 outside.
	block int
	// quote is the quote that opened a scalar not yet closed on an earlier
	// line, or 0.
	quote byte
}

var blockIndicator = regexp.MustCompile(`(?:^|[ \t])[|>][0-9+-]*$`)

// scanLine reads one line, returns its comment if it has one, and keeps
// the state for the next line.
func scanLine(s *scanState, raw string) []string {
	l := strings.TrimRight(raw, " \t\r")
	ind := len(l) - len(strings.TrimLeft(l, " \t"))
	if s.block >= 0 {
		if strings.TrimSpace(l) == "" || ind > s.block {
			return nil
		}
		s.block = -1
	}
	var out []string
	data := l
	prev := byte(0) // the last character that is not a blank, 0 at the line's start
	spaced := true  // the character before is a blank or the line's start
	for i := 0; i < len(l); i++ {
		c := l[i]
		if s.quote != 0 {
			switch {
			case s.quote == '\'' && c == '\'' && i+1 < len(l) && l[i+1] == '\'':
				i++
			case s.quote == '\'' && c == '\'':
				s.quote = 0
			case s.quote == '"' && c == '\\':
				i++
			case s.quote == '"' && c == '"':
				s.quote = 0
			}
			prev, spaced = c, false
			continue
		}
		if c == '#' && spaced {
			out = append(out, strings.TrimSpace(l[i+1:]))
			data = l[:i]
			break
		}
		if (c == '\'' || c == '"') && (prev == 0 || strings.IndexByte("[{,", prev) >= 0 || (spaced && strings.IndexByte("-:?", prev) >= 0)) {
			s.quote = c
		}
		if c == ' ' || c == '\t' {
			spaced = true
			continue
		}
		prev, spaced = c, false
	}
	if s.quote == 0 && blockIndicator.MatchString(strings.TrimRight(data, " \t")) {
		col := ind
		for strings.HasPrefix(l[col:], "- ") {
			next := col + 2
			for next < len(l) && l[next] == ' ' {
				next++
			}
			if next >= len(l) || l[next] == '|' || l[next] == '>' {
				break
			}
			col = next
		}
		s.block = col
	}
	return out
}
