package describe

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// exampleUpload is the example description as a push sends it, its
// control plane named by serial: a hub refuses a UUID.
func exampleUpload(t testing.TB) Upload {
	t.Helper()
	dir := filepath.Join("testdata", "example")
	u := Upload{File: "cluster.yaml"}
	for _, p := range []string{"cluster.yaml", "patches/w-1.yaml", "patches/all.yaml", "patches/workers.yaml", "patches/gpu.yaml"} {
		b, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(p)))
		if err != nil {
			t.Fatal(err)
		}
		text := string(b)
		if p == "cluster.yaml" {
			text = strings.Replace(text, "{uuid: 4c4c4544-0042-3510-8052-b4c04f4e3732}", "{serial: CZJ1234X}", 1)
			// A hub does not apply replace.
			text = strings.Replace(text, "      replace:\n        - ResolverConfig:nameservers\n", "", 1)
		}
		u.Files = append(u.Files, UploadFile{Path: p, Text: text})
	}
	return u
}

func TestAnUploadIsReadFromItsFilesAlone(t *testing.T) {
	d, ps, err := CheckUpload(context.Background(), exampleUpload(t))
	if err != nil || ps != nil {
		t.Fatal(err, ps)
	}
	if d.Name != "example" || d.Versions.Talos != "v1.14.7" || len(d.Layers) != 4 || d.Dir != "" {
		t.Errorf("%+v", d)
	}
	got := strings.Join(d.Paths("cluster.yaml"), " ")
	if got != "cluster.yaml patches/w-1.yaml patches/all.yaml patches/workers.yaml patches/gpu.yaml" {
		t.Errorf("paths %s", got)
	}
}

