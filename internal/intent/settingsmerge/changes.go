package settingsmerge

import (
	"strings"

	"github.com/minosfleet/minosd/internal/intent"
	"github.com/minosfleet/minosd/internal/talosbase"
)

// ChangesOf are what a text of the settings form changes on a machine, as
// the leaves of a patch are read (intent.Leaves): its values and what it
// removes, without the values the machine keeps. The text is one a save
// takes; it is not judged here.
func ChangesOf(text string) ([]intent.Leaf, error) {
	r, err := Merge([]Part{{Text: text}})
	if err != nil {
		return nil, err
	}
	out := make([]intent.Leaf, 0, len(r.Leaves))
	for _, l := range r.Leaves {
		kind, name, _ := strings.Cut(l.Document, "/")
		if kind == "v1alpha1" {
			kind = ""
		}
		leaf := intent.Leaf{Path: intent.Path{Document: l.Document}, Kind: kind, Name: name}
		if len(l.Names) == 1 && l.Names[0] == "$patch" {
			leaf.Remove = true
			out = append(out, leaf)
			continue
		}
		leaf.Names, leaf.Path.Path = l.Names, intent.RenderNames(l.Names)
		switch n := l.Node(); {
		case n == nil:
		case n.Tag == talosbase.KeptTag:
			continue
		case n.Tag == talosbase.RemoveTag:
			leaf.Remove = true
		default:
			leaf.Node = n
			_ = n.Decode(&leaf.Value)
		}
		out = append(out, leaf)
	}
	return out, nil
}
