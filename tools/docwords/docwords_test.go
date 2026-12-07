package docwords

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
)

// TestRepositoryWords is the check (make docs-words).
func TestRepositoryWords(t *testing.T) {
	files, problems, err := Check(os.DirFS(filepath.Join("..", "..")), Caps, ADRCaps, ADRCap, LastLongADR)
	if err != nil {
		t.Fatal(err)
	}
	// A walk that found nothing would pass without counting anything.
	for _, want := range []string{"README.md", "docs/attach.md", "docs/hub.md", "docs/adr/0001-clean-room.md"} {
		if !slices.Contains(files, want) {
			t.Errorf("%s was not counted; the walk no longer sees the documentation", want)
		}
	}
	for _, p := range problems {
		t.Error(p)
	}
	// A cap for a file that is gone keeps room for nobody.
	for f := range Caps {
		if !slices.Contains(files, f) {
			t.Errorf("tools/docwords/caps.go has a cap for %s, which is not there", f)
		}
	}
	t.Logf("%d Markdown files counted", len(files))
}

// TestTheCheckGoesRed: a page over its cap, a page without one, a new ADR
// over the ADR cap and an old ADR over its own size each fail; the
// generated inventory is not counted.
func TestTheCheckGoesRed(t *testing.T) {
	words := func(n int) []byte { return []byte(strings.Repeat("word ", n)) }
	inventory := "<!-- inventory of Talos 1.14: generated -->\n" + strings.Repeat("row ", 500) + "\n<!-- end of the inventory of Talos 1.14 -->\n"
	fsys := fstest.MapFS{
		"README.md":                    {Data: words(11)},
		"docs/page.md":                 {Data: words(5)},
		"docs/attach.md":               {Data: append(words(9), inventory...)},
		"docs/new.md":                  {Data: words(1)},
		"docs/adr/0002-old.md":         {Data: words(31)},
		"docs/adr/0003-new.md":         {Data: words(21)},
		"docs/adr/0004-short.md":       {Data: words(20)},
		"CHANGELOG.md":                 {Data: words(1000)},
		"web/node_modules/x/README.md": {Data: words(1000)},
		"internal/x/testdata/STEPS.md": {Data: words(1000)},
	}
	caps := map[string]int{"README.md": 10, "docs/page.md": 5, "docs/attach.md": 10}
	adrCaps := map[string]int{"docs/adr/0002-old.md": 30}
	_, problems, err := Check(fsys, caps, adrCaps, 20, 2)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, p := range problems {
		got = append(got, p.String())
	}
	want := []string{
		"README.md: 11 words, over its cap of 10",
		"docs/adr/0002-old.md: 31 words, over its cap of 30",
		"docs/adr/0003-new.md: 21 words, over its cap of 20",
		"docs/new.md: 1 words and no cap: give it one in tools/docwords/caps.go",
	}
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("problems:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}
