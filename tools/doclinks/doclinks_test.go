package doclinks

import (
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"testing/fstest"
)

// TestRepositoryLinks is the check: every relative link and #anchor in the
// Markdown files of the repository resolves.
func TestRepositoryLinks(t *testing.T) {
	res, err := Check(filepath.Join("..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	// A walk that found nothing would pass without checking anything.
	for _, want := range []string{"README.md", "docs/README.md", "docs/concepts.md", "api/README.md", "web/README.md"} {
		found := false
		for _, f := range res.Files {
			found = found || f == want
		}
		if !found {
			t.Errorf("%s was not read; the walk no longer sees the documentation", want)
		}
	}
	if res.Links < 100 {
		t.Errorf("only %d relative links were checked; the parser no longer finds them", res.Links)
	}
	for _, p := range res.Problems {
		t.Error(p)
	}
	t.Logf("%d Markdown files, %d relative links checked", len(res.Files), res.Links)
}

func TestSlug(t *testing.T) {
	for heading, want := range map[string]string{
		"What stays, and why":                                     "what-stays-and-why",
		"`minosctl attach`":                                       "minosctl-attach",
		"Used by `minosctl attach` and `minosctl detach`":         "used-by-minosctl-attach-and-minosctl-detach",
		"The hub is down for a day. What happens to my clusters?": "the-hub-is-down-for-a-day-what-happens-to-my-clusters",
		"The inventory, Talos 1.13":                               "the-inventory-talos-113",
		"Sign-in and access":                                      "sign-in-and-access",
		"A [link](x.md) in a heading":                             "a-link-in-a-heading",
		"snake_case stays":                                        "snake_case-stays",
		"Two  spaces":                                             "two--spaces",
	} {
		if got := Slug(heading); got != want {
			t.Errorf("Slug(%q) = %q, want %q", heading, got, want)
		}
	}
}

func TestAnchors(t *testing.T) {
	text := strings.Join([]string{
		"# Title",
		"## Limits",
		"## Limits",
		"```sh",
		"# not a heading",
		"```",
		"Setext heading",
		"--------------",
		"| a | b |",
		"|---|---|",
		`<a id="explicit"></a>`,
		"## Closed ##",
	}, "\n")
	got := Anchors(text)
	want := map[string]bool{"title": true, "limits": true, "limits-1": true, "setext-heading": true, "explicit": true, "closed": true}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Anchors = %v, want %v", got, want)
	}
}

func TestLinks(t *testing.T) {
	text := strings.Join([]string{
		"A [link](a.md) and an ![image](img/x.png \"title\").", // line 1
		"A [link whose text",                             // line 2
		"runs over a line](b.md#part).",                  // line 3
		"`[not a link](code.md)` and ``a ` [no](x.md)``", // line 4
		"<!-- [hidden](c.md) -->",                        // line 5
		"```",                                            // line 6
		"[in a fence](d.md)",                             // line 7
		"```",                                            // line 8
		"[ref]: e.md",                                    // line 9
		`<a href="f.md">f</a> [web](https://example.com) [<g.md>](<g.md>)`, // line 10
	}, "\n")
	got := Links(text)
	want := []Link{
		{1, "a.md"}, {1, "img/x.png"}, {3, "b.md#part"}, {9, "e.md"},
		{10, "<g.md>"}, {10, "f.md"}, {10, "https://example.com"},
	}
	if !reflect.DeepEqual(sorted(got), sorted(want)) {
		t.Errorf("Links = %v, want %v", got, want)
	}
}

func sorted(ls []Link) map[Link]int {
	m := map[Link]int{}
	for _, l := range ls {
		m[l]++
	}
	return m
}

// TestCheckFindsBrokenLinks shows the check going red: each kind of broken
// link in a small tree is reported, and the good ones are not.
func TestCheckFindsBrokenLinks(t *testing.T) {
	root := t.TempDir()
	write := func(name, text string) {
		t.Helper()
		p := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("README.md", strings.Join([]string{
		"# Top",
		"[good](docs/a.md#part-one) [good dir](docs/) [good self](#top) [good file](LICENSE)", // 2
		"[missing file](docs/nope.md)",                   // 3
		"[missing anchor](docs/a.md#part-two)",           // 4
		"[missing self anchor](#nowhere)",                // 5
		"[outside](../elsewhere.md)",                     // 6
		"[anchor into a non-Markdown file](LICENSE#top)", // 7
	}, "\n"))
	write("LICENSE", "text")
	write("docs/a.md", "# A\n\n## Part one\n\n[back](../README.md#top)\n")
	write("node_modules/x/README.md", "[ignored](nope.md)")
	write("internal/x/testdata/STEPS.md", "[ignored](nope.md)")

	res, err := Check(root)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, p := range res.Problems {
		got = append(got, p.File+":"+strconv.Itoa(p.Line)+" "+p.Target)
	}
	want := []string{
		"README.md:3 docs/nope.md",
		"README.md:4 docs/a.md#part-two",
		"README.md:5 #nowhere",
		"README.md:6 ../elsewhere.md",
		"README.md:7 LICENSE#top",
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("problems:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if !reflect.DeepEqual(res.Files, []string{"README.md", "docs/a.md"}) {
		t.Errorf("files read: %v", res.Files)
	}
}

// TestCodeSpanEndsWithParagraph: a code span cannot cross a blank line, so
// a stray backtick hides nothing beyond its own paragraph, and an unmatched
// backtick run is literal text.
func TestCodeSpanEndsWithParagraph(t *testing.T) {
	text := strings.Join([]string{
		"A stray ` backtick, then [same paragraph](a.md).", // line 1
		"",                                   // line 2
		"[next paragraph](b.md)",             // line 3
		" \t",                                // line 4: blank, with spaces and a tab
		"A closing ` and [after it](c.md).",  // line 5
		"",                                   // line 6
		"A `code span over",                  // line 7
		"a line break [hidden](d.md)` ends.", // line 8
		"```",                                // line 9: a fence ends a paragraph too
		"x",                                  // line 10
		"```",                                // line 11
		"`` [after a fence](e.md)",           // line 12
		"",                                   // line 13
		"`` closes nothing here",             // line 14
	}, "\n")
	got := Links(text)
	want := []Link{{1, "a.md"}, {3, "b.md"}, {5, "c.md"}, {12, "e.md"}}
	if !reflect.DeepEqual(sorted(got), sorted(want)) {
		t.Errorf("Links = %v, want %v", got, want)
	}
}

// TestCodeSpanEndsWithBlock: a line that starts a block (a list item, a
// heading, a quote, a thematic break, an HTML comment) ends the paragraph
// before it, and a heading and each table cell hold their own code spans,
// so a stray backtick there hides nothing beyond its own block. A quote's
// lines and a list item's continuation lines stay one paragraph.
func TestCodeSpanEndsWithBlock(t *testing.T) {
	text := strings.Join([]string{
		// lines 1-2: a tight list
		"- one `stray",
		"- [list item](a.md) and `code`",
		// lines 3-4: a heading
		"# A `heading",
		"[after a heading](b.md) `x`",
		// lines 5-6: table rows and their cells
		"| `cell | [table cell](c.md) `x` |",
		"| [next row](d.md) | `y` |",
		// lines 7-11: a quote after a paragraph, a span over two of its
		// lines, and a lazy continuation line
		"text `stray",
		"> [quote](e.md) `x`",
		"> a `code span over",
		"> a quote line [hidden](f.md)` ends.",
		"text `stray",
		// lines 12-13: a thematic break
		"***",
		"[after a break](g.md) `x`",
		// lines 14-16: an HTML comment
		"text `stray",
		"<!-- a comment -->",
		"[after a comment](h.md) `x`",
		// lines 17-20: an ordered list, then a nested item whose span runs
		// over its continuation line
		"1. one `stray",
		"2. [ordered item](i.md) `x`",
		"  - a `code span over",
		"    a continuation [hidden](j.md)` ends.",
		// lines 21-22: emphasis at the start of a line starts no block
		"a `code span over",
		"**bold** [hidden](k.md)` ends.",
	}, "\n")
	got := Links(text)
	want := []Link{
		{2, "a.md"}, {4, "b.md"}, {5, "c.md"}, {6, "d.md"}, {8, "e.md"},
		{13, "g.md"}, {16, "h.md"}, {18, "i.md"},
	}
	if !reflect.DeepEqual(sorted(got), sorted(want)) {
		t.Errorf("Links = %v, want %v", got, want)
	}
}

// TestLinkTargetWithParentheses: balanced parentheses in a target belong to
// it, as in CommonMark.
func TestLinkTargetWithParentheses(t *testing.T) {
	text := strings.Join([]string{
		"[one](notes_(draft).md) [two](a_(b)_(c).md#x \"title\")", // line 1
		"[nested](a_(b_(c)).md)",                                  // line 2
		"[after](b.md)(not part of it)",                           // line 3
		"[unbalanced](x(y.md) stays text",                         // line 4
	}, "\n")
	got := Links(text)
	want := []Link{{1, "notes_(draft).md"}, {1, "a_(b)_(c).md#x"}, {2, "a_(b_(c)).md"}, {3, "b.md"}}
	if !reflect.DeepEqual(sorted(got), sorted(want)) {
		t.Errorf("Links = %v, want %v", got, want)
	}
}

// foldFS is a file system that ignores case, as on macOS and Windows: every
// name opens the file of the same name in lower case, while a directory
// lists the names as they were written.
type foldFS struct{ m fstest.MapFS }

func (f foldFS) Open(name string) (fs.File, error) { return f.m.Open(strings.ToLower(name)) }

// TestCheckFindsWrongCase: a link whose case differs from the file's name is
// reported even where the file system would open it, because GitHub and
// Linux would not.
func TestCheckFindsWrongCase(t *testing.T) {
	fsys := foldFS{fstest.MapFS{
		"readme.md": {Data: []byte(strings.Join([]string{
			"[good](docs/guide.md#part) [good dir](docs/)", // line 1
			"[file](docs/Guide.md)",                        // line 2
			"[dir](Docs/guide.md)",                         // line 3
			"[dir only](DOCS/)",                            // line 4
			"[with anchor](docs/GUIDE.md#part)",            // line 5
		}, "\n"))},
		"docs/guide.md": {Data: []byte("# Part\n")},
	}}
	if _, err := fs.Stat(fsys, "Docs/Guide.md"); err != nil {
		t.Fatalf("the test file system does not ignore case: %v", err)
	}
	res, err := check(fsys)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, p := range res.Problems {
		got = append(got, strconv.Itoa(p.Line)+" "+p.Target+": "+p.Reason)
	}
	want := []string{
		"2 docs/Guide.md: no such file or directory: docs/Guide.md (the name is docs/guide.md)",
		"3 Docs/guide.md: no such file or directory: Docs/guide.md (the name is docs/guide.md)",
		"4 DOCS/: no such file or directory: DOCS (the name is docs)",
		"5 docs/GUIDE.md#part: no such file or directory: docs/GUIDE.md (the name is docs/guide.md)",
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("problems:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// TestCheckFindsWrongCaseOnDisk is the same on the disk of the machine that
// runs it, whatever its file system does with case.
func TestCheckFindsWrongCaseOnDisk(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "README.md"), []byte("[wrong case](license)\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "LICENSE"), []byte("text"), 0o644); err != nil {
		t.Fatal(err)
	}
	res, err := Check(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Problems) != 1 || res.Problems[0].Reason != "no such file or directory: license (the name is LICENSE)" {
		t.Errorf("problems: %v", res.Problems)
	}
}
