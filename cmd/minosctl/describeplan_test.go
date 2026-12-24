package main

import (
	"encoding/json"
	"encoding/pem"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// planHub answers a read of cluster cl-1 with observed as the hub would.
func planHub(t *testing.T, observed string) (url, caFile string) {
	t.Helper()
	return planHubDescription(t, observed, "")
}

// planHubDescription is planHub that also answers the read of cl-1's
// description with description, when it is not empty. It answers as a
// hub does a token limited to the description: any other operation is
// 403.
func planHubDescription(t *testing.T, observed, description string) (url, caFile string) {
	t.Helper()
	return planHubChecked(t, observed, description, http.StatusOK, `{"problems":[],"unseen":[],"unchecked":[]}`)
}

// planHubChecked is planHubDescription that answers the check of a
// description with check.
func planHubChecked(t *testing.T, observed, description string, status int, check string) (url, caFile string) {
	t.Helper()
	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+goodToken {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		problem := func(status int) {
			w.Header().Set("Content-Type", "application/problem+json")
			w.WriteHeader(status)
			_, _ = w.Write([]byte(`{"title":"` + http.StatusText(status) + `","status":` + strconv.Itoa(status) + `}`))
		}
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/api/v1alpha1/clusters/cl-1/description/check":
			w.Header().Set("Content-Type", "application/json")
			if status != http.StatusOK {
				w.Header().Set("Content-Type", "application/problem+json")
			}
			w.WriteHeader(status)
			_, _ = w.Write([]byte(check))
		case r.Method != http.MethodGet:
			problem(http.StatusForbidden)
		case r.URL.Path == "/api/v1alpha1/clusters/cl-1":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"id":"cl-1","name":"example","etag":"e","createdAt":"2026-12-18T00:00:00Z","attachment":{"state":"connected","mode":"observe"},"observed":` + observed + `}`))
		case r.URL.Path == "/api/v1alpha1/clusters/cl-1/description" && description != "":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(description))
		case strings.HasPrefix(r.URL.Path, "/api/v1alpha1/clusters/cl-1/description"):
			problem(http.StatusNotFound)
		case strings.HasPrefix(r.URL.Path, "/api/v1alpha1/clusters/cl-1/"):
			// Not an operation of a token limited to the description.
			problem(http.StatusForbidden)
		default:
			problem(http.StatusNotFound)
		}
	}))
	t.Cleanup(ts.Close)
	caFile = filepath.Join(t.TempDir(), "hub-ca.pem")
	if err := os.WriteFile(caFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: ts.Certificate().Raw}), 0o600); err != nil {
		t.Fatal(err)
	}
	return ts.URL, caFile
}

func TestDescribePlanRefusesAnOlderVersion(t *testing.T) {
	plan := func(observed string, extra ...string) (int, string, string) {
		url, ca := planHub(t, observed)
		return minosctl(append([]string{"describe", "plan", "-f", pushable(t), "--cluster-id", "cl-1",
			"--hub-url", url, "--hub-ca-file", ca, "--token-file", tokenFile(t, goodToken, 0o600)}, extra...)...)
	}
	view := func(talos, kube string) string {
		return `{"observedAt":"2026-12-18T10:00:00Z","talosVersions":["` + talos + `"],"kubernetesVersions":["` + kube + `"],"health":"healthy","machines":{"total":3,"controlPlane":1,"worker":2,"ready":3}}`
	}
	code, out, errOut := plan(view("v1.14.7", "v1.35.9"))
	if code != 0 || !strings.Contains(out, "Talos: v1.14.7, as the cluster runs") || !strings.Contains(out, "Kubernetes: v1.35.9 -> v1.36.3, a person starts it in the console") {
		t.Errorf("an upgrade: exit %d\n%s\n%s", code, out, errOut)
	}
	code, out, errOut = plan(view("v1.14.7", "v1.37.0"))
	if code != 1 || !strings.Contains(out, "Kubernetes: v1.36.3 is older than the cluster runs (v1.37.0); refused") {
		t.Errorf("a stale file: exit %d\n%s\n%s", code, out, errOut)
	}
	// Went back: the cluster runs the file's version, but the hub upgraded it past it.
	back := strings.TrimSuffix(view("v1.14.7", "v1.36.3"), "}") +
		`,"behind":[{"kind":"kubernetes","expected":"v1.37.0","older":["v1.36.3"],"requestId":"up-1","endedAt":"2026-12-18T09:00:00Z","requestedBy":{"kind":"anonymous"}}]}`
	if code, out, _ = plan(back); code != 1 || !strings.Contains(out, "older than the cluster runs (v1.37.0)") {
		t.Errorf("a cluster that went back: exit %d\n%s", code, out)
	}
	url, ca := planHub(t, view("v1.14.7", "v1.36.3"))
	if code, _, errOut = minosctl("describe", "plan", "-f", pushable(t), "--cluster-id", "cl-9",
		"--hub-url", url, "--hub-ca-file", ca, "--token-file", tokenFile(t, goodToken, 0o600)); code != 1 || !strings.Contains(errOut, "no cluster cl-9") {
		t.Errorf("another cluster: exit %d %s", code, errOut)
	}
}

// keptDescription is the hub's read of cl-1's description, its one file
// unlike any here, with mismatches as roleMismatches.
func keptDescription(mismatches string) string {
	return `{"id":"ds-1","clusterId":"cl-1","file":"cluster.yaml","files":[{"path":"cluster.yaml","text":"kept"}],"name":"example",` +
		`"versions":{"talos":"v1.14.7","kubernetes":"v1.36.3","contract":"v1.14"},"machines":[],"layers":[],"version":3,` +
		`"savedBy":{"kind":"anonymous"},"savedAt":"2026-12-18T00:00:00Z","createdAt":"2026-12-18T00:00:00Z","etag":"e","roleMismatches":` + mismatches + `}`
}

// w1IsAControlPlane is what the hub says of w-1, described as a worker.
const w1IsAControlPlane = `[{"name":"w-1","match":{"hostname":"w-1"},"described":"worker","actual":"controlplane"}]`

// exampleWith is a copy of the example description in which w-1 has
// role.
func exampleWith(t *testing.T, role string) string {
	t.Helper()
	return exampleEdited(t, "match: {hostname: w-1}\n      role: worker", "match: {hostname: w-1}\n      role: "+role)
}

// pushable is a copy of the example description as a hub keeps one: its
// control plane is named by serial, not by UUID.
func pushable(t *testing.T) string {
	t.Helper()
	return filepath.Join(describedCopy(t, false), "cluster.yaml")
}

// exampleEdited is pushable with from replaced by to in its file.
func exampleEdited(t *testing.T, from, to string) string {
	t.Helper()
	src := describedCopy(t, false)
	dst := t.TempDir()
	err := filepath.WalkDir(src, func(p string, e fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		if e.IsDir() {
			return os.MkdirAll(filepath.Join(dst, rel), 0o700)
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		if rel == "cluster.yaml" {
			if !strings.Contains(string(b), from) {
				t.Fatalf("the example has no %q", from)
			}
			b = []byte(strings.Replace(string(b), from, to, 1))
		}
		return os.WriteFile(filepath.Join(dst, rel), b, 0o600)
	})
	if err != nil {
		t.Fatal(err)
	}
	return filepath.Join(dst, "cluster.yaml")
}

// An upgrade that stopped half-way: one machine runs the file's version,
// the others an older one. The plan says the rest of the upgrade waits,
// and --detailed-exitcode that there is a change to make; with every
// machine on the version there is none.
func TestDescribePlanSaysTheRestOfAnUpgradeWaits(t *testing.T) {
	dir := filepath.Dir(pushable(t))
	var files []map[string]string
	for _, p := range []string{"cluster.yaml", "patches/w-1.yaml", "patches/all.yaml", "patches/workers.yaml", "patches/gpu.yaml"} {
		files = append(files, map[string]string{"path": p, "text": readText(t, filepath.Join(dir, p))})
	}
	b, err := json.Marshal(files)
	if err != nil {
		t.Fatal(err)
	}
	kept := strings.Replace(keptDescription(`[]`), `[{"path":"cluster.yaml","text":"kept"}]`, string(b), 1)
	for _, c := range []struct {
		talos string
		code  int
		says  string
	}{
		{`"v1.14.7"`, 0, "Talos: v1.14.7, as the cluster runs"},
		{`"v1.14.5","v1.14.7"`, 2, "Talos: v1.14.5 -> v1.14.7, a person starts it in the console"},
	} {
		url, ca := planHubDescription(t, `{"observedAt":"2026-12-18T10:00:00Z","talosVersions":[`+c.talos+`],"kubernetesVersions":["v1.36.3"],"health":"healthy","machines":{"total":3,"controlPlane":1,"worker":2,"ready":3}}`, kept)
		code, out, errOut := minosctl("describe", "plan", "-f", pushable(t), "--cluster-id", "cl-1", "--detailed-exitcode",
			"--hub-url", url, "--hub-ca-file", ca, "--token-file", tokenFile(t, goodToken, 0o600))
		if code != c.code || !strings.Contains(out, c.says) {
			t.Errorf("machines on %s: exit %d, want %d and %q\n%s%s", c.talos, code, c.code, c.says, out, errOut)
		}
	}
}

// A machine the hub says is of another role than the kept description
// gives, read with a token limited to the description (its read of the
// intent's layers is 403): plan refuses (exit 1) while the file still gives
// the wrong role, and says the push repairs it (a change, exit 2) when the
// file gives its real role. Without one, the limited token still reaches
// exit 2.
func TestDescribePlanSaysAMachineOfAnotherRole(t *testing.T) {
	view := `{"observedAt":"2026-12-18T10:00:00Z","talosVersions":["v1.14.7"],"kubernetesVersions":["v1.36.3"],"health":"healthy","machines":{"total":3,"controlPlane":1,"worker":2,"ready":3}}`
	plan := func(file, mismatches string) (int, string, string) {
		url, ca := planHubDescription(t, view, keptDescription(mismatches))
		return minosctl("describe", "plan", "-f", file, "--cluster-id", "cl-1", "--detailed-exitcode",
			"--hub-url", url, "--hub-ca-file", ca, "--token-file", tokenFile(t, goodToken, 0o600))
	}
	code, out, errOut := plan(pushable(t), w1IsAControlPlane)
	want := "Machines: w-1 is described as a worker and is a control plane: its layers reach no machine, and the hub refuses every apply request of the cluster; give it role: controlplane\n"
	if code != 1 || strings.Count(out, want) != 1 {
		t.Errorf("a file that still gives the wrong role: exit %d\n%s\n%s", code, out, errOut)
	}
	code, out, errOut = plan(exampleWith(t, "controlplane"), w1IsAControlPlane)
	want = "Machines: w-1 is a control plane and the hub's description says a worker; this file gives it role: controlplane: the push repairs it\n"
	if code != 2 || strings.Count(out, want) != 1 || strings.Contains(out, "Machines: not compared") {
		t.Errorf("a file that gives the real role: exit %d\n%s\n%s", code, out, errOut)
	}
	// Kept under its name with other keys, still a worker: the same
	// machine, still wrong.
	code, out, errOut = plan(exampleEdited(t, "match: {hostname: w-1}", "match: {address: 10.9.0.21}"), w1IsAControlPlane)
	want = "Machines: w-1 is described as a worker and is a control plane: its layers reach no machine, and the hub refuses every apply request of the cluster; give it role: controlplane\n"
	if code != 1 || strings.Count(out, want) != 1 || strings.Contains(out, "no longer lists") {
		t.Errorf("a file that changed the machine's keys only: exit %d\n%s\n%s", code, out, errOut)
	}
	if code, out, errOut = plan(pushable(t), `[]`); code != 2 || strings.Contains(out, "Machines:") {
		t.Errorf("no machine of another role: exit %d\n%s\n%s", code, out, errOut)
	}
}

// plan refuses what push refuses over a generated base, in the same words,
// so that CI says it before the merge; validate takes the file, which a
// render offline still uses.
func TestDescribePlanRefusesALayerAHubDoesNotKeep(t *testing.T) {
	file := pushable(t)
	workers := filepath.Join(filepath.Dir(file), "patches", "workers.yaml")
	if err := os.WriteFile(workers, []byte("machine:\n  install:\n    image: ghcr.io/siderolabs/installer:v1.14.7\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	url, ca := planHub(t, `{"observedAt":"2026-12-18T10:00:00Z","talosVersions":["v1.14.7"],"kubernetesVersions":["v1.36.3"],"health":"healthy","machines":{"total":3,"controlPlane":1,"worker":2,"ready":3}}`)
	for _, extra := range [][]string{nil, {"--detailed-exitcode"}} {
		code, out, errOut := minosctl(append([]string{"describe", "plan", "-f", file, "--cluster-id", "cl-1",
			"--hub-url", url, "--hub-ca-file", ca, "--token-file", tokenFile(t, goodToken, 0o600)}, extra...)...)
		if code != 1 || !strings.Contains(errOut, "(patches/workers.yaml): refused: sets machine.install.image, an image upgrades own") {
			t.Errorf("plan %v: exit %d\n%s\n%s", extra, code, out, errOut)
		}
	}
	if code, out, errOut := minosctl("describe", "validate", "-f", file); code != 0 {
		t.Errorf("validate: exit %d\n%s\n%s", code, out, errOut)
	}
}

// keptFiles is pushable as a hub keeps it, with one layer file's text
// replaced.
func keptFiles(t *testing.T, replaced, text string) string {
	t.Helper()
	dir := filepath.Dir(pushable(t))
	var files []map[string]string
	for _, p := range []string{"cluster.yaml", "patches/w-1.yaml", "patches/all.yaml", "patches/workers.yaml", "patches/gpu.yaml"} {
		b := readText(t, filepath.Join(dir, p))
		if p == replaced {
			b = text
		}
		files = append(files, map[string]string{"path": p, "text": b})
	}
	b, err := json.Marshal(files)
	if err != nil {
		t.Fatal(err)
	}
	return strings.Replace(keptDescription(`[]`), `[{"path":"cluster.yaml","text":"kept"}]`, string(b), 1)
}

const planView = `{"observedAt":"2026-12-18T10:00:00Z","talosVersions":["v1.14.7"],"kubernetesVersions":["v1.36.3"],"health":"healthy","machines":{"total":3,"controlPlane":1,"worker":2,"ready":3}}`

// The plan names the fields a push changes, by layer file, with the
// machines; its last line says that the hub checked the version.
func TestDescribePlanNamesFieldsAndMachines(t *testing.T) {
	url, ca := planHubDescription(t, planView, keptFiles(t, "patches/workers.yaml", "machine:\n  sysctls:\n    vm.max_map_count: \"262144\"\n"))
	code, out, errOut := minosctl("describe", "plan", "-f", pushable(t), "--cluster-id", "cl-1", "--detailed-exitcode",
		"--hub-url", url, "--hub-ca-file", ca, "--token-file", tokenFile(t, goodToken, 0o600))
	if code != 2 || !strings.HasPrefix(out, "Configuration: ") || !strings.Contains(out, "\n  patches/workers.yaml\n") ||
		!strings.Contains(out, `- machine.sysctls."vm.max_map_count"`) || !strings.Contains(out, "262144") || !strings.Contains(out, "w-1, w-2") ||
		!strings.HasSuffix(out, "Checked by minosd: this version can be applied.\n") || errOut != "" {
		t.Errorf("exit %d\n%s\n%s", code, out, errOut)
	}
}

// What a machine cannot take makes the plan fail, with the file, the line,
// the machine and the way out, and a push save nothing unless told to.
func TestDescribePlanFailsOnWhatAMachineCannotTake(t *testing.T) {
	const found = `{"problems":[{"severity":"error","file":"patches/workers.yaml","line":4,"document":"v1alpha1","path":"machine.nodeLabels","message":"already set in KubeNodeConfig","hint":"set it as labels of a KubeNodeConfig document","machines":["w-1","w-2"]},` +
		`{"severity":"warning","file":"patches/all.yaml","line":1,"message":"deprecated","machines":["cp-1","w-1","w-2"]}],"unseen":["w-2"],"unchecked":[]}`
	url, ca := planHubChecked(t, planView, keptFiles(t, "", ""), http.StatusOK, found)
	hub := []string{"--cluster-id", "cl-1", "--hub-url", url, "--hub-ca-file", ca, "--token-file", tokenFile(t, goodToken, 0o600)}
	for _, extra := range [][]string{nil, {"--detailed-exitcode"}} {
		code, out, errOut := minosctl(append(append([]string{"describe", "plan", "-f", pushable(t)}, hub...), extra...)...)
		want := `
error patches/workers.yaml:4  machine.nodeLabels
      w-1, w-2: already set in KubeNodeConfig. set it as labels of a
      KubeNodeConfig document
warning patches/all.yaml:1
      all 3 machines: deprecated

1 error: this version can't be applied.
  w-2: checked without the machine's own documents, which the hub does not know.
`
		if code != 1 || !strings.HasSuffix(out, want) {
			t.Errorf("%v: exit %d\n%s\n%s", extra, code, out, errOut)
		}
	}
	file := filepath.Join(describedCopy(t, false), "cluster.yaml")
	code, out, errOut := minosctl(append([]string{"describe", "push", "--force", "-f", file}, hub...)...)
	if code != 1 || !strings.Contains(errOut, "error patches/workers.yaml:4  machine.nodeLabels") || !strings.Contains(errOut, "nothing was saved: 1 error, so this version can't be applied") {
		t.Errorf("a push: exit %d\n%s\n%s", code, out, errOut)
	}
	// Told to, it goes on to the save, which this hub refuses to the token.
	code, _, errOut = minosctl(append([]string{"describe", "push", "--force", "--allow-errors", "-f", file}, hub...)...)
	if code != 1 || strings.Contains(errOut, "nothing was saved") || !strings.Contains(errOut, "403") {
		t.Errorf("a push told to: exit %d\n%s", code, errOut)
	}
}

// A hub without the check says so and the plan stands; a check that was
// refused or did not end is no green plan.
func TestDescribePlanWithoutTheHubsCheck(t *testing.T) {
	for name, c := range map[string]struct {
		status  int
		body    string
		code    int
		out, er string
	}{
		"an older hub":   {http.StatusNotFound, `{"title":"Not Found","status":404}`, 0, "Not checked by minosd: this hub is older", "warning: "},
		"no time":        {http.StatusServiceUnavailable, `{"title":"Service Unavailable","status":503,"detail":"the check took longer than the hub allows; try again"}`, 1, "", "the check took longer than the hub allows"},
		"not allowed":    {http.StatusForbidden, `{"title":"Forbidden","status":403}`, 1, "", "you may not ask the hub to check"},
		"a save refuses": {http.StatusUnprocessableEntity, `{"title":"Unprocessable","status":422,"problems":[{"where":"cluster.yaml: spec.machines[0]","what":"a UUID"}]}`, 1, "", "  cluster.yaml: spec.machines[0]: a UUID"},
	} {
		url, ca := planHubChecked(t, planView, keptFiles(t, "", ""), c.status, c.body)
		code, out, errOut := minosctl("describe", "plan", "-f", pushable(t), "--cluster-id", "cl-1", "--detailed-exitcode",
			"--hub-url", url, "--hub-ca-file", ca, "--token-file", tokenFile(t, goodToken, 0o600))
		if code != c.code || !strings.Contains(out, c.out) || !strings.Contains(errOut, c.er) || strings.Contains(out, "can be applied") {
			t.Errorf("%s: exit %d\n%s\n%s", name, code, out, errOut)
		}
	}
}

// The files are sent to be checked, so what a hub would refuse is refused
// here, and nothing is sent: this hub counts what it is asked to check.
func TestDescribePlanSendsNothingAHubWouldRefuse(t *testing.T) {
	file := pushable(t)
	if err := os.WriteFile(filepath.Join(filepath.Dir(file), "patches", "all.yaml"), []byte("cluster:\n  token: abcdef.0123456789abcdef\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	asked := false
	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked = true
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer ts.Close()
	ca := filepath.Join(t.TempDir(), "hub-ca.pem")
	if err := os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: ts.Certificate().Raw}), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{file, exampleDescription} {
		code, out, errOut := minosctl("describe", "plan", "-f", f, "--cluster-id", "cl-1", "--hub-url", ts.URL, "--hub-ca-file", ca, "--token-file", tokenFile(t, goodToken, 0o600))
		if code != 1 || asked || strings.Contains(out+errOut, "0123456789abcdef") || !strings.Contains(errOut, "refuse") {
			t.Errorf("%s: exit %d, asked %v\n%s\n%s", f, code, asked, out, errOut)
		}
	}
}
