package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/api/memory"
	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/intent/intentview"
)

const oldDescription = "apiVersion: minosd.io/v1alpha1\nkind: Cluster\nmetadata: {name: example}\nspec:\n  base: imported\n  versions: {talos: v1.14.5, kubernetes: v1.35.1, contract: v1.14}\n" +
	"  machines:\n    - {name: cp, match: {hostname: m-a}, role: controlplane}\n  layers:\n    - {to: all, file: all.yaml}\n"

// beforeRead runs before the agent of convertHub gives its read.
var beforeRead atomic.Pointer[func()]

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
				if f := beforeRead.Load(); f != nil {
					(*f)()
				}
				m := func(uid, role string) intentview.ImportMachine {
					x := intentview.ImportMachine{ID: memory.MachineID(clusterID, uid), Role: role, Text: "version: v1alpha1\nmachine:\n  type: !kept\n", Contract: contract, SettingsReason: "secretInSettings"}
					if contract != "" {
						x.Settings, x.SettingsReason = "machine:\n  sysctls:\n    net.core.somaxconn: \"4096\"\n", ""
					}
					return x
				}
				if err := srv.ReadConfigImport(ci.Id, []intentview.ImportMachine{m("uid-a", "controlplane"), m("uid-b", "worker")},
					map[string]server.ConfigImportMachineReason{memory.MachineID(clusterID, "uid-c"): server.ConfigImportMachineReasonUnreachable}); err != nil && !strings.Contains(err.Error(), "no config import") {
					t.Error(err) // a stopped command deletes its import before the read comes
				}
			}
		}
	}()
	hubArgs := []string{"--cluster-id", clusterID, "--hub-url", url, "--hub-ca-file", ca, "--token-file", tokenFile(t, goodToken, 0o600)}
	return srv, func(args ...string) (int, string, string) { return minosctl(append(args, hubArgs...)...) }, clusterID
}

// A description over an imported base, of an earlier release, is refused
// with the way out; convert writes the cluster's description over a
// generated base, and it is pushed over the version it was read at.
func TestDescribeConvert(t *testing.T) {
	srv, run, id := convertHub(t, "1.14")
	old := t.TempDir()
	for n, text := range map[string]string{"cluster.yaml": oldDescription, "all.yaml": "machine:\n  sysctls:\n    net.core.somaxconn: \"1024\"\n"} {
		if err := os.WriteFile(filepath.Join(old, n), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	all := "machine:\n  sysctls:\n    net.core.somaxconn: \"1024\"\n"
	if err := srv.OldDescription(id, server.ClusterDescriptionWrite{File: "cluster.yaml", Files: []server.DescriptionFile{{Path: "cluster.yaml", Text: new(oldDescription)}, {Path: "all.yaml", Text: &all}}},
		"example", server.DescriptionVersions{Talos: "v1.14.5", Kubernetes: "v1.35.1", Contract: "v1.14"}, all); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(old, "cluster.yaml")
	if code, _, errOut := run("describe", "push", "-f", file); code != 1 || !strings.Contains(errOut, "imported is no more: minosctl describe convert") {
		t.Fatalf("push of the old description: %d\n%s", code, errOut)
	}
	if _, _, errOut := run("describe", "plan", "-f", file); !strings.Contains(errOut, "imported is no more: minosctl describe convert") {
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

	// The import was the command's own: it is gone.
	noImports(t, srv, id)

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

// noImports fails when the hub keeps a config import of the cluster.
func noImports(t *testing.T, srv *memory.Server, id string) {
	t.Helper()
	r, err := srv.ListConfigImports(context.Background(), server.ListConfigImportsRequestObject{ClusterId: id})
	if page, ok := r.(server.ListConfigImports200JSONResponse); err != nil || !ok || len(page.Items) != 0 {
		t.Errorf("imports left on the hub: %+v %v", r, err)
	}
}

// during runs f while a conversion waits for the machines' read.
func during(t *testing.T, f func()) {
	t.Helper()
	beforeRead.Store(&f)
	t.Cleanup(func() { beforeRead.Store(nil) })
}

// Files that come to the directory while the machines are read stay.
func TestDescribeConvertKeepsFilesThatCameMeanwhile(t *testing.T) {
	srv, run, id := convertHub(t, "1.14")
	out := t.TempDir()
	mine := filepath.Join(out, "cluster.yaml")
	during(t, func() {
		if err := os.WriteFile(mine, []byte("mine\n"), 0o600); err != nil {
			t.Error(err)
		}
	})
	code, _, errOut := run("describe", "convert", "--out", out)
	if code != 1 || !strings.Contains(errOut, "holds cluster.yaml") || !strings.Contains(errOut, "Nothing is written") {
		t.Errorf("convert: %d\n%s", code, errOut)
	}
	if b, err := os.ReadFile(mine); err != nil || string(b) != "mine\n" {
		t.Errorf("the owner's file: %v %q", err, b)
	}
	if es, err := os.ReadDir(out); err != nil || len(es) != 1 {
		t.Errorf("the directory: %v %v", es, err)
	}
	noImports(t, srv, id)
}

// A description that lacks a machine is written, named with what it lacks,
// and is no success: nothing is said of what applying it would change.
func TestDescribeConvertOfAPart(t *testing.T) {
	srv, run, id := convertHub(t, "1.14")
	during(t, func() {
		var machines []memory.ObservedMachine
		for _, m := range []struct {
			uid, host string
			role      server.MachineRole
		}{{"uid-a", "m-a", server.Controlplane}, {"uid-b", "", server.Worker}} {
			machines = append(machines, memory.ObservedMachine{UID: m.uid, Machine: server.Machine{Hostname: m.host, Role: m.role, Stage: server.MachineStageRunning, Ready: true, Addresses: []string{},
				Versions: server.MachineVersions{Talos: "v1.14.5", Kubelet: new("v1.35.1"), Extensions: []server.MachineExtension{}}, LastSeenAt: time.Now()}})
		}
		if err := srv.Observe(id, memory.Observation{AgentVersion: "v0.1.0", KubernetesVersion: "v1.35.1", Machines: machines,
			Health: server.ClusterHealth{Status: server.HealthStatusHealthy, Conditions: []server.HealthCondition{}, EtcdMembers: []server.EtcdMember{}}}); err != nil {
			t.Error(err)
		}
	})
	out := filepath.Join(t.TempDir(), "new")
	code, stdout, errOut := run("describe", "convert", "--out", out)
	if code != 1 || !strings.Contains(errOut, "parts are missing") || !strings.Contains(errOut, "machine m-b: ") {
		t.Errorf("convert: %d\n%s", code, errOut)
	}
	if strings.Contains(stdout, "changes nothing") {
		t.Errorf("said of files that lack a machine:\n%s", stdout)
	}
	if _, err := os.Stat(filepath.Join(out, "cluster.yaml")); err != nil {
		t.Error(err)
	}
}

// A stop while the machines are read leaves no import on the hub.
func TestDescribeConvertStoppedLeavesNoImport(t *testing.T) {
	srv, run, id := convertHub(t, "1.14")
	was := convertWait
	convertWait = 300 * time.Millisecond
	t.Cleanup(func() { convertWait = was })
	during(t, func() { time.Sleep(600 * time.Millisecond) })
	if code, _, errOut := run("describe", "convert", "--out", filepath.Join(t.TempDir(), "new")); code != 1 {
		t.Errorf("convert: %d\n%s", code, errOut)
	}
	noImports(t, srv, id)
}
