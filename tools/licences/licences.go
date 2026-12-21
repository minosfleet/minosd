//go:build devtool

// Command licences fails when a dependency's licence is not one this
// project takes, cannot be told, or when a dependency comes from a place
// nothing may be taken from (ADR 0001).
//
//	go run -tags devtool ./tools/licences          check
//	go run -tags devtool ./tools/licences -list    the licence texts not on the list, to read
//
// Every licence file that covers a package built here (its own directory
// up to its module's root) is held against texts.txt: the licence texts
// someone has read, by the hash of the text without its copyright lines.
// A text not on the list fails, whatever it says: a module that changes
// its licence is seen at its next update, and nothing has to recognise the
// Business Source License for it to be refused. The Go modules are those
// of every platform and build tag of this repository, tests and tools
// included; the npm packages are those of api/package-lock.json, by the
// licence each declares (the interface's are held by
// web/scripts/check-deps.mjs).
package main

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

//go:embed texts.txt
var textsFile string

// phrases are the licences this project takes, each with words its text
// must hold, so that a line of texts.txt cannot call one licence another.
// A text of several is written with " + " between them.
var phrases = map[string]string{
	"Apache-2.0":    "apache license",
	"MIT":           "permission is hereby granted free of charge to any person obtaining a copy",
	"BSD-2-Clause":  "redistributions in binary form must reproduce the above copyright notice",
	"BSD-3-Clause":  "to endorse or promote products derived from this software without specific prior written permission",
	"ISC":           "permission to use copy modify and",
	"MPL-2.0":       "mozilla public license",
	"Public-Domain": "public domain",
	// Of a module's documents or its logo, which no build here takes.
	"not-code": "",
}

// npmAllowed are the licences an npm tool of api/ may declare. None of
// them ships.
var npmAllowed = []string{"MIT", "ISC", "Apache-2.0", "BSD-2-Clause", "BSD-3-Clause", "0BSD", "BlueOak-1.0.0", "(MIT OR CC0-1.0)"}

// forbidden are the places nothing may be taken from: the Omni repository
// and the providers built on its client, and the two works of the same
// vendor under the Business Source License.
var forbidden = regexp.MustCompile(`(?i)github\.com[/:]siderolabs/(omni([-/@. "]|$)|discovery-service|image-factory(/v\d+)?/enterprise)`)

var licenceFile = regexp.MustCompile(`(?i)^(un)?(licen[sc]e|copying|copyright)([-._].*)?$`)

// tags are the build tags of this repository, all at once and none.
var tags = []string{"", "stand,devtool,devserver,manage,webui"}

var systems = []string{"linux", "darwin", "windows"}

type module struct {
	Path, Version, Dir string
	Main               bool
	Replace            *module
}

type pkg struct {
	ImportPath, Dir string
	Standard        bool
	Module          *module
}

// text is one licence file of a module.
type text struct{ module, version, path, rel, hash string }

func main() {
	list := flag.Bool("list", false, "print the licence texts that are not on the list")
	flag.Parse()
	known, err := readTexts(textsFile)
	if err != nil {
		fmt.Fprintln(os.Stderr, "licences:", err)
		os.Exit(2)
	}
	pkgs, err := packages(".")
	if err != nil {
		fmt.Fprintln(os.Stderr, "licences:", err)
		os.Exit(2)
	}
	texts, problems := scan(pkgs, known)
	problems = append(problems, mislabelled(texts, known)...)
	if *list {
		printUnknown(os.Stdout, texts, known)
		return
	}
	more, err := repository(".")
	if err != nil {
		fmt.Fprintln(os.Stderr, "licences:", err)
		os.Exit(2)
	}
	lock, err := os.ReadFile(filepath.Join("api", "package-lock.json"))
	if err != nil {
		fmt.Fprintln(os.Stderr, "licences:", err)
		os.Exit(2)
	}
	n, npm := npmProblems(lock)
	problems = append(append(problems, more...), npm...)
	if len(problems) > 0 {
		for _, p := range problems {
			fmt.Fprintln(os.Stderr, "licences:", p)
		}
		os.Exit(1)
	}
	mods := map[string]bool{}
	for _, t := range texts {
		mods[t.module] = true
	}
	fmt.Printf("licences: %d Go modules and %d npm tools, every licence on the list, nothing from a forbidden place\n", len(mods), n)
}

