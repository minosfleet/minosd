package talosline_test

import (
	"slices"
	"testing"

	"github.com/siderolabs/talos/pkg/machinery/gendata"

	"github.com/minosfleet/minosd/internal/agent/allowlist"
	"github.com/minosfleet/minosd/internal/agent/livelist"
	"github.com/minosfleet/minosd/internal/attach"
	"github.com/minosfleet/minosd/internal/intent"
	"github.com/minosfleet/minosd/internal/intent/validate"
	"github.com/minosfleet/minosd/internal/talosline"
)

// The release supports the lines 1.13 and 1.14: 1.15 is opened only
// together with the agent that Talos 1.15 runs itself. Written from that
// requirement, not from the list.
func TestTheSupportedLinesAre113And114(t *testing.T) {
	if got := talosline.Supported(); !slices.Equal(got, []string{"1.13", "1.14"}) {
		t.Errorf("supported lines %v, want [1.13 1.14]", got)
	}
	if talosline.Newest() != "1.14" {
		t.Errorf("the newest supported line is %s, want 1.14", talosline.Newest())
	}
	for tag, want := range map[string]bool{
		"v1.13.12": true, "v1.14.7": true, "v1.14.0-beta.1": true,
		"v1.15.0": false, "v1.15.0-beta.0": false, "v1.16.0-alpha.0": false, "v1.12.12": false, "v2.14.0": false,
		"1.14.7": false, "v1.14": false, "": false, "v1.14.7 ": false,
	} {
		if got := talosline.TagSupported(tag); got != want {
			t.Errorf("TagSupported(%q) = %v, want %v", tag, got, want)
		}
	}
}

// A tag beyond the newest supported line is one of 1.15 or later, or a text
// that is not a tag; an older line is not beyond.
func TestBeyondTheNewestLine(t *testing.T) {
	for tag, want := range map[string]bool{
		"v1.15.0": true, "v1.15.0-beta.0": true, "v1.16.0-alpha.0": true, "v2.0.0": true, "v1.100.0": true,
		"v1.14.7": false, "v1.14.100": false, "v1.13.12": false, "v1.12.12": false, "v0.15.0": false,
		"1.15.0": true, "": true, "latest": true,
	} {
		if got := talosline.BeyondNewest(tag); got != want {
			t.Errorf("BeyondNewest(%q) = %v, want %v", tag, got, want)
		}
	}
}

// The machinery this build links is of a line newer than every supported
// one: the release keeps refusing its line until it is opened above. When
// the machinery is of a supported line again this test says so, and is
// changed with the reason.
func TestTheMachineryIsOfALineNotYetSupported(t *testing.T) {
	line, ok := talosline.Of(gendata.VersionTag)
	if !ok {
		t.Fatalf("the machinery's version %q is not a version tag", gendata.VersionTag)
	}
	if line != "1.15" || talosline.IsSupported(line) {
		t.Errorf("the machinery is of Talos %s (supported %v), want 1.15, not supported", line, talosline.IsSupported(line))
	}
}

// Every table kept per line names exactly the supported lines: opening a
// line in talosline turns this red until each has it.
func TestEveryTableOfLinesIsTheSupportedOnes(t *testing.T) {
	want := talosline.Supported()
	var attachLines []string
	for _, l := range attach.Lines {
		attachLines = append(attachLines, string(l))
	}
	for name, got := range map[string][]string{
		"attach.Lines":       attachLines,
		"allowlist.Lines":    allowlist.Lines,
		"livelist.LineNames": livelist.LineNames,
		"validate.Lines":     validate.Lines(),
	} {
		if !slices.Equal(got, want) {
			t.Errorf("%s is %v, want the supported lines %v", name, got, want)
		}
	}
	for _, line := range want {
		if _, decided := intent.KnownTo("v1alpha1", "v"+line+".0"); !decided {
			t.Errorf("the table of kinds does not decide for Talos %s", line)
		}
	}
	if _, decided := intent.KnownTo("v1alpha1", "v1.15.0"); decided {
		t.Error("the table of kinds decides for Talos 1.15, which is not supported")
	}
}