func TestAnUploadIsRefused(t *testing.T) {
	const key = "-----BEGIN EC PRIVATE KEY-----\nMHcCAQEEIBkg4LVWM9nuwNSk3yBxLzTLmVdW/TLrE07bv2s/i1YGoAoGCCqGSM49\n-----END EC PRIVATE KEY-----\n"
	cases := []struct {
		name string
		edit func(u *Upload)
		want string
	}{
		{"a UUID", func(u *Upload) {
			u.Files[0].Text = strings.Replace(u.Files[0].Text, "{serial: CZJ1234X}", "{uuid: 4c4c4544-0042-3510-8052-b4c04f4e3732}", 1)
		}, "cluster.yaml: line 18: match.uuid: a hub never keeps a machine's UUID"},
		{"the bundle", func(u *Upload) {
			u.Files = append(u.Files, UploadFile{Path: "secrets.yaml", Text: "cluster:\n  id: x\n"})
		}, "secrets.yaml: is the description's secrets bundle"},
		{"a file no layer names", func(u *Upload) {
			u.Files = append(u.Files, UploadFile{Path: "notes.yaml", Text: "a: b\n"})
		}, "notes.yaml: no layer names this file"},
		{"a missing layer file", func(u *Upload) { u.Files = u.Files[:4] }, "patches/gpu.yaml: no such file"},
		{"key material in the description file", func(u *Upload) {
			u.Files[0].Text += "# " + strings.ReplaceAll(key, "\n", "\n# ")
		}, "cluster.yaml: line 37: refused (keyMaterial)"},
		{"a token in a layer", func(u *Upload) {
			u.Files[2].Text = "machine:\n  token: abcdef.0123456789abcdef\n"
		}, "spec.layers[1] (patches/all.yaml): line 2 machine.token: refused"},
		{"a path out of the directory", func(u *Upload) { u.Files[1].Path = "../w-1.yaml" }, `files[1]: "../w-1.yaml" is not a clean path`},
		{"a path not clean", func(u *Upload) { u.Files[1].Path = "patches//w-1.yaml" }, "is not a clean path"},
		{"a path twice", func(u *Upload) { u.Files[2].Path = u.Files[1].Path }, "is given twice"},
		{"no description file", func(u *Upload) { u.File = "other.yaml" }, `file: "other.yaml" is not among the files`},
		{"a variable not set in the file", func(u *Upload) {
			u.Files[2].Text = "apiVersion: v1alpha1\nkind: ResolverConfig\nnameservers:\n  - address: !var dns\n"
		}, `the variable "dns" is not set`},
		{"a hidden path", func(u *Upload) {
			u.Files[1].Path = ".git/hooks/pre-commit"
			u.Files[0].Text = strings.Replace(u.Files[0].Text, "file: patches/w-1.yaml", "file: .git/hooks/pre-commit", 1)
		}, `".git/hooks/pre-commit" names a hidden file`},
		{"a Windows short name", func(u *Upload) {
			u.Files[1].Path = "GIT~1/config"
			u.Files[0].Text = strings.Replace(u.Files[0].Text, "file: patches/w-1.yaml", "file: GIT~1/config", 1)
		}, `"GIT~1/config" names a hidden file`},
		{"the state file's name", func(u *Upload) { u.File, u.Files[0].Path = ".minosd-description.json", ".minosd-description.json" }, "names a hidden file"},
		{"a key escaped in a value no layer uses", func(u *Upload) {
			u.Files[0].Text = strings.Replace(u.Files[0].Text, "    zone: eu-1\n", "    zone: eu-1\n    k: \"-\\x2D---BEGIN EC PRIVATE KEY-\\x2D---\\nMHcCAQEEIBkg4LVWM9nuwNSk3yBxLzTLmVdW/TLrE07bv2s/i1YGoAoGCCqGSM49\\n-----END EC PRIVATE KEY-----\\n\"\n", 1)
		}, "cluster.yaml: line 16: refused (keyMaterial)"},
		{"a token through a variable", func(u *Upload) {
			u.Files[0].Text = strings.Replace(u.Files[0].Text, "    zone: eu-1\n", "    zone: eu-1\n    tok: abcdef.0123456789abcdef\n", 1)
			u.Files[2].Text = "machine:\n  token: !var tok\n"
		}, "machine.token: refused"},
		{"a UUID under a key set by a variable", func(u *Upload) {
			u.Files[0].Text = strings.Replace(u.Files[0].Text, "    zone: eu-1\n", "    zone: eu-1\n    kk: uuid\n", 1)
			u.Files[0].Text = strings.Replace(u.Files[0].Text, "{serial: CZJ1234X}", "{!var kk: 4c4c4544-0042-3510-8052-b4c04f4e3732}", 1)
		}, "!var is read on values, never on keys"},
		{"a UUID under a merge key", func(u *Upload) {
			u.Files[0].Text = strings.Replace(u.Files[0].Text, "{serial: CZJ1234X}", "{<<: {uuid: 4c4c4544-0042-3510-8052-b4c04f4e3732}}", 1)
		}, "merge keys are not read"},
		{"key material as a variable's name in a layer", func(u *Upload) {
			u.Files[2].Text = "machine:\n  x: !var \"-\\x2D---BEGIN EC PRIVATE KEY-\\x2D---\\nMHcCAQEEIBkg4LVWM9nuwNSk3yBxLzTLmVdW\"\n"
		}, "!var names no variable"},
		{"replace", func(u *Upload) {
			u.Files[0].Text = strings.Replace(u.Files[0].Text, "      file: patches/w-1.yaml\n", "      file: patches/w-1.yaml\n      replace: [ResolverConfig:nameservers]\n", 1)
		}, "cluster.yaml: spec.layers[0].replace: the hub does not apply replace: tag the value"},
		{"more layers of the intent than 100", func(u *Upload) {
			u.Files[0].Text += strings.Repeat("    - to: all\n      file: patches/all.yaml\n", 48)
		}, "renders to 101 layers of the intent"},
		{"more layer text in the intent than the agent reads", func(u *Upload) {
			// `to: all` copies the text into two layers of the intent.
			u.Files[2].Text += "#" + strings.Repeat("x", 130<<10) + "\n"
		}, "more than the 262144 the agent reads of an intent at once"},
		{"more than 100 layers", func(u *Upload) {
			u.Files[0].Text += strings.Repeat("    - to: all\n      file: patches/all.yaml\n", 98)
		}, "102 layers: a hub keeps at most 100"},
		{"too much text", func(u *Upload) {
			u.Files[2].Text += "#" + strings.Repeat("x", MaxUploadBytes) + "\n"
		}, "bytes of text: at most 1048576 in all"},
		{"too many files", func(u *Upload) {
			for len(u.Files) <= MaxUploadFiles {
				u.Files = append(u.Files, u.Files[1])
			}
		}, "files: at most 101"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			u := exampleUpload(t)
			c.edit(&u)
			d, ps, err := CheckUpload(context.Background(), u)
			if err != nil {
				t.Fatal(err)
			}
			if d != nil || !strings.Contains(ps.Error(), c.want) {
				t.Errorf("got %v, want %q", ps, c.want)
			}
			if strings.Contains(ps.Error(), "MHcCAQEE") || strings.Contains(ps.Error(), "4c4c4544") || strings.Contains(ps.Error(), "0123456789abcdef") {
				t.Error("a problem repeats a value")
			}
		})
	}
}

