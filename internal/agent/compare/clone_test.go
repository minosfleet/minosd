package compare

import (
	"errors"
	"strings"
	"testing"
)

// The removal of one key of a map, in settings, leaves the machine's others
// and is done: what is tried to learn whether another document governs the
// key is tried on a copy. It was tried on what is sent, whose map the copy
// shared, so the key was there again and the removal was taken for one Talos undoes.
func TestARemovalInSettingsIsNotUndoneByWhatIsTried(t *testing.T) {
	for _, line := range []string{"1.13", "1.14"} {
		for name, c := range map[string]struct{ common, layer, has, hasNot string }{
			"nodeAnnotations": {"machine:\n  nodeAnnotations:\n    example/a: one\n    example/b: two\n",
				"machine:\n  nodeAnnotations:\n    example/b: !remove\n", "example/a: one", "example/b"},
			"features.imageCache": {"machine:\n  features:\n    imageCache:\n      localEnabled: true\n",
				"machine:\n  features:\n    imageCache:\n      localEnabled: !remove\n", "features:", "localEnabled"},
			"baseRuntimeSpecOverrides": {"machine:\n  baseRuntimeSpecOverrides:\n    process:\n      rlimits: one\n      other: two\n",
				"machine:\n  baseRuntimeSpecOverrides:\n    process:\n      other: !remove\n", "rlimits: one", "other: "},
		} {
			t.Run(line+" "+name, func(t *testing.T) {
				r, err := renderOnLine(t, line, c.common, c.layer)
				if err != nil {
					t.Fatal(err)
				}
				if !strings.Contains(r.Text, c.has) || strings.Contains(r.Text, c.hasNot) {
					t.Errorf("want %q and no %q in\n%s", c.has, c.hasNot, r.Text)
				}
			})
		}
	}
}

// Between two parts of settings a free field's number keeps its form too:
// 1.0 is a float, a narrower layer's 2.5 goes over it, and a whole number,
// which Talos's patcher refuses there, is not taken.
func TestAFreeFieldsNumberKeepsItsFormBetweenParts(t *testing.T) {
	text := func(x string) string {
		return "machine:\n  baseRuntimeSpecOverrides:\n    process:\n      x: " + x + "\n"
	}
	for _, line := range []string{"1.13", "1.14"} {
		if r, err := renderOnLine(t, line, text("1.0"), text("2.5")); err != nil || !strings.Contains(r.Text, "x: 2.5") {
			t.Errorf("%s: 2.5 over 1.0: %v, want it in\n%s", line, err, r.Text)
		}
		if _, err := renderOnLine(t, line, text("1.0"), text("2")); !errors.Is(err, ErrSettingsUnmerged) {
			t.Errorf("%s: 2 over 1.0: %v, want what Talos's patcher says of it", line, err)
		}
	}
}
