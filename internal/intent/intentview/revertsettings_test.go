package intentview

import (
	"errors"
	"fmt"
	"slices"
	"testing"

	"github.com/minosfleet/minosd/internal/api/server"
	core "github.com/minosfleet/minosd/internal/intent"
)

// What a revert of settings says per part: a setting the earlier version
// says otherwise comes back, one only the reverted version says is no
// setting any more, and one both say alike is not named.
func TestSettingsRevertPaths(t *testing.T) {
	earlier := []core.RevertPart{
		{Patches: "machine:\n  sysctls:\n    a: \"1\"\n    same: \"1\"\n    gone: \"1\"\n"},
		{Layer: "ly-1", Patches: "machine:\n  sysctls:\n    l: \"1\"\n"},
		{Layer: "ly-2", Patches: "machine:\n  sysctls:\n    dropped: \"1\"\n"},
	}
	reverted := []core.RevertPart{
		{Patches: "machine:\n  sysctls:\n    a: \"2\"\n    same: \"1\"\n    added: \"1\"\n"},
		{Layer: "ly-1", Patches: "machine:\n  sysctls:\n    l: \"1\"\n"},
		{Layer: "ly-3", Patches: "machine:\n  sysctls:\n    new: \"1\"\n"},
	}
	paths, err := SettingsRevertPaths(earlier, reverted)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, p := range paths {
		layer := ""
		if p.LayerId != nil {
			layer = *p.LayerId
		}
		got = append(got, fmt.Sprintf("%s %s %s", layer, p.Path, p.Action))
	}
	want := []string{
		` machine.sysctls.a restore`, ` machine.sysctls.gone restore`, ` machine.sysctls.added unset`,
		`ly-2 machine.sysctls.dropped restore`, `ly-3 machine.sysctls.new unset`,
	}
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("the paths:\n%q\nwant\n%q", got, want)
	}

	// A layer that only moved among the others may win or lose where it did
	// not: its settings are said. One for other machines is no revert.
	at := func(target string, position int64) []core.RevertPart {
		return []core.RevertPart{{}, {Layer: "ly-1", Target: target, Position: position, Patches: "machine:\n  sysctls:\n    l: \"1\"\n"}}
	}
	if paths, err := SettingsRevertPaths(at("worker", 1), at("worker", 1)); err != nil || len(paths) != 0 {
		t.Errorf("a layer as it was: %v, %v", paths, err)
	}
	if paths, err := SettingsRevertPaths(at("worker", 1), at("worker", 7)); err != nil || len(paths) != 1 || paths[0].Action != server.IntentRevertRestores {
		t.Errorf("a layer that moved: %v, %v", paths, err)
	}
	var re *core.RevertError
	if _, err := SettingsRevertPaths(at("worker", 1), at("controlplane", 1)); !errors.As(err, &re) || re.Reason != core.RevertTargetChanged || re.Path.Layer != "ly-1" {
		t.Errorf("a layer for other machines: %v", err)
	}
}
