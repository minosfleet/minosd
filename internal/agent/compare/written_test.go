package compare

import (
	"fmt"
	"testing"

	"github.com/siderolabs/talos/pkg/machinery/config"
	"github.com/siderolabs/talos/pkg/machinery/config/configpatcher"
	"github.com/siderolabs/talos/pkg/machinery/config/machine"

	"github.com/minosfleet/minosd/internal/link/linkclient"
	"github.com/minosfleet/minosd/internal/talosbase"
)

// ours and theirs are a machine with a text patched in, by the patch the
// agent builds from the text's leaves and by Talos's own reading of it.
func oursAndTheirs(t *testing.T, raw []byte, text string) (ours, theirs config.Provider) {
	t.Helper()
	cfg, err := talosbase.Load(raw)
	if err != nil {
		t.Fatal(err)
	}
	built, err := Patch(leaves(t, text))
	if err != nil {
		t.Fatalf("no patch of %q: %v", text, err)
	}
	read, err := configpatcher.LoadPatch([]byte(text))
	if err != nil {
		t.Fatal(err)
	}
	if ours, err = apply(cfg, built); err != nil {
		t.Fatal(err)
	}
	if theirs, err = apply(cfg, read); err != nil {
		t.Fatal(err)
	}
	return ours, theirs
}

// The patch the agent builds says to Talos what the owner's text says,
// spelling included: a number, a date or a boolean in a field of text is the
// text as written, never a number written anew. The machine that holds it
// matches, and one that holds the other spelling differs.
func TestAValueIsPatchedAsTheTextWritesIt(t *testing.T) {
	raw := node(t, "1.13", machine.TypeWorker, "")
	places := map[string]string{
		"a node label":     "machine:\n  nodeLabels:\n    release: %s\n",
		"a sysctl":         "machine:\n  sysctls:\n    kernel.x: %s\n",
		"a variable":       "machine:\n  env:\n    V: %s\n",
		"an argument":      "machine:\n  kubelet:\n    extraArgs:\n      v: %s\n",
		"a list's element": "machine:\n  certSANs:\n    - %s\n",
		"a document":       "apiVersion: v1alpha1\nkind: EnvironmentConfig\nvariables:\n  V: %s\n",
	}
	for place, form := range places {
		for _, v := range []string{"1.10", "010", "0x10", "1_000", "1e3", "+5", "1.0", "2024-01-01", "True", "12345678901234567890123", "10", "true", `"1.10"`} {
			text := fmt.Sprintf(form, v)
			ours, theirs := oursAndTheirs(t, raw, text)
			d, err := talosbase.Equal(theirs, ours)
			if err != nil {
				t.Fatal(err)
			}
			if len(d) > 0 {
				t.Errorf("%s: %s: the patch gives another value than the text at %v", place, v, d)
			}
		}
	}
	text := "machine:\n  nodeLabels:\n    release: 1.10\n"
	for held, state := range map[string]linkclient.PathState{`"1.10"`: linkclient.Matches, `"1.1"`: linkclient.Differs} {
		got, err := Machine(node(t, "1.13", machine.TypeWorker, "machine:\n  nodeLabels:\n    release: "+held+"\n"), tags["1.13"], leaves(t, text))
		if err != nil {
			t.Fatal(err)
		}
		check(t, got, []want{{"v1alpha1 machine.nodeLabels.release", state, ""}})
	}
}

// Two layers' lists that Talos appends keep each element as its layer
// writes it.
func TestAListOfTwoLayersKeepsEachElementAsWritten(t *testing.T) {
	part := func(layer, text string) Part {
		return Part{Layer: layer, Leaves: leaves(t, text), target: linkclient.Layer{Rank: linkclient.RankRole, Role: "worker"}}
	}
	got, _, err := Effective([]Part{part("", "machine:\n  certSANs: [1.10]\n"), part("l", "machine:\n  certSANs: [010]\n")}, Facts{RoleKnown: true})
	if err != nil {
		t.Fatal(err)
	}
	p, err := Patch(got)
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := talosbase.Load(node(t, "1.13", machine.TypeWorker, ""))
	if err != nil {
		t.Fatal(err)
	}
	if cfg, err = apply(cfg, p); err != nil {
		t.Fatal(err)
	}
	if sans := fmt.Sprint(cfg.RawV1Alpha1().MachineConfig.MachineCertSANs); sans != "[1.10 010]" {
		t.Errorf("the machine gets %s", sans)
	}
}
