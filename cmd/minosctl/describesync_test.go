package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// describedCopy copies the example description to a directory of its own,
// its control plane named by serial (a hub refuses a UUID) unless uuid.
func describedCopy(t *testing.T, uuid bool) string {
	t.Helper()
	from := filepath.Dir(exampleDescription)
	dir := filepath.Join(t.TempDir(), "described")
	if err := os.CopyFS(dir, os.DirFS(from)); err != nil {
		t.Fatal(err)
	}
	if !uuid {
		f := filepath.Join(dir, "cluster.yaml")
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(f, []byte(strings.Replace(string(b), "{uuid: 4c4c4544-0042-3510-8052-b4c04f4e3732}", "{serial: CZJ1234X}", 1)), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestDescribePushPullAndPlan(t *testing.T) {
	url, ca, clusterID, _ := intentHub(t)
	hubArgs := []string{"--cluster-id", clusterID, "--hub-url", url, "--hub-ca-file", ca, "--token-file", tokenFile(t, goodToken, 0o600)}
	run := func(args ...string) (int, string, string) {
		return minosctl(append(args, hubArgs...)...)
	}
	a := describedCopy(t, false)
	fileA := filepath.Join(a, "cluster.yaml")

	code, out, errOut := run("describe", "push", "-f", fileA)
	if code != 0 || !strings.Contains(out, "example: saved as version 1, 5 files") {
		t.Fatalf("push: %d\n%s\n%s", code, out, errOut)
	}
	if _, err := os.Stat(filepath.Join(a, pulledFile)); err != nil {
		t.Fatal(err)
	}
	if code, out, errOut = run("describe", "push", "-f", fileA); code != 0 || !strings.Contains(out, "unchanged, version 1") {
		t.Errorf("the same push: %d\n%s\n%s", code, out, errOut)
	}
	if code, out, errOut = run("describe", "plan", "-f", fileA, "--detailed-exitcode"); code != 0 || !strings.Contains(out, "files: as the hub keeps them, version 1") {
		t.Errorf("plan, nothing changed: %d\n%s\n%s", code, out, errOut)
	}

	// Pulled elsewhere: the same bytes, the bundle's file not among them.
	b := filepath.Join(t.TempDir(), "pulled")
	if code, out, errOut = run("describe", "pull", "--out", b); code != 0 || !strings.Contains(out, "example: version 1, 5 files") {
		t.Fatalf("pull: %d\n%s\n%s", code, out, errOut)
	}
	for _, p := range []string{"cluster.yaml", "patches/all.yaml", "patches/gpu.yaml", "patches/w-1.yaml", "patches/workers.yaml"} {
		want, _ := os.ReadFile(filepath.Join(a, p))
		got, err := os.ReadFile(filepath.Join(b, p))
		if err != nil || string(got) != string(want) {
			t.Errorf("%s pulled: %v\n%s", p, err, got)
		}
	}

	// A change in A: plan says it, push saves it.
	all := filepath.Join(a, "patches", "all.yaml")
	if err := os.WriteFile(all, []byte("apiVersion: v1alpha1\nkind: ResolverConfig\nnameservers:\n  - address: 10.9.0.3\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if code, out, errOut = run("describe", "plan", "-f", fileA, "--detailed-exitcode"); code != 2 || !strings.Contains(out, "files: patches/all.yaml: changed") {
		t.Errorf("plan, a change: %d\n%s\n%s", code, out, errOut)
	}
	if code, out, _ = run("describe", "plan", "-f", fileA); code != 0 {
		t.Errorf("plan without --detailed-exitcode: %d\n%s", code, out)
	}
	if code, out, errOut = run("describe", "push", "-f", fileA); code != 0 || !strings.Contains(out, "saved as version 2") {
		t.Fatalf("push of the change: %d\n%s\n%s", code, out, errOut)
	}

	// B was pulled at version 1: its push is refused, --force replaces.
	fileB := filepath.Join(b, "cluster.yaml")
	if code, _, errOut = run("describe", "push", "-f", fileB); code != 1 || !strings.Contains(errOut, "changed since your pull (version 1 here)") {
		t.Errorf("a stale push: %d\n%s", code, errOut)
	}
	if code, out, errOut = run("describe", "push", "-f", fileB, "--force"); code != 0 || !strings.Contains(out, "saved as version 3") {
		t.Errorf("a forced push: %d\n%s\n%s", code, out, errOut)
	}

	// A directory that never pulled: refused while the hub has one.
	c := describedCopy(t, false)
	if code, _, errOut = run("describe", "push", "-f", filepath.Join(c, "cluster.yaml")); code != 1 || !strings.Contains(errOut, "was not pulled here") {
		t.Errorf("a push over an unpulled description: %d\n%s", code, errOut)
	}

	// What only the hub refuses comes back whole, and nothing is saved.
	u := describedCopy(t, true)
	if code, _, errOut = run("describe", "push", "-f", filepath.Join(u, "cluster.yaml"), "--force"); code != 1 || !strings.Contains(errOut, "a hub never keeps a machine's UUID") {
		t.Errorf("a UUID: %d\n%s", code, errOut)
	}
	if code, out, _ = run("describe", "plan", "-f", fileB); !strings.Contains(out, "files: as the hub keeps them, version 3") {
		t.Errorf("after the refusal: %d\n%s", code, out)
	}
}
