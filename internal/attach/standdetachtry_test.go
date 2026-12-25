//go:build stand

package attach

import (
	"bytes"
	"context"
	"os"
	"strings"
	"testing"
	"time"
)

// The setting a control plane tries while the stand is detached, and how
// long Talos holds the try: longer than detach needs to come to it.
const (
	detachTrySysctl = "net.ipv4.tcp_fin_timeout"
	detachTryWindow = 3 * time.Minute
)

// detachDuringATry detaches while a control plane runs a change Talos only
// tries, as it does in the middle of an apply. Talos keeps what a machine
// runs with any configuration applied for good, so detach must write none:
// it says so and fails, Talos then takes the change back by itself, and the
// detach after this one finishes. That the change is gone for good the
// comparison with the snapshot of before attach shows.
func detachDuringATry(t *testing.T, a *Access, facts *Facts, detach func() (string, error)) {
	t.Helper()
	cp := ""
	for _, n := range facts.Nodes {
		if n.ControlPlane {
			cp = n.Address
			break
		}
	}
	runs := func() bool {
		out, err := a.talosctl(context.Background(), []string{cp}, "get", "machineconfig", "v1alpha1", "-o", "json")
		if err != nil {
			t.Fatalf("the configuration of %s cannot be read", cp)
		}
		return bytes.Contains(out, []byte(detachTrySysctl))
	}
	if runs() {
		t.Fatalf("%s sets %s already", cp, detachTrySysctl)
	}
	file := t.TempDir() + "/try.yaml"
	if err := os.WriteFile(file, []byte("machine:\n  sysctls:\n    "+detachTrySysctl+": \"59\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	tried := time.Now()
	mustTalosctl(t, a, []string{cp}, "patch", "machineconfig", "--patch", "@"+file, "--mode=try", "--timeout="+detachTryWindow.String())
	if !runs() {
		t.Fatalf("%s does not run the change it was given to try", cp)
	}
	report, err := detach()
	took := time.Since(tried)
	if took >= detachTryWindow {
		t.Fatalf("detach took %s, longer than the try: this run shows nothing", took.Round(time.Second))
	}
	if err == nil {
		t.Errorf("detach during a try succeeded:\n%s", report)
	} else if !strings.Contains(report, "runs another configuration than it keeps") {
		t.Errorf("detach during a try failed for another reason: %v\n%s", err, report)
	}
	for deadline := tried.Add(detachTryWindow + time.Minute); runs(); time.Sleep(3 * time.Second) {
		if time.Now().After(deadline) {
			t.Fatalf("%s still runs the change %s after it was given to try for %s: detach kept it", cp, time.Since(tried).Round(time.Second), detachTryWindow)
		}
	}
	t.Logf("detach during a try, %s after it began: refused; Talos took the change back %s after it began", took.Round(time.Second), time.Since(tried).Round(time.Second))
}
