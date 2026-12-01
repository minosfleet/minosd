// Package allowlist decides, for every value of a Talos machine
// configuration, whether it may leave the cluster in clear or only as a
// keyed digest.
//
// The decision is made per leaf path of the Talos machinery's Go types. The
// same walk over those types produces the committed lists (see
// tools/allowlist-gen) and reads a configuration at run time, so a path in
// a list and a path of a value are the same thing by construction. A value
// whose path is not in the list of the node's Talos line, or whose list
// entry says digest, or whose text does not have the form its entry names,
// leaves as a digest: when the code cannot decide, it does not send.
package allowlist

import (
	"encoding"
	"fmt"
	"reflect"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	yaml "go.yaml.in/yaml/v4"
)

// Shape is what a leaf is by its Go type. It is derived by reflection only.
type Shape string

const (
	ShapeBool     Shape = "bool"
	ShapeInt      Shape = "int"
	ShapeUint     Shape = "uint"
	ShapeFloat    Shape = "float"
	ShapeDuration Shape = "duration"
	// ShapeString is any type of kind string without a marshaler of its own.
	ShapeString Shape = "string"
	ShapeBytes  Shape = "bytes"
	// ShapeAny is a free-form subtree (an interface value): everything below
	// it is one value.
	ShapeAny Shape = "any"
	// ShapeRecursive is a struct type met again inside itself; the walk stops
	// there and the rest is one value.
	ShapeRecursive Shape = "recursive"
	// ShapeEnum is a type of an integer kind that writes itself as text: a
	// closed set of names defined in code, which cannot carry free text.
	ShapeEnum Shape = "enum"
	// ShapeCustom is any other type that writes itself (a marshaler): its
	// wire form is not derived, so it is classified by its type name.
	ShapeCustom Shape = "custom"
	// ShapeMapKey is the key of a map: owner-chosen text in most cases.
	ShapeMapKey Shape = "mapkey"
)

// KeySuffix ends the template path of a map's key leaf.
const KeySuffix = "~key"

var (
	yamlMarshaler = reflect.TypeFor[yaml.Marshaler]()
	textMarshaler = reflect.TypeFor[encoding.TextMarshaler]()
	durationType  = reflect.TypeFor[time.Duration]()
)

func marshals(t reflect.Type) bool {
	return t.Implements(yamlMarshaler) || reflect.PointerTo(t).Implements(yamlMarshaler) ||
		t.Implements(textMarshaler) || reflect.PointerTo(t).Implements(textMarshaler)
}

func isIntKind(k reflect.Kind) bool {
	switch k {
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return true
	}
	return false
}

// leafShape says whether t ends the walk, and as what. Kinds that the walk
// descends into (struct, slice, map, pointer) return "".
func leafShape(t reflect.Type) (Shape, error) {
	if marshals(t) {
		if isIntKind(t.Kind()) {
			return ShapeEnum, nil
		}
		return ShapeCustom, nil
	}
	if t == durationType {
		return ShapeDuration, nil
	}
	switch t.Kind() {
	case reflect.Bool:
		return ShapeBool, nil
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		return ShapeInt, nil
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return ShapeUint, nil
	case reflect.Float32, reflect.Float64:
		return ShapeFloat, nil
	case reflect.String:
		return ShapeString, nil
	case reflect.Interface:
		return ShapeAny, nil
	case reflect.Slice, reflect.Array:
		if t.Elem().Kind() == reflect.Uint8 && !marshals(t.Elem()) {
			return ShapeBytes, nil
		}
		return "", nil
	case reflect.Struct, reflect.Map, reflect.Pointer:
		return "", nil
	}
	return "", fmt.Errorf("allowlist: Go kind %s (type %s) has no rule", t.Kind(), t)
}

// TypeLeaf is one leaf path of a document type.
type TypeLeaf struct {
	// Path is the template path: YAML keys joined by ".", "[]" after a list,
	// "{}" after a map, and KeySuffix for the key of a map.
	Path  string
	Shape Shape
	// GoType is the leaf's Go type as reflection prints it.
	GoType string
}

