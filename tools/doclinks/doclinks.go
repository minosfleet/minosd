// Package doclinks checks the relative links of the repository's Markdown
// files: every link to a file must name a file or directory that exists,
// and every #anchor must name a heading (or an HTML id) of the file it
// points into. Links with a scheme (https:, mailto:) are not followed.
//
// Its test runs it over the whole repository (make docs-links). It reads
// Markdown the way GitHub shows it, closely enough for these files: fenced
// code blocks, code spans and HTML comments hold no links, a link's text may
// run over a line break, a target may hold balanced parentheses, and an
// anchor is made from a heading as GitHub makes it. The case of a path is
// checked against the directory listings, so a link that differs from a
// file's name only in case fails on every operating system.
//
// Limits: a code span ends where its paragraph ends, at a blank line or a
// line that starts a block, and a heading and each table cell hold their
// own; but the line starts are told apart by their first characters only, so
// a line such as "2. ..." inside a paragraph ends it here although CommonMark
// would continue it, and the other HTML blocks and a table row without a
// leading "|" are not seen as blocks. A target written with
// backslash escapes, such as a\(b\).md, is not unescaped: it fails as a
// file that does not exist, or, when its parentheses are unbalanced, it is
// not read as a link. Titles in parentheses and titles over several lines
// are not read either, and such a link is not checked.
package doclinks

import (
	"bytes"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode"
)

// Problem is one link that does not resolve.
type Problem struct {
	File   string // relative to the root, with forward slashes
	Line   int
	Target string
	Reason string
}

func (p Problem) String() string {
	return fmt.Sprintf("%s:%d: %s: %s", p.File, p.Line, p.Target, p.Reason)
}

// Result is what a check found.
type Result struct {
	Files    []string // the Markdown files read, relative to the root
	Links    int      // the relative links checked
	Problems []Problem
}

// skipDir names directories whose Markdown is not part of the documentation:
// tools' downloads, build output, installed packages, and test data (the
// golden files of attach are written into an owner's directory, where their
// links are relative to that).
func skipDir(name string) bool {
	switch name {
	case "node_modules", "tmp", "dist", "testdata":
		return true
	}
	return strings.HasPrefix(name, ".") && name != "."
}

// Check reads every *.md file under root and checks its links.
func Check(root string) (Result, error) {
	return check(os.DirFS(root))
}

// check reads every *.md file of fsys and checks its links.
func check(fsys fs.FS) (Result, error) {
	var res Result
	err := fs.WalkDir(fsys, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if p != "." && skipDir(d.Name()) {
				return fs.SkipDir
			}
			return nil
		}
		if strings.HasSuffix(d.Name(), ".md") {
			res.Files = append(res.Files, p)
		}
		return nil
	})
	if err != nil {
		return res, err
	}
	sort.Strings(res.Files)

	anchors := map[string]map[string]bool{} // file -> anchors, read once
	anchorsOf := func(file string) (map[string]bool, error) {
		if a, ok := anchors[file]; ok {
			return a, nil
		}
		data, err := fs.ReadFile(fsys, file)
		if err != nil {
			return nil, err
		}
		a := Anchors(string(data))
		anchors[file] = a
		return a, nil
	}

	lists := map[string][]fs.DirEntry{} // directory -> its entries, read once
	for _, file := range res.Files {
		data, err := fs.ReadFile(fsys, file)
		if err != nil {
			return res, err
		}
		for _, l := range Links(string(data)) {
			target, ok := relative(l.Target)
			if !ok {
				continue
			}
			res.Links++
			bad := func(reason string) {
				res.Problems = append(res.Problems, Problem{File: file, Line: l.Line, Target: l.Target, Reason: reason})
			}
			pathPart, frag, _ := strings.Cut(target, "#")
			pathPart, _, _ = strings.Cut(pathPart, "?")
			pathPart, err := url.PathUnescape(pathPart)
			if err != nil {
				bad("the path is not valid percent-encoding")
				continue
			}
			dest := file // a bare #anchor points into the same file
			if pathPart != "" {
				if strings.HasPrefix(pathPart, "/") {
					dest = path.Clean(strings.TrimPrefix(pathPart, "/"))
				} else {
					dest = path.Join(path.Dir(file), pathPart)
				}
				if dest == ".." || strings.HasPrefix(dest, "../") {
					bad("points outside the repository")
					continue
				}
				info, listed, err := statExact(fsys, dest, lists)
				if err != nil {
					reason := "no such file or directory: " + dest
					if listed != "" {
						reason += " (the name is " + listed + ")"
					}
					bad(reason)
					continue
				}
				if frag != "" && (info.IsDir() || !strings.HasSuffix(dest, ".md")) {
					bad("an anchor into " + dest + ", which is not a Markdown file")
					continue
				}
			}
			if frag == "" {
				continue
			}
			frag, err = url.PathUnescape(frag)
			if err != nil {
				bad("the anchor is not valid percent-encoding")
				continue
			}
			a, err := anchorsOf(dest)
			if err != nil {
				return res, err
			}
			if !a[frag] {
				bad("no heading in " + dest + " has the anchor #" + frag)
			}
		}
	}
	return res, nil
}

