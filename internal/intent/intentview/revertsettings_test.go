package intentview

import (
	"fmt"
	"slices"
	"testing"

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
}
