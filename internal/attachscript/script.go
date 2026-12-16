// Package attachscript writes attach.sh, the script of the attach line: it
// fetches the minosctl of a release from the hub an attach link names,
// checks it against the sums written into the script, and runs its wizard.
//
// The release publishes the script with the sums of its own archives; a hub
// serves the same script with the sums of the archives it carries, and the
// script then says that it compares with the hub's list only.
package attachscript

import (
	"bufio"
	"bytes"
	_ "embed"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"text/template"

	"github.com/minosfleet/minosd/internal/attach"
)

//go:embed attach.sh.tmpl
var text string

var script = template.Must(template.New("attach.sh").Parse(text))

// Platforms are the platforms minosctl is built for, as a release names them
// (build/release/goreleaser.yaml), and as the script tells them from uname.
var Platforms = []string{"linux_amd64", "linux_arm64", "darwin_arm64"}

// LinkEnv is how the script hands the link to minosctl: in its environment,
// the name minosctl reads.
const LinkEnv = attach.LinkEnv

// Sum is the SHA-256 of the minosctl archive of a platform.
type Sum struct {
	Platform string
	Sum      string
}

// Params are what a script is written for.
type Params struct {
	// Version is the release's, with its v: the script fetches the
	// archives of this version only.
	Version string
	// Sums are the archives' sums, one per platform at most.
	Sums []Sum
	// FromHub marks the copy a hub serves: the sums are the hub's own
	// word, and the script says so and asks before it fetches.
	FromHub bool
}

var (
	// A release's version, or a build's from git (-snapshot.<commit>,
	// -12-g<commit>, -dirty, +meta): characters that stay what they are
	// inside the script's single quotes and in a file name.
	versionRE = regexp.MustCompile(`^v[0-9]+\.[0-9]+\.[0-9]+([-+][0-9A-Za-z.+-]+)?$`)
	sumRE     = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

// Render writes the script. Every value is checked to a form that cannot
// leave its place in the shell text: a version, a platform of Platforms, 64
// lower-case hex digits.
func Render(p Params) ([]byte, error) {
	if !versionRE.MatchString(p.Version) {
		return nil, fmt.Errorf("attach.sh: %q is not a release version", p.Version)
	}
	if len(p.Sums) == 0 {
		return nil, errors.New("attach.sh: no sum of minosctl")
	}
	seen := map[string]bool{}
	for _, s := range p.Sums {
		if !slices.Contains(Platforms, s.Platform) || seen[s.Platform] {
			return nil, fmt.Errorf("attach.sh: %q is not a platform of minosctl, or is named twice", s.Platform)
		}
		seen[s.Platform] = true
		if !sumRE.MatchString(s.Sum) {
			return nil, fmt.Errorf("attach.sh: the sum of %s is not 64 lower-case hex digits", s.Platform)
		}
	}
	var b bytes.Buffer
	if err := script.Execute(&b, p); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}

// Archive is the name of the minosctl archive of a version for a platform,
// as a release names it.
func Archive(version, platform string) string {
	return "minosctl_" + strings.TrimPrefix(version, "v") + "_" + platform + ".tar.gz"
}

// SumsOf reads the sums of the minosctl archives of version from a list in
// the form of a release's checksums.txt, in the order of Platforms; the
// other lines are passed over. A platform the list does not name is left
// out.
func SumsOf(version string, list []byte) ([]Sum, error) {
	listed := map[string]string{}
	sc := bufio.NewScanner(bytes.NewReader(list))
	for sc.Scan() {
		sum, name, ok := strings.Cut(sc.Text(), "  ")
		if !ok {
			return nil, fmt.Errorf("a line of the list is not \"<sum>  <name>\": %q", sc.Text())
		}
		if _, dup := listed[name]; dup {
			return nil, fmt.Errorf("the list names %s twice", name)
		}
		listed[name] = sum
	}
	var sums []Sum
	for _, p := range Platforms {
		if s, ok := listed[Archive(version, p)]; ok {
			sums = append(sums, Sum{Platform: p, Sum: s})
		}
	}
	return sums, nil
}
