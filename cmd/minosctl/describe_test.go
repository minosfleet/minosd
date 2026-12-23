package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/siderolabs/talos/pkg/machinery/config"
	"github.com/siderolabs/talos/pkg/machinery/config/generate/secrets"
	yaml4 "go.yaml.in/yaml/v4"
)

const exampleDescription = "../../internal/describe/testdata/example/cluster.yaml"

// A bundle file as talosctl gen secrets writes it, drawn for the test.
func bundleFile(t *testing.T) string {
	t.Helper()
	b, err := secrets.NewBundle(secrets.NewFixedClock(time.Date(2026, 12, 18, 0, 0, 0, 0, time.UTC)), config.TalosVersion1_14)
	if err != nil {
		t.Fatal(err)
	}
	data, err := yaml4.Marshal(b)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "secrets.yaml")
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestDescribeRenderWritesEachMachineAndItsPatches(t *testing.T) {
	out, patches := filepath.Join(t.TempDir(), "out"), filepath.Join(t.TempDir(), "patches")
	code, stdout, stderr := minosctl("describe", "render", "-f", exampleDescription, "--out", out, "--secrets", bundleFile(t), "--patches", patches)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	for _, m := range []string{"cp-1", "w-1", "w-2"} {
		if !strings.Contains(stdout, "  "+m+".yaml") {
			t.Errorf("stdout names no %s: %s", m, stdout)
		}
		st, err := os.Stat(filepath.Join(out, m+".yaml"))
		if err != nil {
			t.Fatal(err)
		}
		if st.Mode().Perm() != 0o600 {
			t.Errorf("%s.yaml is %v: it holds the cluster's keys", m, st.Mode().Perm())
		}
	}
	sums, err := os.ReadFile(filepath.Join(out, "sha256sums"))
	if err != nil || strings.Count(string(sums), "\n") != 3 {
		t.Errorf("sha256sums: %q %v", sums, err)
	}
	entries, err := os.ReadDir(filepath.Join(patches, "w-1"))
	if err != nil || len(entries) != 1 || entries[0].Name() != "001-settings.yaml" {
		t.Errorf("w-1's patches: %v %v", entries, err)
	}
}

func TestDescribeRefusesWithoutTheBundleAndWritesNothing(t *testing.T) {
	out := filepath.Join(t.TempDir(), "out")
	code, _, stderr := minosctl("describe", "render", "-f", exampleDescription, "--out", out, "--secrets", filepath.Join(t.TempDir(), "none.yaml"))
	if code != 1 || !strings.Contains(stderr, "the secrets bundle") {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	if _, err := os.Stat(out); !os.IsNotExist(err) {
		t.Errorf("something was written: %v", err)
	}
	if code, _, _ := minosctl("describe", "render", "-f", exampleDescription); code != 2 {
		t.Errorf("no --out: exit %d, want 2", code)
	}
}

// The base, the output and the patches are three directories: a render
// into its own imported base would overwrite what it reads.
func TestDescribeRefusesOneDirectoryTwice(t *testing.T) {
	dir := t.TempDir()
	if err := os.Symlink(dir, filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"--out", dir, "--base", dir + "/."},
		{"--out", dir, "--patches", dir},
		{"--out", filepath.Join(dir, "o"), "--base", dir, "--patches", dir},
		{"--out", dir, "--base", filepath.Join(dir, "link")},
		{"--out", "../../internal/describe/testdata/example"},
	} {
		code, _, stderr := minosctl(append([]string{"describe", "render", "-f", exampleDescription, "--secrets", bundleFile(t)}, args...)...)
		if code != 2 || !strings.Contains(stderr, "are different directories") {
			t.Errorf("%v: exit %d: %s", args, code, stderr)
		}
	}
}

func TestDescribeValidateSaysWhatIsRefused(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "p.yaml"), []byte("cluster:\n  secretboxEncryptionSecret: c2VjcmV0LXZhbHVlLW5vdC1zaG93bg\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	desc := "apiVersion: minosd.io/v1alpha1\nkind: Cluster\nmetadata: {name: c}\nspec:\n  endpoint: https://10.0.0.1:6443\n  versions: {talos: v1.14.7, kubernetes: v1.36.3, contract: v1.14}\n  base: generated\n  machines:\n    - name: m\n      match: {hostname: m}\n      role: worker\n  layers:\n    - to: all\n      file: p.yaml\n"
	if err := os.WriteFile(filepath.Join(dir, "cluster.yaml"), []byte(desc), 0o600); err != nil {
		t.Fatal(err)
	}
	code, _, stderr := minosctl("describe", "validate", "-f", filepath.Join(dir, "cluster.yaml"))
	if code != 1 || !strings.Contains(stderr, "cluster.secretboxEncryptionSecret: refused") || strings.Contains(stderr, "c2VjcmV0") {
		t.Errorf("exit %d: %s", code, stderr)
	}
	if code, stdout, stderr := minosctl("describe", "validate", "-f", exampleDescription); code != 0 || !strings.Contains(stdout, "example: valid, 3 machines, 4 layers") {
		t.Errorf("the example: exit %d %s %s", code, stdout, stderr)
	}
}

// A person who asks a describe command how it is used did not use it
// wrong: -h exits 0, as that of every other command.
func TestDescribeHelpExitsZero(t *testing.T) {
	for _, cmd := range []string{"validate", "render", "plan", "push", "pull", "delete"} {
		if code, _, errOut := minosctl("describe", cmd, "-h"); code != 0 || !strings.Contains(errOut, "minosctl describe "+cmd) {
			t.Errorf("describe %s -h: exit %d %s", cmd, code, errOut)
		}
	}
}
