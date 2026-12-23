package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/api/memory"
	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/intent/intentview"
)

const oldDescription = "apiVersion: minosd.io/v1alpha1\nkind: Cluster\nmetadata: {name: example}\nspec:\n  base: imported\n  versions: {talos: v1.14.5, kubernetes: v1.35.1, contract: v1.14}\n" +
	"  machines:\n    - {name: cp, match: {hostname: m-a}, role: controlplane}\n  layers:\n    - {to: all, file: all.yaml}\n"

// convertHub is a hub with a cluster of three machines whose agent reads
// them for every import: m-a and m-b with settings as given, m-c not.
func convertHub(t *testing.T, contract string) (srv *memory.Server, run func(args ...string) (int, string, string), clusterID string) {
	t.Helper()
	was := convertPoll
	convertPoll = 5 * time.Millisecond
	t.Cleanup(func() { convertPoll = was })
	srv = memory.New(time.Millisecond)
	url, ca, _, clusterID := intentHubOn(t, srv)
	if err := srv.SayConfigImport(clusterID, "allowed"); err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithCancel(context.Background())
	done := make(chan struct{})
	t.Cleanup(func() { stop(); <-done })
	go func() {
		defer close(done)
		read := map[string]bool{}
		for ctx.Err() == nil {
			time.Sleep(5 * time.Millisecond)
			r, err := srv.ListConfigImports(ctx, server.ListConfigImportsRequestObject{ClusterId: clusterID})
			page, ok := r.(server.ListConfigImports200JSONResponse)
			if err != nil || !ok {
				continue
			}
			for _, ci := range page.Items {
				if read[ci.Id] || ci.State != server.ConfigImportStatePending {
					continue
				}
				read[ci.Id] = true
				m := func(uid, role string) intentview.ImportMachine {
					x := intentview.ImportMachine{ID: memory.MachineID(clusterID, uid), Role: role, Text: "version: v1alpha1\nmachine:\n  type: !kept\n", Contract: contract, SettingsReason: "secretInSettings"}
					if contract != "" {
						x.Settings, x.SettingsReason = "machine:\n  sysctls:\n    net.core.somaxconn: \"4096\"\n", ""
					}
					return x
				}
				if err := srv.ReadConfigImport(ci.Id, []intentview.ImportMachine{m("uid-a", "controlplane"), m("uid-b", "worker")},
					map[string]server.ConfigImportMachineReason{memory.MachineID(clusterID, "uid-c"): server.ConfigImportMachineReasonUnreachable}); err != nil {
					t.Error(err)
				}
			}
		}
	}()
	hubArgs := []string{"--cluster-id", clusterID, "--hub-url", url, "--hub-ca-file", ca, "--token-file", tokenFile(t, goodToken, 0o600)}
	return srv, func(args ...string) (int, string, string) { return minosctl(append(args, hubArgs...)...) }, clusterID
}

