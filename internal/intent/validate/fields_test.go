package validate

import (
	"slices"
	"strings"
	"testing"
	"unicode/utf8"
)

func fieldAt(t *testing.T, docs []DocumentFields, kind, path string) Field {
	t.Helper()
	for _, d := range docs {
		if d.Kind != kind {
			continue
		}
		for _, f := range d.Fields {
			if f.Path == path {
				return f
			}
		}
		t.Fatalf("%s has no field %s", kind, path)
	}
	t.Fatalf("no document of kind %s", kind)
	return Field{}
}

func TestFieldsOfEveryLine(t *testing.T) {
	for _, line := range Lines() {
		docs, err := Fields(line)
		if err != nil {
			t.Fatalf("%s: %v", line, err)
		}
		if len(docs) < 2 || docs[0].Kind > docs[len(docs)-1].Kind {
			t.Fatalf("%s: %d documents, not in order", line, len(docs))
		}
		typ := fieldAt(t, docs, "v1alpha1", "machine.type")
		if typ.Type != "string" || !slices.Equal(typ.Values, []string{"controlplane", "worker"}) || !strings.HasPrefix(typ.Description, "Defines the role of the machine") {
			t.Errorf("%s machine.type: %+v", line, typ)
		}
		if f := fieldAt(t, docs, "v1alpha1", "machine.certSANs"); f.Type != "array" {
			t.Errorf("%s machine.certSANs: %+v", line, f)
		}
		for _, d := range docs {
			if (d.Kind == "v1alpha1") != (d.APIVersion == "") {
				t.Errorf("%s %s: apiVersion %q", line, d.Kind, d.APIVersion)
			}
			seen := map[string]bool{}
			for _, f := range d.Fields {
				// A parent comes before its children.
				parent := f.Path[:max(strings.LastIndexByte(f.Path, '.'), 0)]
				parent = strings.TrimSuffix(parent, "[]")
				if parent != "" && !seen[parent] {
					t.Errorf("%s %s: %s before its parent", line, d.Kind, f.Path)
				}
				seen[f.Path] = true
				if len(f.Description) > maxDescription || strings.Contains(f.Description, "\n") || !utf8.ValidString(f.Description) {
					t.Errorf("%s %s %s: description %q", line, d.Kind, f.Path, f.Description)
				}
			}
		}
	}
	docs, _ := Fields("1.13")
	// A list of objects: its items' fields under "[]".
	if f := fieldAt(t, docs, "v1alpha1", "machine.files[].path"); f.Type != "string" {
		t.Errorf("machine.files[].path: %+v", f)
	}
	docs, _ = Fields("1.14")
	if d := docs[slices.IndexFunc(docs, func(d DocumentFields) bool { return d.Kind == "ExistingVolumeConfig" })]; d.APIVersion != "v1alpha1" {
		t.Errorf("ExistingVolumeConfig: %+v", d)
	}
	if _, err := Fields("1.12"); err == nil {
		t.Error("a line without a schema gave fields")
	}
}

func TestFieldsOfASchemaThatRefersToItself(t *testing.T) {
	docs, err := fieldsFrom([]byte(`{
		"$defs": {
			"v1alpha1.Config": {"properties": {"node": {"$ref": "#/$defs/Node"}}},
			"Node": {"type": "object", "description": "A node.", "properties": {"child": {"$ref": "#/$defs/Node"}, "list": {"type": "array", "items": {"$ref": "#/$defs/Node"}}}}
		},
		"oneOf": [{"$ref": "#/$defs/v1alpha1.Config"}]
	}`))
	if err != nil {
		t.Fatal(err)
	}
	var paths []string
	for _, f := range docs[0].Fields {
		paths = append(paths, f.Path+":"+f.Type)
	}
	if want := []string{"node:object", "node.child:", "node.list:array"}; !slices.Equal(paths, want) {
		t.Errorf("paths %v, want %v", paths, want)
	}
}

func TestADescriptionIsItsFirstSentence(t *testing.T) {
	for in, want := range map[string]string{
		"Defines the role.\n\nControl Plane\n": "Defines the role.",
		"One line\nwrapped here. Then more.":   "One line wrapped here.",
		"Version 1.2 is fine, e.g. this.":      "Version 1.2 is fine, e.g.",
		strings.Repeat("word ", 100):           strings.TrimSpace(strings.Repeat("word ", 59)) + "…",
		strings.Repeat("é", 400):               strings.Repeat("é", 148) + "…",
		"":                                     "",
	} {
		if got := sentence(in); got != want {
			t.Errorf("sentence(%.30q) = %q, want %q", in, got, want)
		}
	}
}
