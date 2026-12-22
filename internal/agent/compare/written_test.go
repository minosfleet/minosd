package compare

import (
	"context"
	"fmt"
	"testing"

	"github.com/siderolabs/talos/pkg/machinery/config"
	"github.com/siderolabs/talos/pkg/machinery/config/configpatcher"
	"github.com/siderolabs/talos/pkg/machinery/config/machine"

	"github.com/minosfleet/minosd/internal/intent"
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

// A machine that holds what Talos reads from the text matches it, whatever
// the text's spelling and the field's type, also a whole number written as a
// float in a field without a type, which Talos keeps as an integer and will
// not merge a float over. So does a machine given the same value in another
// spelling (as an agent once wrote it: the value read and written again)
// where Talos takes the two for one; where it does not, as in a field of
// text, the machine differs. No spelling is invalid.
func TestAMachineMatchesWhatTalosReadsFromTheText(t *testing.T) {
	raw := node(t, "1.13", machine.TypeWorker, "")
	spellings := []string{"1.0", "1e3", "5.", "0.0", "!!float 1", "1e20", "1.10", "010", "0x10", "1_000", "+5", "True", "true", "5", "~", "12345678901234567890123", `"1.0"`}
	same := map[string]bool{}
	for place, form := range map[string]string{
		"text":               "machine:\n  sysctls:\n    a: %s\n",
		"text in a list":     "machine:\n  certSANs:\n    - %s\n",
		"no type":            "machine:\n  kubelet:\n    extraConfig:\n      a: %s\n      b: 1.0\n",
		"no type, in a list": "machine:\n  kubelet:\n    extraConfig:\n      l:\n        - {a: %s}\n        - 2.0\n",
		"replaced whole":     "cluster:\n  apiServer:\n    auditPolicy:\n      a: %s\n      b: 1.0\n",
	} {
		for _, v := range spellings {
			if v == "~" && place == "text in a list" {
				continue
			}
			text := fmt.Sprintf(form, v)
			ls := leaves(t, text)
			_, now := oursAndTheirs(t, raw, text)
			for i := range ls {
				ls[i].Node = nil
			}
			respelled, err := Patch(ls)
			if err != nil {
				t.Fatal(err)
			}
			cfg, err := talosbase.Load(raw)
			if err != nil {
				t.Fatal(err)
			}
			before, err := apply(cfg, respelled)
			if err != nil {
				t.Fatal(err)
			}
			d, err := talosbase.Equal(now, before)
			if err != nil {
				t.Fatal(err)
			}
			same[place] = same[place] || len(d) > 0
			for held, c := range map[string]struct {
				cfg  config.Provider
				want bool
			}{"Talos's own reading": {now, true}, "the value spelled anew": {before, len(d) == 0}} {
				b, err := c.cfg.EncodeBytes()
				if err != nil {
					t.Fatal(err)
				}
				got, err := Machine(b, tags["1.13"], leaves(t, text))
				if err != nil {
					t.Fatal(err)
				}
				matches := true
				for _, r := range got {
					matches = matches && r.State == linkclient.Matches
					if r.State == linkclient.Invalid {
						t.Errorf("%s: %s: %s: invalid: %s", place, v, held, r.Message)
					}
				}
				if matches != c.want {
					t.Errorf("%s: %s: %s: %+v, want a match: %v", place, v, held, got, c.want)
				}
			}
		}
	}
	if !same["text"] || same["no type"] {
		t.Errorf("a spelling is another value in %v; the test proves nothing", same)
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

// A file's content is the owner's text in every way a text reaches a
// machine and back: in a patch, in the settings and in an import of the
// settings, whatever the content starts with and however the text writes it.
func TestAFilesContentIsKeptAsTheOwnerWroteIt(t *testing.T) {
	raw := node(t, "1.13", machine.TypeWorker, "")
	content := func(cfg config.Provider) string { return cfg.RawV1Alpha1().MachineConfig.MachineFiles[0].FileContent }
	for _, written := range []string{
		`"a = 1\nb = 2\n"`, `"\n[plugins]\n  x = true\n"`, `"  a: 1\n  b: 2\n"`, `"    a: 1\n    b: 2\n"`, `"\n# managed by us\n"`, `"  hello\n"`, `" x"`, `"\tx\n\ty\n"`,
		"|2\n        \tx\n        \ty", "|\n\n        [plugins]\n          x = true", "|2\n            a: 1\n          b: 2", ">+\n        a\n\n\n",
	} {
		text := "machine:\n  files:\n    - path: /var/etc/x.conf\n      op: create\n      permissions: 0o644\n      content: " + written + "\n"
		ours, theirs := oursAndTheirs(t, raw, text)
		want := content(theirs)
		if got := content(ours); got != want {
			t.Errorf("the owner wrote %q, the patch gives %q", want, got)
		}
		held, err := theirs.EncodeBytes()
		if err != nil {
			t.Fatal(err)
		}
		if got, err := Machine(held, tags["1.13"], leaves(t, text)); err != nil || len(got) != 1 || got[0].State != linkclient.Matches {
			t.Errorf("the machine that holds %q: %+v, %v", want, got, err)
		}
		judged, why := intent.CheckSettings(text, intent.TalosRedaction)
		if why != "" {
			t.Errorf("%q: the settings are refused: %s", want, why)
			continue
		}
		c, err := talosbase.Compile([]byte(judged))
		if err != nil {
			t.Errorf("%q: %v", want, err)
			continue
		}
		cfg, err := talosbase.Load(raw)
		if err != nil {
			t.Fatal(err)
		}
		if cfg, err = talosbase.Render(cfg, c); err != nil {
			t.Fatal(err)
		}
		if got := content(cfg); got != want {
			t.Errorf("the owner wrote %q, the settings give %q", want, got)
		}
		machines := lineCluster(t, "1.14", "", text, "")
		p := settingsPass(machines, lineTags["1.14"])
		imported := importOf(t, p, "1.14")
		for name, second := range map[string]string{"the import": imported[1], "the owner's text": text} {
			for _, r := range p.Compare(context.Background(), settingsIntent("1.14", "", []string{imported[0], second, imported[2]}), settingsAddrs) {
				if r.NotCompared || !r.Whole || len(r.Paths) > 0 {
					t.Errorf("%q: %s does not compare equal: %+v", want, name, r)
				}
			}
		}
	}
}
