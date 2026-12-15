package validate

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
)

// Field is one field of a document kind, as a line's schema describes it:
// its path from the document's root (keys joined by dots, "[]" for a
// list's items), its type, the values the schema lists, and the first
// sentence of its description.
type Field struct {
	Path        string
	Type        string
	Values      []string
	Description string
}

// DocumentFields are the fields of one document kind: "v1alpha1" for the
// machine configuration, otherwise the kind, with its apiVersion.
type DocumentFields struct {
	Kind       string
	APIVersion string
	Fields     []Field
}

// Limits of what Fields gives, as the contract bounds them.
const (
	maxValues      = 64
	maxDescription = 300
	maxFields      = 5000
)

var fieldsOf struct {
	sync.Mutex
	m map[string][]DocumentFields
}

// Fields reads the fields of every document kind of a line's schema, by
// kind, once per line for the life of the process. The result is shared:
// callers do not change it.
func Fields(line string) ([]DocumentFields, error) {
	fieldsOf.Lock()
	defer fieldsOf.Unlock()
	if f, ok := fieldsOf.m[line]; ok {
		return f, nil
	}
	raw, ok := schemaFiles[line]
	if !ok {
		return nil, fmt.Errorf("no schema for Talos %s", line)
	}
	out, err := fieldsFrom(raw)
	if err != nil {
		return nil, fmt.Errorf("the schema of Talos %s: %w", line, err)
	}
	if fieldsOf.m == nil {
		fieldsOf.m = map[string][]DocumentFields{}
	}
	fieldsOf.m[line] = out
	return out, nil
}

func fieldsFrom(raw []byte) ([]DocumentFields, error) {
	var root struct {
		Defs  map[string]map[string]any `json:"$defs"`
		OneOf []map[string]any          `json:"oneOf"`
	}
	if err := json.Unmarshal(raw, &root); err != nil {
		return nil, err
	}
	if len(root.Defs) == 0 || len(root.OneOf) == 0 {
		return nil, errors.New("no $defs or no oneOf")
	}
	var out []DocumentFields
	for _, r := range root.OneOf {
		name, ok := defName(r["$ref"])
		if !ok {
			return nil, fmt.Errorf("a document that is not a reference: %v", r)
		}
		def := root.Defs[name]
		if def == nil {
			return nil, fmt.Errorf("a reference to no definition: %s", name)
		}
		props, _ := def["properties"].(map[string]any)
		d := DocumentFields{Kind: "v1alpha1"}
		if name != "v1alpha1.Config" {
			d.Kind, d.APIVersion = firstEnum(props["kind"]), firstEnum(props["apiVersion"])
			if d.Kind == "" || d.APIVersion == "" {
				return nil, fmt.Errorf("%s names no kind or no apiVersion", name)
			}
		}
		w := walker{defs: root.Defs}
		w.object(def, "", map[string]bool{name: true})
		if len(w.out) > maxFields {
			return nil, fmt.Errorf("%s has %d fields, more than %d", name, len(w.out), maxFields)
		}
		d.Fields = w.out
		out = append(out, d)
	}
	slices.SortFunc(out, func(a, b DocumentFields) int { return strings.Compare(a.Kind, b.Kind) })
	for i := 1; i < len(out); i++ {
		if out[i].Kind == out[i-1].Kind {
			return nil, fmt.Errorf("two documents of kind %s", out[i].Kind)
		}
	}
	return out, nil
}

func defName(v any) (string, bool) {
	ref, _ := v.(string)
	name, ok := strings.CutPrefix(ref, "#/$defs/")
	return name, ok && name != ""
}

type walker struct {
	defs map[string]map[string]any
	out  []Field
}

// resolve follows a reference to its definition. A definition already on
// the way down is not entered again: the schema may refer to itself.
func (w *walker) resolve(n map[string]any, seen map[string]bool) (map[string]any, map[string]bool) {
	name, ok := defName(n["$ref"])
	if !ok {
		return n, seen
	}
	if seen[name] || w.defs[name] == nil {
		return nil, seen
	}
	next := make(map[string]bool, len(seen)+1)
	for k := range seen {
		next[k] = true
	}
	next[name] = true
	return w.defs[name], next
}

// object lists the properties of a node, each before its own children, in
// the order of their names.
func (w *walker) object(n map[string]any, path string, seen map[string]bool) {
	props, _ := n["properties"].(map[string]any)
	names := make([]string, 0, len(props))
	for k := range props {
		names = append(names, k)
	}
	slices.Sort(names)
	for _, k := range names {
		p, _ := props[k].(map[string]any)
		if p == nil {
			continue
		}
		at := k
		if path != "" {
			at = path + "." + k
		}
		w.field(p, at, seen)
	}
}

func (w *walker) field(p map[string]any, path string, seen map[string]bool) {
	desc := sentence(p["description"])
	node, inner := w.resolve(p, seen)
	if node == nil {
		w.out = append(w.out, Field{Path: path, Description: desc})
		return
	}
	if desc == "" {
		desc = sentence(node["description"])
	}
	f := Field{Path: path, Type: typeOf(node), Values: values(node["enum"]), Description: desc}
	w.out = append(w.out, f)
	switch f.Type {
	case "object":
		w.object(node, path, inner)
	case "array":
		items, _ := node["items"].(map[string]any)
		if items == nil {
			return
		}
		items, inner = w.resolve(items, inner)
		if items == nil {
			return
		}
		if typeOf(items) == "object" {
			w.object(items, path+"[]", inner)
		}
	}
}

// typeOf is the node's one type. A node with properties and no type is an
// object; an enum with no type has the type its values share.
func typeOf(n map[string]any) string {
	if t, ok := n["type"].(string); ok {
		return t
	}
	if _, ok := n["properties"]; ok {
		return "object"
	}
	e, _ := n["enum"].([]any)
	t := ""
	for i, v := range e {
		var vt string
		switch v.(type) {
		case string:
			vt = "string"
		case bool:
			vt = "boolean"
		case float64:
			vt = "number"
		}
		if vt == "" || (i > 0 && vt != t) {
			return ""
		}
		t = vt
	}
	return t
}

func values(v any) []string {
	e, _ := v.([]any)
	if len(e) == 0 || len(e) > maxValues {
		return nil
	}
	out := make([]string, 0, len(e))
	for _, x := range e {
		out = append(out, fmt.Sprint(x))
	}
	return out
}

// sentence is the first sentence of a description's first paragraph, on
// one line, at most maxDescription bytes, cut at a word.
func sentence(v any) string {
	s, _ := v.(string)
	s, _, _ = strings.Cut(strings.TrimSpace(s), "\n\n")
	s = strings.Join(strings.Fields(s), " ")
	if i := strings.Index(s, ". "); i >= 0 {
		s = s[:i+1]
	}
	if len(s) > maxDescription {
		cut := s[:maxDescription-len("…")]
		if i := strings.LastIndexByte(cut, ' '); i > 0 {
			cut = cut[:i]
		} else {
			cut = strings.ToValidUTF8(cut, "")
		}
		s = cut + "…"
	}
	return s
}