// statExact is fs.Stat that also holds every element of name to the case
// its directory lists, so that a link whose case differs from the file's
// name fails on every file system, as it does on GitHub and on Linux, and
// not only where the file system tells case apart. When only the case
// differs, listed is the name as the directories spell it.
func statExact(fsys fs.FS, name string, lists map[string][]fs.DirEntry) (info fs.FileInfo, listed string, err error) {
	if name != "." {
		dir, folded := ".", false
		for _, elem := range strings.Split(name, "/") {
			entries, ok := lists[dir]
			if !ok {
				entries, err = fs.ReadDir(fsys, dir)
				if err != nil {
					return nil, "", err
				}
				lists[dir] = entries
			}
			match := ""
			for _, e := range entries {
				if e.Name() == elem {
					match = elem
					break
				}
				if match == "" && strings.EqualFold(e.Name(), elem) {
					match = e.Name()
				}
			}
			if match == "" {
				return nil, "", fs.ErrNotExist
			}
			folded = folded || match != elem
			dir = path.Join(dir, match)
		}
		if folded {
			return nil, dir, fs.ErrNotExist
		}
	}
	info, err = fs.Stat(fsys, name)
	return info, "", err
}

var schemeRE = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9+.-]*:`)

// relative reports whether a link target is checked here, and returns it
// without the angle brackets Markdown allows around it.
func relative(target string) (string, bool) {
	target = strings.TrimSuffix(strings.TrimPrefix(target, "<"), ">")
	if target == "" || strings.HasPrefix(target, "//") || schemeRE.MatchString(target) {
		return "", false
	}
	return target, true
}

// Link is one link target found in a Markdown text.
type Link struct {
	Line   int
	Target string
}

var (
	// [label]: target
	refDefRE = regexp.MustCompile(`(?m)^ {0,3}\[[^\]\n]+\]:[ \t]*(<[^>\n]*>|\S+)`)
	// <a href="target">, <img src="target">
	htmlLinkRE = regexp.MustCompile(`(?i)<(?:a|img)\s[^>]*?\b(?:href|src)\s*=\s*"([^"]*)"`)
)

// Links returns the link targets of a Markdown text, outside code and
// comments, in the order they appear.
func Links(text string) []Link {
	prose := Prose(text)
	var out []Link
	add := func(spans [][]int) {
		for _, m := range spans {
			out = append(out, Link{
				Line:   1 + strings.Count(prose[:m[2]], "\n"),
				Target: prose[m[2]:m[3]],
			})
		}
	}
	add(inlineLinks(prose))
	add(refDefRE.FindAllStringSubmatchIndex(prose, -1))
	add(htmlLinkRE.FindAllStringSubmatchIndex(prose, -1))
	sort.SliceStable(out, func(i, j int) bool { return out[i].Line < out[j].Line })
	return out
}

// inlineLinks finds [text](target) and ![alt](target), with an optional
// title, and returns spans shaped as regexp's submatch indexes: the whole
// link from "](" on, then the target. The text may run over line breaks; the
// target may not. A target in angle brackets is taken whole; a bare one ends
// at white space or at a ")" that closes no "(" of its own, so that balanced
// parentheses, nested to any depth, belong to it, as in CommonMark.
func inlineLinks(s string) [][]int {
	var out [][]int
	for i := 0; ; {
		k := strings.Index(s[i:], "](")
		if k < 0 {
			return out
		}
		open := i + k
		if start, end, next, ok := inlineTarget(s, open+2); ok {
			out = append(out, []int{open, next, start, end})
			i = next
			continue
		}
		i = open + 2
	}
}

