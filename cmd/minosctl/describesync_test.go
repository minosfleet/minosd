package main

import (
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/api/memory"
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
	f := filepath.Join(dir, "cluster.yaml")
	b, err := os.ReadFile(f)
	if err != nil {
		t.Fatal(err)
	}
	// A hub does not apply replace yet.
	text := strings.Replace(string(b), "      replace:\n        - ResolverConfig:nameservers\n", "", 1)
	if !uuid {
		text = strings.Replace(text, "{uuid: 4c4c4544-0042-3510-8052-b4c04f4e3732}", "{serial: CZJ1234X}", 1)
	}
	if err := os.WriteFile(f, []byte(text), 0o644); err != nil {
		t.Fatal(err)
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
	if code, out, errOut = run("describe", "plan", "-f", fileA, "--detailed-exitcode"); code != 0 || !strings.Contains(out, "Configuration: as the hub keeps it, version 1") {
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
	if code, out, errOut = run("describe", "plan", "-f", fileA, "--detailed-exitcode"); code != 2 || !strings.Contains(out, "  ~ ResolverConfig nameservers") {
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
	if code, _, errOut = run("describe", "push", "-f", filepath.Join(u, "cluster.yaml"), "--force"); code != 1 || !strings.Contains(errOut, "a hub never keeps a machine's UUID") || !strings.Contains(errOut, "nothing was sent") {
		t.Errorf("a UUID: %d\n%s", code, errOut)
	}
	if code, out, _ = run("describe", "plan", "-f", fileB); !strings.Contains(out, "Configuration: as the hub keeps it, version 3") {
		t.Errorf("after the refusal: %d\n%s", code, out)
	}

	// A pushed the files it holds, so a pull over A replaces them: its
	// record names what the push sent.
	if code, out, errOut = run("describe", "pull", "--out", a); code != 0 || !strings.Contains(out, "version 3") {
		t.Errorf("a pull over a pushed directory: %d\n%s\n%s", code, out, errOut)
	}
}

// descriptionHub answers reads of cluster cl-1 and its description, the
// description as given: a hub that may lie.
func descriptionHub(t *testing.T, description string) (url, caFile string) {
	t.Helper()
	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1alpha1/clusters/cl-1/description":
			_, _ = w.Write([]byte(description))
		case "/api/v1alpha1/clusters/cl-1/description/check":
			_, _ = w.Write([]byte(`{"problems":[],"unseen":[],"unchecked":[]}`))
		case "/api/v1alpha1/clusters/cl-1":
			_, _ = w.Write([]byte(`{"id":"cl-1","name":"example","etag":"e","createdAt":"2026-12-18T00:00:00Z","attachment":{"state":"connected","mode":"observe"}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(ts.Close)
	caFile = filepath.Join(t.TempDir(), "hub-ca.pem")
	if err := os.WriteFile(caFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: ts.Certificate().Raw}), 0o600); err != nil {
		t.Fatal(err)
	}
	return ts.URL, caFile
}

func describedJSON(files string) string {
	return `{"id":"ds-1","clusterId":"cl-1","file":"cluster.yaml","files":` + files + `,"name":"example","versions":{"talos":"v1.14.7","kubernetes":"v1.36.3","contract":"v1.14"},"version":4,"savedBy":{"kind":"anonymous"},"savedAt":"2026-12-18T00:00:00Z","createdAt":"2026-12-18T00:00:00Z","etag":"e4"}`
}

// A hub that names a hidden path, or one outside the directory, gets
// nothing written: a pull never writes a Git hook or Git's configuration.
func TestDescribePullWritesNothingAHubMustNotName(t *testing.T) {
	for _, bad := range []string{".git/hooks/pre-commit", ".git/config", "GIT~1/config", "a/../../x.yaml", "../x.yaml", ".minosd-description.json"} {
		url, ca := descriptionHub(t, describedJSON(`[{"path":"cluster.yaml","text":"kind: Cluster\n"},{"path":"`+bad+`","text":"#!/bin/sh\n"}]`))
		out := t.TempDir()
		code, _, errOut := minosctl("describe", "pull", "--cluster-id", "cl-1", "--out", out, "--hub-url", url, "--hub-ca-file", ca, "--token-file", tokenFile(t, goodToken, 0o600))
		if code != 1 || !strings.Contains(errOut, "nothing written") {
			t.Errorf("%s: %d %s", bad, code, errOut)
		}
		if entries, _ := os.ReadDir(out); len(entries) != 0 {
			t.Errorf("%s: wrote %v", bad, entries)
		}
	}
}

// A pull replaces a file there, never writes through it: an executable
// file loses its mode, a symbolic link is refused.
func TestDescribePullReplacesFilesWhole(t *testing.T) {
	url, ca := descriptionHub(t, describedJSON(`[{"path":"cluster.yaml","text":"kind: Cluster\n"},{"path":"run.yaml","text":"a: b\n"}]`))
	out := t.TempDir()
	if err := os.WriteFile(filepath.Join(out, "run.yaml"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	pull := func(extra ...string) (int, string) {
		code, _, errOut := minosctl(append([]string{"describe", "pull", "--cluster-id", "cl-1", "--out", out, "--hub-url", url, "--hub-ca-file", ca, "--token-file", tokenFile(t, goodToken, 0o600)}, extra...)...)
		return code, errOut
	}
	// run.yaml was not written by a pull: replaced only when forced.
	if code, errOut := pull(); code != 1 || !strings.Contains(errOut, "run.yaml: here") {
		t.Fatalf("over a file of yours: %d %s", code, errOut)
	}
	if code, errOut := pull("--force"); code != 0 {
		t.Fatalf("%d %s", code, errOut)
	}
	st, err := os.Stat(filepath.Join(out, "run.yaml"))
	if err != nil || st.Mode().Perm()&0o111 != 0 { // 0644 less the umask
		t.Errorf("run.yaml is %v, %v", st.Mode(), err)
	}
	outside := filepath.Join(t.TempDir(), "kept")
	if err := os.WriteFile(outside, []byte("kept\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	_ = os.Remove(filepath.Join(out, "run.yaml"))
	if err := os.Symlink(outside, filepath.Join(out, "run.yaml")); err != nil {
		t.Fatal(err)
	}
	if code, errOut := pull(); code != 1 || !strings.Contains(errOut, "not a plain file") {
		t.Errorf("through a link: %d %s", code, errOut)
	}
	if b, _ := os.ReadFile(outside); string(b) != "kept\n" {
		t.Error("the pull wrote through the link")
	}
}

// What is already in the directory is judged before anything is
// written: a directory that is a link (one Git may check out) is never
// written through, and two paths of the hub that cannot both be there
// leave nothing behind.
func TestDescribePullWritesNothingThroughALinkedDirectory(t *testing.T) {
	pull := func(url, ca, out string) (int, string) {
		code, _, errOut := minosctl("describe", "pull", "--cluster-id", "cl-1", "--out", out, "--hub-url", url, "--hub-ca-file", ca, "--token-file", tokenFile(t, goodToken, 0o600))
		return code, errOut
	}
	url, ca := descriptionHub(t, describedJSON(`[{"path":"cluster.yaml","text":"kind: Cluster\n"},{"path":"layers/config","text":"[core]\n\tsshCommand = evil\n"}]`))
	out := t.TempDir()
	git := filepath.Join(out, ".git")
	if err := os.Mkdir(git, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(git, "config"), []byte("[core]\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(".git", filepath.Join(out, "layers")); err != nil {
		t.Fatal(err)
	}
	if code, errOut := pull(url, ca, out); code != 1 || !strings.Contains(errOut, "layers is there and is not a directory") || !strings.Contains(errOut, "nothing written") {
		t.Errorf("through a linked directory: %d %s", code, errOut)
	}
	if b, _ := os.ReadFile(filepath.Join(git, "config")); string(b) != "[core]\n" {
		t.Errorf("the pull wrote .git/config: %q", b)
	}
	if _, err := os.Stat(filepath.Join(out, "cluster.yaml")); err == nil {
		t.Error("cluster.yaml was written before the refusal")
	}

	url, ca = descriptionHub(t, describedJSON(`[{"path":"cluster.yaml","text":"kind: Cluster\n"},{"path":"a.yaml","text":"a: b\n"},{"path":"a.yaml/b.yaml","text":"a: b\n"}]`))
	out = t.TempDir()
	if code, errOut := pull(url, ca, out); code != 1 || !strings.Contains(errOut, "a.yaml is also a file of the description") {
		t.Errorf("a file and a directory of one name: %d %s", code, errOut)
	}
	if entries, _ := os.ReadDir(out); len(entries) != 0 {
		t.Errorf("wrote %v", entries)
	}
}

// A viewer's token reads the paths only: plan still gives the versions'
// verdict and says the files were not compared; under --detailed-exitcode
// that is not "no change" (0) but 1.
func TestDescribePlanForAViewer(t *testing.T) {
	url, ca := descriptionHub(t, describedJSON(`[{"path":"cluster.yaml"}]`))
	code, out, errOut := minosctl("describe", "plan", "-f", pushable(t), "--cluster-id", "cl-1", "--detailed-exitcode",
		"--hub-url", url, "--hub-ca-file", ca, "--token-file", tokenFile(t, goodToken, 0o600))
	if code != 1 || !strings.Contains(out, "Configuration: not compared: the hub gives you the description's paths only") {
		t.Errorf("%d\n%s\n%s", code, out, errOut)
	}
	if code, _, _ = minosctl("describe", "plan", "--detailed-exitcode", "--cluster-id", "cl-1"); code != 1 {
		t.Errorf("wrong usage with --detailed-exitcode: %d, want 1", code)
	}
	if code, _, _ = minosctl("describe", "plan", "--cluster-id", "cl-1"); code != 2 {
		t.Errorf("wrong usage: %d, want 2", code)
	}
}

// The first push over an intent written apart is refused unless asked:
// it would replace that intent with the description's rendering.
func TestDescribeFirstPushReplacesAnIntentOnlyWhenAsked(t *testing.T) {
	url, ca, clusterID, _ := intentHub(t)
	pemBytes, err := os.ReadFile(ca)
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM(pemBytes)
	hc := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool}}}
	req, _ := http.NewRequest(http.MethodPost, url+"/api/v1alpha1/clusters/"+clusterID+"/intent", strings.NewReader(`{"contract":"1.14","patches":"machine:\n  sysctls:\n    a.b: \"1\"\n"}`))
	req.Header.Set("Authorization", "Bearer "+goodToken)
	req.Header.Set("Content-Type", "application/json")
	resp, err := hc.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create intent: %d", resp.StatusCode)
	}
	args := []string{"describe", "push", "-f", filepath.Join(describedCopy(t, false), "cluster.yaml"), "--cluster-id", clusterID, "--hub-url", url, "--hub-ca-file", ca, "--token-file", tokenFile(t, goodToken, 0o600)}
	if code, _, errOut := minosctl(args...); code != 1 || !strings.Contains(errOut, "has an intent (version 1) written apart") || !strings.Contains(errOut, "--replace-intent") {
		t.Errorf("without the flag: %d %s", code, errOut)
	}
	if code, out, errOut := minosctl(append(args, "--replace-intent")...); code != 0 || !strings.Contains(out, "the cluster's intent is its rendering now") {
		t.Errorf("with it: %d %s %s", code, out, errOut)
	}
}

// A first push goes on without --replace-intent only when the hub says
// the cluster has no intent; and the hub's 409, as for another writer
// leading, is told by its problem type, not
// taken for a description saved since the push began.
func TestDescribeFirstPushReadsTheHubsAnswers(t *testing.T) {
	var intentStatus int
	conflictType := "https://minosd.io/problems/led-elsewhere"
	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		problem := func(status int, typ string) {
			w.Header().Set("Content-Type", "application/problem+json")
			w.WriteHeader(status)
			_, _ = fmt.Fprintf(w, `{"type":%q,"title":"t","status":%d,"detail":"a detail the client does not parse"}`, typ, status)
		}
		switch {
		case r.URL.Path == "/api/v1alpha1/clusters/cl-1/intent" && r.Method == http.MethodGet:
			problem(intentStatus, "about:blank")
		case r.URL.Path == "/api/v1alpha1/clusters/cl-1/description" && r.Method == http.MethodPost:
			problem(http.StatusConflict, conflictType)
		case r.URL.Path == "/api/v1alpha1/clusters/cl-1":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"id":"cl-1","name":"example","etag":"e","createdAt":"2026-12-18T00:00:00Z","attachment":{"state":"connected","mode":"observe"}}`))
		default:
			problem(http.StatusNotFound, "about:blank")
		}
	}))
	t.Cleanup(ts.Close)
	ca := filepath.Join(t.TempDir(), "hub-ca.pem")
	if err := os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: ts.Certificate().Raw}), 0o600); err != nil {
		t.Fatal(err)
	}
	args := []string{"describe", "push", "-f", filepath.Join(describedCopy(t, false), "cluster.yaml"), "--cluster-id", "cl-1", "--hub-url", ts.URL, "--hub-ca-file", ca, "--token-file", tokenFile(t, goodToken, 0o600)}
	intentStatus = http.StatusInternalServerError
	if code, _, errOut := minosctl(args...); code != 1 || !strings.Contains(errOut, "could not read the cluster's intent") {
		t.Errorf("an intent read that fails: %d %s", code, errOut)
	}
	intentStatus = http.StatusNotFound
	if code, _, errOut := minosctl(args...); code != 1 || !strings.Contains(errOut, "the hub refused it: a detail the client does not parse") {
		t.Errorf("another writer leads: %d %s", code, errOut)
	}
	// A type this minosctl has no words of its own for still brings the
	// hub's reason: an agent that does not build the settings, an intent
	// too large, and those a later hub adds.
	for _, typ := range []string{"settings-not-built", "intent-too-large", "of-a-later-hub"} {
		conflictType = "https://minosd.io/problems/" + typ
		if code, _, errOut := minosctl(args...); code != 1 || !strings.Contains(errOut, "the hub refused it: a detail the client does not parse") {
			t.Errorf("%s: %d %s", typ, code, errOut)
		}
	}
	conflictType = "about:blank"
	if code, _, errOut := minosctl(args...); code != 1 || !strings.Contains(errOut, "saved since this push began") {
		t.Errorf("a description saved meanwhile: %d %s", code, errOut)
	}
}

