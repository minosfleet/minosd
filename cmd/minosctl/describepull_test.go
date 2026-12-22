package main

import (
	"encoding/pem"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// pullHub answers reads of cluster cl-1 and its description, the
// description as last set: a hub whose description changes between pulls.
func pullHub(t *testing.T) (pull func(out string, extra ...string) (int, string, string), set func(files string)) {
	t.Helper()
	var mu sync.Mutex
	description := describedJSON(`[]`)
	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1alpha1/clusters/cl-1/description":
			mu.Lock()
			_, _ = w.Write([]byte(description))
			mu.Unlock()
		case "/api/v1alpha1/clusters/cl-1":
			_, _ = w.Write([]byte(`{"id":"cl-1","name":"example","etag":"e","createdAt":"2026-12-18T00:00:00Z","attachment":{"state":"connected","mode":"observe"}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(ts.Close)
	ca := filepath.Join(t.TempDir(), "hub-ca.pem")
	if err := os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: ts.Certificate().Raw}), 0o600); err != nil {
		t.Fatal(err)
	}
	token := tokenFile(t, goodToken, 0o600)
	pull = func(out string, extra ...string) (int, string, string) {
		return minosctl(append([]string{"describe", "pull", "--cluster-id", "cl-1", "--out", out, "--hub-url", ts.URL, "--hub-ca-file", ca, "--token-file", token}, extra...)...)
	}
	set = func(files string) {
		mu.Lock()
		description = describedJSON(files)
		mu.Unlock()
	}
	return pull, set
}

func readText(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func writeText(t *testing.T, p, text string) {
	t.Helper()
	if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

const (
	pulledV1 = `[{"path":"cluster.yaml","text":"kind: Cluster\n"},{"path":"patches/a.yaml","text":"a: 1\n"},{"path":"patches/b.yaml","text":"b: 1\n"}]`
	pulledV2 = `[{"path":"cluster.yaml","text":"kind: Cluster\nv: 2\n"},{"path":"patches/a.yaml","text":"a: 2\n"}]`
)

// A second pull over a file edited since the first is refused and writes
// nothing; --force replaces it.
func TestDescribePullKeepsAnEditedFile(t *testing.T) {
	pull, set := pullHub(t)
	out := filepath.Join(t.TempDir(), "d")
	set(pulledV1)
	if code, _, errOut := pull(out); code != 0 {
		t.Fatalf("first pull: %d %s", code, errOut)
	}
	a := filepath.Join(out, "patches", "a.yaml")
	writeText(t, a, "a: mine\n")
	set(pulledV2)
	code, _, errOut := pull(out)
	if code != 1 || !strings.Contains(errOut, "patches/a.yaml: edited since the last pull") || !strings.Contains(errOut, "nothing written") || !strings.Contains(errOut, "--force") {
		t.Fatalf("over an edited file: %d %s", code, errOut)
	}
	if got := readText(t, a); got != "a: mine\n" {
		t.Errorf("the edited file: %q", got)
	}
	if got := readText(t, filepath.Join(out, "cluster.yaml")); got != "kind: Cluster\n" {
		t.Errorf("cluster.yaml written before the refusal: %q", got)
	}
	if code, _, errOut = pull(out, "--force"); code != 0 {
		t.Fatalf("--force: %d %s", code, errOut)
	}
	if got := readText(t, a); got != "a: 2\n" {
		t.Errorf("after --force: %q", got)
	}
	// A file the pull did not write, at a path the hub now names, is
	// refused the same way.
	writeText(t, filepath.Join(out, "patches", "c.yaml"), "c: mine\n")
	set(`[{"path":"cluster.yaml","text":"kind: Cluster\nv: 2\n"},{"path":"patches/a.yaml","text":"a: 2\n"},{"path":"patches/c.yaml","text":"c: 1\n"}]`)
	if code, _, errOut = pull(out); code != 1 || !strings.Contains(errOut, "patches/c.yaml: not written by the last pull") {
		t.Errorf("over a file of yours: %d %s", code, errOut)
	}
	// A file edited back to the hub's text is not a loss.
	writeText(t, a, "a: 3\n")
	set(`[{"path":"cluster.yaml","text":"kind: Cluster\nv: 2\n"},{"path":"patches/a.yaml","text":"a: 3\n"}]`)
	if code, _, errOut = pull(out); code != 0 {
		t.Errorf("an edit equal to the hub's: %d %s", code, errOut)
	}
}

// A pull into a directory that holds files and no record of a pull is
// refused; hidden entries (a Git checkout's) do not count; --force
// writes.
func TestDescribePullIntoADirectoryWithoutARecord(t *testing.T) {
	pull, set := pullHub(t)
	set(pulledV1)
	out := t.TempDir()
	writeText(t, filepath.Join(out, "notes.txt"), "mine\n")
	code, _, errOut := pull(out)
	if code != 1 || !strings.Contains(errOut, "notes.txt: here, and the directory holds no record of a pull") {
		t.Fatalf("a directory with files: %d %s", code, errOut)
	}
	if _, err := os.Stat(filepath.Join(out, "cluster.yaml")); !os.IsNotExist(err) {
		t.Errorf("cluster.yaml written: %v", err)
	}
	if code, _, errOut = pull(out, "--force"); code != 0 || readText(t, filepath.Join(out, "notes.txt")) != "mine\n" {
		t.Errorf("--force: %d %s", code, errOut)
	}

	checkout := t.TempDir()
	if err := os.Mkdir(filepath.Join(checkout, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeText(t, filepath.Join(checkout, ".gitignore"), pulledFile+"\n")
	if code, _, errOut = pull(checkout); code != 0 {
		t.Errorf("a checkout with hidden entries only: %d %s", code, errOut)
	}
}

// A layer file the last pull wrote and the hub no longer names goes when
// unedited; edited, it is named in the refusal, and kept under --force.
func TestDescribePullRemovesAFileNoLongerNamed(t *testing.T) {
	pull, set := pullHub(t)
	set(pulledV1)
	out := filepath.Join(t.TempDir(), "d")
	if code, _, errOut := pull(out); code != 0 {
		t.Fatalf("first pull: %d %s", code, errOut)
	}
	b := filepath.Join(out, "patches", "b.yaml")
	set(pulledV2)
	code, stdout, errOut := pull(out)
	if code != 0 || !strings.Contains(stdout, "removed patches/b.yaml") {
		t.Fatalf("an unedited file no longer named: %d %s %s", code, stdout, errOut)
	}
	if _, err := os.Stat(b); !os.IsNotExist(err) {
		t.Errorf("patches/b.yaml stays: %v", err)
	}

	set(pulledV1)
	if code, _, errOut = pull(out); code != 0 {
		t.Fatalf("pull of v1 again: %d %s", code, errOut)
	}
	writeText(t, b, "b: mine\n")
	set(pulledV2)
	code, _, errOut = pull(out)
	if code != 1 || !strings.Contains(errOut, "patches/b.yaml: edited since the last pull, and the description no longer names it") {
		t.Fatalf("an edited file no longer named: %d %s", code, errOut)
	}
	if code, stdout, errOut = pull(out, "--force"); code != 0 || !strings.Contains(stdout, "kept patches/b.yaml") {
		t.Fatalf("--force: %d %s %s", code, stdout, errOut)
	}
	if got := readText(t, b); got != "b: mine\n" {
		t.Errorf("the edited file under --force: %q", got)
	}
	// Kept, it is no longer the pull's: the next pull leaves it alone.
	if code, stdout, errOut = pull(out); code != 0 || strings.Contains(stdout, "b.yaml") {
		t.Errorf("the pull after: %d %s %s", code, stdout, errOut)
	}
}

// A record that names a path no pull writes is not taken: nothing is
// removed on its word.
func TestDescribePullRefusesARecordNamingAHiddenPath(t *testing.T) {
	pull, set := pullHub(t)
	set(pulledV1)
	out := t.TempDir()
	if err := os.Mkdir(filepath.Join(out, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeText(t, filepath.Join(out, ".git", "config"), "[core]\n")
	writeText(t, filepath.Join(out, pulledFile), `{"hub":"x","clusterId":"cl-1","version":3,"etag":"e3","files":{".git/config":"`+digestOf([]byte("[core]\n"))+`"}}`)
	if code, _, errOut := pull(out); code != 1 || !strings.Contains(errOut, "is not what minosctl writes") {
		t.Errorf("%d %s", code, errOut)
	}
	if got := readText(t, filepath.Join(out, ".git", "config")); got != "[core]\n" {
		t.Errorf(".git/config: %q", got)
	}
}

// exportHub answers for cluster cl-1 with no description and the export
// of its intent (version 4) as last set.
func exportHub(t *testing.T) (pull func(out string, extra ...string) (int, string, string), set func(files string)) {
	t.Helper()
	var mu sync.Mutex
	export := `[]`
	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1alpha1/clusters/cl-1":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"id":"cl-1","name":"example","etag":"e","createdAt":"2026-12-18T00:00:00Z","attachment":{"state":"connected","mode":"observe"}}`))
		case "/api/v1alpha1/clusters/cl-1/description/export":
			w.Header().Set("Content-Type", "application/json")
			mu.Lock()
			_, _ = w.Write([]byte(`{"file":"cluster.yaml","files":` + export + `,"intentVersion":4,"partial":false,"omitted":[]}`))
			mu.Unlock()
		default:
			w.Header().Set("Content-Type", "application/problem+json")
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"type":"about:blank","title":"t","status":404}`))
		}
	}))
	t.Cleanup(ts.Close)
	ca := filepath.Join(t.TempDir(), "hub-ca.pem")
	if err := os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: ts.Certificate().Raw}), 0o600); err != nil {
		t.Fatal(err)
	}
	token := tokenFile(t, goodToken, 0o600)
	pull = func(out string, extra ...string) (int, string, string) {
		return minosctl(append([]string{"describe", "pull", "--cluster-id", "cl-1", "--out", out, "--hub-url", ts.URL, "--hub-ca-file", ca, "--token-file", token}, extra...)...)
	}
	set = func(files string) {
		mu.Lock()
		export = files
		mu.Unlock()
	}
	return pull, set
}

// An export pulled again into its own directory follows the same rules as
// a description: an unedited layer file no longer named goes, an edited
// one is named in the refusal.
func TestDescribePullOfAnExportAgain(t *testing.T) {
	pull, set := exportHub(t)
	out := filepath.Join(t.TempDir(), "d")
	set(pulledV1)
	if code, _, errOut := pull(out); code != 0 {
		t.Fatalf("first pull: %d %s", code, errOut)
	}
	b := filepath.Join(out, "patches", "b.yaml")
	set(pulledV2)
	code, stdout, errOut := pull(out)
	if code != 0 || !strings.Contains(stdout, "removed patches/b.yaml") {
		t.Fatalf("an unedited file no longer named: %d %s %s", code, stdout, errOut)
	}
	if _, err := os.Stat(b); !os.IsNotExist(err) {
		t.Errorf("patches/b.yaml stays: %v", err)
	}
	set(pulledV1)
	if code, _, errOut = pull(out); code != 0 {
		t.Fatalf("pull of v1 again: %d %s", code, errOut)
	}
	writeText(t, b, "b: mine\n")
	set(pulledV2)
	if code, _, errOut = pull(out); code != 1 || !strings.Contains(errOut, "patches/b.yaml: edited since the last pull, and the description no longer names it") {
		t.Errorf("an edited file no longer named: %d %s", code, errOut)
	}
	if got := readText(t, b); got != "b: mine\n" {
		t.Errorf("the edited file: %q", got)
	}
}

// foldingCase skips the test on a file system that keeps letter case apart.
func foldingCase(t *testing.T) {
	t.Helper()
	d := t.TempDir()
	writeText(t, filepath.Join(d, "A"), "")
	if _, err := os.Stat(filepath.Join(d, "a")); err != nil {
		t.Skip("this file system keeps letter case apart")
	}
}

// A layer file renamed by letter case only is there after the next pull,
// under its new name and with the hub's text, also where the file system
// takes both names for one file; an edit of it is still not lost.
func TestDescribePullOfAFileRenamedByCase(t *testing.T) {
	foldingCase(t)
	pull, set := pullHub(t)
	const first = `[{"path":"cluster.yaml","text":"kind: Cluster\n"},{"path":"patches/GPU.yaml","text":"a: 1\n"}]`
	for _, text := range []string{"a: 1\n", "a: 2\n"} {
		set(first)
		out := filepath.Join(t.TempDir(), "d")
		if code, _, errOut := pull(out); code != 0 {
			t.Fatalf("first pull: %d %s", code, errOut)
		}
		set(fmt.Sprintf(`[{"path":"cluster.yaml","text":"kind: Cluster\nv: 2\n"},{"path":"patches/gpu.yaml","text":%q}]`, text))
		code, stdout, errOut := pull(out)
		if code != 0 || strings.Contains(stdout, "removed") {
			t.Fatalf("exit %d\n%s%s", code, stdout, errOut)
		}
		names, err := os.ReadDir(filepath.Join(out, "patches"))
		if err != nil || len(names) != 1 || names[0].Name() != "gpu.yaml" || readText(t, filepath.Join(out, "patches", "gpu.yaml")) != text {
			t.Errorf("patches holds %v %v", names, err)
		}
	}
	set(first)
	out := filepath.Join(t.TempDir(), "d")
	if code, _, errOut := pull(out); code != 0 {
		t.Fatalf("first pull: %d %s", code, errOut)
	}
	writeText(t, filepath.Join(out, "patches", "GPU.yaml"), "mine: 1\n")
	set(`[{"path":"cluster.yaml","text":"kind: Cluster\n"},{"path":"patches/gpu.yaml","text":"a: 2\n"}]`)
	if code, _, errOut := pull(out); code != 1 || !strings.Contains(errOut, "patches/gpu.yaml: edited since the last pull") {
		t.Errorf("an edited file: %d %s", code, errOut)
	}
	if got := readText(t, filepath.Join(out, "patches", "GPU.yaml")); got != "mine: 1\n" {
		t.Errorf("the edit was lost: %q", got)
	}
}

// Two files whose names differ in letter case only cannot both be written
// where the file system takes them for one: the pull says so and writes
// nothing, also when one name is a directory of the other.
func TestDescribePullOfTwoNamesOneByCase(t *testing.T) {
	foldingCase(t)
	pull, set := pullHub(t)
	for _, two := range []string{
		`{"path":"patches/GPU.yaml","text":"a: 1\n"},{"path":"patches/gpu.yaml","text":"b: 2\n"}`,
		`{"path":"Patches/gpu.yaml","text":"a: 1\n"},{"path":"patches","text":"b: 2\n"}`,
	} {
		set(`[{"path":"cluster.yaml","text":"kind: Cluster\n"},` + two + `]`)
		out := filepath.Join(t.TempDir(), "d")
		code, stdout, errOut := pull(out)
		if code != 1 || !strings.Contains(errOut, "takes for one name: nothing written") {
			t.Errorf("exit %d\n%s%s", code, stdout, errOut)
		}
		if left, err := os.ReadDir(out); err != nil || len(left) != 0 {
			t.Errorf("left in the directory: %v %v", left, err)
		}
	}
	// Directories spelled two ways are one directory, and lose nothing.
	set(`[{"path":"cluster.yaml","text":"kind: Cluster\n"},{"path":"Patches/a.yaml","text":"a: 1\n"},{"path":"patches/b.yaml","text":"b: 2\n"}]`)
	out := filepath.Join(t.TempDir(), "d")
	if code, _, errOut := pull(out); code != 0 || readText(t, filepath.Join(out, "patches", "a.yaml")) != "a: 1\n" {
		t.Errorf("one directory: %d %s", code, errOut)
	}
}
