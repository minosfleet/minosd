package validate

import (
	"reflect"
	"slices"
	"strings"

	"github.com/siderolabs/talos/pkg/machinery/config"
	"go.yaml.in/yaml/v3"
)

// noEffect warns of an empty list and a null: Talos merges a patch into the
// configuration a machine has, so neither takes anything from it, where a
// person who wrote it meant to. A document that gives nothing else is left
// alone: an empty field there only states that the machine holds it. So is
// an empty list Talos sets whole (podSubnets), which does empty the field.
func (v *run) noEffect(d doc, cfg config.Provider) {
	var left any = cfg.RawV1Alpha1()
	if d.kind != "v1alpha1" {
		left = nil
		if ds := cfg.Documents(); len(ds) == 1 {
			left = ds[0]
		}
	}
	if left == nil {
		return
	}
	var found []Problem
	gives := false
	var walk func(n *yaml.Node, path []string)
	walk = func(n *yaml.Node, path []string) {
		for i := 0; i+1 < len(n.Content); i += 2 {
			k, e := n.Content[i], n.Content[i+1]
			if len(path) == 0 && (k.Value == "apiVersion" || k.Value == "kind" || k.Value == "name") {
				continue
			}
			at := append(slices.Clone(path), k.Value)
			null := e.Kind == yaml.ScalarNode && e.Tag == "!!null"
			switch {
			case e.Kind == yaml.MappingNode && len(e.Content) > 0:
				walk(e, at)
			case null, e.Kind == yaml.SequenceNode && len(e.Content) == 0:
				if !merged(reflect.TypeOf(left), at) {
					gives = true
					continue
				}
				what := "an empty list"
				if null {
					what = "null"
				}
				found = append(found, Problem{Document: d.id, Path: render(at), Line: k.Line, Severity: Warning, Kind: NoEffect,
					Message: what + " removes nothing: Talos keeps what the machine has here; delete the key"})
			case e.Kind == yaml.MappingNode:
			default:
				gives = true
			}
		}
	}
	walk(d.root, nil)
	if gives {
		v.problems = append(v.problems, found...)
	}
}

// merged says whether an empty value at a path of a Talos type changes
// nothing: the path is known by its fields alone, and its last field is one
// Talos merges. A path through a free-form map is not judged.
func merged(t reflect.Type, path []string) bool {
	tag := ""
	for _, name := range path {
		for t.Kind() == reflect.Pointer {
			t = t.Elem()
		}
		if t.Kind() != reflect.Struct {
			return false
		}
		f, ok := fieldNamed(t, name)
		if !ok {
			return false
		}
		t, tag = f.Type, f.Tag.Get("merge")
	}
	return !slices.Contains(strings.Split(tag, ","), "replace")
}

// fieldNamed is the field a type writes under a YAML name, the fields of
// an inlined type included.
func fieldNamed(t reflect.Type, name string) (reflect.StructField, bool) {
	for i := range t.NumField() {
		f := t.Field(i)
		parts := strings.Split(f.Tag.Get("yaml"), ",")
		if parts[0] == name {
			return f, true
		}
		if slices.Contains(parts[1:], "inline") {
			in := f.Type
			for in.Kind() == reflect.Pointer {
				in = in.Elem()
			}
			if in.Kind() == reflect.Struct {
				if g, ok := fieldNamed(in, name); ok {
					return g, true
				}
			}
		}
	}
	return reflect.StructField{}, false
}
