package wholeimport

import (
	"testing"

	"go.yaml.in/yaml/v3"
)

// setIn puts a value at a field of the text's machine configuration, as
// SettingsOwn writes what a machine holds of its own.
func setIn(t *testing.T, text string, names []string, value string) string {
	t.Helper()
	ts, err := readTexts(text)
	if err != nil {
		t.Fatal(err)
	}
	m, err := ts.doc("v1alpha1", nil)
	if err != nil {
		t.Fatal(err)
	}
	v, err := oneNode(value)
	if err != nil {
		t.Fatal(err)
	}
	setAt(m, names, v)
	out, err := ts.write()
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestAValueIsSetWhereItBelongs(t *testing.T) {
	base := "version: v1alpha1\nmachine:\n  sysctls:\n    a: \"1\"\n    b: \"2\"\n"
	for _, c := range []struct {
		name, text, value string
		names             []string
		want              string
	}{
		{"a value replaced", base, "\"9\"\n", []string{"machine", "sysctls", "a"},
			"version: v1alpha1\nmachine:\n  sysctls:\n    a: \"9\"\n    b: \"2\"\n"},
		{"a map made on the way", base, "- a\n- b\n", []string{"machine", "time", "servers"},
			"version: v1alpha1\nmachine:\n  sysctls:\n    a: \"1\"\n    b: \"2\"\n  time:\n    servers:\n      - a\n      - b\n"},
		{"a scalar on the way replaced by a map", base, "y\n", []string{"machine", "sysctls", "a", "x"},
			"version: v1alpha1\nmachine:\n  sysctls:\n    a:\n      x: y\n    b: \"2\"\n"},
	} {
		if got := setIn(t, c.text, c.names, c.value); got != c.want {
			t.Errorf("%s:\n%s\nwant\n%s", c.name, got, c.want)
		}
	}
}

// Writing a value changes nothing else of a text: a file's content that
// starts with a tab, or that a folded block holds, reads as it was written.
func TestAnEditKeepsTheOtherTexts(t *testing.T) {
	for written, content := range map[string]string{"|2\n        \tx\n        \ty\n": "\tx\n\ty\n", ">+\n        a\n\n\n": "a\n\n\n"} {
		out := setIn(t, "version: v1alpha1\nmachine:\n  files:\n    - path: /x\n      content: "+written, []string{"machine", "sysctls", "a"}, "\"1\"\n")
		var got struct {
			Machine struct{ Files []struct{ Content string } }
		}
		if err := yaml.Unmarshal([]byte(out), &got); err != nil || len(got.Machine.Files) != 1 || got.Machine.Files[0].Content != content {
			t.Errorf("%q reads %+v (%v) in\n%s", content, got, err, out)
		}
	}
}
