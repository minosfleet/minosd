package validate

import (
	"slices"
	"testing"
)

func TestFieldNamesComeFromTheLinesSchema(t *testing.T) {
	cases := []struct {
		line, kind, path, want string
	}{
		{"1.14", "", "machine.certSANs", "Extra certificate subject alternative names for the machine’s certificate"},
		{"1.13", "v1alpha1", "machine.install.image", "Allows for supplying the image used to perform the installation"},
		// The first sentence only: "Filesystem type. Default is xfs."
		{"1.14", "UserVolumeConfig", "filesystem.type", "Filesystem type"},
		// A key of a map whose entries have no description: the map's name and the key.
		{"1.13", "", `machine.nodeLabels."demo/patched"`, "Configures the node labels for the machine: demo/patched"},
		{"1.14", "KubeNodeConfig", "labels.demo/patched", "Configures the node labels for the machine: demo/patched"},
		// A list element is named as its list's items.
		{"1.14", "", "machine.certSANs[0]", ""},
		// Moved out of the 1.14 machine configuration: no name, the path stands.
		{"1.14", "", "machine.install.image", ""},
		{"1.14", "", "machine.noSuchField", ""},
		{"1.14", "NoSuchKind", "labels", ""},
		{"1.12", "", "machine.certSANs", ""},
		{"1.14", "", "machine..certSANs", ""},
	}
	for _, c := range cases {
		if got := FieldName(c.line, c.kind, c.path); got != c.want {
			t.Errorf("%s %s %s: %q, want %q", c.line, c.kind, c.path, got, c.want)
		}
	}
}

func TestSplitPathReadsThePathsAsTheIntentWritesThem(t *testing.T) {
	cases := map[string][]string{
		"machine.install.image":                      {"machine", "install", "image"},
		`machine.sysctls."net.ipv4.ip_forward"`:      {"machine", "sysctls", "net.ipv4.ip_forward"},
		`machine.files[0].content`:                   {"machine", "files", "[]", "content"},
		`a."say \"hi\"".b`:                           {"a", `say "hi"`, "b"},
		`machine.registries.config."r.example:5000"`: {"machine", "registries", "config", "r.example:5000"},
	}
	for in, want := range cases {
		got, ok := splitPath(in)
		if !ok || !slices.Equal(got, want) {
			t.Errorf("%s: %q %v, want %q", in, got, ok, want)
		}
	}
	for _, bad := range []string{"", ".a", "a.", "a..b", `a."open`, "[0]", "a[", "a[]", `a"b"`} {
		if got, ok := splitPath(bad); ok {
			t.Errorf("%q read as %q", bad, got)
		}
	}
}
