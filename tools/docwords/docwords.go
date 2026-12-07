// Package docwords holds the documentation to a word budget: every Markdown
// file of the repository has a cap, and a file over its cap, or a file with
// no cap, fails. The caps are in caps.go; a new page gets one there in the
// same change.
//
// Words are counted as wc -w counts them: runs of characters between white
// space, markup included. The attach inventory that docs/attach.md carries
// between its generated markers is not counted: its size follows the code.
//
// ADRs: one written after the documentation was cut (a number above
// lastLongADR) is held to adrCap; the older ones are held to their own size
// until they are shortened.
package docwords

import (
	"fmt"
	"io/fs"
	"path"
	"regexp"
	"strconv"
	"strings"
)

// generated is a block a page carries that a tool writes from the code.
var generated = regexp.MustCompile(`(?s)<!-- inventory of [^>]*-->.*?<!-- end of the inventory of [^>]*-->`)

// Count gives the words of a Markdown text, less its generated blocks.
func Count(text string) int {
	return len(strings.Fields(generated.ReplaceAllString(text, " ")))
}

// skipped are directories whose Markdown is not documentation of the
// project: installed packages, test data and the release history.
func skipped(p string) bool {
	switch path.Base(p) {
	case "node_modules", "testdata", ".git", ".tools", "tmp", "dist":
		return true
	}
	return false
}

var adrName = regexp.MustCompile(`^docs/adr/(\d{4})-.*\.md$`)

// Problem is one file over its cap or without one.
type Problem struct {
	File  string
	Words int
	Cap   int // 0: the file has no cap
}

func (p Problem) String() string {
	if p.Cap == 0 {
		return fmt.Sprintf("%s: %d words and no cap: give it one in tools/docwords/caps.go", p.File, p.Words)
	}
	return fmt.Sprintf("%s: %d words, over its cap of %d", p.File, p.Words, p.Cap)
}

// Check walks fsys and returns the files it counted and the problems.
func Check(fsys fs.FS, caps map[string]int, adrCaps map[string]int, adrCap, lastLongADR int) (files []string, problems []Problem, err error) {
	err = fs.WalkDir(fsys, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if p != "." && skipped(p) {
				return fs.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(p, ".md") || p == "CHANGELOG.md" {
			return nil
		}
		raw, err := fs.ReadFile(fsys, p)
		if err != nil {
			return err
		}
		files = append(files, p)
		n := Count(string(raw))
		limit, ok := caps[p]
		if m := adrName.FindStringSubmatch(p); m != nil && !ok {
			num, _ := strconv.Atoi(m[1])
			if num > lastLongADR {
				limit, ok = adrCap, true
			} else {
				limit, ok = adrCaps[p]
			}
		}
		if !ok || n > limit {
			problems = append(problems, Problem{File: p, Words: n, Cap: limit})
		}
		return nil
	})
	return files, problems, err
}
