package format

import (
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/siderolabs/talos/pkg/machinery/config/configloader"
	"github.com/siderolabs/talos/pkg/machinery/config/types/v1alpha1"
	"go.yaml.in/yaml/v3"
)

// The order of Talos's types: the fields of each document as the Talos
// machinery this program is built with declares them, read by reflection
// (inline fields in their place, deprecated fields included). The order of
// the fields of each type is the same in Talos 1.13 and 1.14, so one
// machinery orders the texts of both lines. Keys a type does not declare
// come after those it does, in the owner's order; the entries of a map
// (labels and the like) stay in the owner's order; a type that reads its
// own YAML is left as written.

// documentTypes caches the Go type of each document kind, nil for one the
// machinery does not know.
var documentTypes sync.Map

// documentType is the Go type the machinery decodes a document of kind into
// ("" for the machine configuration), or nil.
func documentType(kind string) reflect.Type {
	if kind == "" {
		return reflect.TypeOf(v1alpha1.Config{})
	}
	if t, ok := documentTypes.Load(kind); ok {
		typ, _ := t.(reflect.Type)
		return typ
	}
	var typ reflect.Type
	for _, text := range []string{"apiVersion: v1alpha1\nkind: " + kind + "\nname: probe\n", "apiVersion: v1alpha1\nkind: " + kind + "\n"} {
		cfg, err := configloader.NewFromBytes([]byte(text), configloader.WithNoValidation())
		if err == nil && len(cfg.Documents()) == 1 {
			typ = reflect.TypeOf(cfg.Documents()[0])
			break
		}
	}
	documentTypes.Store(kind, typ)
	return typ
}

// field is one YAML field of a struct type.
type field struct {
	name string
	typ  reflect.Type
}

// fieldsOf are the YAML fields of a struct type in declaration order, with
// inline fields in their place.
func fieldsOf(typ reflect.Type) []field {
	var out []field
	for i := range typ.NumField() {
		f := typ.Field(i)
		if !f.IsExported() {
			continue
		}
		tag := strings.Split(f.Tag.Get("yaml"), ",")
		if tag[0] == "-" {
			continue
		}
		if slices.Contains(tag[1:], "inline") {
			t := f.Type
			for t.Kind() == reflect.Pointer {
				t = t.Elem()
			}
			if t.Kind() == reflect.Struct {
				out = append(out, fieldsOf(t)...)
			}
			continue
		}
		name := tag[0]
		if name == "" {
			name = strings.ToLower(f.Name)
		}
		out = append(out, field{name: name, typ: f.Type})
	}
	return out
}

// readsItself reports whether a type decodes its own YAML: its fields say
// nothing of the text's shape.
func readsItself(typ reflect.Type) bool {
	if _, ok := typ.MethodByName("UnmarshalYAML"); ok {
		return true
	}
	_, ok := reflect.PointerTo(typ).MethodByName("UnmarshalYAML")
	return ok
}

// order puts the fields of a document in Talos's order and records the
// fields that move.
func (f *formatter) order(root *yaml.Node) {
	if root.Kind != yaml.MappingNode {
		return
	}
	kind := ""
	for i := 0; i+1 < len(root.Content); i += 2 {
		if root.Content[i].Value == "kind" && root.Content[i+1].Kind == yaml.ScalarNode {
			kind = root.Content[i+1].Value
		}
	}
	typ := documentType(kind)
	if typ == nil {
		return
	}
	doc := "v1alpha1"
	if kind != "" {
		doc = kind
	}
	f.orderNode(root, typ, doc, nil)
}

func (f *formatter) orderNode(n *yaml.Node, typ reflect.Type, doc string, path []string) {
	for typ.Kind() == reflect.Pointer {
		typ = typ.Elem()
	}
	if readsItself(typ) {
		return
	}
	switch {
	case typ.Kind() == reflect.Struct && n.Kind == yaml.MappingNode:
		fields := fieldsOf(typ)
		rank := func(key string) int {
			if i := slices.IndexFunc(fields, func(x field) bool { return x.name == key }); i >= 0 {
				return i
			}
			return len(fields)
		}
		type pair struct {
			k, v *yaml.Node
			was  int
		}
		pairs := make([]pair, 0, len(n.Content)/2)
		for i := 0; i+1 < len(n.Content); i += 2 {
			pairs = append(pairs, pair{n.Content[i], n.Content[i+1], i / 2})
		}
		slices.SortStableFunc(pairs, func(a, b pair) int { return rank(a.k.Value) - rank(b.k.Value) })
		was := make([]int, len(pairs))
		for i, p := range pairs {
			was[i] = p.was
		}
		stay := increasing(was)
		for i, p := range pairs {
			n.Content[2*i], n.Content[2*i+1] = p.k, p.v
			if !stay[i] {
				where := strings.Join(append(slices.Clone(path), p.k.Value), ".")
				f.change(Change{Kind: ChangeFieldOrdered, Document: doc, Path: where, Line: p.k.Line, Message: where + " moves to its place in Talos's order"})
				if commented(p.k) || commented(p.v) {
					f.change(Change{Kind: ChangeCommentMoved, Document: doc, Path: where, Line: p.k.Line, Message: "the comments of " + where + " move with it"})
				}
			}
			if r := rank(p.k.Value); r < len(fields) {
				f.orderNode(p.v, fields[r].typ, doc, append(slices.Clone(path), p.k.Value))
			}
		}
	case typ.Kind() == reflect.Map && n.Kind == yaml.MappingNode:
		for i := 0; i+1 < len(n.Content); i += 2 {
			f.orderNode(n.Content[i+1], typ.Elem(), doc, append(slices.Clone(path), n.Content[i].Value))
		}
	case (typ.Kind() == reflect.Slice || typ.Kind() == reflect.Array) && n.Kind == yaml.SequenceNode:
		for i, el := range n.Content {
			f.orderNode(el, typ.Elem(), doc, append(slices.Clone(path), "["+strconv.Itoa(i)+"]"))
		}
	}
}

// commented reports whether a node carries a comment of its own.
func commented(n *yaml.Node) bool {
	return n.HeadComment != "" || n.LineComment != "" || n.FootComment != ""
}

// increasing marks the elements of a longest increasing subsequence of xs:
// the fields that keep their order; the others are the ones that move.
func increasing(xs []int) []bool {
	n := len(xs)
	length, prev := make([]int, n), make([]int, n)
	best := -1
	for i := range n {
		length[i], prev[i] = 1, -1
		for j := range i {
			if xs[j] < xs[i] && length[j]+1 > length[i] {
				length[i], prev[i] = length[j]+1, j
			}
		}
		if best < 0 || length[i] > length[best] {
			best = i
		}
	}
	out := make([]bool, n)
	for i := best; i >= 0; i = prev[i] {
		out[i] = true
	}
	return out
}