// field is one struct field as the walk sees it.
type field struct {
	index     int
	name      string
	inline    bool
	omitempty bool
}

// fields lists the fields of a struct type that the walk follows, in the
// order of the type. A field tagged "-" or unexported is not followed.
func fields(t reflect.Type) []field {
	var out []field
	for i := range t.NumField() {
		f := t.Field(i)
		tag := f.Tag.Get("yaml")
		if tag == "-" || (!f.IsExported() && !f.Anonymous) {
			continue
		}
		parts := strings.Split(tag, ",")
		fl := field{index: i, name: parts[0], omitempty: slices.Contains(parts[1:], "omitempty")}
		switch {
		case slices.Contains(parts[1:], "inline"):
			fl.inline = true
		case fl.name == "" && f.Anonymous:
			fl.inline = true
		case fl.name == "":
			fl.name = strings.ToLower(f.Name)
		}
		// An unexported embedded field can be followed only through a
		// struct; anything else is unreachable for reflection.
		if !f.IsExported() {
			ft := f.Type
			for ft.Kind() == reflect.Pointer {
				ft = ft.Elem()
			}
			if ft.Kind() != reflect.Struct {
				continue
			}
		}
		out = append(out, fl)
	}
	return out
}

func join(path, name string) string {
	if path == "" {
		return name
	}
	return path + "." + name
}

// TypeLeaves returns every leaf path of t, sorted by path. It fails on a Go
// kind it has no rule for, and when two fields give the same path.
func TypeLeaves(t reflect.Type) ([]TypeLeaf, error) {
	out := map[string]TypeLeaf{}
	if err := walkType(t, "", map[reflect.Type]bool{}, out); err != nil {
		return nil, err
	}
	leaves := make([]TypeLeaf, 0, len(out))
	for _, l := range out {
		leaves = append(leaves, l)
	}
	sort.Slice(leaves, func(i, j int) bool { return leaves[i].Path < leaves[j].Path })
	return leaves, nil
}

func addLeaf(out map[string]TypeLeaf, l TypeLeaf) error {
	if old, ok := out[l.Path]; ok && old != l {
		return fmt.Errorf("allowlist: path %q is reached as %s (%s) and as %s (%s)", l.Path, old.Shape, old.GoType, l.Shape, l.GoType)
	}
	out[l.Path] = l
	return nil
}

func walkType(t reflect.Type, path string, seen map[reflect.Type]bool, out map[string]TypeLeaf) error {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	shape, err := leafShape(t)
	if err != nil {
		return fmt.Errorf("%w (at %q)", err, path)
	}
	if shape != "" {
		return addLeaf(out, TypeLeaf{Path: path, Shape: shape, GoType: t.String()})
	}
	switch t.Kind() {
	case reflect.Struct:
		if seen[t] {
			return addLeaf(out, TypeLeaf{Path: path, Shape: ShapeRecursive, GoType: t.String()})
		}
		seen[t] = true
		defer delete(seen, t)
		for _, f := range fields(t) {
			p := path
			if !f.inline {
				p = join(path, f.name)
			}
			if err := walkType(t.Field(f.index).Type, p, seen, out); err != nil {
				return err
			}
		}
	case reflect.Slice, reflect.Array:
		return walkType(t.Elem(), path+"[]", seen, out)
	case reflect.Map:
		if err := addLeaf(out, TypeLeaf{Path: path + "{}" + KeySuffix, Shape: ShapeMapKey, GoType: t.Key().String()}); err != nil {
			return err
		}
		return walkType(t.Elem(), path+"{}", seen, out)
	}
	return nil
}

