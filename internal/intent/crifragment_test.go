package intent

import (
	"fmt"
	"strings"
	"testing"
)

// The hub stores any CRI fragment as the owner's text; the manage mode's
// gate passes only one of reviewed keys of their types (ADR 0099): the one
// Spegel needs. Every credential, header, program, import or other key of
// containerd fails the gate, and so does a comment, which parsing would drop.
func TestTheCRIFragmentGateTakesOnlyReviewedKeys(t *testing.T) {
	doc := func(content string) string {
		return "apiVersion: v1alpha1\nkind: CRICustomizationConfig\nname: spegel\ncontent: |\n" + indentFragment(content) + "\n"
	}
	for _, tc := range []struct {
		name, content string
		pass          bool
		credential    bool
	}{
		{"Spegel's setting", "[plugins.\"io.containerd.cri.v1.images\"]\n  discard_unpacked_layers = false", true, false},
		{"the same, dotted", "plugins.\"io.containerd.cri.v1.images\".discard_unpacked_layers = true", true, false},
		{"a string where a boolean stands", "[plugins.\"io.containerd.cri.v1.images\"]\n  discard_unpacked_layers = \"false\"", false, false},
		{"registry auth", "[plugins.\"io.containerd.cri.v1.images\".registry.configs.\"r.example\".auth]\n  username = \"u\"\n  password = \"p\"", false, true},
		{"an Authorization header", "[plugins.\"io.containerd.cri.v1.images\".registry.headers]\n  Authorization = [\"Bearer x\"]", false, true},
		{"a stream processor", "[stream_processors.\"x\"]\n  path = \"/bin/sh\"\n  args = [\"-c\", \"id\"]", false, false},
		{"an import", "imports = [\"/var/tmp/x.toml\"]", false, false},
		{"the version", "version = 2", false, false},
		{"the v2 name of the plugin", "[plugins.\"io.containerd.grpc.v1.cri\"]\n  discard_unpacked_layers = false", false, false},
		{"a comment", "[plugins.\"io.containerd.cri.v1.images\"]\n  discard_unpacked_layers = false # kept for spegel", false, false},
		{"not TOML", "[plugins\n  x = ", false, false},
		{"empty", "", false, false},
		{"an empty table", "[plugins]", false, false},
		{"an inline table", "plugins = {\"io.containerd.cri.v1.images\" = {discard_unpacked_layers = false}}", false, false},
		{"an array where a boolean stands", "[plugins.\"io.containerd.cri.v1.images\"]\n  discard_unpacked_layers = [false]", false, false},
		{"a number where a boolean stands", "[plugins.\"io.containerd.cri.v1.images\"]\n  discard_unpacked_layers = 0", false, false},
		{"the reviewed key beside another", "[plugins.\"io.containerd.cri.v1.images\"]\n  discard_unpacked_layers = false\n  snapshotter = \"native\"", false, false},
		{"longer than 4 KiB", "[plugins.\"io.containerd.cri.v1.images\"]\n  discard_unpacked_layers = false" + strings.Repeat(" ", 4100), false, false},
		{"just under 4 KiB", "[plugins.\"io.containerd.cri.v1.images\"]\n  discard_unpacked_layers = false" + strings.Repeat(" ", 3900), true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := CRIFragmentReviewed(tc.content); got != tc.pass {
				t.Errorf("the gate passes %v, want %v", got, tc.pass)
			}
			if tc.content == "" {
				return
			}
			_, refused := CheckDetailed(doc(tc.content))
			if tc.credential != (len(refused) != 0) {
				t.Errorf("the hub refuses %+v, want a refusal %v", refused, tc.credential)
			}
		})
	}
}