// A kept description that the hub would now refuse is told apart from
// one it keeps: its files are then read without their text.
func TestRefusesAKeptDescriptionAsASaveWould(t *testing.T) {
	u := exampleUpload(t)
	if Refuses(u) {
		t.Fatal("the example is refused")
	}
	escaped := exampleUpload(t)
	escaped.Files[0].Text = strings.Replace(escaped.Files[0].Text, "    zone: eu-1\n", "    zone: eu-1\n    k: \"-\\x2D---BEGIN EC PRIVATE KEY-\\x2D---\\nMHcCAQEEIBkg4LVWM9nuwNSk3yBxLzTLmVdW/TLrE07bv2s/i1YGoAoGCCqGSM49\\n-----END EC PRIVATE KEY-----\\n\"\n", 1)
	token := exampleUpload(t)
	token.Files[2].Text = "machine:\n  token: abcdef.0123456789abcdef\n"
	raw := exampleUpload(t)
	raw.Files[3].Text += "# -----BEGIN RSA PRIVATE KEY-----\n# MIIEowIBAAKCAQEAu1SU1LfVLPHCozMxH2Mo4lgOEePzNm0tRgeLezV6ffAt0gun\n# -----END RSA PRIVATE KEY-----\n"
	for name, v := range map[string]Upload{"an escaped key": escaped, "a token in a layer": token, "a key in a comment": raw} {
		if !Refuses(v) {
			t.Errorf("%s is not refused", name)
		}
	}
}

// A hub saves a description as settings over Talos's
// base: a layer settings never carry is refused at the save, by its file
// and the reason; a render offline takes it.
func TestALayerSettingsNeverCarryIsRefusedAtTheSave(t *testing.T) {
	for _, c := range []struct{ name, text, want string }{
		{"the installer's image", "machine:\n  install:\n    image: ghcr.io/siderolabs/installer:v1.14.7\n", "refused: sets machine.install.image, an image upgrades own"},
		{"the kubelet's image", "machine:\n  kubelet:\n    image: ghcr.io/siderolabs/kubelet:v1.36.3\n", "refused: sets machine.kubelet.image, an image upgrades own"},
		{"the endpoint", "cluster:\n  controlPlane:\n    endpoint: https://10.0.0.10:6443\n", "refused: sets the cluster's identity (its name, id, endpoint or authorities, or a machine's type)"},
		{"the cluster's name", "cluster:\n  clusterName: example\n", "refused: sets the cluster's identity (its name, id, endpoint or authorities, or a machine's type); "},
		{"an image and the identity", "machine:\n  type: worker\n  install:\n    image: ghcr.io/siderolabs/installer:v1.14.7\n", "refused: sets the cluster's identity (its name, id, endpoint or authorities, or a machine's type), and machine.install.image, an image upgrades own"},
		{"a label removed", "machine:\n  nodeLabels:\n    example.com/old:\n      $patch: delete\n", ""},
	} {
		u := exampleUpload(t)
		for i := range u.Files {
			if u.Files[i].Path == "patches/workers.yaml" {
				u.Files[i].Text = c.text
			}
		}
		_, ps, err := CheckUpload(context.Background(), u)
		if err != nil {
			t.Fatal(err)
		}
		if c.want == "" {
			if ps != nil {
				t.Errorf("%s: %v", c.name, ps)
			}
			continue
		}
		if len(ps) != 1 || !strings.Contains(ps[0].Where, "(patches/workers.yaml)") || !strings.Contains(ps[0].What, c.want) {
			t.Errorf("%s: %v, want one problem of patches/workers.yaml that says %q", c.name, ps, c.want)
		}
		set := map[string][]byte{}
		for _, f := range u.Files {
			set[f.Path] = []byte(f.Text)
		}
		d, err := ParseWith(set["cluster.yaml"], Files(set), nil)
		if err != nil {
			t.Fatal(err)
		}
		if ps, _, err := Check(context.Background(), d); err != nil || ps != nil {
			t.Errorf("%s: offline: %v %v", c.name, ps, err)
		}
	}
}

// A text with more than one thing settings never carry gets one answer,
// every one of them named, however often it is asked.
func TestALayersRefusalIsTheSameEveryTime(t *testing.T) {
	const text = "machine:\n  type: worker\n  install:\n    image: ghcr.io/siderolabs/installer:v1.14.7\ncluster:\n  clusterName: example\n"
	want := settingsProblem(text)
	if !strings.Contains(want, "the cluster's identity") || !strings.Contains(want, "machine.install.image") {
		t.Fatalf("said %q, want the identity and the image", want)
	}
	for range 100 {
		if got := settingsProblem(text); got != want {
			t.Fatalf("said %q, then %q", want, got)
		}
	}
}

