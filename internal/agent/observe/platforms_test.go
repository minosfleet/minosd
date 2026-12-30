package observe

import (
	"os"
	"slices"
	"strings"
	"testing"
)

// agentPlatforms are the architectures of Linux the agent's images are
// built for: the static checks of what the agent may do load its code for
// each, so that a file built for one only is not left unchecked.
var agentPlatforms = []string{"amd64", "arm64"}

// koPlatforms reads the platforms the images are built for from the
// build's own file, as "linux/ARCH" lines under defaultPlatforms.
func koPlatforms(t *testing.T, path string) []string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	in := false
	for _, l := range strings.Split(string(b), "\n") {
		switch {
		case strings.HasPrefix(l, "defaultPlatforms:"):
			in = true
		case in && strings.HasPrefix(strings.TrimSpace(l), "- linux/"):
			out = append(out, strings.TrimPrefix(strings.TrimSpace(l), "- linux/"))
		case in:
			in = strings.TrimSpace(l) == ""
			if !in {
				return out
			}
		}
	}
	return out
}

func TestTheChecksLoadEveryPlatformOfTheImages(t *testing.T) {
	for _, f := range []string{"../../../build/image/.ko.yaml", "../../../build/image/manage/.ko.yaml"} {
		got := koPlatforms(t, f)
		slices.Sort(got)
		if !slices.Equal(got, agentPlatforms) {
			t.Errorf("%s builds for %v; the checks load %v", f, got, agentPlatforms)
		}
	}
}
