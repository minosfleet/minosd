// Package dependabot checks the settings of the dependency bot.
//
// GitHub documents that an ignore entry with a dependency name and no
// update-types stops the security updates of that dependency as well as
// its version updates; update-types affects version updates only. The
// repository wants every security update (docs/adr/0032), so every ignore
// entry must name its update-types, only the documented version-update
// types, and no versions; and there is no allow list, which would hold back
// the security updates of whatever it leaves out. The holds on the modules
// that follow the Talos machinery must be there, with all three types.
package dependabot

import (
	"os"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

type config struct {
	Version int `yaml:"version"`
	Updates []struct {
		Ecosystem string           `yaml:"package-ecosystem"`
		Directory string           `yaml:"directory"`
		Allow     []map[string]any `yaml:"allow"`
		Ignore    []struct {
			Name        string   `yaml:"dependency-name"`
			Versions    []string `yaml:"versions"`
			UpdateTypes []string `yaml:"update-types"`
		} `yaml:"ignore"`
	} `yaml:"updates"`
}

// versionTypes are the update types GitHub documents for ignore.
var versionTypes = map[string]bool{
	"version-update:semver-major": true,
	"version-update:semver-minor": true,
	"version-update:semver-patch": true,
}

// held are the Go modules whose version updates follow the Talos machinery:
// every version-update type of each must be ignored.
var held = []string{"github.com/cosi-project/runtime", "google.golang.org/grpc"}

// problems lists every setting that would hold back a security update, and
// every missing hold of a module that follows the machinery.
func problems(data []byte) ([]string, error) {
	var c config
	if err := yaml.Unmarshal(data, &c); err != nil {
		return nil, err
	}
	var out []string
	if len(c.Updates) == 0 {
		out = append(out, "no update entries: the file is empty or its keys are wrong")
	}
	holds := map[string]map[string]bool{}
	for _, u := range c.Updates {
		if len(u.Allow) > 0 {
			out = append(out, u.Ecosystem+" "+u.Directory+": an allow list holds back the security updates of what it leaves out")
		}
		for _, ig := range u.Ignore {
			if u.Ecosystem == "gomod" {
				if holds[ig.Name] == nil {
					holds[ig.Name] = map[string]bool{}
				}
				for _, t := range ig.UpdateTypes {
					holds[ig.Name][t] = true
				}
			}
			where := u.Ecosystem + " " + u.Directory + ": ignore " + ig.Name
			switch {
			case len(ig.Versions) > 0:
				out = append(out, where+" names versions, which also stops security updates; use update-types")
			case len(ig.UpdateTypes) == 0:
				out = append(out, where+" names no update-types, so it also stops the security updates of "+ig.Name)
			}
			for _, t := range ig.UpdateTypes {
				if !versionTypes[t] {
					out = append(out, where+" names update type "+t+", which is not one of the three version-update types")
				}
			}
		}
	}
	for _, m := range held {
		for t := range versionTypes {
			if !holds[m][t] {
				out = append(out, "gomod: "+m+" follows the Talos machinery, but its "+t+" updates are not ignored")
			}
		}
	}
	return out, nil
}

func TestEveryIgnoreLetsSecurityUpdatesThrough(t *testing.T) {
	data, err := os.ReadFile("../../.github/dependabot.yml")
	if err != nil {
		t.Fatal(err)
	}
	ps, err := problems(data)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range ps {
		t.Error(p)
	}
}

func TestProblemsFindsEveryKind(t *testing.T) {
	held := `
      - dependency-name: "github.com/cosi-project/runtime"
        update-types: ["version-update:semver-major", "version-update:semver-minor", "version-update:semver-patch"]
      - dependency-name: "google.golang.org/grpc"
        update-types: ["version-update:semver-major", "version-update:semver-minor", "version-update:semver-patch"]`
	bad := []byte(`version: 2
updates:
  - package-ecosystem: gomod
    directory: /
    ignore:` + held + `
      - dependency-name: "a"
      - dependency-name: "b"
        versions: ["1.x"]
      - dependency-name: "c"
        update-types: ["security-update"]
      - dependency-name: "d"
        update-types: ["version-update:semver-major"]
      - dependency-name: "e"
        update-types: ["version-update:semver-pacth"]
  - package-ecosystem: npm
    directory: /web
    allow:
      - dependency-name: "react"
`)
	ps, err := problems(bad)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"ignore a ", "ignore b ", "ignore c ", "ignore e ", "npm /web: an allow list"}
	if len(ps) != len(want) {
		t.Fatalf("problems = %q, want one each for %q", ps, want)
	}
	for i, w := range want {
		if !strings.Contains(ps[i], w) {
			t.Errorf("problem %d = %q, want it about %q", i, ps[i], w)
		}
	}
}

func TestProblemsFindsAMissingHold(t *testing.T) {
	ps, err := problems([]byte(`version: 2
updates:
  - package-ecosystem: gomod
    directory: /
    ignore:
      - dependency-name: "google.golang.org/grpc"
        update-types: ["version-update:semver-major", "version-update:semver-minor"]
`))
	if err != nil {
		t.Fatal(err)
	}
	// grpc lacks patch; the COSI runtime lacks all three.
	if len(ps) != 4 {
		t.Fatalf("problems = %q, want four missing holds", ps)
	}
	for _, p := range ps {
		if !strings.Contains(p, "are not ignored") {
			t.Errorf("problem %q is not about a missing hold", p)
		}
	}
	empty, err := problems([]byte("version: 2\n"))
	if err != nil {
		t.Fatal(err)
	}
	if len(empty) == 0 || !strings.Contains(empty[0], "no update entries") {
		t.Errorf("problems of a file without updates = %q, want it refused", empty)
	}
}