// A description over an imported base is written again over a generated
// one, and pushed over the version it was read at; plan and push of the
// old one say that its base ends.
func TestDescribeConvert(t *testing.T) {
	_, run, _ := convertHub(t, "1.14")
	old := t.TempDir()
	for n, text := range map[string]string{"cluster.yaml": oldDescription, "all.yaml": "machine:\n  sysctls:\n    net.core.somaxconn: \"1024\"\n"} {
		if err := os.WriteFile(filepath.Join(old, n), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	file := filepath.Join(old, "cluster.yaml")
	if code, _, errOut := run("describe", "push", "-f", file); code != 0 || !strings.Contains(errOut, "base: imported ends in the next release") {
		t.Fatalf("push of the old description: %d\n%s", code, errOut)
	}
	if _, _, errOut := run("describe", "plan", "-f", file); !strings.Contains(errOut, "base: imported ends in the next release") {
		t.Errorf("plan of the old description:\n%s", errOut)
	}

	// The owner's own files stay.
	if code, _, errOut := run("describe", "convert", "--out", old); code != 1 || !strings.Contains(errOut, "convert into a new directory") {
		t.Errorf("into the old directory: %d\n%s", code, errOut)
	}
	out := filepath.Join(t.TempDir(), "new")
	code, stdout, errOut := run("describe", "convert", "--out", out)
	if code != 0 {
		t.Fatalf("convert: %d\n%s\n%s", code, stdout, errOut)
	}
	for _, want := range []string{
		"over base: generated, contract 1.14",
		"it changes nothing on 2 of the 2 machines read",
		"m-c: not in the description, its configuration was not read (unreachable)",
		"m-a: not compared with the cluster's intent: the files hold what the machine runs",
		"Nothing is saved on the hub until you push them: minosctl describe push\n",
	} {
		if !strings.Contains(stdout, want) {
			t.Errorf("not said: %q in\n%s", want, stdout)
		}
	}
	b, err := os.ReadFile(filepath.Join(out, "cluster.yaml"))
	if err != nil || !strings.Contains(string(b), "base: generated") || !strings.Contains(string(b), "m-b") || strings.Contains(string(b), "m-c") {
		t.Fatalf("the description: %v\n%s", err, b)
	}
	if b, err := os.ReadFile(file); err != nil || string(b) != oldDescription {
		t.Errorf("the old file: %v\n%s", err, b)
	}

	// The push replaces the version read, not a later one.
	last, err := readPulled(out)
	if err != nil || last == nil || last.Version != 1 || last.Export {
		t.Fatalf("the record: %+v %v", last, err)
	}
	next := filepath.Join(t.TempDir(), "late")
	if code, _, errOut := run("describe", "convert", "--out", next); code != 0 {
		t.Fatalf("a second convert: %d %s", code, errOut)
	}
	code, stdout, errOut = run("describe", "push", "-f", filepath.Join(out, "cluster.yaml"))
	if code != 0 || !strings.Contains(stdout, "saved as version 2") || strings.Contains(errOut, "warning: base") {
		t.Errorf("push of the converted: %d\n%s\n%s", code, stdout, errOut)
	}
	late := filepath.Join(next, "cluster.yaml")
	if b, err = os.ReadFile(late); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(late, append(b, "# mine\n"...), 0o644); err != nil {
		t.Fatal(err)
	}
	if code, _, errOut := run("describe", "push", "-f", late); code != 1 || !strings.Contains(errOut, "changed since your pull") {
		t.Errorf("push over a later version: %d\n%s", code, errOut)
	}
	if code, _, errOut := run("describe", "convert", "--out", filepath.Join(t.TempDir(), "again")); code != 1 || !strings.Contains(errOut, "nothing to convert") {
		t.Errorf("convert of a converted one: %d\n%s", code, errOut)
	}
}

// A cluster with no description and no intent is described from its
// machines: nothing was asked of them, and the first push is a create.
func TestDescribeConvertOfAClusterWithoutAnIntent(t *testing.T) {
	_, run, _ := convertHub(t, "1.14")
	out := filepath.Join(t.TempDir(), "new")
	code, stdout, errOut := run("describe", "convert", "--out", out)
	if code != 0 || strings.Contains(stdout, "what was asked of it") || strings.Contains(stdout, "--replace-intent") {
		t.Fatalf("convert: %d\n%s\n%s", code, stdout, errOut)
	}
	if last, err := readPulled(out); err != nil || last == nil || !last.Export || last.IntentVersion != nil {
		t.Errorf("the record: %+v %v", last, err)
	}
	if code, stdout, errOut = run("describe", "push", "-f", filepath.Join(out, "cluster.yaml")); code != 0 || !strings.Contains(stdout, "saved as version 1") {
		t.Errorf("its push: %d\n%s\n%s", code, stdout, errOut)
	}
}

// A machine without settings stops the conversion, named with its reason,
// and nothing is written.
func TestDescribeConvertSaysWhichMachineHasNoSettings(t *testing.T) {
	_, run, _ := convertHub(t, "")
	out := filepath.Join(t.TempDir(), "new")
	code, _, errOut := run("describe", "convert", "--out", out)
	if code != 1 || !strings.Contains(errOut, "m-a: secretInSettings") || !strings.Contains(errOut, "m-b: secretInSettings") {
		t.Errorf("convert: %d\n%s", code, errOut)
	}
	if _, err := os.Stat(out); !os.IsNotExist(err) {
		t.Errorf("something is written: %v", err)
	}
}

// An owner's refusal of config imports is said as such.
func TestDescribeConvertWhereImportsAreForbidden(t *testing.T) {
	srv, run, id := convertHub(t, "1.14")
	if err := srv.SayConfigImport(id, "forbidden"); err != nil {
		t.Fatal(err)
	}
	if code, _, errOut := run("describe", "convert", "--out", filepath.Join(t.TempDir(), "new")); code != 1 || !strings.Contains(errOut, "forbids config imports") {
		t.Errorf("convert: %d\n%s", code, errOut)
	}
}
