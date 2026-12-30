//go:build !manage

package talosaccess

import (
	"os"
	"strings"
	"testing"

	"golang.org/x/tools/go/packages"
)

// The observe build signs for the observe group alone.
var wantGroups = []string{"minosd:observe"}

// The observe build's files do not hold the manage group's name, so no
// change of this build can ask for it.
func TestTheObserveBuildCannotNameTheManageGroup(t *testing.T) {
	for _, arch := range agentPlatforms {
		observeBuildOn(t, arch)
	}
}

// observeBuildOn is TestTheObserveBuildCannotNameTheManageGroup for one
// architecture of the agent's images.
func observeBuildOn(t *testing.T, arch string) {
	pkgs, err := packages.Load(&packages.Config{Mode: packages.NeedFiles | packages.NeedName, Dir: ".",
		Env: append(os.Environ(), "GOOS=linux", "GOARCH="+arch, "CGO_ENABLED=0")}, ".")
	if err != nil || len(pkgs) != 1 {
		t.Fatalf("load: %v", err)
	}
	if len(pkgs[0].GoFiles) < 4 {
		t.Fatalf("only %d files: the check is not looking", len(pkgs[0].GoFiles))
	}
	for _, f := range pkgs[0].GoFiles {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(b), "minosd:manage") {
			t.Errorf("%s names the manage group in the observe build", f)
		}
	}
}
