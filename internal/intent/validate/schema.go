package validate

import (
	"bytes"
	_ "embed"
	"errors"
	"fmt"
	"strconv"
	"sync"

	"github.com/santhosh-tekuri/jsonschema/v6"
	"github.com/santhosh-tekuri/jsonschema/v6/kind"
	"go.yaml.in/yaml/v3"
)

// The configuration schema Talos publishes for each line, embedded as
// copied (schemas/README.md says from where, with their digests and
// licence). A schema is compiled on its first use and kept for the life of
// the process.

//go:embed schemas/talos-1.13.schema.json
var schema113 []byte

//go:embed schemas/talos-1.14.schema.json
var schema114 []byte

var schemaFiles = map[string][]byte{"1.13": schema113, "1.14": schema114}

// lineSchema is a line's schema, compiled: one schema per document kind.
type lineSchema struct {
	// defs are the compiled definitions of the document kinds, by
	// "kind/apiVersion", "v1alpha1" for the machine configuration.
	defs map[string]*jsonschema.Schema
}

var compiled struct {
	sync.Mutex
	m map[string]*lineSchema
}

// noLoader refuses every reference outside the embedded file: the compiler
// never reads a file or the network.
type noLoader struct{}

func (noLoader) Load(url string) (any, error) {
	return nil, fmt.Errorf("the schema of a Talos line refers outside itself: %s", url)
}

// schemaOf compiles a line's schema once.
func schemaOf(line string) (*lineSchema, error) {
	compiled.Lock()
	defer compiled.Unlock()
	if s := compiled.m[line]; s != nil {
		return s, nil
	}
	raw, ok := schemaFiles[line]
	if !ok {
		return nil, fmt.Errorf("no schema for Talos %s", line)
	}
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	root, ok := doc.(map[string]any)
	if !ok {
		return nil, errors.New("the schema is not an object")
	}
	id, _ := root["$id"].(string)
	defs, _ := root["$defs"].(map[string]any)
	if id == "" || len(defs) == 0 {
		return nil, errors.New("the schema has no $id or no $defs")
	}
	c := jsonschema.NewCompiler()
	c.UseLoader(noLoader{})
	if err := c.AddResource(id, doc); err != nil {
		return nil, err
	}
	out := &lineSchema{defs: map[string]*jsonschema.Schema{}}
	for name, d := range defs {
		props, _ := d.(map[string]any)["properties"].(map[string]any)
		key := ""
		switch {
		case name == "v1alpha1.Config":
			key = "v1alpha1"
		case props["kind"] != nil:
			k := firstEnum(props["kind"])
			v := firstEnum(props["apiVersion"])
			if k == "" || v == "" {
				continue
			}
			key = k + "/" + v
		default:
			continue
		}
		sch, err := c.Compile(id + "#/$defs/" + name)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		out.defs[key] = sch
	}
	if out.defs["v1alpha1"] == nil {
		return nil, errors.New("the schema has no machine configuration")
	}
	if compiled.m == nil {
		compiled.m = map[string]*lineSchema{}
	}
	compiled.m[line] = out
	return out, nil
}

func firstEnum(v any) string {
	m, _ := v.(map[string]any)
	e, _ := m["enum"].([]any)
	if len(e) == 0 {
		return ""
	}
	s, _ := e[0].(string)
	return s
}

// unknownFields are the field paths of a document that its kind's schema
// does not describe, each as the names from the document's root, a list
// element as its index. Errors under a oneOf or an anyOf are not taken: a
// branch that does not match says nothing of a field.
func (s *lineSchema) unknownFields(key string, root *yaml.Node) (paths [][]string, known bool) {
	sch := s.defs[key]
	if sch == nil {
		return nil, false
	}
	err := sch.Validate(value(root))
	var verr *jsonschema.ValidationError
	if !errors.As(err, &verr) {
		return nil, true
	}
	seen := map[string]bool{}
	var walk func(e *jsonschema.ValidationError)
	walk = func(e *jsonschema.ValidationError) {
		switch k := e.ErrorKind.(type) {
		case *kind.OneOf, *kind.AnyOf:
			return
		case *kind.AdditionalProperties:
			for _, p := range k.Properties {
				path := append(append([]string{}, e.InstanceLocation...), p)
				id := fmt.Sprintf("%q", path)
				if !seen[id] {
					seen[id] = true
					paths = append(paths, path)
				}
			}
		}
		for _, c := range e.Causes {
			walk(c)
		}
	}
	walk(verr)
	return paths, true
}

// value is a YAML node as the validator reads JSON: maps with string keys,
// lists, strings, numbers, booleans and null.
func value(n *yaml.Node) any {
	switch n.Kind {
	case yaml.DocumentNode:
		if len(n.Content) == 0 {
			return nil
		}
		return value(n.Content[0])
	case yaml.MappingNode:
		m := make(map[string]any, len(n.Content)/2)
		for i := 0; i+1 < len(n.Content); i += 2 {
			m[n.Content[i].Value] = value(n.Content[i+1])
		}
		return m
	case yaml.SequenceNode:
		l := make([]any, 0, len(n.Content))
		for _, c := range n.Content {
			l = append(l, value(c))
		}
		return l
	case yaml.ScalarNode:
		switch n.ShortTag() {
		case "!!null":
			return nil
		case "!!bool":
			var b bool
			if n.Decode(&b) == nil {
				return b
			}
		case "!!int":
			var i int64
			if n.Decode(&i) == nil {
				return i
			}
		case "!!float":
			if f, err := strconv.ParseFloat(n.Value, 64); err == nil {
				return f
			}
		}
		return n.Value
	}
	return nil
}
