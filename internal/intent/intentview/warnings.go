package intentview

import (
	"github.com/minosfleet/minosd/internal/agent/livelist"
	"github.com/minosfleet/minosd/internal/api/server"
	core "github.com/minosfleet/minosd/internal/intent"
)

// MaxWarningPaths is the most paths a line of warnings lists.
const MaxWarningPaths = 100

// ApplyWarnings is what applying leaves means on one Talos line ("1.14").
func ApplyWarnings(leaves []core.Leaf, line string) server.ApplyWarningsLine {
	out := server.ApplyWarningsLine{Line: line, Warnings: []server.ApplyWarning{}, Paths: []server.ApplyWarningPath{}}
	l, ok := livelist.Named(line)
	if !ok {
		return out
	}
	out.Managed = true
	var classes []livelist.Class
	seen := map[[2]string]bool{}
	// The paths never applied first, then the warned ones: the cap of the
	// list never hides a refused path behind warned ones.
	for _, refused := range []bool{true, false} {
		for _, leaf := range leaves {
			kind := leaf.Kind
			if kind == "" {
				kind = "v1alpha1"
			}
			c := l.Classify(kind, leaf.Names)
			if leaf.Path.Path == "" && leaf.Remove && leaf.Kind != "" && !c.Refused {
				// A whole document goes: a word of the removal, whatever
				// the document's class. Not for the machine configuration
				// itself (v1alpha1), which the agent does not ask it for:
				// its fields are refused, or hold secrets, so it is not
				// removed.
				c.Words = livelist.Union(c, livelist.Class{Words: []livelist.Word{livelist.RemovesDocument}})
			}
			if refused {
				classes = append(classes, c)
			}
			if c.Refused != refused || (!c.Refused && len(c.Words) == 0) {
				continue
			}
			key := [2]string{leaf.Document, leaf.Path.Path}
			if seen[key] || len(out.Paths) >= MaxWarningPaths {
				continue
			}
			seen[key] = true
			p := server.ApplyWarningPath{Document: leaf.Document, NotApplied: c.Refused, Warnings: Warnings(c.Words)}
			if c.Refused {
				why := server.ApplyRefusal(c.Why)
				p.NotAppliedFor = &why
			}
			if leaf.Path.Path != "" {
				text := leaf.Path.Path
				p.Path = &text
			}
			out.Paths = append(out.Paths, p)
		}
	}
	out.Warnings = Warnings(livelist.Union(classes...))
	return out
}

// Warnings are words as the API names them.
func Warnings(ws []livelist.Word) []server.ApplyWarning {
	out := make([]server.ApplyWarning, 0, len(ws))
	for _, w := range ws {
		out = append(out, server.ApplyWarning(w))
	}
	return out
}
