package intentview

import (
	"slices"
	"testing"

	"github.com/minosfleet/minosd/internal/api/server"
	core "github.com/minosfleet/minosd/internal/intent"
)

// A whole document removed carries removesDocument, on the document's path
// and in the line's words; a field removed, or a document added, does not.
func TestARemovedDocumentCarriesItsWord(t *testing.T) {
	leaf := func(path string, remove bool) core.Leaf {
		l, ok := core.WholeLeaf(core.Path{Document: "EtcFileConfig/app.conf", Path: path}, remove)
		if !ok {
			t.Fatalf("no leaf of %q", path)
		}
		return l
	}
	for name, c := range map[string]struct {
		leaf core.Leaf
		want bool
	}{
		"the document removed": {leaf("", true), true},
		"the document added":   {leaf("", false), false},
		"a field removed":      {leaf("contents", true), false},
		"the machine configuration removed": {func() core.Leaf {
			l, ok := core.WholeLeaf(core.Path{Document: "v1alpha1"}, true)
			if !ok {
				t.Fatal("no leaf of the machine configuration")
			}
			return l
		}(), false},
	} {
		w := ApplyWarnings([]core.Leaf{c.leaf}, "1.14")
		if got := slices.Contains(w.Warnings, server.ApplyWarningRemovesDocument); got != c.want {
			t.Errorf("%s: the line's words %v", name, w.Warnings)
		}
		onPath := slices.ContainsFunc(w.Paths, func(p server.ApplyWarningPath) bool {
			return p.Path == nil && slices.Contains(p.Warnings, server.ApplyWarningRemovesDocument)
		})
		if onPath != c.want {
			t.Errorf("%s: the paths %+v", name, w.Paths)
		}
	}
}