// inlineTarget reads what follows "](": the target, an optional title in
// quotes, and the closing ")". It returns where the target starts and ends
// and where the link ends.
func inlineTarget(s string, p int) (start, end, next int, ok bool) {
	space := func(c byte) bool { return c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\f' }
	skip := func(p int) int {
		for p < len(s) && space(s[p]) {
			p++
		}
		return p
	}
	p = skip(p)
	start = p
	if p < len(s) && s[p] == '<' {
		q := strings.IndexAny(s[p+1:], ">\n")
		if q < 0 || s[p+1+q] != '>' {
			return 0, 0, 0, false
		}
		p += q + 2
	} else {
		depth := 0
	scan:
		for ; p < len(s) && !space(s[p]); p++ {
			switch s[p] {
			case '(':
				depth++
			case ')':
				if depth == 0 {
					break scan
				}
				depth--
			}
		}
		if p == start || depth != 0 {
			return 0, 0, 0, false
		}
	}
	end = p
	p = skip(p)
	if p > end && p < len(s) && (s[p] == '"' || s[p] == '\'') {
		q := strings.IndexAny(s[p+1:], s[p:p+1]+"\n")
		if q < 0 || s[p+1+q] != s[p] {
			return 0, 0, 0, false
		}
		p = skip(p + q + 2)
	}
	if p >= len(s) || s[p] != ')' {
		return 0, 0, 0, false
	}
	return start, end, p + 1, true
}

var fenceRE = regexp.MustCompile("^ {0,3}(`{3,}|~{3,})")

// Prose returns the text with fenced code blocks, code spans and HTML
// comments blanked out. Every line keeps its place, so that line numbers
// found in the result are those of the text.
func Prose(text string) string {
	lines := strings.Split(text, "\n")
	fence := ""
	for i, line := range lines {
		if fence != "" {
			trimmed := strings.TrimLeft(line, " ")
			if strings.HasPrefix(trimmed, fence) && strings.Trim(trimmed, fence[:1]+" \t") == "" {
				fence = ""
			}
			lines[i] = ""
			continue
		}
		if m := fenceRE.FindStringSubmatch(line); m != nil {
			fence = m[1]
			lines[i] = ""
		}
	}
	return blankComments(blankCodeSpans(strings.Join(lines, "\n")))
}

var (
	// A line that starts a block and so ends the paragraph before it: a
	// heading, a list item, an HTML comment or a thematic break. Any
	// indentation is allowed, because a nested list item is indented.
	blockStartRE = regexp.MustCompile(`^[ \t]*(?:#{1,6}(?:[ \t]|$)|[-*+](?:[ \t]|$)|[0-9]{1,9}[.)](?:[ \t]|$)|<!--|(?:\*[ \t]*){3,}$|(?:-[ \t]*){3,}$|(?:_[ \t]*){3,}$)`)
	// Blocks of one line, whose code spans end with the line.
	headingLineRE = regexp.MustCompile(`^[ \t]*#{1,6}(?:[ \t]|$)`)
	tableRowRE    = regexp.MustCompile(`^[ \t]*\|`)
	// The marker of a block quote, which a line may repeat.
	quoteMarkRE = regexp.MustCompile(`^ {0,3}>[ \t]?`)
)

// blankCodeSpans replaces each code span with spaces; line breaks inside it
// stay. As in CommonMark, a code span is a run of backticks up to the next
// run of the same length in the same paragraph, and a run that is not closed
// there is literal text. A paragraph ends at a blank line (a fence line,
// which Prose has blanked, counts) and before a line that starts a block: a
// heading, a list item, a quote after a line that is not one, an HTML
// comment or a thematic break. A heading is a paragraph of its own, and so is
// each cell of a table row.
func blankCodeSpans(s string) string {
	b := []byte(s)
	para := 0 // where the current paragraph starts
	prevQuoted := false
	for i := 0; i < len(b); {
		end := len(b)
		if j := bytes.IndexByte(b[i:], '\n'); j >= 0 {
			end = i + j + 1
		}
		line, quoted := unquote(strings.TrimRight(string(b[i:end]), "\r\n"))
		switch {
		case strings.TrimSpace(line) == "": // a blank line, also ">" alone
			blankSpans(b[para:i])
			para = end
		case tableRowRE.MatchString(line):
			blankSpans(b[para:i])
			blankCells(b[i:end])
			para = end
		case headingLineRE.MatchString(line):
			blankSpans(b[para:i])
			blankSpans(b[i:end])
			para = end
		case blockStartRE.MatchString(line) || (quoted && !prevQuoted):
			blankSpans(b[para:i])
			para = i
		}
		prevQuoted = quoted
		i = end
	}
	blankSpans(b[para:])
	return string(b)
}

// unquote strips the block quote markers from the start of a line and
// reports whether there were any.
func unquote(line string) (string, bool) {
	quoted := false
	for {
		m := quoteMarkRE.FindStringIndex(line)
		if m == nil {
			return line, quoted
		}
		line, quoted = line[m[1]:], true
	}
}

// blankCells blanks the code spans of a table row, one cell at a time: as
// in GitHub's tables, the row is split at each "|" that no backslash escapes
// before its cells are read.
func blankCells(b []byte) {
	start := 0
	for k := 0; k < len(b); k++ {
		switch b[k] {
		case '\\':
			k++ // the next byte is escaped
		case '|':
			blankSpans(b[start:k])
			start = k + 1
		}
	}
	blankSpans(b[start:])
}

// blankSpans blanks the code spans of one paragraph, in place.
func blankSpans(b []byte) {
	for i := 0; i < len(b); {
		if b[i] != '`' {
			i++
			continue
		}
		n := 0
		for i+n < len(b) && b[i+n] == '`' {
			n++
		}
		end := -1
		for j := i + n; j < len(b); {
			if b[j] != '`' {
				j++
				continue
			}
			m := 0
			for j+m < len(b) && b[j+m] == '`' {
				m++
			}
			if m == n {
				end = j + m
				break
			}
			j += m
		}
		if end < 0 { // no closing run: the backticks are literal
			i += n
			continue
		}
		for k := i; k < end; k++ {
			if b[k] != '\n' {
				b[k] = ' '
			}
		}
		i = end
	}
}

// blankComments replaces each HTML comment with spaces; line breaks stay.
func blankComments(s string) string {
	b := []byte(s)
	for i := 0; ; {
		start := strings.Index(string(b[i:]), "<!--")
		if start < 0 {
			break
		}
		start += i
		end := strings.Index(string(b[start+4:]), "-->")
		stop := len(b)
		if end >= 0 {
			stop = start + 4 + end + 3
		}
		for k := start; k < stop; k++ {
			if b[k] != '\n' {
				b[k] = ' '
			}
		}
		i = stop
		if i >= len(b) {
			break
		}
	}
	return string(b)
}

var (
	atxHeadingRE = regexp.MustCompile(`^ {0,3}#{1,6}(?:[ \t]+(.*?))?(?:[ \t]+#+)?[ \t]*$`)
	setextRE     = regexp.MustCompile(`^ {0,3}(?:=+|-+)[ \t]*$`)
	htmlIDRE     = regexp.MustCompile(`(?i)<[a-z][a-z0-9]*\s[^>]*?\b(?:id|name)\s*=\s*"([^"]+)"`)
	linkTextRE   = regexp.MustCompile(`!?\[([^\]]*)\]\([^)]*\)`)
	htmlTagRE    = regexp.MustCompile(`<[^>]+>`)
)

// Anchors returns the anchors of a Markdown text: one per heading, made as
// GitHub makes them, a suffix -1, -2, ... on repeats, and the id or name of
// any HTML element.
func Anchors(text string) map[string]bool {
	out := map[string]bool{}
	seen := map[string]int{}
	add := func(heading string) {
		slug := Slug(heading)
		if n, ok := seen[slug]; ok {
			seen[slug] = n + 1
			slug = slug + "-" + strconv.Itoa(n+1)
		} else {
			seen[slug] = 0
		}
		out[slug] = true
	}

	// Headings are read from the text with fenced code removed but code
	// spans kept: their content is part of the heading's text.
	lines := strings.Split(text, "\n")
	fence := ""
	prev := ""
	for _, line := range lines {
		if fence != "" {
			trimmed := strings.TrimLeft(line, " ")
			if strings.HasPrefix(trimmed, fence) && strings.Trim(trimmed, fence[:1]+" \t") == "" {
				fence = ""
			}
			prev = ""
			continue
		}
		if m := fenceRE.FindStringSubmatch(line); m != nil {
			fence = m[1]
			prev = ""
			continue
		}
		if m := atxHeadingRE.FindStringSubmatch(line); m != nil {
			add(m[1])
			prev = ""
			continue
		}
		// A line of = or - under a line of text makes that line a heading,
		// unless the text is a table row, a list item or a quote.
		if setextRE.MatchString(line) && strings.TrimSpace(prev) != "" && !strings.ContainsAny(prev, "|") &&
			!strings.HasPrefix(strings.TrimSpace(prev), "- ") && !strings.HasPrefix(strings.TrimSpace(prev), "* ") &&
			!strings.HasPrefix(strings.TrimSpace(prev), ">") {
			add(prev)
			prev = ""
			continue
		}
		prev = line
	}
	for _, m := range htmlIDRE.FindAllStringSubmatch(Prose(text), -1) {
		out[m[1]] = true
	}
	return out
}

// Slug makes the anchor of a heading as GitHub does: the heading's text,
// without link targets and tags, in lower case, without punctuation and
// symbols except - and _, and each space replaced with -.
func Slug(heading string) string {
	s := linkTextRE.ReplaceAllString(heading, "$1")
	s = htmlTagRE.ReplaceAllString(s, "")
	s = strings.TrimSpace(strings.ToLower(s))
	var b strings.Builder
	for _, r := range s {
		switch {
		case r == ' ':
			b.WriteRune('-')
		case r == '-' || r == '_':
			b.WriteRune(r)
		case unicode.IsPunct(r) || unicode.IsSymbol(r) || unicode.IsControl(r):
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}
