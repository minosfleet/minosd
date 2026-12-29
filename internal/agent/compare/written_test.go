package compare

import (
	"context"
	"fmt"
	"testing"

	"github.com/siderolabs/talos/pkg/machinery/config"
	"github.com/siderolabs/talos/pkg/machinery/config/configpatcher"

	"github.com/minosfleet/minosd/internal/intent"
	"github.com/minosfleet/minosd/internal/talosbase"
)

// The merged settings say to Talos what each part's text says, spelling
// included: a number, a date or a boolean in a field of text is the text as
// written, never a number written anew, alone, beside another part's value
// and over one. Held to Talos's patcher applied part after part.
func TestAValueIsMergedAsTheTextWritesIt(t *testing.T) {
	places := map[string]string{
		"a sysctl":         "machine:\n  sysctls:\n    %s: %s\n",
		"a variable":       "machine:\n  env:\n    %s: %s\n",
		"a free field":     "machine:\n  baseRuntimeSpecOverrides:\n    process:\n      %s: %s\n",
		"a list's element": "machine:\n  certSANs:\n    - %s-san\n    - %s\n",
	}
	spellings := []string{"1.10", "010", "0x10", "1_000", "1e3", "+5", "1.0", "2024-01-01", "True", "10", "true", `"1.10"`, "12345678901234567890123"}
	for place, form := range places {
		for i, v := range spellings {
			w := spellings[(i+1)%len(spellings)]
			for name, texts := range map[string][2]string{
				"alone":             {fmt.Sprintf(form, "a", v), ""},
				"beside another":    {fmt.Sprintf(form, "a", v), fmt.Sprintf(form, "b", w)},
				"over an equal one": {fmt.Sprintf(form, "a", v), fmt.Sprintf(form, "a", v)},
			} {
				if place == "a list's element" && texts[1] != "" {
					continue // a narrower list replaces a broader one whole, by design
				}
				if place == "a free field" && (v == "2024-01-01" || name == "beside another" && w == "2024-01-01") {
					// The Talos library of 1.15 cannot copy a YAML date
					// in an untyped field and fails: the text is refused
					// (TestADateInAFreeFieldIsRefusedNotMerged).
					continue
				}
				if name == "over an equal one" && place == "a free field" {
					// Talos's patcher writes 1e3 as 1000 there and refuses
					// the next part's 1e3 over it: nothing to be held to.
					continue
				}
				merged, inTurn := mergedAndInTurn(t, "1.13", texts[0], texts[1])
				d, err := talosbase.Equal(inTurn, merged)
				if err != nil {
					t.Fatal(err)
				}
				if len(d) > 0 {
					t.Errorf("%s: %s, %s: the merge gives another value than the texts at %v", place, v, name, d)
				}
			}
		}
	}
}

// A YAML date written without quotes in a field Talos keeps untyped cannot
// be copied by the Talos library of 1.15 (it panics, "cannot deep copy
// time.Time"): rendering it is an error, never a value merged otherwise.
func TestADateInAFreeFieldIsRefusedNotMerged(t *testing.T) {
	cfg, err := talosbase.Load(lineCluster(t, "1.13", "", "")[1])
	if err != nil {
		t.Fatal(err)
	}
	s, err := talosbase.Compile([]byte("machine:\n  baseRuntimeSpecOverrides:\n    process:\n      a: 2024-01-01\n"))
	if err != nil {
		t.Fatal(err)
	}
	c, err := talosbase.Render(cfg, s)
	if err == nil {
		_, err = talosbase.Render(c, s)
	}
	if err == nil {
		t.Error("a date in a free field was rendered twice, want an error")
	}
}

// A file's content is the owner's text in every way a text reaches a
// machine and back: in the settings and in an import of the settings, whatever the content starts with and however the text writes it.
func TestAFilesContentIsKeptAsTheOwnerWroteIt(t *testing.T) {
	raw := lineCluster(t, "1.13", "", "")[1]
	content := func(cfg config.Provider) string { return cfg.RawV1Alpha1().MachineConfig.MachineFiles[0].FileContent }
	for _, written := range []string{
		`"a = 1\nb = 2\n"`, `"\n[plugins]\n  x = true\n"`, `"  a: 1\n  b: 2\n"`, `"    a: 1\n    b: 2\n"`, `"\n# managed by us\n"`, `"  hello\n"`, `" x"`, `"\tx\n\ty\n"`,
		"|2\n        \tx\n        \ty", "|\n\n        [plugins]\n          x = true", "|2\n            a: 1\n          b: 2", ">+\n        a\n\n\n",
	} {
		text := "machine:\n  files:\n    - path: /var/etc/x.conf\n      op: create\n      permissions: 0o644\n      content: " + written + "\n"
		read, err := configpatcher.LoadPatch([]byte(text))
		if err != nil {
			t.Fatal(err)
		}
		cfg, err := talosbase.Load(raw)
		if err != nil {
			t.Fatal(err)
		}
		out, err := configpatcher.Apply(configpatcher.WithConfig(cfg), []configpatcher.Patch{read})
		if err != nil {
			t.Fatal(err)
		}
		theirs, err := out.Config()
		if err != nil {
			t.Fatal(err)
		}
		want := content(theirs)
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
				if r.NotCompared || len(r.Paths) > 0 {
					t.Errorf("%q: %s does not compare equal: %+v", want, name, r)
				}
			}
		}
	}
}