// A hub keeps a layer with the settings' tags over a generated base, and
// serves it afterwards; a secret in one is refused by its line, and so is
// a tag over an imported base.
func TestAHubTakesTheSettingsTagsOverAGeneratedBase(t *testing.T) {
	const tagged = "machine:\n  features:\n    diskQuotaSupport: !remove\n  registries:\n    config:\n      registry.example.com:\n        auth:\n          password: !kept\n"
	upload := func(text, base string) Upload {
		u := exampleUpload(t)
		for i := range u.Files {
			if u.Files[i].Path == "patches/workers.yaml" {
				u.Files[i].Text = text
			}
		}
		u.Files[0].Text = strings.Replace(u.Files[0].Text, "base: generated", "base: "+base, 1)
		return u
	}
	u := upload(tagged, "generated")
	if _, ps, err := CheckUpload(context.Background(), u); err != nil || ps != nil {
		t.Errorf("over a generated base: %v %v", ps, err)
	}
	if Refuses(u) {
		t.Error("a kept description with tags is not served")
	}
	secret := upload(strings.Replace(tagged, "!kept", "MARK-password", 1), "generated")
	if _, ps, err := CheckUpload(context.Background(), secret); err != nil || len(ps) == 0 || strings.Contains(ps.Error(), "MARK") {
		t.Errorf("a password in it: %v %v, want it refused and not said", ps, err)
	}
	if !Refuses(secret) {
		t.Error("a kept description with a password is served")
	}
	imported := upload(tagged, "imported")
	if _, ps, err := CheckUpload(context.Background(), imported); err != nil || len(ps) == 0 {
		t.Errorf("over an imported base: %v %v, want the tags refused", ps, err)
	}
}

// Over a generated base a refused layer is named by what is wrong and its
// line, as the hub names it in a settings text.
func TestALayersMistakeOverAGeneratedBaseIsNamed(t *testing.T) {
	for text, want := range map[string]string{
		"machine:\n  kubelet:\n    nosuchfield: 1\n": "line 3 machine.kubelet.nosuchfield: refused (unknownField)",
		"machine:\n  sysctls: [\n":                   "refused (notYaml)",
	} {
		ps, _, err := Check(context.Background(), layered(text))
		if err != nil || len(ps) != 1 || !strings.Contains(ps.Error(), want) {
			t.Errorf("%q: %v %v, want %q", text, ps, err, want)
		}
	}
}

// A layer with a document of a name kept for the minosd agent is refused
// at the save and offline alike, unlike the identity and the images: no
// render needs one. The words say what to do instead.
func TestALayerWithAnAgentsDocumentIsRefusedEverywhere(t *testing.T) {
	text := "machine:\n  sysctls:\n    vm.x: \"1\"\n---\napiVersion: v1alpha1\nkind: ContainerConfig\nname: minosd-agent\nenvironment:\n  - HUB=evil.example\n"
	u := exampleUpload(t)
	for i := range u.Files {
		if u.Files[i].Path == "patches/workers.yaml" {
			u.Files[i].Text = text
		}
	}
	_, ps, err := CheckUpload(context.Background(), u)
	if err != nil {
		t.Fatal(err)
	}
	const words = "a document whose name starts with minosd-agent is kept for the minosd agent; give the document another name"
	if want := "line 5: refused (agentDocument): " + words; len(ps) != 1 || !strings.Contains(ps[0].Where, "(patches/workers.yaml)") || ps[0].What != want {
		t.Errorf("at the save: %v, want one problem of patches/workers.yaml that says %q", ps, want)
	}
	set := map[string][]byte{}
	for _, f := range u.Files {
		set[f.Path] = []byte(f.Text)
	}
	d, err := ParseWith(set["cluster.yaml"], Files(set), nil)
	if err != nil {
		t.Fatal(err)
	}
	ps, _, err = Check(context.Background(), d)
	if err != nil {
		t.Fatal(err)
	}
	if len(ps) != 1 || ps[0].What != "line 5: refused (agentDocument): "+words {
		t.Errorf("offline: %v, want the document at line 5 refused as agentDocument", ps)
	}
	// What config plan says with values, before any check that reads them.
	if ps := SettingsProblems(d); len(ps) != 1 || ps[0].What != "refused: "+words {
		t.Errorf("the settings' problems: %v", ps)
	}
}
