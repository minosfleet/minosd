package intent

import (
	"errors"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

// TestEditsMergeIntoTheOneDocument: an edit sets its field in the one
// document of its kind, keeps the owner's comments, adds the document when
// there is none, and refuses what it cannot write.
func TestEditsMergeIntoTheOneDocument(t *testing.T) {
	text := "# note\nmachine:\n  sysctls:\n    a.b: \"1\" # kept\n"
	out, err := ApplyEdits(text, []FieldEdit{
		{Document: "v1alpha1", Path: "machine.sysctls{=a.b}", Value: "2", Kind: "string"},
		{Document: "v1alpha1", Path: "machine.features.kubePrism.enabled", Value: "true", Kind: "bool"},
		{Document: "KubeNodeConfig", Path: "labels{=zone}", Value: "a", Kind: "string"},
	})
	if err != nil {
		t.Fatal(err)
	}
	again, err := ApplyEdits(out, []FieldEdit{{Document: "v1alpha1", Path: "machine.sysctls{=a.b}", Value: "3", Kind: "string"}})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"# note", "# kept", `a.b: "3"`, "enabled: true", "kind: KubeNodeConfig", `zone: "a"`} {
		if !strings.Contains(again, want) {
			t.Errorf("no %q in:\n%s", want, again)
		}
	}
	if n := strings.Count(again, "machine:"); n != 1 {
		t.Errorf("%d documents of the machine configuration:\n%s", n, again)
	}
	if _, refused := Check(again); len(refused) > 0 {
		t.Errorf("the intent refuses the edited text: %+v\n%s", refused, again)
	}
	for name, e := range map[string]FieldEdit{
		"a key known by its digest": {Document: "v1alpha1", Path: "machine.sysctls{#0123456789abcdef0123456789abcdef}", Value: "1", Kind: "string"},
		"through a value":           {Document: "v1alpha1", Path: "machine.sysctls{=a.b}.c", Value: "1", Kind: "string"},
		"a bool that is not one":    {Document: "v1alpha1", Path: "machine.features.kubePrism.enabled", Value: "yes", Kind: "bool"},
		"a number that is not one":  {Document: "v1alpha1", Path: "machine.features.kubePrism.port", Value: "0x1", Kind: "number"},
		// YAML reads a leading zero as octal (010 is 8), and an integer past
		// 64 bits does not read back.
		"a number with a leading zero": {Document: "v1alpha1", Path: "machine.features.kubePrism.port", Value: "010", Kind: "number"},
		"a number too long":            {Document: "v1alpha1", Path: "machine.features.kubePrism.port", Value: "99999999999999999999", Kind: "number"},
		"a document no edit changes":   {Document: "HostnameConfig", Path: "hostname", Value: "x", Kind: "string"},
		"a path not of a setting":      {Document: "v1alpha1", Path: "machine.x[0]", Value: "1", Kind: "string"},
	} {
		if _, err := ApplyEdits(text, []FieldEdit{e}); !errors.Is(err, ErrEdit) || strings.Contains(err.Error(), "MinosdValue") {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// TestEditsTakeWhatTheIntentTakes: a text the intent accepts with empty
// documents in it (a trailing ---, one of comments only between two
// others) is edited with those kept; a text of comments only keeps them;
// a path through an empty value makes the map there; and edits that set
// what the text already holds give the text back unchanged.
func TestEditsTakeWhatTheIntentTakes(t *testing.T) {
	labels := []FieldEdit{{Document: "v1alpha1", Path: "machine.nodeLabels{=team}", Value: "payments", Kind: "string"}}
	for name, c := range map[string]struct {
		text string
		want []string
	}{
		"a trailing ---":                 {"machine:\n  sysctls:\n    a.b: \"1\"\n---\n", []string{`a.b: "1"`}},
		"a document of comments between": {"machine:\n  sysctls:\n    a.b: \"1\"\n---\n# between\n---\napiVersion: v1alpha1\nkind: KubeNodeConfig\nlabels:\n  zone: \"a\"\n", []string{"# between", `zone: "a"`}},
		"comments only":                  {"# the owner's note\n", []string{"# the owner's note"}},
		"through an empty value":         {"machine:\n  nodeLabels: # filled later\n", []string{"# filled later"}},
		"through a null":                 {"machine:\n  nodeLabels: ~\n", nil},
	} {
		out, err := ApplyEdits(c.text, labels)
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		for _, want := range append(c.want, `team: "payments"`) {
			if n := strings.Count(out, want); n != 1 {
				t.Errorf("%s: %d of %q in:\n%s", name, n, want, out)
			}
		}
		if _, refused := Check(out); len(refused) > 0 {
			t.Errorf("%s: the intent refuses the edited text: %+v\n%s", name, refused, out)
		}
		if again, err := ApplyEdits(out, labels); err != nil || again != out {
			t.Errorf("%s: the same edit again changed the text (%v):\n%s\nto\n%s", name, err, out, again)
		}
	}
}

// An edit, and a value a revert writes, change nothing else of the text: a
// file's content that starts with a tab, or that a folded block holds, reads
// as the owner wrote it.
func TestAnEditKeepsTheOtherTexts(t *testing.T) {
	for written, content := range map[string]string{
		"|2\n        \tx\n        \ty\n": "\tx\n\ty\n", ">+\n        a\n\n\n": "a\n\n\n", "|\n\n        [a]\n          b = 1\n": "\n[a]\n  b = 1\n",
	} {
		text := "machine:\n  sysctls:\n    a.b: \"1\"\n  files:\n    - path: /x\n      content: " + written
		ls, err := Leaves("machine:\n  sysctls:\n    a.b: \"2\"\n")
		if err != nil {
			t.Fatal(err)
		}
		edited, err := ApplyEdits(text, []FieldEdit{{Document: "v1alpha1", Path: "machine.sysctls{=a.b}", Value: "2", Kind: "string"}})
		if err != nil {
			t.Fatal(err)
		}
		reverted, err := writeValue(text, ls[0], `"2"`)
		if err != nil {
			t.Fatal(err)
		}
		for name, out := range map[string]string{"an edit": edited, "a revert": reverted} {
			var got struct {
				Machine struct {
					Sysctls map[string]string
					Files   []struct{ Content string }
				}
			}
			if err := yaml.Unmarshal([]byte(out), &got); err != nil || len(got.Machine.Files) != 1 || got.Machine.Files[0].Content != content || got.Machine.Sysctls["a.b"] != "2" {
				t.Errorf("%s of %q gives %+v (%v):\n%s", name, content, got, err, out)
			}
		}
	}
}