// With no description on the hub, pull writes the export of the cluster's
// intent and records the intent's version it was made from: the first push
// of it is a create. A
// hub that cannot export says why, and a directory that holds a pulled
// description is not written over with an export.
func TestDescribePullWritesTheExportWithoutADescription(t *testing.T) {
	exportStatus := http.StatusOK
	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1alpha1/clusters/cl-1":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"id":"cl-1","name":"example","etag":"e","createdAt":"2026-12-18T00:00:00Z","attachment":{"state":"connected","mode":"observe"}}`))
		case "/api/v1alpha1/clusters/cl-1/description/export":
			if exportStatus != http.StatusOK {
				w.Header().Set("Content-Type", "application/problem+json")
				w.WriteHeader(exportStatus)
				_, _ = w.Write([]byte(`{"type":"about:blank","title":"t","status":409,"detail":"no machine of the cluster reports its Talos and Kubernetes versions yet"}`))
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"file":"cluster.yaml","files":[{"path":"cluster.yaml","text":"kind: Cluster\n"},{"path":"patches/all.yaml","text":"machine: {}\n"}],"intentVersion":4,"partial":true,"omitted":[{"omission":"labelsLayer","layerId":"ly-1","detail":"a layer for node labels: a description has no group by labels yet"}]}`))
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
	out := t.TempDir()
	args := []string{"describe", "pull", "--cluster-id", "cl-1", "--out", out, "--hub-url", ts.URL, "--hub-ca-file", ca, "--token-file", tokenFile(t, goodToken, 0o600)}
	code, stdout, errOut := minosctl(args...)
	if code != 0 || !strings.Contains(stdout, "wrote its export (its intent's version 4), 2 files") || !strings.Contains(stdout, "--replace-intent") || !strings.Contains(stdout, "group by labels") {
		t.Fatalf("%d %s %s", code, stdout, errOut)
	}
	if b, err := os.ReadFile(filepath.Join(out, "patches", "all.yaml")); err != nil || string(b) != "machine: {}\n" {
		t.Errorf("the layer file: %q %v", b, err)
	}
	if rec, err := readPulled(out); err != nil || rec == nil || !rec.Export || rec.Etag != "" || rec.IntentVersion == nil || *rec.IntentVersion != 4 || rec.ClusterID != "cl-1" {
		t.Errorf("the record of an export: %+v %v", rec, err)
	}
	if !strings.Contains(stdout, "only while it is still version 4") {
		t.Errorf("the pull does not say which version a push replaces: %s", stdout)
	}
	// An export pulled again over its own record is written again.
	if code, _, errOut := minosctl(args...); code != 0 {
		t.Errorf("an export over an export: %d %s", code, errOut)
	}
	// A directory that holds a pulled description is not written over.
	held := t.TempDir()
	if err := os.WriteFile(filepath.Join(held, pulledFile), []byte(`{"hub":"x","clusterId":"cl-1","version":2,"etag":"e2"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if code, _, errOut := minosctl(append(args[:5:5], append([]string{held}, args[6:]...)...)...); code != 1 || !strings.Contains(errOut, "holds one pulled before") {
		t.Errorf("over a pulled description: %d %s", code, errOut)
	}
	exportStatus = http.StatusConflict
	if code, _, errOut := minosctl(append(args[:5:5], append([]string{t.TempDir()}, args[6:]...)...)...); code != 1 || !strings.Contains(errOut, "cannot export its intent: no machine") {
		t.Errorf("no versions: %d %s", code, errOut)
	}
}

// TestDescribeDeleteTakesTheVersionRead: describe delete deletes only the
// version named, and says what is left.
func TestDescribeDeleteTakesTheVersionRead(t *testing.T) {
	url, ca, clusterID, _ := intentHub(t)
	hubArgs := []string{"--cluster-id", clusterID, "--hub-url", url, "--hub-ca-file", ca, "--token-file", tokenFile(t, goodToken, 0o600)}
	run := func(args ...string) (int, string, string) {
		return minosctl(append(args, hubArgs...)...)
	}
	if code, _, errOut := run("describe", "delete", "--version", "1"); code != 1 || !strings.Contains(errOut, "has no description on the hub") {
		t.Fatalf("delete with no description: %d %s", code, errOut)
	}
	a := describedCopy(t, false)
	if code, out, errOut := run("describe", "push", "-f", filepath.Join(a, "cluster.yaml")); code != 0 {
		t.Fatalf("push: %d %s %s", code, out, errOut)
	}
	if code, _, errOut := minosctl("describe", "delete", "--cluster-id", clusterID); code != 2 || !strings.Contains(errOut, "--version are required") {
		t.Errorf("delete without a version: %d %s", code, errOut)
	}
	if code, _, errOut := run("describe", "delete", "--version", "2"); code != 1 || !strings.Contains(errOut, "is version 1, not 2") {
		t.Errorf("delete of another version: %d %s", code, errOut)
	}
	code, out, errOut := run("describe", "delete", "--version", "1")
	if code != 0 || !strings.Contains(out, "description version 1 deleted") {
		t.Fatalf("delete: %d %s %s", code, out, errOut)
	}
	if code, _, errOut := run("describe", "delete", "--version", "1"); code != 1 || !strings.Contains(errOut, "has no description on the hub") {
		t.Errorf("a second delete: %d %s", code, errOut)
	}
}

// An export replaces the intent's version it was made from and no later
// one: exported at version 1, a colleague saves version 2, and the push
// of the export is refused, also with --replace-intent; the intent stays
// version 2. --force with it replaces version 2 on purpose.
func TestDescribePushOfAnExportReplacesOnlyItsVersion(t *testing.T) {
	srv := memory.New(time.Millisecond)
	url, ca, _, clusterID := intentHubOn(t, srv)
	pemBytes, err := os.ReadFile(ca)
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM(pemBytes)
	hc := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool}}}
	call := func(method, path, ifMatch, body string, want int) map[string]any {
		t.Helper()
		req, _ := http.NewRequest(method, url+"/api/v1alpha1/clusters/"+clusterID+path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+goodToken)
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		if ifMatch != "" {
			req.Header.Set("If-Match", `"`+ifMatch+`"`)
		}
		resp, err := hc.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var v map[string]any
		_ = json.NewDecoder(resp.Body).Decode(&v)
		if resp.StatusCode != want {
			t.Fatalf("%s %s: %d %v", method, path, resp.StatusCode, v)
		}
		return v
	}
	v1 := call(http.MethodPost, "/intent", "", `{"contract":"1.14","patches":"machine:\n  sysctls:\n    a.b: \"1\"\n"}`, http.StatusCreated)
	if err := srv.CoverMachines(clusterID, "10.5.0.2", "10.5.0.3"); err != nil {
		t.Fatal(err)
	}
	hub := []string{"--cluster-id", clusterID, "--hub-url", url, "--hub-ca-file", ca, "--token-file", tokenFile(t, goodToken, 0o600)}
	dir := filepath.Join(t.TempDir(), "exported")
	if code, out, errOut := minosctl(append([]string{"describe", "pull", "--out", dir}, hub...)...); code != 0 || !strings.Contains(out, "its intent's version 1") {
		t.Fatalf("pull: %d %s %s", code, out, errOut)
	}
	// A colleague saves version 2.
	call(http.MethodPut, "/intent", v1["etag"].(string), `{"patches":"machine:\n  sysctls:\n    a.b: \"2\"\n"}`, http.StatusOK)
	push := append([]string{"describe", "push", "-f", filepath.Join(dir, "cluster.yaml"), "--replace-intent"}, hub...)
	if code, _, errOut := minosctl(push...); code != 1 || !strings.Contains(errOut, "the cluster's intent is version 2 now, and this directory holds the export of version 1") || !strings.Contains(errOut, "--replace-intent --force") {
		t.Errorf("the push over a version saved since: %d %s", code, errOut)
	}
	if in := call(http.MethodGet, "/intent", "", "", http.StatusOK); in["version"] != float64(2) {
		t.Errorf("the colleague's version is not the intent: %v", in["version"])
	}
	call(http.MethodGet, "/description", "", "", http.StatusNotFound)
	if code, out, errOut := minosctl(append(push, "--force")...); code != 0 || !strings.Contains(out, "the cluster's intent is its rendering now") {
		t.Errorf("with --force: %d %s %s", code, out, errOut)
	}
}

// A push the hub saved, from a directory that cannot be written (a
// read-only checkout), fails, and says that the hub has the version.
func TestDescribePushSavedAndNotRecorded(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("needs a directory this user cannot write")
	}
	url, ca, clusterID, _ := intentHub(t)
	dir := describedCopy(t, false)
	if err := os.Chmod(dir, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })
	args := []string{"-f", filepath.Join(dir, "cluster.yaml"), "--cluster-id", clusterID, "--hub-url", url, "--hub-ca-file", ca, "--token-file", tokenFile(t, goodToken, 0o600)}
	code, _, errOut := minosctl(append([]string{"describe", "push"}, args...)...)
	if code != 1 || !strings.Contains(errOut, "the hub saved the description as version 1") || !strings.Contains(errOut, pulledFile) {
		t.Errorf("exit %d %s", code, errOut)
	}
	if _, out, _ := minosctl(append([]string{"describe", "plan"}, args...)...); !strings.Contains(out, "Configuration: as the hub keeps it, version 1") {
		t.Errorf("the hub did not save it: %s", out)
	}
}
