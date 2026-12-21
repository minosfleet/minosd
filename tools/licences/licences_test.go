//go:build devtool

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const mit = `The MIT License (MIT)

Copyright (c) 2016 Somebody

Permission is hereby granted, free of charge, to any person obtaining a copy of
this software and associated documentation files (the "Software"), to deal in
the Software without restriction, including without limitation the rights to
use, copy, modify, merge, publish, distribute, sublicense, and/or sell copies of
the Software, and to permit persons to whom the Software is furnished to do so,
subject to the following conditions:

The above copyright notice and this permission notice shall be included in all
copies or substantial portions of the Software.

THE SOFTWARE IS PROVIDED "AS IS", WITHOUT WARRANTY OF ANY KIND, EXPRESS OR
IMPLIED, INCLUDING BUT NOT LIMITED TO THE WARRANTIES OF MERCHANTABILITY, FITNESS
FOR A PARTICULAR PURPOSE AND NONINFRINGEMENT. IN NO EVENT SHALL THE AUTHORS OR
COPYRIGHT HOLDERS BE LIABLE FOR ANY CLAIM, DAMAGES OR OTHER LIABILITY, WHETHER
IN AN ACTION OF CONTRACT, TORT OR OTHERWISE, ARISING FROM, OUT OF OR IN
CONNECTION WITH THE SOFTWARE OR THE USE OR OTHER DEALINGS IN THE SOFTWARE.
`

const busl = `License text copyright (c) 2020 MariaDB Corporation Ab, All Rights Reserved.
"Business Source License" is a trademark of MariaDB Corporation Ab.

Parameters

Licensor:             Example, Inc.
Licensed Work:        Example v1.0.0
Additional Use Grant: You may make use of the Licensed Work for non-production use only.
Change Date:          2030-01-01
Change License:       Mozilla Public License 2.0

Business Source License 1.1
`

func known(t *testing.T) map[string]string {
	t.Helper()
	k, err := readTexts(textsFile)
	if err != nil {
		t.Fatal(err)
	}
	return k
}

// built is a module of its own that is built from one dependency, at path,
// whose directory holds files: go list reads it as it reads this one.
func built(t *testing.T, path string, files map[string]string) []pkg {
	t.Helper()
	dir := t.TempDir()
	write := func(name, text string) {
		p := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("go.mod", "module example.invalid/main\n\ngo 1.27\n\nrequire "+path+" v0.0.0\n\nreplace "+path+" => ./dep\n")
	write("main.go", "package main\n\nimport _ \""+path+"/sub\"\n\nfunc main() {}\n")
	write("dep/go.mod", "module "+path+"\n\ngo 1.27\n")
	write("dep/sub/sub.go", "package sub\n")
	for name, text := range files {
		write("dep/"+name, text)
	}
	t.Setenv("GOFLAGS", "-mod=mod")
	t.Setenv("GOPROXY", "off")
	pkgs, err := packages(dir)
	if err != nil {
		t.Fatal(err)
	}
	return pkgs
}

// What fails, and what does not, through the same reading of a module's
// packages as the check of this repository.
func TestADependencyIsHeldToItsLicence(t *testing.T) {
	for name, c := range map[string]struct {
		path  string
		files map[string]string
		want  string
	}{
		"a licence on the list":                   {"example.invalid/dep", map[string]string{"LICENSE": mit}, ""},
		"another holder, laid out otherwise":      {"example.invalid/dep", map[string]string{"LICENSE.md": strings.ReplaceAll(strings.Replace(mit, "2016 Somebody", "2024 The Others", 1), "\n", "\r\n")}, ""},
		"the Business Source License":             {"example.invalid/dep", map[string]string{"LICENSE": busl}, "is on no list"},
		"the same under a subdirectory":           {"example.invalid/dep", map[string]string{"LICENSE": mit, "sub/LICENSE": busl}, "sub/LICENSE is on no list"},
		"a second licence file beside the first":  {"example.invalid/dep", map[string]string{"LICENSE": mit, "COPYING": busl}, "COPYING is on no list"},
		"a known text with a clause of its own":   {"example.invalid/dep", map[string]string{"LICENSE": mit + "\nThe Software shall not be used in production.\n"}, "is on no list"},
		"a clause inside a copyright line":        {"example.invalid/dep", map[string]string{"LICENSE": strings.Replace(mit, "2016 Somebody", "2016 Somebody, not for production use", 1)}, "is on no list"},
		"no licence":                              {"example.invalid/dep", nil, "no licence file"},
		"a directory without a build's packages":  {"example.invalid/dep", map[string]string{"LICENSE": mit, "enterprise/LICENSE": busl}, ""},
		"the Omni repository, whatever it says":   {"github.com/siderolabs/omni/client", map[string]string{"LICENSE": mit}, "nothing is taken from there"},
		"a provider built on its client":          {"github.com/siderolabs/omni-infra-provider-x", map[string]string{"LICENSE": mit}, "nothing is taken from there"},
		"the discovery service":                   {"github.com/siderolabs/discovery-service", map[string]string{"LICENSE": mit}, "nothing is taken from there"},
		"a module of the same owner that is free": {"github.com/siderolabs/discovery-api", map[string]string{"LICENSE": mit}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			_, problems := scan(built(t, c.path, c.files), known(t))
			got := strings.Join(problems, "\n")
			if (c.want == "") != (got == "") || !strings.Contains(got, c.want) {
				t.Errorf("got %q, want %q", got, c.want)
			}
		})
	}
}