func indentFragment(s string) string {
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

// A CRI fragment that names a registry credential is refused when it is
// saved, as a secret field: containerd's registry auth (whole or as its
// fields, at any depth, in any case, dotted, inline or as a table), an
// Authorization header, an identity token; also where the text is not
// TOML. The refusal names the content and never its value. Keys that only
// contain such a word, and values that do, are the owner's.
func TestACRIFragmentWithRegistryCredentialsIsRefused(t *testing.T) {
	const images = "[plugins.\"io.containerd.cri.v1.images\"]\n  discard_unpacked_layers = false\n"
	for _, tc := range []struct {
		name, content string
		refused       bool
	}{
		{"an auth table", "[plugins.\"io.containerd.grpc.v1.cri\".registry.configs.\"r.example\".auth]\n  username = \"u\"\n  password = \"hunter2\"\n", true},
		{"an auth table without a password", "[plugins.\"io.containerd.grpc.v1.cri\".registry.configs.\"r.example\".auth]\n  username = \"u\"\n", true},
		{"the auth field", "[plugins.\"io.containerd.grpc.v1.cri\".registry.configs.\"r.example\"]\n  auth = \"dTpw\"\n", true},
		{"dotted", "plugins.\"io.containerd.grpc.v1.cri\".registry.configs.\"r.example\".auth.password = \"hunter2\"\n", true},
		{"inline", "[plugins.\"io.containerd.grpc.v1.cri\".registry.configs]\n  \"r.example\" = {auth = {username = \"u\", password = \"p\"}}\n", true},
		{"an identity token", "[plugins.\"io.containerd.grpc.v1.cri\".registry.configs.\"r.example\".auth]\n  identitytoken = \"abc\"\n", true},
		{"a quoted key", images + "  \"Password\" = \"p\"\n", true},
		{"upper case", images + "  PASSWORD = \"p\"\n", true},
		{"identity_token", images + "  identity_token = \"t\"\n", true},
		{"registrytoken", images + "  registrytoken = \"t\"\n", true},
		{"another header", "[plugins.\"io.containerd.cri.v1.images\".registry.headers]\n  Proxy-Authorization = [\"Basic x\"]\n", true},
		{"headers, dotted", "plugins.\"io.containerd.cri.v1.images\".registry.headers.X-Registry-Auth = [\"x\"]\n", true},
		{"headers outside a registry", images + "  [plugins.\"io.containerd.cri.v1.images\".x.headers]\n    a = \"b\"\n", false},
		{"a token", images + "  token = \"t\"\n", true},
		{"an Authorization header", "[plugins.\"io.containerd.cri.v1.images\".registry.headers]\n  Authorization = [\"Bearer x\"]\n", true},
		{"in an array of tables", "[[x]]\n  [x.y]\n    password = \"p\"\n", true},
		{"an escaped key", images + "  \"pass\\u0077ord\" = \"p\"\n", true},
		{"not TOML, headers", "[plugins\n  headers = 1\n", true},
		{"not TOML", "[plugins\n  password = \"p\"\n", true},
		{"not TOML, a table", "[a.auth]\n  x = = 1\n", true},
		{"Spegel's setting", images, false},
		{"a key that contains the word", images + "  auth_mode = \"none\"\n  tokens_dir = \"/x\"\n", false},
		{"a value that contains the word", images + "  snapshotter = \"password\"\n", false},
		{"a mirror named like a key", "[plugins.\"io.containerd.cri.v1.images\".registry.mirrors.\"auth.example\"]\n  endpoint = [\"https://m.example\"]\n", false},
		{"a mirror", "[plugins.\"io.containerd.cri.v1.images\".registry.mirrors.\"r.example\"]\n  endpoint = [\"https://m.example\"]\n", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := CRIFragmentHoldsCredentials(tc.content); got != tc.refused {
				t.Errorf("credentials %v, want %v", got, tc.refused)
			}
			text := "apiVersion: v1alpha1\nkind: CRICustomizationConfig\nname: c\ncontent: |\n" + indentFragment(tc.content) + "\n"
			_, refused := Check(text)
			got := strings.Join(parts(refused), "|")
			want := ""
			if tc.refused {
				want = "4 content secretField"
			}
			if got != want {
				t.Errorf("refused %q, want %q", got, want)
			}
			if strings.Contains(fmt.Sprint(refused), "hunter2") {
				t.Errorf("the refusal shows the value: %+v", refused)
			}
		})
	}
	// The same words in another document's free text are the owner's.
	if _, refused := CheckDetailed("apiVersion: v1alpha1\nkind: EtcFileConfig\nname: a.toml\ncontents: |\n  [a.auth]\n  password = \"p\"\n"); len(refused) != 0 {
		t.Errorf("another document's text refused: %+v", refused)
	}
}