// packages are the packages of dir's module and of everything it is built
// from, on every system and with every tag, tests and tools included.
func packages(dir string) ([]pkg, error) {
	var out []pkg
	seen := map[string]bool{}
	for _, system := range systems {
		for _, tag := range tags {
			for _, what := range []string{"./...", "tool"} {
				cmd := exec.Command("go", "list", "-deps", "-test", "-json=ImportPath,Dir,Standard,Module", "-tags", tag, what)
				cmd.Dir = dir
				cmd.Env = append(os.Environ(), "GOOS="+system, "CGO_ENABLED=0")
				var stderr bytes.Buffer
				cmd.Stderr = &stderr
				b, err := cmd.Output()
				if err != nil {
					return nil, fmt.Errorf("go list %s (%s, tags %q): %w: %s", what, system, tag, err, stderr.String())
				}
				dec := json.NewDecoder(bytes.NewReader(b))
				for {
					var p pkg
					if err := dec.Decode(&p); errors.Is(err, io.EOF) {
						break
					} else if err != nil {
						return nil, err
					}
					if p.Standard || p.Module == nil || p.Module.Main || p.Dir == "" || seen[p.Dir] {
						continue
					}
					seen[p.Dir] = true
					out = append(out, p)
				}
			}
		}
	}
	if len(out) == 0 {
		return nil, errors.New("go list names no dependency")
	}
	return out, nil
}

// scan reads the licence files that cover each package.
func scan(pkgs []pkg, known map[string]string) (texts []text, problems []string) {
	bad := func(format string, args ...any) {
		if s := fmt.Sprintf(format, args...); !slices.Contains(problems, s) {
			problems = append(problems, s)
		}
	}
	dirs := map[string]bool{}
	rooted := map[string]bool{}
	for _, p := range pkgs {
		m := p.Module
		if forbidden.MatchString(p.ImportPath + "/") {
			bad("%s: nothing is taken from there (docs/adr/0001-clean-room.md)", p.ImportPath)
		}
		root := m.Dir
		if m.Replace != nil && m.Replace.Dir != "" {
			root = m.Replace.Dir
		}
		found := false
		for dir := p.Dir; ; dir = filepath.Dir(dir) {
			if !dirs[dir] {
				dirs[dir] = true
				ts, err := licencesIn(dir)
				if err != nil {
					bad("%s: %v", m.Path, err)
				}
				for _, t := range ts {
					t.module, t.version = m.Path, m.Version
					t.rel, _ = filepath.Rel(root, t.path)
					texts = append(texts, t)
					rooted[root] = true
					if known[t.hash] == "" {
						bad("%s@%s: the text of %s is on no list. Read it; if its licence is one this project takes, add to tools/licences/texts.txt: %s <licence>", m.Path, m.Version, t.rel, t.hash)
					}
				}
			}
			found = found || rooted[root]
			if dir == root || len(dir) <= len(root) {
				break
			}
		}
		if !found {
			bad("%s@%s: no licence file", m.Path, m.Version)
		}
	}
	slices.Sort(problems)
	return texts, problems
}

func licencesIn(dir string) ([]text, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var out []text
	for _, e := range entries {
		// A Go file named for its subject (license.go) is code.
		if e.IsDir() || !licenceFile.MatchString(e.Name()) || strings.HasSuffix(e.Name(), ".go") {
			continue
		}
		path := filepath.Join(dir, e.Name())
		b, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		out = append(out, text{path: path, hash: hashOf(string(b))})
	}
	return out, nil
}

var (
	// A line that only names a holder: short, and without a word that
	// could be a term of the licence.
	copyrightLine = regexp.MustCompile(`(?i)^\W*(portions |original work |modified work )?(copyright\b.*(\d{4}|\(c\)|©|authors|contributors).*|\(c\) .*|all rights reserved\.?)$`)
	term          = regexp.MustCompile(`(?i)licen[sc]|permi|\b(may|must|shall|not|use|only)\b`)
	mitTitle      = regexp.MustCompile(`(?i)^\W*(the )?mit licen[sc]e( \(mit\)| \(expat\))?\W*$`)
	notWords      = regexp.MustCompile(`[^a-z0-9]+`)
)

const maxCopyrightLine = 160

