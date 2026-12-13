package doclinks

import (
	"os"
	"path/filepath"
	"regexp"
	"testing"
)

var (
	// The first release heading of the changelog: the newest release.
	newestRelease = regexp.MustCompile(`(?m)^## ([0-9]+\.[0-9]+\.[0-9]+(-[a-z]+\.[0-9]+)?)$`)
	// The release the quickstart installs.
	quickstartRelease = regexp.MustCompile(`(?m)^v=([^ ]+) `)
)

// TestTheQuickstartInstallsTheNewestRelease: the quickstart names the newest
// release of the changelog, so that a person following it does not install
// one that is behind. A release moves both in one change.
func TestTheQuickstartInstallsTheNewestRelease(t *testing.T) {
	root := filepath.Join("..", "..")
	changelog, err := os.ReadFile(filepath.Join(root, "CHANGELOG.md"))
	if err != nil {
		t.Fatal(err)
	}
	quickstart, err := os.ReadFile(filepath.Join(root, "docs", "quickstart.md"))
	if err != nil {
		t.Fatal(err)
	}
	newest := newestRelease.FindSubmatch(changelog)
	if newest == nil {
		t.Fatal("CHANGELOG.md has no release heading of the form \"## 0.2.0-alpha.11\"")
	}
	all := quickstartRelease.FindAllSubmatch(quickstart, -1)
	if len(all) != 1 {
		t.Fatalf("docs/quickstart.md sets the release %d times, want once (a line \"v=<release> ...\")", len(all))
	}
	if got, want := string(all[0][1]), string(newest[1]); got != want {
		t.Errorf("docs/quickstart.md installs %s; the newest release in CHANGELOG.md is %s", got, want)
	}
}
