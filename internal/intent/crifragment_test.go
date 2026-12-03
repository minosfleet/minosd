package intent

import (
	"strings"
	"testing"
)

// A CRI fragment passes only with reviewed keys of their types (ADR 0099): the
// one Spegel needs; every credential, header, program, import or other key
// of containerd is refused, and so is a comment, which parsing would drop.
func TestTheCRIFragmentTakesOnlyReviewedKeys(t *testing.T) {
	doc := func(content string) string {
		return "apiVersion: v1alpha1\nkind: CRICustomizationConfig\nname: spegel\ncontent: |\n" + indent(content) + "\n"
	}
	for _, tc := range []struct {
		name, content string
		pass          bool
	}{
		{"Spegel's setting", "[plugins.\"io.containerd.cri.v1.images\"]\n  discard_unpacked_layers = false", true},
		{"the same, dotted", "plugins.\"io.containerd.cri.v1.images\".discard_unpacked_layers = true", true},
		{"a string where a boolean stands", "[plugins.\"io.containerd.cri.v1.images\"]\n  discard_unpacked_layers = \"false\"", false},
		{"registry auth", "[plugins.\"io.containerd.cri.v1.images\".registry.configs.\"r.example\".auth]\n  username = \"u\"\n  password = \"p\"", false},
		{"an Authorization header", "[plugins.\"io.containerd.cri.v1.images\".registry.headers]\n  Authorization = [\"Bearer x\"]", false},
		{"a stream processor", "[stream_processors.\"x\"]\n  path = \"/bin/sh\"\n  args = [\"-c\", \"id\"]", false},
		{"an import", "imports = [\"/var/tmp/x.toml\"]", false},
		{"the version", "version = 2", false},
		{"the v2 name of the plugin", "[plugins.\"io.containerd.grpc.v1.cri\"]\n  discard_unpacked_layers = false", false},
		{"a comment", "[plugins.\"io.containerd.cri.v1.images\"]\n  discard_unpacked_layers = false # kept for spegel", false},
		{"not TOML", "[plugins\n  x = ", false},
		{"empty", "", false},
		{"an empty table", "[plugins]", false},
		{"an inline table", "plugins = {\"io.containerd.cri.v1.images\" = {discard_unpacked_layers = false}}", false},
		{"an array where a boolean stands", "[plugins.\"io.containerd.cri.v1.images\"]\n  discard_unpacked_layers = [false]", false},
		{"a number where a boolean stands", "[plugins.\"io.containerd.cri.v1.images\"]\n  discard_unpacked_layers = 0", false},
		{"the reviewed key beside another", "[plugins.\"io.containerd.cri.v1.images\"]\n  discard_unpacked_layers = false\n  snapshotter = \"native\"", false},
		{"longer than 4 KiB", "[plugins.\"io.containerd.cri.v1.images\"]\n  discard_unpacked_layers = false" + strings.Repeat(" ", 4100), false},
		{"just under 4 KiB", "[plugins.\"io.containerd.cri.v1.images\"]\n  discard_unpacked_layers = false" + strings.Repeat(" ", 3900), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, refused := CheckDetailed(doc(tc.content))
			if got := len(refused) == 0; got != tc.pass {
				t.Errorf("passed %v, want %v; refused %+v", got, tc.pass, refused)
			}
			for _, r := range refused {
				if r.Part.Path != nil && *r.Part.Path != "content" {
					t.Errorf("refused at %q, want the content", *r.Part.Path)
				}
			}
		})
	}
}

func indent(s string) string {
	out := ""
	for _, l := range splitLines(s) {
		out += "  " + l + "\n"
	}
	return out
}

func splitLines(s string) []string {
	var out []string
	start := 0
	for i := range len(s) {
		if s[i] == '\n' {
			out = append(out, s[start:i])
			start = i + 1
		}
	}
	return append(out, s[start:])
}

// A fragment in a YAML scalar with a tag of its own is refused, as any tag
// outside YAML's standard ones is; a removal of the content is never made.
func TestTheCRIFragmentIsAPlainStringAndIsNeverRemoved(t *testing.T) {
	tagged := "apiVersion: v1alpha1\nkind: CRICustomizationConfig\nname: spegel\ncontent: !x \"plugins.\\\"io.containerd.cri.v1.images\\\".discard_unpacked_layers = true\"\n"
	if _, refused := CheckDetailed(tagged); len(refused) == 0 {
		t.Error("a tagged fragment passed")
	}
	if _, err := RemovalLeaf(Removal{APIVersion: "v1alpha1", Kind: criFragmentKind, Name: "spegel", Names: []string{"content"}}); err == nil {
		t.Error("a removal of a CRI fragment's content was taken")
	}
	// The control: the same removal of another document's field is taken.
	if _, err := RemovalLeaf(Removal{APIVersion: "v1alpha1", Kind: "KubeNodeConfig", Names: []string{"labels", "tier"}}); err != nil {
		t.Errorf("a removal of a node label was refused: %v", err)
	}
}
