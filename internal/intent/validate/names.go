package validate

import (
	"bytes"
	"encoding/json"
	"strings"
	"sync"
	"unicode/utf8"
)

// The names of fields in words, for the history of a cluster: the first
// sentence of a field's description in the schema of a Talos line. Only
// descriptions are read, never a default, an example or an enumerated
// value. Each line's schema is decoded once per process.

// MaxNameLength is the longest name given; a longer first sentence gives none.
const MaxNameLength = 160

type nameIndex struct {
	defs map[string]map[string]any
	// docs are the definitions of the document kinds: "v1alpha1" for the
	// machine configuration, else the kind.
	docs map[string]map[string]any
}

var nameIndexes struct {
	sync.Mutex
	m map[string]*nameIndex
}

func namesOf(line string) *nameIndex {
	nameIndexes.Lock()
	defer nameIndexes.Unlock()
	if x, ok := nameIndexes.m[line]; ok {
		return x
	}
	if nameIndexes.m == nil {
		nameIndexes.m = map[string]*nameIndex{}
	}
	var x *nameIndex
	if raw, ok := schemaFiles[line]; ok {
		var root struct {
			Defs map[string]map[string]any `json:"$defs"`
		}
		if json.NewDecoder(bytes.NewReader(raw)).Decode(&root) == nil {
			x = &nameIndex{defs: root.Defs, docs: map[string]map[string]any{}}
			for name, d := range root.Defs {
				props, _ := d["properties"].(map[string]any)
				switch {
				case name == "v1alpha1.Config":
					x.docs["v1alpha1"] = d
				case props["kind"] != nil:
					if k := firstEnum(props["kind"]); k != "" {
						x.docs[k] = d
					}
				}
			}
		}
	}
	nameIndexes.m[line] = x
	return x
}

// FieldName is the name in words of a field path of a document, read from
// the schema of a Talos line: kind is "" or "v1alpha1" for the machine
// configuration; path is named as the intent names paths (dots, quoted
// names, [n] for a list element). It is "" when the line, the document or
// the field is unknown to the schema, or the field has no description.
func FieldName(line, kind, path string) string {
	steps, ok := splitPath(path)
	if !ok {
		return ""
	}
	return FieldNameOf(line, kind, steps)
}

// FieldNameOf is FieldName for a path given as its steps; a list element
// is the step "[]".
func FieldNameOf(line, kind string, steps []string) string {
	x := namesOf(line)
	if x == nil || len(steps) == 0 {
		return ""
	}
	if kind == "" {
		kind = "v1alpha1"
	}
	node := x.docs[kind]
	if node == nil {
		return ""
	}
	// described is the last step that had a description, and where it was.
	described, at := "", -1
	for i, s := range steps {
		node = x.child(x.resolve(node), s)
		if node == nil {
			return ""
		}
		if d := firstSentence(node["description"]); d != "" {
			described, at = d, i
		}
	}
	switch {
	case at == len(steps)-1:
		return described
	case at == len(steps)-2 && steps[len(steps)-1] != "[]":
		// A key of a map whose entries have no description of their own:
		// the map's name and the key ("Node labels: demo/patched").
		if n := described + ": " + steps[len(steps)-1]; utf8.RuneCountInString(n) <= MaxNameLength {
			return n
		}
	}
	return ""
}

// resolve follows a reference into the schema's definitions.
func (x *nameIndex) resolve(node map[string]any) map[string]any {
	for range 8 {
		ref, _ := node["$ref"].(string)
		name, ok := strings.CutPrefix(ref, "#/$defs/")
		if !ok {
			return node
		}
		if node = x.defs[name]; node == nil {
			return nil
		}
	}
	return nil
}

// child is the schema of one step under node: a property, an entry of a
// map, or an element of a list.
func (x *nameIndex) child(node map[string]any, step string) map[string]any {
	if node == nil {
		return nil
	}
	if step == "[]" {
		c, _ := node["items"].(map[string]any)
		return c
	}
	if props, _ := node["properties"].(map[string]any); props != nil {
		if c, _ := props[step].(map[string]any); c != nil {
			return c
		}
	}
	if c, _ := node["additionalProperties"].(map[string]any); c != nil {
		return c
	}
	if pp, _ := node["patternProperties"].(map[string]any); len(pp) == 1 {
		for _, v := range pp {
			c, _ := v.(map[string]any)
			return c
		}
	}
	return nil
}

// firstSentence is a description's first sentence, without its full stop,
// or "" when it is longer than MaxNameLength.
func firstSentence(v any) string {
	s, _ := v.(string)
	s = strings.TrimSpace(s)
	if i := strings.Index(s, "\n"); i >= 0 {
		s = s[:i]
	}
	if i := strings.Index(s, ". "); i >= 0 {
		s = s[:i]
	}
	s = strings.TrimSuffix(strings.TrimSpace(s), ".")
	if s == "" || utf8.RuneCountInString(s) > MaxNameLength {
		return ""
	}
	return s
}

// splitPath reads a path as the intent renders it: names joined by dots, a
// name in double quotes (with \" inside) when it holds a dot, a quote, a
// bracket or a space, and [n] after a name for a list element.
func splitPath(p string) ([]string, bool) {
	var out []string
	for i := 0; i < len(p); {
		if len(out) > 0 {
			switch p[i] {
			case '[':
				j := strings.IndexByte(p[i:], ']')
				if j < 2 {
					return nil, false
				}
				out = append(out, "[]")
				i += j + 1
				continue
			case '.':
				i++
			default:
				return nil, false
			}
			if i == len(p) {
				return nil, false
			}
		}
		if p[i] == '"' {
			var b strings.Builder
			j := i + 1
			for ; j < len(p) && p[j] != '"'; j++ {
				if p[j] == '\\' && j+1 < len(p) && p[j+1] == '"' {
					j++
				}
				b.WriteByte(p[j])
			}
			if j == len(p) {
				return nil, false
			}
			out = append(out, b.String())
			i = j + 1
			continue
		}
		j := i
		for j < len(p) && p[j] != '.' && p[j] != '[' {
			if p[j] == '"' {
				return nil, false // a name that holds a quote is written in quotes
			}
			j++
		}
		if j == i {
			return nil, false
		}
		out = append(out, p[i:j])
		i = j
	}
	return out, len(out) > 0
}