// normal is a licence text as it is compared: its words in lower case,
// without punctuation, layout, the lines that only say whose copyright it
// is and the title of the MIT licence. Every other word counts: a text with a clause of its own is
// another text.
func normal(s string) string {
	var b strings.Builder
	for line := range strings.Lines(s) {
		line = strings.TrimSpace(line)
		if (len(line) <= maxCopyrightLine && copyrightLine.MatchString(line) && !term.MatchString(line)) || mitTitle.MatchString(line) {
			continue
		}
		b.WriteString(line + " ")
	}
	return strings.TrimSpace(notWords.ReplaceAllString(strings.ToLower(b.String()), " "))
}

func hashOf(s string) string {
	h := sha256.Sum256([]byte(normal(s)))
	return hex.EncodeToString(h[:12])
}

// readTexts reads the list: a hash and the licence, one text a line.
func readTexts(s string) (map[string]string, error) {
	out := map[string]string{}
	sc := bufio.NewScanner(strings.NewReader(s))
	for n := 1; sc.Scan(); n++ {
		line, _, _ := strings.Cut(sc.Text(), "#")
		if line = strings.TrimSpace(line); line == "" {
			continue
		}
		hash, id, _ := strings.Cut(line, " ")
		id = strings.TrimSpace(id)
		if len(hash) != 24 || slices.ContainsFunc(strings.Split(id, " + "), func(one string) bool { _, ok := phrases[one]; return !ok }) {
			return nil, fmt.Errorf("texts.txt, line %d: not a hash and a licence this project takes", n)
		}
		if out[hash] != "" {
			return nil, fmt.Errorf("texts.txt, line %d: the text stands twice", n)
		}
		out[hash] = id
	}
	return out, sc.Err()
}

// mislabelled are the texts whose words are not those of the licences the
// list gives them.
func mislabelled(texts []text, known map[string]string) (out []string) {
	for _, t := range texts {
		if known[t.hash] == "" {
			continue
		}
		b, err := os.ReadFile(t.path)
		for id := range strings.SplitSeq(known[t.hash], " + ") {
			if err != nil || !strings.Contains(normal(string(b)), phrases[id]) {
				out = append(out, fmt.Sprintf("%s: %s is not %s", t.module, t.rel, id))
			}
		}
	}
	return out
}

// repository looks for a forbidden place in every module file, checksum
// file and npm lock of the tree, where a dependency no build reaches yet
// stands too.
func repository(dir string) (problems []string, err error) {
	files := 0
	err = filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		name := d.Name()
		if d.IsDir() {
			if name == "node_modules" || name == "testdata" || name == "tmp" || (strings.HasPrefix(name, ".") && path != dir) {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(name, ".mod") && !strings.HasSuffix(name, ".sum") && name != "package-lock.json" {
			return nil
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		files++
		n := 0
		for line := range strings.Lines(string(b)) {
			n++
			if forbidden.MatchString(line) {
				problems = append(problems, fmt.Sprintf("%s, line %d: nothing is taken from there (docs/adr/0001-clean-room.md)", path, n))
			}
		}
		return nil
	})
	if err == nil && files == 0 {
		err = errors.New("no module file found")
	}
	return problems, err
}

// npmProblems holds the licence each package of a lock file declares.
func npmProblems(lock []byte) (n int, problems []string) {
	var l struct {
		Packages map[string]struct {
			Version, License string
			Link             bool
		}
	}
	if err := json.Unmarshal(lock, &l); err != nil {
		return 0, []string{"api/package-lock.json: " + err.Error()}
	}
	for name, p := range l.Packages {
		if name == "" || p.Link {
			continue
		}
		n++
		if !slices.Contains(npmAllowed, p.License) {
			problems = append(problems, fmt.Sprintf("npm %s@%s: licence %q is not allowed", strings.TrimPrefix(name, "node_modules/"), p.Version, p.License))
		}
	}
	if n == 0 {
		problems = append(problems, "api/package-lock.json names no package")
	}
	slices.Sort(problems)
	return n, problems
}

func printUnknown(w io.Writer, texts []text, known map[string]string) {
	by := map[string][]text{}
	var order []string
	for _, t := range texts {
		if known[t.hash] == "" {
			if by[t.hash] == nil {
				order = append(order, t.hash)
			}
			by[t.hash] = append(by[t.hash], t)
		}
	}
	for _, h := range order {
		fmt.Fprintf(w, "%s  %d files, the first %s@%s %s\n  %s\n", h, len(by[h]), by[h][0].module, by[h][0].version, by[h][0].rel, by[h][0].path)
	}
}
