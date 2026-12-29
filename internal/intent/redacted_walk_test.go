package intent

import (
	"reflect"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/siderolabs/talos/pkg/machinery/config/config"
	"github.com/siderolabs/talos/pkg/machinery/config/container"
	"github.com/siderolabs/talos/pkg/machinery/config/encoder"
	"go.yaml.in/yaml/v3"
)

// walkKey is the map key the walk fills a map with; a path through it is
// "*" in redactedFields.
const walkKey = "walk-key"

// fillValue sets every exported field a type can hold to a value that is
// not empty: a text probe, bytes, a number 1, true, a list of one element,
// a map of one key walkKey. A struct type already on the way down is left
// empty, so that a recursive type ends.
func fillValue(v reflect.Value, on []reflect.Type) {
	if !v.CanSet() || len(on) > 64 {
		return
	}
	switch v.Kind() {
	case reflect.Pointer:
		if slices.Contains(on, v.Type().Elem()) {
			return
		}
		v.Set(reflect.New(v.Type().Elem()))
		fillValue(v.Elem(), on)
	case reflect.String:
		v.SetString(probe)
	case reflect.Bool:
		v.SetBool(true)
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		v.SetInt(1)
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		v.SetUint(1)
	case reflect.Float32, reflect.Float64:
		v.SetFloat(1)
	case reflect.Slice:
		if v.Type().Elem().Kind() == reflect.Uint8 {
			v.SetBytes([]byte("AAA"))
			return
		}
		s := reflect.MakeSlice(v.Type(), 1, 1)
		fillValue(s.Index(0), on)
		v.Set(s)
	case reflect.Map:
		if v.Type().Key().Kind() != reflect.String {
			return
		}
		m := reflect.MakeMap(v.Type())
		e := reflect.New(v.Type().Elem()).Elem()
		fillValue(e, on)
		m.SetMapIndex(reflect.ValueOf(walkKey).Convert(v.Type().Key()), e)
		v.Set(m)
	case reflect.Struct:
		on = append(slices.Clone(on), v.Type())
		for i := range v.NumField() {
			if v.Type().Field(i).IsExported() {
				fillValue(v.Field(i), on)
			}
		}
	}
}

// secretDocument reports whether the machinery's type of a kind redacts
// itself: the machine configuration, or a document Talos's RedactSecrets
// calls.
func secretDocument(kind string) bool {
	if kind == "v1alpha1" {
		return true
	}
	typ := documentType(kind)
	return typ != nil && typ.Implements(reflect.TypeOf((*config.SecretDocument)(nil)).Elem())
}

// machineryRedacted fills every field of a document kind of the pinned
// machinery, redacts it with Talos's own RedactSecrets and returns the
// filled document as YAML values with the paths redaction changed. ok is
// false when the kind cannot be filled and encoded.
func machineryRedacted(kind string) (filled map[string]any, paths [][]seg, ok bool) {
	defer func() {
		if recover() != nil {
			ok = false
		}
	}()
	typ := documentType(kind)
	if typ == nil {
		return nil, nil, false
	}
	for typ.Kind() == reflect.Pointer {
		typ = typ.Elem()
	}
	v := reflect.New(typ)
	fillValue(v.Elem(), nil)
	doc, isDoc := v.Interface().(config.Document)
	if !isDoc {
		return nil, nil, false
	}
	c, err := container.New(doc)
	if err != nil {
		return nil, nil, false
	}
	red := c.RedactSecrets("redacted-walk")
	plain, err1 := c.EncodeBytes(encoder.WithComments(encoder.CommentsDisabled))
	hidden, err2 := red.EncodeBytes(encoder.WithComments(encoder.CommentsDisabled))
	if err1 != nil || err2 != nil {
		return nil, nil, false
	}
	var a, z map[string]any
	if yaml.Unmarshal(plain, &a) != nil || yaml.Unmarshal(hidden, &z) != nil {
		return nil, nil, false
	}
	diff(a, z, nil, &paths)
	return a, paths, true
}

// fieldNames is a path of the walk as redactedFields writes it.
func fieldNames(segs []seg) []string {
	var out []string
	for _, s := range segs {
		switch {
		case s.list:
		case s.name == walkKey:
			out = append(out, "*")
		default:
			out = append(out, s.name)
		}
	}
	return out
}

