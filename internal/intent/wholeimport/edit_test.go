package wholeimport

import (
	"testing"

	"go.yaml.in/yaml/v3"
)

func TestEditsOfAPartText(t *testing.T) {
	base := "version: v1alpha1\nmachine:\n  sysctls:\n    a: \"1\"\n    b: \"2\"\n"
	source := base + "---\napiVersion: v1alpha1\nkind: TimeSyncConfig\nenabled: false\n"
	cases := []struct {
		name string
		edit func() (string, error)
		want string
	}{
		{"a value replaced", func() (string, error) {
			return SetField(base, "v1alpha1", []string{"machine", "sysctls", "a"}, "\"9\"\n", source)
		},
			"version: v1alpha1\nmachine:\n  sysctls:\n    a: \"9\"\n    b: \"2\"\n"},
		{"a map made on the way", func() (string, error) {
			return SetField(base, "v1alpha1", []string{"machine", "time", "servers"}, "- a\n- b\n", source)
		}, "version: v1alpha1\nmachine:\n  sysctls:\n    a: \"1\"\n    b: \"2\"\n  time:\n    servers:\n      - a\n      - b\n"},
		{"a scalar on the way replaced by a map", func() (string, error) {
			return SetField(base, "v1alpha1", []string{"machine", "sysctls", "a", "x"}, "y\n", source)
		}, "version: v1alpha1\nmachine:\n  sysctls:\n    a:\n      x: y\n    b: \"2\"\n"},
		{"a document made from the source's header", func() (string, error) {
			return SetField("", "TimeSyncConfig", []string{"enabled"}, "true\n", source)
		}, "apiVersion: v1alpha1\nkind: TimeSyncConfig\nenabled: true\n"},
		{"a removal written", func() (string, error) {
			return DeleteField("", "v1alpha1", []string{"machine", "sysctls", "a"}, source)
		},
			"version: v1alpha1\nmachine:\n  sysctls:\n    a:\n      $patch: delete\n"},
		{"a removal replaced by a value", func() (string, error) {
			return SetField("version: v1alpha1\nmachine:\n  sysctls:\n    a:\n      $patch: delete\n", "v1alpha1", []string{"machine", "sysctls", "a"}, "\"3\"\n", source)
		}, "version: v1alpha1\nmachine:\n  sysctls:\n    a: \"3\"\n"},
		{"a document added", func() (string, error) {
			return AddDocument(base, "apiVersion: v1alpha1\nkind: TimeSyncConfig\nenabled: false\n")
		},
			base + "---\napiVersion: v1alpha1\nkind: TimeSyncConfig\nenabled: false\n"},
		{"a document's removal written", func() (string, error) { return DeleteDocument(base, "TimeSyncConfig", source) },
			base + "---\napiVersion: v1alpha1\nkind: TimeSyncConfig\n$patch: delete\n"},
	}
	for _, c := range cases {
		got, err := c.edit()
		if err != nil || got != c.want {
			t.Errorf("%s: %v\n%s\nwant\n%s", c.name, err, got, c.want)
		}
	}
	// A field taken out takes the maps left empty, and a document left
	// with its header alone.
	got, ok, err := RemoveField(base, "v1alpha1", []string{"machine", "sysctls", "a"})
	if err != nil || !ok || got != "version: v1alpha1\nmachine:\n  sysctls:\n    b: \"2\"\n" {
		t.Errorf("a field taken out: %v %v\n%s", ok, err, got)
	}
	got, ok, err = RemoveField("version: v1alpha1\nmachine:\n  sysctls:\n    a: \"1\"\n", "v1alpha1", []string{"machine", "sysctls", "a"})
	if err != nil || !ok || got != "" {
		t.Errorf("the last field taken out: %v %v %q", ok, err, got)
	}
	if _, ok, err := RemoveField(base, "v1alpha1", []string{"machine", "nope"}); ok || err != nil {
		t.Errorf("a field the text does not hold: %v %v", ok, err)
	}
	got, ok, err = RemoveDocument(source, "TimeSyncConfig")
	if err != nil || !ok || got != base {
		t.Errorf("a document taken out: %v %v\n%s", ok, err, got)
	}
}

// An edit changes nothing else of a part's text: a file's content that
// starts with a tab, or that a folded block holds, reads as it was written.
func TestAnEditKeepsTheOtherTexts(t *testing.T) {
	for written, content := range map[string]string{"|2\n        \tx\n        \ty\n": "\tx\n\ty\n", ">+\n        a\n\n\n": "a\n\n\n"} {
		text := "version: v1alpha1\nmachine:\n  files:\n    - path: /x\n      content: " + written
		out, err := SetField(text, "v1alpha1", []string{"machine", "sysctls", "a"}, "\"1\"\n", text)
		if err != nil {
			t.Fatal(err)
		}
		var got struct {
			Machine struct{ Files []struct{ Content string } }
		}
		if err := yaml.Unmarshal([]byte(out), &got); err != nil || len(got.Machine.Files) != 1 || got.Machine.Files[0].Content != content {
			t.Errorf("%q reads %+v (%v) in\n%s", content, got, err, out)
		}
	}
}