// Step is one step of the path of a value: a field, an element of a list or
// an entry of a map.
type Step struct {
	// Field is the YAML key of a struct field; empty for the other two.
	Field string
	// Index is the position in a list when IsIndex is set.
	Index   int
	IsIndex bool
	// Key is the key of a map entry when IsKey is set. It is owner-chosen
	// text: the caller decides how it may be shown.
	Key   string
	IsKey bool
}

// ValueLeaf is one leaf of a document value.
type ValueLeaf struct {
	// Template is the leaf's template path, as in TypeLeaf.
	Template string
	// Steps lead to this value from the document's root.
	Steps []Step
	Shape Shape
	Value reflect.Value
}

// WalkValue calls emit for every leaf that is set in v, in a fixed order:
// fields in the order of the type, lists by position, maps by key. It
// follows the same rules as TypeLeaves, so every Template it reports is a
// path that TypeLeaves reports for v's type. A leaf is not set when it is
// behind a nil pointer or interface, or holds its zero value in a field
// tagged omitempty: this is what the YAML form of the document leaves out.
func WalkValue(v reflect.Value, emit func(ValueLeaf)) error {
	w := valueWalk{emit: emit, seen: map[reflect.Type]bool{}}
	return w.walk(v, "", nil, false)
}

type valueWalk struct {
	emit func(ValueLeaf)
	seen map[reflect.Type]bool
}

func (w *valueWalk) leaf(v reflect.Value, template string, steps []Step, shape Shape) {
	w.emit(ValueLeaf{Template: template, Steps: slices.Clone(steps), Shape: shape, Value: v})
}

func (w *valueWalk) walk(v reflect.Value, template string, steps []Step, omitempty bool) error {
	for v.Kind() == reflect.Pointer {
		if v.IsNil() {
			return nil
		}
		v = v.Elem()
	}
	t := v.Type()
	shape, err := leafShape(t)
	if err != nil {
		return fmt.Errorf("%w (at %q)", err, template)
	}
	if shape != "" {
		if shape == ShapeAny && v.IsNil() {
			return nil
		}
		if shape == ShapeBytes && v.Len() == 0 {
			return nil
		}
		if omitempty && v.IsZero() {
			return nil
		}
		w.leaf(v, template, steps, shape)
		return nil
	}
	switch t.Kind() {
	case reflect.Struct:
		if w.seen[t] {
			if omitempty && v.IsZero() {
				return nil
			}
			w.leaf(v, template, steps, ShapeRecursive)
			return nil
		}
		w.seen[t] = true
		defer delete(w.seen, t)
		for _, f := range fields(t) {
			fv := v.Field(f.index)
			if f.inline {
				if err := w.walk(fv, template, steps, f.omitempty); err != nil {
					return err
				}
				continue
			}
			if err := w.walk(fv, join(template, f.name), append(steps, Step{Field: f.name}), f.omitempty); err != nil {
				return err
			}
		}
	case reflect.Slice, reflect.Array:
		for i := range v.Len() {
			if err := w.walk(v.Index(i), template+"[]", append(steps, Step{Index: i, IsIndex: true}), false); err != nil {
				return err
			}
		}
	case reflect.Map:
		keys := v.MapKeys()
		texts := make([]string, len(keys))
		for i, k := range keys {
			texts[i] = keyText(k)
		}
		order := make([]int, len(keys))
		for i := range order {
			order[i] = i
		}
		sort.Slice(order, func(a, b int) bool { return texts[order[a]] < texts[order[b]] })
		for _, i := range order {
			if err := w.walk(v.MapIndex(keys[i]), template+"{}", append(steps, Step{Key: texts[i], IsKey: true}), false); err != nil {
				return err
			}
		}
	}
	return nil
}

// keyText is the text of a map key. Keys of the configuration types are
// strings; any other kind is printed in Go's syntax so that different keys
// stay different.
func keyText(k reflect.Value) string {
	if k.Kind() == reflect.String {
		return k.String()
	}
	if k.CanInterface() {
		return fmt.Sprintf("%#v", k.Interface())
	}
	return strconv.Quote(k.String())
}