// redactedInside are the documents whose secrets Talos redacts inside an
// untyped field, which the walk cannot fill: the field redactedFields
// lists, and a text with a secret there that Check must refuse.
var redactedInside = map[string]struct {
	field []string
	text  string
	want  string
}{
	"KubeEtcdEncryptionConfig": {
		field: []string{"config"},
		text: "apiVersion: v1alpha1\nkind: KubeEtcdEncryptionConfig\nconfig:\n  apiVersion: apiserver.config.k8s.io/v1\n  kind: EncryptionConfiguration\n" +
			"  resources:\n    - resources: [secrets]\n      providers:\n        - secretbox:\n            keys:\n              - name: key1\n                secret: c2VjcmV0c2VjcmV0c2VjcmV0c2VjcmV0c2VjcmV0MTI=\n",
		want: "config.resources[0].providers[0].secretbox.keys[0].secret redactedPath",
	},
}

// redactedProblems compares a list of redacted fields with what the walk
// found for the given kinds; it returns what is wrong, sorted.
func redactedProblems(kinds []string, list map[string][][]string) []string {
	var out []string
	want := map[string]bool{}
	for _, kind := range kinds {
		if !secretDocument(kind) {
			continue
		}
		_, paths, ok := machineryRedacted(kind)
		if !ok {
			out = append(out, "kind "+kind+" redacts itself and the walk cannot fill it")
			continue
		}
		if in, ok := redactedInside[kind]; ok {
			want[kind+" "+strings.Join(in.field, ".")] = true
		} else if len(paths) == 0 {
			out = append(out, "kind "+kind+" redacts itself and the walk finds no field it redacts: add it to redactedInside with a text")
		}
		for _, p := range paths {
			want[kind+" "+strings.Join(fieldNames(p), ".")] = true
		}
	}
	listed := map[string]bool{}
	for kind, fields := range list {
		for _, f := range fields {
			key := kind + " " + strings.Join(f, ".")
			listed[key] = true
			if !want[key] {
				out = append(out, "redactedFields names "+key+", which Talos does not redact")
			}
		}
	}
	for key := range want {
		if !listed[key] {
			out = append(out, key+": Talos redacts it and redactedFields does not name it")
		}
	}
	sort.Strings(out)
	return out
}

// TestRedactedFieldsAreTheMachinerys: redactedFields, which a removal is
// held to, names exactly the fields the pinned machinery's RedactSecrets
// changes, found by filling every field of every document kind that
// redacts itself. A new Talos that redacts another field turns it red.
func TestRedactedFieldsAreTheMachinerys(t *testing.T) {
	kinds := append(registeredKinds(t), "v1alpha1")
	for _, p := range redactedProblems(kinds, redactedFields) {
		t.Error(p)
	}
}

