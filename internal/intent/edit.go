package intent

import (
	"bytes"
	"errors"
	"io"
	"regexp"
	"strconv"
	"strings"

	yaml "go.yaml.in/yaml/v3"

	"github.com/minosfleet/minosd/internal/link/content"
	"github.com/minosfleet/minosd/internal/talosbase"
)

// FieldEdit is one structured edit of a text: the value a field of a
// document is to have. Path is in the form of a setting's path
// (content.SettingPath): field names joined by ".", a map key as {=name}.
type FieldEdit struct {
	// Document is "v1alpha1" (the machine configuration) or
	// "KubeNodeConfig".
	Document string
	Path     string
	Value    string
	// Kind says how the value is written: "bool" and "number" as YAML's
	// own, anything else as a quoted string.
	Kind string
}

// MaxFieldEdits is the most edits one request makes.
const MaxFieldEdits = 256

// ErrEdit wraps every refusal of an edit; its text names the rule and the
// edit by its position, never a value.
var ErrEdit = errors.New("intent: an edit cannot be made")

var (
	reEditBool   = regexp.MustCompile(`^(true|false)$`)
	reEditNumber = regexp.MustCompile(`^-?(0|[1-9][0-9]{0,17})(\.[0-9]{1,20})?$`)
)

// editDocs are the documents an edit may change, with the identity fields
// a new one of them is written with.
var editDocs = map[string][][2]string{
	"v1alpha1":       nil,
	"KubeNodeConfig": {{"apiVersion", "v1alpha1"}, {"kind", "KubeNodeConfig"}},
}

func editRefused(i int, rule string) error {
	return errors.Join(ErrEdit, errors.New("edit "+strconv.Itoa(i+1)+": "+rule))
}

// ApplyEdits merges edits into text: each edit sets one field of the one
// document of its kind, which is made at the end of the text when there is
// none. The rest of the text, its comments included, stays as the YAML
// library keeps it. The result is a text like any other: the caller runs
// every check of the intent on it.
func ApplyEdits(text string, edits []FieldEdit) (string, error) {
	if len(edits) == 0 || len(edits) > MaxFieldEdits {
		return "", errors.Join(ErrEdit, errors.New("between 1 and "+strconv.Itoa(MaxFieldEdits)+" edits"))
	}
	var docs []*yaml.Node
	dec := yaml.NewDecoder(strings.NewReader(text))
	for {
		var n yaml.Node
		err := dec.Decode(&n)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil || n.Kind != yaml.DocumentNode || len(n.Content) != 1 ||
			(n.Content[0].Kind != yaml.MappingNode && !isNull(n.Content[0])) {
			// The library's error quotes the text: it is not passed on.
			return "", errors.Join(ErrEdit, errors.New("the text is not YAML documents of mappings"))
		}
		// An empty document (a trailing ---, or one of comments only) is
		// kept as it is, and skipped as the intent's check skips it.
		docs = append(docs, &n)
	}
	// A text of comments only holds no document: the library would drop
	// its comments, so the text goes before what the edits write.
	var kept string
	if len(docs) == 0 && strings.TrimSpace(text) != "" {
		kept = text
		if !strings.HasSuffix(kept, "\n") {
			kept += "\n"
		}
	}
	for i, e := range edits {
		ident, ok := editDocs[e.Document]
		if !ok {
			return "", editRefused(i, "a document no edit changes")
		}
		names, ok := content.SettingPath(e.Path)
		if !ok {
			return "", editRefused(i, "a path not in the form of a setting")
		}
		for _, n := range names {
			if strings.HasPrefix(n, "#") {
				return "", editRefused(i, "a map key known only by its digest")
			}
		}
		value := &yaml.Node{Kind: yaml.ScalarNode, Value: e.Value, Tag: "!!str", Style: yaml.DoubleQuotedStyle}
		switch e.Kind {
		case "bool":
			if !reEditBool.MatchString(e.Value) {
				return "", editRefused(i, "a bool that is not true or false")
			}
			value.Tag, value.Style = "!!bool", 0
		case "number":
			if !reEditNumber.MatchString(e.Value) {
				return "", editRefused(i, "a number not in decimal form")
			}
			value.Tag, value.Style = "!!int", 0
			if strings.Contains(e.Value, ".") {
				value.Tag = "!!float"
			}
		}
		// The one document of the kind; a second would be refused by the
		// intent's checks.
		kind := e.Document
		if kind == "v1alpha1" {
			kind = "" // the machine configuration has no kind field
		}
		var root *yaml.Node
		for _, d := range docs {
			if d.Content[0].Kind == yaml.MappingNode && scalarAt(d.Content[0], "kind") == kind {
				root = d.Content[0]
				break
			}
		}
		if root == nil {
			root = &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
			for _, kv := range ident {
				root.Content = append(root.Content, scalar(kv[0]), scalar(kv[1]))
			}
			docs = append(docs, &yaml.Node{Kind: yaml.DocumentNode, Content: []*yaml.Node{root}})
		}
		at := root
		for j, name := range names {
			var next *yaml.Node
			for k := 0; k+1 < len(at.Content); k += 2 {
				if at.Content[k].Kind == yaml.ScalarNode && at.Content[k].Value == name {
					next = at.Content[k+1]
					break
				}
			}
			last := j == len(names)-1
			switch {
			case last && next == nil:
				at.Content = append(at.Content, scalar(name), value)
			case last:
				// The value replaces what stood there; its comments stay.
				value.HeadComment, value.LineComment, value.FootComment = next.HeadComment, next.LineComment, next.FootComment
				*next = *value
			case next == nil:
				next = &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
				at.Content = append(at.Content, scalar(name), next)
			case isNull(next):
				// A place left empty (`nodeLabels:` with nothing under it)
				// becomes the map the path goes through; its comments stay.
				*next = yaml.Node{Kind: yaml.MappingNode, Tag: "!!map",
					HeadComment: next.HeadComment, LineComment: next.LineComment, FootComment: next.FootComment}
			case next.Kind != yaml.MappingNode:
				return "", editRefused(i, "the path goes through a value that is not a map")
			}
			at = next
		}
	}
	var b bytes.Buffer
	b.WriteString(kept)
	enc := yaml.NewEncoder(&b)
	enc.SetIndent(2)
	for _, d := range docs {
		talosbase.KeepText(d)
		if err := enc.Encode(d); err != nil {
			return "", errors.Join(ErrEdit, errors.New("the edited text cannot be written"))
		}
	}
	if err := enc.Close(); err != nil {
		return "", errors.Join(ErrEdit, errors.New("the edited text cannot be written"))
	}
	return b.String(), nil
}

// isNull says whether a node is YAML's null: an empty value, "~" or "null".
func isNull(n *yaml.Node) bool { return n.Kind == yaml.ScalarNode && n.ShortTag() == "!!null" }

func scalar(s string) *yaml.Node { return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: s} }
