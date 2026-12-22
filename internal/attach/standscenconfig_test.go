//go:build stand

package attach

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/api/client"
)

// scenKernelArgsConflict is the word of an upgrade request for a machine
// whose extraKernelArgs stand beside grubUseUKICmdline: true, as the API
// gives it.
const scenKernelArgsConflict = "kernelArgsConflict"

// scenPutConfig gives a machine the configuration it held before.
func scenPutConfig(ctx context.Context, a *Access, address string, raw []byte) error {
	args := []string{"--talosconfig", a.Talosconfig}
	if a.TalosContext != "" {
		args = append(args, "--context", a.TalosContext)
	}
	args = append(args, "--nodes", address, "apply-config", "--mode", "no-reboot", "--file", "/dev/stdin")
	cmd := exec.CommandContext(ctx, a.talosctlBin(), args...)
	cmd.Stdin = bytes.NewReader(raw)
	if _, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("the configuration of %s was not given back: %w", address, err)
	}
	return nil
}

// e2eScenInstallerRefuses holds that an upgrade of Talos asks what the
// installer will ask before it touches a machine: the last machine of the
// rollout gets kernel arguments beside grubUseUKICmdline: true, by hand (a
// running Talos takes it, its installer does not), and one request of
// every machine must end failed with no machine changed, naming that
// machine and the conflict. The configuration is then given back.
func e2eScenInstallerRefuses(t *testing.T, r *e2eScenTalosRun, base string, facts *Facts, body client.UpgradeRequestCreate, versions func() map[string]string) {
	t.Helper()
	ctx := context.Background()
	var last Node
	for _, n := range facts.Nodes {
		if !n.ControlPlane {
			last = n
		}
	}
	was := versions()
	held, err := machineConfigs(ctx, r.a, &Facts{Nodes: []Node{last}})
	if err != nil {
		t.Fatal(err)
	}
	back := false
	giveBack := func() {
		if back {
			return
		}
		if err := scenPutConfig(ctx, r.a, last.Address, held[last.Address]); err != nil {
			t.Errorf("THE STAND KEEPS THE KERNEL ARGUMENTS OF THE STEP: %v", err)
			return
		}
		back = true
	}
	r.cleanup.add(giveBack)
	file := t.TempDir() + "/install.yaml"
	if err := os.WriteFile(file, []byte("machine:\n  install:\n    grubUseUKICmdline: true\n    extraKernelArgs:\n      - minosd.e2e=1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	mustTalosctl(t, r.a, []string{last.Address}, "patch", "machineconfig", "--patch", "@"+file, "--mode=no-reboot")

	var ur client.UpgradeRequest
	for deadline := time.Now().Add(5 * time.Minute); ; time.Sleep(5 * time.Second) {
		var raw json.RawMessage
		code := r.hub.callWith(http.MethodPost, base+"/upgrade-requests", body, &raw)
		if code/100 == 2 {
			if err := json.Unmarshal(raw, &ur); err != nil {
				t.Fatal("the request's answer cannot be read")
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the request is refused with %d after 5 minutes: %s", code, e2eProblem(raw))
		}
	}
	id := ur.Id
	for deadline := time.Now().Add(10 * time.Minute); ur.State != client.UpgradeDone && ur.State != client.UpgradeFailed && ur.State != client.UpgradeCanceled; time.Sleep(3 * time.Second) {
		ur = client.UpgradeRequest{}
		if code := r.hub.call(http.MethodGet, base+"/upgrade-requests/"+id, nil, nil, &ur); code != http.StatusOK {
			t.Fatalf("reading the request: %d", code)
		}
		if time.Now().After(deadline) {
			t.Fatalf("the request is %s after 10 minutes; want failed before a machine is touched.\nThe agent's log:\n%s", ur.State, r.agentLog())
		}
	}
	named := ""
	for _, m := range ur.Machines {
		if m.Reason != nil && *m.Reason == scenKernelArgsConflict {
			named = m.Machine
		}
		if m.State == client.MachineUpgradeDone || m.StartedAt != nil {
			t.Errorf("kernel arguments: %s is %s; want no machine begun", m.Machine, m.State)
		}
	}
	because := ""
	if ur.RefusedBecause != nil {
		because = *ur.RefusedBecause
	}
	if ur.State != client.UpgradeFailed || because != scenKernelArgsConflict || named != last.Address {
		t.Errorf("kernel arguments: the request ended %s, refused because of %q, the conflict named at %q; want failed, %s, at %s", ur.State, because, named, scenKernelArgsConflict, last.Address)
	}
	for addr, v := range versions() {
		if v != was[addr] {
			t.Errorf("kernel arguments: %s runs %s after the refused request; want %s", addr, v, was[addr])
		}
	}
	giveBack()
	if t.Failed() {
		t.FailNow()
	}
	t.Logf("kernel arguments: a configuration the installer refuses, at %s, ended the request with no machine changed", last.Address)
}