// TestTheRedactionWalkGoesRed: the comparison reports a field taken away,
// a field Talos does not redact, and a kind that redacts itself where the
// walk finds nothing.
func TestTheRedactionWalkGoesRed(t *testing.T) {
	kinds := append(registeredKinds(t), "v1alpha1")
	list := map[string][][]string{}
	for k, v := range redactedFields {
		list[k] = v
	}
	delete(list, "HCloudVIPConfig")
	list["v1alpha1"] = append(slices.Clone(list["v1alpha1"]), []string{"machine", "env"})
	saved := redactedInside["KubeEtcdEncryptionConfig"]
	delete(redactedInside, "KubeEtcdEncryptionConfig")
	defer func() { redactedInside["KubeEtcdEncryptionConfig"] = saved }()
	want := []string{
		"HCloudVIPConfig apiToken: Talos redacts it and redactedFields does not name it",
		"kind KubeEtcdEncryptionConfig redacts itself and the walk finds no field it redacts: add it to redactedInside with a text",
		"redactedFields names KubeEtcdEncryptionConfig config, which Talos does not redact",
		"redactedFields names v1alpha1 machine.env, which Talos does not redact",
	}
	if got := redactedProblems(kinds, list); !slices.Equal(got, want) {
		t.Errorf("problems:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// prune keeps of a document's values only the path to one leaf.
func prune(v any, segs []seg) any {
	if len(segs) == 0 {
		return v
	}
	s := segs[0]
	if s.list {
		return []any{prune(v.([]any)[s.index], segs[1:])}
	}
	return map[string]any{s.name: prune(v.(map[string]any)[s.name], segs[1:])}
}

// emptyKept are the fields Talos redacts only in part, so that an empty
// value there holds nothing it would redact: a URL whose query's token
// Talos takes out.
var emptyKept = map[string]bool{"SideroLinkConfig apiUrl": true}

// TestEveryRedactedFieldIsRefused: for every field the pinned machinery
// redacts, a text that sets only that field, with the walk's value, is
// refused at its path as redactedPath, and so is the same field left empty
// (but for emptyKept); a document that exists to carry a secret is refused
// whole; the fields redacted inside untyped ones are refused by their
// texts.
func TestEveryRedactedFieldIsRefused(t *testing.T) {
	openEveryLine(t)
	n := 0
	for _, kind := range append(registeredKinds(t), "v1alpha1") {
		if !secretDocument(kind) {
			continue
		}
		filled, paths, ok := machineryRedacted(kind)
		if !ok {
			t.Errorf("%s: the walk cannot fill it", kind)
			continue
		}
		for _, p := range paths {
			doc := prune(filled, p).(map[string]any)
			if kind != "v1alpha1" {
				doc["apiVersion"], doc["kind"] = "v1alpha1", kind
				if _, named := filled["name"]; named {
					doc["name"] = "walk"
				}
				if flag, ok := redactedOnlyWith[kind]; ok {
					doc[flag] = true
				}
			}
			for _, empty := range []bool{false, true} {
				if empty && emptyKept[kind+" "+render(p)] {
					continue
				}
				if empty {
					emptyAt(doc, p)
				}
				text, err := yaml.Marshal(doc)
				if err != nil {
					t.Fatal(err)
				}
				_, refused := CheckDetailed(string(text))
				var got []string
				for _, r := range refused {
					got = append(got, str(r.Part.Path)+" "+string(r.Part.Reason))
				}
				want := render(p) + " redactedPath"
				if secretDocuments[kind] {
					want = " secretField"
				}
				if _, whole := redactedOnlyWith[kind]; whole {
					// Talos renames every file of a secret inline volume, so
					// the text is refused at each field of the file; a mode
					// left empty is no mode, and the document is refused.
					if !slices.Contains(got, want) && !slices.Equal(got, []string{" notConfigDocument"}) {
						t.Errorf("%s (empty %v): refused %q, want %q among them\n%s", kind, empty, got, want, text)
					}
				} else if !slices.Equal(got, []string{want}) {
					t.Errorf("%s (empty %v): refused %q, want %q\n%s", kind, empty, got, want, text)
				}
				n++
			}
		}
	}
	for kind, in := range redactedInside {
		_, refused := CheckDetailed(in.text)
		var got []string
		for _, r := range refused {
			got = append(got, str(r.Part.Path)+" "+string(r.Part.Reason))
		}
		if !slices.Equal(got, []string{in.want}) {
			t.Errorf("%s: refused %q, want %q", kind, got, in.want)
		}
		n++
	}
	if n < 60 {
		t.Errorf("only %d fields were tried", n)
	}
}

// emptyAt sets the leaf at a path of a pruned document to an empty text.
func emptyAt(doc map[string]any, segs []seg) {
	var v any = doc
	for i, s := range segs {
		last := i == len(segs)-1
		if s.list {
			l := v.([]any)
			if last {
				l[0] = ""
				return
			}
			v = l[0]
			continue
		}
		m := v.(map[string]any)
		if last {
			m[s.name] = ""
			return
		}
		v = m[s.name]
	}
}

// TestEveryRedactedFieldIsRefusedInTheWholeForm: the whole form, where a
// field Talos redacts is written !kept, refuses every one of them written
// in clear, in every document kind that redacts itself (the discovery
// identity, the API server's and aggregator's CAs, the service-account
// key, the etcd encryption configuration, volume encryption, WireGuard,
// SideroLink, registries), at the field's path.
func TestEveryRedactedFieldIsRefusedInTheWholeForm(t *testing.T) {
	openEveryLine(t)
	n := 0
	for _, kind := range append(registeredKinds(t), "v1alpha1") {
		if !secretDocument(kind) {
			continue
		}
		filled, paths, ok := machineryRedacted(kind)
		if !ok {
			t.Errorf("%s: the walk cannot fill it", kind)
			continue
		}
		for _, p := range paths {
			doc := prune(filled, p).(map[string]any)
			if kind == "v1alpha1" {
				doc["version"] = "v1alpha1"
			} else {
				doc["apiVersion"], doc["kind"] = "v1alpha1", kind
				if _, named := filled["name"]; named {
					doc["name"] = "walk"
				}
				if flag, ok := redactedOnlyWith[kind]; ok {
					doc[flag] = true
				}
			}
			text, err := yaml.Marshal(doc)
			if err != nil {
				t.Fatal(err)
			}
			_, refused := CheckWholeDetailedWith(string(text), TalosRedaction)
			var got []string
			at := false
			for _, r := range refused {
				got = append(got, str(r.Part.Path)+" "+string(r.Part.Reason))
				at = at || str(r.Part.Path) == render(p)
			}
			if !at {
				t.Errorf("%s: the whole form refused %q, want a refusal at %s\n%s", kind, got, render(p), text)
			}
			n++
		}
	}
	for kind, in := range redactedInside {
		if _, refused := CheckWholeDetailedWith(in.text, TalosRedaction); refused == nil {
			t.Errorf("%s: the whole form keeps %q", kind, in.text)
		}
		n++
	}
	if n < 30 {
		t.Errorf("only %d fields were tried", n)
	}
}