func TestAForbiddenPlaceIsSeenInEveryModuleFile(t *testing.T) {
	for name, c := range map[string]struct {
		file, text string
		bad        bool
	}{
		"a requirement nothing builds": {"go.mod", "require github.com/siderolabs/omni/client v1.0.0 // indirect\n", true},
		"a checksum":                   {"tools/x/y.sum", "github.com/siderolabs/omni v1.0.0 h1:x=\n", true},
		"another letter case":          {"go.mod", "require github.com/SideroLabs/Omni v1.0.0\n", true},
		"an npm lock":                  {"api/package-lock.json", `"resolved": "git+ssh://git@github.com/siderolabs/omni.git#abc"`, true},
		"the image factory, open part": {"go.mod", "require github.com/siderolabs/image-factory v1.0.0\n", false},
		"its enterprise folder":        {"go.mod", "require github.com/siderolabs/image-factory/enterprise v1.0.0\n", true},
		"a name that only starts so":   {"go.mod", "require github.com/siderolabs/omnibus v1.0.0\n", false},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			p := filepath.Join(dir, filepath.FromSlash(c.file))
			if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(p, []byte(c.text), 0o644); err != nil {
				t.Fatal(err)
			}
			problems, err := repository(dir)
			if err != nil || (len(problems) > 0) != c.bad {
				t.Errorf("%v, %v", problems, err)
			}
		})
	}
	if _, err := repository(t.TempDir()); err == nil {
		t.Error("a tree without a module file passes")
	}
}

func TestAnNpmToolDeclaresAnAllowedLicence(t *testing.T) {
	for lock, want := range map[string]string{
		`{"packages":{"":{},"node_modules/a":{"version":"1.0.0","license":"MIT"}}}`:                                               "",
		`{"packages":{"":{},"node_modules/a":{"version":"1.0.0","license":"BUSL-1.1"}}}`:                                          `licence "BUSL-1.1" is not allowed`,
		`{"packages":{"":{},"node_modules/a":{"version":"1.0.0"}}}`:                                                               `licence "" is not allowed`,
		`{"packages":{"":{},"node_modules/a":{"version":"1.0.0","license":"MIT"},"node_modules/b":{"license":"SEE LICENSE IN"}}}`: "SEE LICENSE IN",
		`{"packages":{"":{}}}`: "names no package",
		`[]`:                   "package-lock.json",
	} {
		_, problems := npmProblems([]byte(lock))
		if got := strings.Join(problems, "\n"); (want == "") != (got == "") || !strings.Contains(got, want) {
			t.Errorf("%s: got %q, want %q", lock, got, want)
		}
	}
}

func TestTheListHoldsOnlyLicencesThisProjectTakes(t *testing.T) {
	for _, line := range []string{"0123456789abcdef01234567 BUSL-1.1", "0123456789abcdef01234567 MIT + BUSL-1.1", "0123456789abcdef01234567", "0123 MIT",
		"0123456789abcdef01234567 MIT\n0123456789abcdef01234567 MIT"} {
		if _, err := readTexts(line); err == nil {
			t.Errorf("%q is taken", line)
		}
	}
	p := filepath.Join(t.TempDir(), "LICENSE")
	if err := os.WriteFile(p, []byte(busl), 0o644); err != nil {
		t.Fatal(err)
	}
	h := hashOf(busl)
	if got := mislabelled([]text{{module: "m", path: p, hash: h}}, map[string]string{h: "MIT"}); len(got) != 1 {
		t.Errorf("the Business Source License listed as MIT: %v", got)
	}
}
