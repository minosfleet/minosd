package compare

import (
	"errors"
	"reflect"
	"slices"
	"strings"

	"github.com/siderolabs/talos/pkg/machinery/config/configloader"
	"github.com/siderolabs/talos/pkg/machinery/config/types/v1alpha1"
	"go.yaml.in/yaml/v3"

	"github.com/minosfleet/minosd/internal/intent"
)

// errNoField says that a step of a path is not a field of its document's
// type in this machinery. The patch of such a path does not load, so it is
// judged before this is asked; reaching it decides nothing.
var errNoField = errors.New("compare: a step of the path is not a field of the machinery's type")

// replacedAt is how many steps of a leaf's path lead to the first field that
// Talos's merge replaces instead of merging into (the struct tag
// merge:"replace" of the machinery), or 0 when no field on the path is one.
// The tag is read from the Go type the machinery decodes the leaf's document
// into, field by field along the path, so the answer is always that of the
// merge this agent's machinery runs: no list of such fields is kept here.
//
// Below a replaced field nothing is merged, so the first one decides: the
// machine's value there is what applying the intent leaves of it only when
// it is equal to what the intent sets there, as a whole.
func replacedAt(l intent.Leaf) (int, error) {
	typ, err := documentType(l)
	if err != nil {
		return 0, err
	}
	return replacedIn(typ, l.Names)
}

// merger is the interface of a type that Talos's merge lets merge itself.
type merger interface{ Merge(other any) error }

var mergerType = reflect.TypeFor[merger]()

// replacedIn is replacedAt for the path names in a document of type typ.
func replacedIn(typ reflect.Type, names []string) (int, error) {
	for i, n := range names {
		typ = deref(typ)
		switch typ.Kind() {
		case reflect.Struct:
			f, inlineReplaces, ok := fieldByYAML(typ, n)
			if !ok {
				return 0, errNoField
			}
			if inlineReplaces {
				// An inline field is merged as a field of its own: a
				// replaced one is replaced whole, with this step in it.
				return i + 1, nil
			}
			if replaces(f) {
				return i + 1, nil
			}
			typ = f.Type
		case reflect.Map:
			// A map that merges itself (the machinery's Args copies each
			// key's value over the old one) is not merged into below its
			// keys: the value at this key is taken whole. Any other map is
			// merged key by key, and the merge goes on into its value.
			if reflect.PointerTo(typ).Implements(mergerType) {
				return i + 1, nil
			}
			typ = typ.Elem()
		default:
			// A list, an interface or a scalar holds no tagged field below:
			// the intent's path never goes into a list element, and an
			// untyped place carries no struct tags.
			return 0, nil
		}
	}
	return 0, nil
}

// documentType is the Go type the machinery decodes the leaf's document
// into: the machine configuration, or an empty document of its kind with
// its identity.
func documentType(l intent.Leaf) (reflect.Type, error) {
	if l.Kind == "" {
		return reflect.TypeFor[v1alpha1.Config](), nil
	}
	doc := map[string]any{}
	for k, v := range l.Identity {
		doc[k] = v
	}
	b, err := yaml.Marshal(doc)
	if err != nil {
		return nil, err
	}
	cfg, err := configloader.NewFromBytes(b, configloader.WithNoValidation())
	if err != nil {
		return nil, err
	}
	docs := cfg.Documents()
	if len(docs) != 1 {
		return nil, errNoField
	}
	return reflect.TypeOf(docs[0]), nil
}

func deref(typ reflect.Type) reflect.Type {
	for typ.Kind() == reflect.Pointer {
		typ = typ.Elem()
	}
	return typ
}

// fieldByYAML is the field of a struct that YAML names name, looked for in
// inline fields as the decoder does; inlineReplaces says that an inline
// field it was found in is one the merge replaces. A name that no field
// takes goes to an inline map, when the struct has one (the machinery's
// Unstructured): the field returned then has the type of the map's values,
// and the step is one of its keys.
func fieldByYAML(typ reflect.Type, name string) (field reflect.StructField, inlineReplaces, found bool) {
	var inlineMap *reflect.StructField
	for i := range typ.NumField() {
		f := typ.Field(i)
		tag := strings.Split(f.Tag.Get("yaml"), ",")
		if slices.Contains(tag[1:], "inline") {
			switch inner := deref(f.Type); inner.Kind() {
			case reflect.Struct:
				if g, r, ok := fieldByYAML(inner, name); ok {
					return g, r || replaces(f), true
				}
			case reflect.Map:
				inlineMap = &f
			}
			continue
		}
		if !f.IsExported() || tag[0] == "-" {
			continue
		}
		key := tag[0]
		if key == "" {
			key = strings.ToLower(f.Name)
		}
		if key == name {
			return f, false, true
		}
	}
	if inlineMap != nil {
		m := deref(inlineMap.Type)
		whole := replaces(*inlineMap) || reflect.PointerTo(m).Implements(mergerType)
		return reflect.StructField{Name: inlineMap.Name, Type: m.Elem()}, whole, true
	}
	return reflect.StructField{}, false, false
}

// replaces reads the merge tag as Talos's merge does.
func replaces(f reflect.StructField) bool {
	for v := range strings.SplitSeq(f.Tag.Get("merge"), ",") {
		if v == "replace" {
			return true
		}
	}
	return false
}
