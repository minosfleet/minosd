//go:build !manage

package main

import (
	"bytes"
	"errors"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The observe build refuses the manage mode: it has no engine to build.
func TestTheObserveBuildRefusesTheManageMode(t *testing.T) {
	if ok, err := newEngine(slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil)), true, nil); ok != nil || !errors.Is(err, errObserveOnly) {
		t.Errorf("the observe build's engine: %v, %v", ok, err)
	}
	if buildKind != "observe" {
		t.Errorf("the build says it is %q", buildKind)
	}
	if u, err := newUpdater(); u != nil || !errors.Is(err, errObserveOnly) {
		t.Errorf("the observe build's agent update: %v, %v", u, err)
	}
}

// The observe binary links no code of the engine: its symbols are read
// from a build of this package as a release builds it, and none is of
// package apply. It does link the Talos client library for its reads, and
// the Go linker keeps that library's ApplyConfiguration and its gRPC stub
// although nothing of the agent calls them (the static tests hold that:
// TestTheAgentReadsTheReviewedTalosTypes, TestObserveMakesNoWriteCall);
// they are counted and logged here, and a binary without the library's
// write is not claimed. The manage binary, built the same way, holds the
// engine: the check sees what it looks for.
func TestTheObserveBinaryLinksNoWriteCall(t *testing.T) {
	dir := t.TempDir()
	symbols := func(t *testing.T, tags, arch string) []string {
		t.Helper()
		out := filepath.Join(dir, "agent-"+tags+"-"+arch)
		args := []string{"build", "-trimpath", "-o", out}
		if tags != "" {
			args = append(args, "-tags="+tags)
		}
		cmd := exec.Command("go", append(args, ".")...)
		cmd.Env = append(os.Environ(), "CGO_ENABLED=0", "GOOS=linux", "GOARCH="+arch)
		if b, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("go build: %v\n%s", err, b)
		}
		nm, err := exec.Command("go", "tool", "nm", out).Output()
		if err != nil {
			t.Fatalf("go tool nm: %v", err)
		}
		var names []string
		for _, l := range strings.Split(string(nm), "\n") {
			if f := strings.Fields(l); len(f) >= 3 {
				names = append(names, f[len(f)-1])
			}
		}
		return names
	}
	count := func(names []string, what string) int {
		n := 0
		for _, s := range names {
			if strings.Contains(s, what) {
				n++
			}
		}
		return n
	}
	// Each architecture of the agent's images is built and read: a file
	// built for one only is not left unchecked.
	for _, arch := range agentPlatforms {
		t.Run(arch, func(t *testing.T) { observeBinaryOn(t, arch, symbols, count, dir) })
	}
}

// observeBinaryOn is TestTheObserveBinaryLinksNoWriteCall for one
// architecture.
func observeBinaryOn(t *testing.T, arch string, symbols func(*testing.T, string, string) []string, count func([]string, string) int, dir string) {
	obs, man := symbols(t, "", arch), symbols(t, "manage", arch)
	const engine = module + "/internal/agent/apply."
	if n := count(obs, engine); n != 0 {
		t.Errorf("the observe binary holds %d symbols of the engine", n)
	}
	if count(man, engine) == 0 {
		t.Error("the manage binary holds no symbol of the engine: the check is not looking")
	}
	// The agent update, the one patch of the agent's own Deployment, is
	// the engine's package: only the manage binary holds it.
	const update = engine + "(*SelfUpdate)."
	if n := count(obs, update); n != 0 {
		t.Errorf("the observe binary holds %d symbols of the agent update", n)
	}
	if count(man, update) == 0 {
		t.Error("the manage binary holds no symbol of the agent update: the check is not looking")
	}
	// The signature check and sigstore-go with it, the upgrade engine, its
	// nodes, the registry reads, the gates' read of the API servers and the
	// manifests sync: the manage binary only.
	for _, what := range []string{module + "/internal/agent/signature.", "github.com/sigstore/sigstore-go/",
		module + "/internal/agent/upgrade.", module + "/internal/agent/nodes.", module + "/internal/ocisig.", module + "/internal/agent/readyz.", module + "/internal/agent/apigate.",
		"github.com/google/go-containerregistry/pkg/v1/remote.",
		// The manifests sync, its server-side apply and its checks.
		module + "/internal/agent/msync.", "github.com/siderolabs/go-kubernetes/", "github.com/fluxcd/",
		"sigs.k8s.io/controller-runtime/"} {
		if n := count(obs, what); n != 0 {
			t.Errorf("the observe binary holds %d symbols of %s", n, what)
		}
		if count(man, what) == 0 {
			t.Errorf("the manage binary holds no symbol of %s: the check is not looking", what)
		}
	}
	// The manage group of the agent's Kubernetes certificate is named in
	// the manage build only (talosaccess): no byte of the observe binary
	// names it, so no certificate it signs can ask for it.
	for tags, want := range map[string]bool{"": false, "manage": true} {
		bin, err := os.ReadFile(filepath.Join(dir, "agent-"+tags+"-"+arch))
		if err != nil {
			t.Fatal(err)
		}
		if got := bytes.Contains(bin, []byte("minosd:manage")); got != want {
			t.Errorf("the binary of tags %q names the manage group: %v, want %v", tags, got, want)
		}
		if !bytes.Contains(bin, []byte("minosd:observe")) {
			t.Errorf("the binary of tags %q does not name the observe group: the check is not looking", tags)
		}
	}
	for _, lib := range []string{
		"pkg/machinery/client.(*Client).ApplyConfiguration",
		"pkg/machinery/api/machine.(*machineServiceClient).ApplyConfiguration",
	} {
		t.Logf("the observe binary links %d symbols %q of the Talos library, which nothing of the agent calls", count(obs, lib), lib)
	}
}

// The observe build never says on the link that it runs upgrade requests
// of kind kubernetes.
func TestTheObserveBuildSaysNoKubernetesUpgrade(t *testing.T) {
	if linkConfig(options{}, nil, nil).UpgradesKubernetes {
		t.Error("the observe build says upgrade_kubernetes")
	}
}

// The observe build never says on the link that it runs upgrade requests
// in steps.
func TestTheObserveBuildSaysNoSteps(t *testing.T) {
	if linkConfig(options{}, nil, nil).UpgradeSteps {
		t.Error("the observe build says upgrade_steps")
	}
}
