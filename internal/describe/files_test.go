package describe

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	yaml4 "go.yaml.in/yaml/v4"
)

// A directory that exists readable by others, a file there of mode 0644
// and a symbolic link at a machine's name: the render leaves a directory
// and files only the owner reads, does not write through the link, and
// names the file it did not write.
func TestTheRenderedFilesAreTheOwnersAlone(t *testing.T) {
	rs, err := Render(example(t, nil), Inputs{Bundle: bundle(t)})
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(t.TempDir(), "out")
	outside := filepath.Join(t.TempDir(), "elsewhere.yaml")
	if err := os.WriteFile(outside, []byte("kept\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "cp-1.yaml"), []byte("old\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "gone.yaml"), []byte("old\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(dir, "w-1.yaml")); err != nil {
		t.Fatal(err)
	}
	others, err := WriteConfigs(dir, rs)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(others, []string{"gone.yaml"}) {
		t.Errorf("others %v, want gone.yaml", others)
	}
	if st, _ := os.Stat(dir); st.Mode().Perm() != 0o700 {
		t.Errorf("the directory is %v", st.Mode().Perm())
	}
	for _, name := range []string{"cp-1.yaml", "w-1.yaml", "w-2.yaml", "sha256sums"} {
		st, err := os.Lstat(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		if !st.Mode().IsRegular() || st.Mode().Perm() != 0o600 {
			t.Errorf("%s is %v", name, st.Mode())
		}
	}
	if b, _ := os.ReadFile(outside); string(b) != "kept\n" {
		t.Error("the render wrote through the link")
	}
	sums, _ := os.ReadFile(filepath.Join(dir, "sha256sums"))
	if !strings.Contains(string(sums), byName(t, rs, "w-2").Digest+"  w-2.yaml\n") {
		t.Errorf("sha256sums: %s", sums)
	}
}

// A second render's patches replace the first's: a step that is gone
// leaves no file.
func TestPatchesOfAnEarlierRunAreRemoved(t *testing.T) {
	rs, err := Render(example(t, nil), Inputs{Bundle: bundle(t)})
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "w-2"), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"009-machine-old.yaml", "notes.txt"} {
		if err := os.WriteFile(filepath.Join(dir, "w-2", name), []byte("x\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := WriteSteps(dir, rs); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(filepath.Join(dir, "w-2"))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	if !slices.Equal(names, []string{"001-settings.yaml", "notes.txt"}) {
		t.Errorf("w-2's directory: %v", names)
	}
}

func TestABundleIsReadOnceAndChecked(t *testing.T) {
	data, err := yaml4.Marshal(bundle(t))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ParseBundle(data, "v1.14"); err != nil {
		t.Fatal(err)
	}
	// A bundle without its cluster part is refused, and nothing of its
	// text is said.
	text := string(data)
	i := strings.Index(text, "cluster:")
	j := strings.Index(text, "secrets:")
	if i < 0 || j < 0 {
		t.Fatalf("the bundle's form: %.200s", text)
	}
	broken := text[:i] + text[j:]
	if i > j {
		broken = text[:i]
	}
	_, err = ParseBundle([]byte(broken), "v1.14")
	if err == nil || strings.Contains(err.Error(), "BEGIN") {
		t.Errorf("an incomplete bundle: %v", err)
	}
	if _, err := ParseBundle([]byte("- not a bundle"), "v1.14"); err == nil || strings.Contains(err.Error(), "not a bundle") {
		t.Errorf("not a bundle: %v", err)
	}
}

// A machine's own configuration, which a kept value is taken from, is
// refused when it is another machine's: the role, the cluster and the
// endpoint must be the description's.
func TestAnotherMachinesConfigurationGivesNoKeptValue(t *testing.T) {
	rs, err := Render(example(t, nil), Inputs{Bundle: bundle(t)})
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	// Swapped: cp-1's file holds w-1's base, and the other way round.
	for _, x := range [][2]string{{"cp-1", "w-1"}, {"w-1", "cp-1"}, {"w-2", "w-2"}} {
		if err := os.WriteFile(filepath.Join(dir, x[0]+".yaml"), byName(t, rs, x[1]).Base, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	d := example(t, nil)
	d.Layers = append(d.Layers, Layer{To: Target{All: true}, Text: "machine:\n  registries:\n    config:\n      registry.example.com:\n        auth:\n          password: !kept\n"})
	b := bundle(t)
	_, err = Render(d, Inputs{Bundle: b, BaseDir: dir})
	if err == nil || !strings.Contains(err.Error(), "cp-1.yaml: it is a worker's configuration, and the description says controlplane") {
		t.Errorf("swapped bases: %v", err)
	}
	d.Name = "another"
	if err := os.WriteFile(filepath.Join(dir, "cp-1.yaml"), byName(t, rs, "cp-1").Base, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err = Render(d, Inputs{Bundle: b, BaseDir: dir}); err == nil || !strings.Contains(err.Error(), `of the cluster "example", and the description is of "another"`) {
		t.Errorf("another cluster: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "w-2.yaml"), []byte("version: v1alpha1\nmachine: {token: x}\nsurprise: 1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	d.Name = "example"
	if _, err = Render(d, Inputs{Bundle: b, BaseDir: dir}); err == nil || strings.Contains(err.Error(), "surprise") {
		t.Errorf("a base Talos cannot load is said without its text: %v", err)
	}
}

func TestAFileOfTheDescriptionStaysInsideItsDirectory(t *testing.T) {
	dir := t.TempDir()
	outside := filepath.Join(t.TempDir(), "p.yaml")
	if err := os.WriteFile(outside, []byte("machine: {sysctls: {a: \"1\"}}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(dir, "p.yaml")); err != nil {
		t.Fatal(err)
	}
	text := "apiVersion: minosd.io/v1alpha1\nkind: Cluster\nmetadata: {name: c}\nspec:\n  endpoint: https://10.0.0.1:6443\n  versions: {talos: v1.14.7, kubernetes: v1.36.3, contract: v1.14}\n  base: generated\n  machines:\n    - name: m\n      match: {hostname: m}\n      role: worker\n  layers:\n    - to: all\n      file: p.yaml\n"
	if _, err := Parse([]byte(text), dir, nil); err == nil || !strings.Contains(err.Error(), "p.yaml") {
		t.Errorf("a layer linked out of the directory: %v", err)
	}
	if _, err := Parse([]byte(text+"---\nkind: Other\n"), dir, nil); err == nil || !strings.Contains(err.Error(), "one YAML document") {
		t.Errorf("a second document: %v", err)
	}
}
