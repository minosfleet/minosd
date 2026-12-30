//go:build stand

package attach

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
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
	// detachRebootBound is the longest a control plane's own reboot takes.
	detachRebootBound = 6 * time.Minute
)

// detachDuringATry detaches while a control plane runs a change Talos only
// tries, as it does in the middle of an apply. Talos keeps what a machine
// runs with any configuration applied for good, so detach must write none:
// it says so and fails, Talos then takes the change back by itself, and the
// detach after this one finishes. That the change is gone for good the
// comparison with the snapshot of before attach shows.
//
// A machine that booted since a configuration was last applied to it for
// good, as every machine did after an upgrade of Talos, shows none that it
// keeps: detach cannot tell a try from anything else then, says that, and
// says it still when the try is over, until the machine reboots. The test
// does what detach tells the owner to do.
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
	keeps := showsKept(t, a, cp)
	want := "runs another configuration than it keeps"
	if !keeps {
		want = "does not say whether it keeps the configuration it runs"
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
	} else if !strings.Contains(report, cp+" "+want) {
		t.Errorf("detach during a try failed for another reason: %v\n%s", err, report)
	}
	for deadline := tried.Add(detachTryWindow + time.Minute); runs(); time.Sleep(3 * time.Second) {
		if time.Now().After(deadline) {
			t.Fatalf("%s still runs the change %s after it was given to try for %s: detach kept it", cp, time.Since(tried).Round(time.Second), detachTryWindow)
		}
	}
	t.Logf("detach during a try, %s after it began: refused; Talos took the change back %s after it began", took.Round(time.Second), time.Since(tried).Round(time.Second))
	if keeps {
		return
	}

	report, err = detach()
	if err == nil || !strings.Contains(report, cp+" "+want) || !strings.Contains(report, "Reboot it and run this again") {
		t.Errorf("detach after a try on a machine that shows no configuration it keeps: %v, want the refusal that says to reboot it\n%s", err, report)
	}
	long := *a
	long.Runner = ExecRunner{Timeout: detachRebootBound}
	rebooted := time.Now()
	mustTalosctl(t, &long, []string{cp}, "reboot")
	if err := health(a, facts, false); err != nil {
		t.Fatalf("the cluster is not healthy after the reboot of %s: %v", cp, err)
	}
	if runs() {
		t.Fatalf("%s runs the change on trial again after its reboot: it was kept", cp)
	}
	t.Logf("%s showed no configuration it keeps: detach refused it after the try too, and it rebooted, the cluster healthy %s later", cp, time.Since(rebooted).Round(time.Second))
}

// showsKept says whether Talos shows a configuration the machine keeps,
// beside the one it runs.
func showsKept(t *testing.T, a *Access, node string) bool {
	t.Helper()
	out, err := a.talosctl(context.Background(), []string{node}, "get", "machineconfig", "-o", "json")
	if err != nil {
		t.Fatalf("the configurations of %s cannot be listed", node)
	}
	ids := map[string]bool{}
	for dec := json.NewDecoder(bytes.NewReader(out)); ; {
		var r struct {
			Metadata struct {
				ID string `json:"id"`
			} `json:"metadata"`
		}
		if err := dec.Decode(&r); err == io.EOF {
			break
		} else if err != nil {
			t.Fatalf("the list of the configurations of %s is not JSON", node)
		}
		ids[r.Metadata.ID] = true
	}
	if !ids["v1alpha1"] {
		t.Fatalf("%s lists no configuration it runs", node)
	}
	return ids["persistent"]
}
