package main

import (
	"bytes"
	"context"
	"encoding/pem"
	"errors"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/getkin/kin-openapi/openapi3filter"

	"github.com/minosfleet/minosd/internal/api/httpapi"
	"github.com/minosfleet/minosd/internal/api/memory"
	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/intent/intentview"
)

// intentHub is testHub with its in-memory server, and two clusters: one
// without machines, and one whose three machines are on Talos 1.14 and
// whose agent reported settings without the old fields.
func intentHub(t *testing.T) (url, caFile, empty, onLine string) {
	t.Helper()
	return intentHubOn(t, memory.New(time.Millisecond))
}

// intentHubOn is intentHub over a server the test holds.
func intentHubOn(t *testing.T, srv *memory.Server) (url, caFile, empty, onLine string) {
	t.Helper()
	ctx := context.Background()
	authenticate := func(_ context.Context, in *openapi3filter.AuthenticationInput) error {
		if in.RequestValidationInput.Request.Header.Get("Authorization") == "Bearer "+goodToken {
			return nil
		}
		return errors.New("refused")
	}
	h, err := httpapi.NewHandler(srv, httpapi.Options{Authenticate: authenticate, Auditor: srv})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewTLSServer(h)
	t.Cleanup(ts.Close)
	caFile = filepath.Join(t.TempDir(), "hub-ca.pem")
	if err := os.WriteFile(caFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: ts.Certificate().Raw}), 0o600); err != nil {
		t.Fatal(err)
	}
	cluster := func(name string) string {
		r, err := srv.CreateCluster(ctx, server.CreateClusterRequestObject{Body: &server.ClusterCreate{Name: name}})
		if err != nil {
			t.Fatal(err)
		}
		c, ok := r.(server.CreateCluster201JSONResponse)
		if !ok {
			t.Fatalf("create cluster: %T", r)
		}
		return c.Body.Id
	}
	empty, onLine = cluster("empty"), cluster("on-1-14")
	r, err := srv.CreateJoinToken(ctx, server.CreateJoinTokenRequestObject{ClusterId: onLine, Body: &server.JoinTokenCreate{ExpiresAt: time.Now().Add(time.Hour)}})
	if err != nil {
		t.Fatal(err)
	}
	tok, ok := r.(server.CreateJoinToken201JSONResponse)
	if !ok {
		t.Fatalf("join token: %T", r)
	}
	if _, err := srv.UseJoinToken(tok.Body.Secret); err != nil {
		t.Fatal(err)
	}
	var machines []memory.ObservedMachine
	for i, role := range []server.MachineRole{server.Controlplane, server.Worker, server.Worker} {
		machines = append(machines, memory.ObservedMachine{UID: "uid-" + string(rune('a'+i)), Machine: server.Machine{
			Hostname: "m-" + string(rune('a'+i)), Role: role, Stage: server.MachineStageRunning, Ready: true, Addresses: []string{},
			Versions: server.MachineVersions{Talos: "v1.14.5", Kubelet: new("v1.35.1"), Extensions: []server.MachineExtension{}}, LastSeenAt: time.Now(),
		}})
	}
	err = srv.Observe(onLine, memory.Observation{
		AgentVersion: "v0.1.0", KubernetesVersion: "v1.35.1", Machines: machines,
		Health:  server.ClusterHealth{Status: server.HealthStatusHealthy, Conditions: []server.HealthCondition{}, EtcdMembers: []server.EtcdMember{}},
		Rewrite: &intentview.RewriteFacts{RoleHolders: []string{memory.MachineID(onLine, "uid-a")}, HoldersKnown: true, MembersRead: true},
		Settings: &server.ClusterSettings{Read: server.SettingsReadReported, Machines: 3, NotRead: []string{}, Sections: []server.SettingsSection{{Name: "KubeNodeConfig labels",
			Settings: []server.Setting{{Document: "KubeNodeConfig", Path: "labels{=node-role.kubernetes.io/control-plane}", Kind: server.SettingKindLabel, Machines: 1,
				Variants: []server.SettingVariant{{Value: new(""), Machines: 1, MachineIds: []string{}}}}}}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	return ts.URL, caFile, empty, onLine
}

func patchesFile(t *testing.T, text string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "patches.yaml")
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// validationTimeout sets the bound the in-memory hub gives one validation,
// for one test. No test of this package runs in parallel.
func validationTimeout(t *testing.T, d time.Duration) {
	was := intentview.ValidationTimeout
	intentview.ValidationTimeout = d
	t.Cleanup(func() { intentview.ValidationTimeout = was })
}

func TestIntentFormatAndRewrite(t *testing.T) {
	// The first rewrite of a process generates Talos configurations for its
	// validation. Under the race detector, beside other test processes on a
	// runner of two cores, that took more than the 10 s the hub gives a
	// validation, and the hub answered 503. The bound is not what this test
	// is about; TestARewritePastTheBoundSaysSo is.
	validationTimeout(t, time.Minute)
	url, ca, empty, onLine := intentHub(t)
	hub := []string{"--hub-url", url, "--hub-ca-file", ca, "--token-file", tokenFile(t, goodToken, 0o600)}
	run := func(args ...string) (int, string, string) {
		return minosctl(append(args, hub...)...)
	}
	messy := patchesFile(t, "cluster:\n    apiServer:\n        extraArgs:\n            a: '1'\nmachine:\n    sysctls:\n        b: '2' # kept\n")

	t.Run("format prints the new text, and the changes to standard error", func(t *testing.T) {
		code, out, errOut := run("config", "format", "--cluster-id", empty, "-f", messy)
		if code != 0 || out != "cluster:\n  apiServer:\n    extraArgs:\n      a: \"1\"\nmachine:\n  sysctls:\n    b: \"2\" # kept\n" {
			t.Fatalf("code %d\n%s\n%s", code, out, errOut)
		}
		if !strings.Contains(errOut, "indentation, quoting") || !strings.Contains(errOut, "Formatted: 1 change; nothing is saved") {
			t.Errorf("stderr: %s", errOut)
		}
	})
	t.Run("--schema-order and --diff", func(t *testing.T) {
		code, out, errOut := run("config", "format", "--cluster-id", empty, "-f", messy, "--schema-order", "--diff")
		if code != 0 || !strings.Contains(out, "- cluster:\n") || !strings.Contains(out, "+ cluster:\n") {
			t.Fatalf("code %d\n%s\n%s", code, out, errOut)
		}
		for _, l := range strings.Split(strings.TrimSuffix(out, "\n"), "\n") {
			if !strings.HasPrefix(l, "- ") && !strings.HasPrefix(l, "+ ") {
				t.Errorf("a line that does not change is printed: %q", l)
			}
		}
		if !strings.Contains(errOut, "cluster moves to its place in Talos's order") {
			t.Errorf("stderr: %s", errOut)
		}
	})
	t.Run("rewrite moves the fields on a cluster of Talos 1.14", func(t *testing.T) {
		code, out, errOut := run("config", "migrate", "--cluster-id", onLine, "-f", patchesFile(t, "machine:\n  nodeLabels:\n    tier: web\n"))
		if code != 0 || out != "apiVersion: v1alpha1\nkind: KubeNodeConfig\nlabels:\n  tier: web\n" {
			t.Fatalf("code %d\n%s\n%s", code, out, errOut)
		}
		if !strings.Contains(errOut, "Migrated to Talos 1.14") {
			t.Errorf("stderr: %s", errOut)
		}
	})
	t.Run("a refused rewrite says why, prints no text and exits 1", func(t *testing.T) {
		code, out, errOut := run("config", "migrate", "--cluster-id", empty, "-f", patchesFile(t, "machine:\n  nodeLabels:\n    tier: web\n"))
		if code != 1 || out != "" || !strings.Contains(errOut, "the cluster's agent is pending") || !strings.Contains(errOut, "Failed: the hub leaves the text as it is") {
			t.Fatalf("code %d\n%s\n%s", code, out, errOut)
		}
	})
	t.Run("a text a save refuses is said by line and reason, never by value", func(t *testing.T) {
		code, out, errOut := run("config", "format", "--cluster-id", empty, "-f", patchesFile(t, "cluster:\n  secret: c2VjcmV0LXZhbHVl\n"))
		if code != 1 || out != "" || !strings.Contains(errOut, "line 2 cluster.secret: redactedPath") || strings.Contains(errOut, "c2VjcmV0") {
			t.Fatalf("code %d\n%s\n%s", code, out, errOut)
		}
	})
	t.Run("a document of the agent's names is refused with what to do instead", func(t *testing.T) {
		code, out, errOut := run("config", "format", "--cluster-id", empty, "-f", patchesFile(t, "machine:\n  sysctls:\n    a: \"1\"\n---\napiVersion: v1alpha1\nkind: ContainerConfig\nname: minosd-agent\nimage: !remove\n"))
		want := "line 5: agentDocument (names starting with minosd-agent are kept for the minosd agent; give the document another name)\n"
		if code != 1 || out != "" || !strings.Contains(errOut, want) {
			t.Fatalf("code %d\n%s\n%s", code, out, errOut)
		}
	})
	t.Run("nothing to change", func(t *testing.T) {
		code, out, errOut := run("config", "format", "--cluster-id", empty, "-f", patchesFile(t, "machine:\n  sysctls:\n    a: \"1\"\n"), "--diff")
		if code != 0 || out != "" || !strings.Contains(errOut, "Nothing to change") {
			t.Fatalf("code %d\n%q\n%s", code, out, errOut)
		}
	})
	t.Run("wrong usage", func(t *testing.T) {
		for _, args := range [][]string{
			{"config", "format", "-f", messy},
			{"config", "format", "--cluster-id", empty},
			{"config", "migrate", "--cluster-id", empty, "-f", messy, "--schema-order"},
			{"config", "format", "--cluster-id", empty, "-f", messy, "--diff", "--output", "json"},
		} {
			if code, _, errOut := run(args...); code != 2 {
				t.Errorf("%q: code %d: %s", args, code, errOut)
			}
		}
		if code, _, _ := minosctl("config", "tidy"); code != 2 {
			t.Errorf("an unknown config command: code %d", code)
		}
	})
}

func TestARewritePastTheBoundSaysSo(t *testing.T) {
	// The validation's time is over before it begins.
	validationTimeout(t, -time.Second)
	url, ca, _, onLine := intentHub(t)
	code, out, errOut := minosctl("config", "migrate", "--cluster-id", onLine, "-f", patchesFile(t, "machine:\n  nodeLabels:\n    tier: web\n"),
		"--hub-url", url, "--hub-ca-file", ca, "--token-file", tokenFile(t, goodToken, 0o600))
	if code != 1 || out != "" || !strings.Contains(errOut, "the hub answered 503: the rewrite's validation took longer than the hub allows") || strings.Contains(errOut, "token") {
		t.Fatalf("code %d\n%s\n%s", code, out, errOut)
	}
}

func TestALongDiffIsNotMade(t *testing.T) {
	url, ca, empty, _ := intentHub(t)
	defer func(n int) { maxDiffCells = n }(maxDiffCells)
	maxDiffCells = 1
	if lineDiff("a\nb\n", "c\nd\n") != nil {
		t.Fatal("a comparison past the bound was made")
	}
	code, out, errOut := minosctl("config", "format", "--cluster-id", empty, "-f", patchesFile(t, "machine:\n    sysctls:\n        a: '1'\n        b: '2'\n"), "--diff",
		"--hub-url", url, "--hub-ca-file", ca, "--token-file", tokenFile(t, goodToken, 0o600))
	if code != 0 || out != "machine:\n  sysctls:\n    a: \"1\"\n    b: \"2\"\n" || !strings.Contains(errOut, "too long to compare") {
		t.Fatalf("code %d\n%s\n%s", code, out, errOut)
	}
}

func TestLineDiff(t *testing.T) {
	got := strings.Join(lineDiff("a\nb\nc\n", "a\nx\nc\nd\n"), "|")
	if want := "  a|- b|+ x|  c|+ d"; got != want {
		t.Errorf("%q, want %q", got, want)
	}
}

// noSpace is standard output on a full disk.
type noSpace struct{}

func (noSpace) Write([]byte) (int, error) { return 0, errors.New("no space left on device") }

// A result that could not be written, `> FILE` on a full disk, is no
// success: each form of intent format fails and says so, and never that
// the text was formatted.
func TestIntentFormatThatCannotBeWritten(t *testing.T) {
	url, ca, empty, _ := intentHub(t)
	f := patchesFile(t, "machine:\n    network:\n        hostname: x\n")
	for _, extra := range [][]string{nil, {"--diff"}, {"--output", "json"}} {
		var errOut bytes.Buffer
		args := append([]string{"config", "format", "--cluster-id", empty, "-f", f, "--hub-url", url, "--hub-ca-file", ca, "--token-file", tokenFile(t, goodToken, 0o600)}, extra...)
		if code := run(context.Background(), args, noSpace{}, &errOut); code != 1 || !strings.Contains(errOut.String(), "could not be written: no space left on device") || strings.Contains(errOut.String(), "Formatted") {
			t.Errorf("%v: exit %d %s", extra, code, errOut.String())
		}
	}
}
