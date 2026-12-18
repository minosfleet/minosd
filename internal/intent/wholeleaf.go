package intent

import (
	"strings"
)

// WholeLeaf is the leaf a path of a comparison of the whole form names,
// for the classes of what an apply changes: its document's kind and name,
// and the field names to it without its list elements. Remove says the
// apply takes the path away. A path of the document alone (Path "") is the
// document's coming or going, a leaf with no field names: its class is the
// kind's. ok is false when the path is not in the form render gives a path.
func WholeLeaf(p Path, remove bool) (Leaf, bool) {
	l := Leaf{Path: p, Remove: remove}
	switch kind, name, _ := strings.Cut(p.Document, "/"); {
	case p.Document == "v1alpha1":
	case kind == "":
		return Leaf{}, false
	default:
		l.Kind, l.Name = kind, name
	}
	if p.Path == "" {
		return l, true
	}
	names, ok := pathNames(p.Path)
	if !ok {
		return Leaf{}, false
	}
	l.Names = names
	return l, true
}

// PathNames reads a path as the intent's paths are written: its field
// names, list elements left out.
func PathNames(s string) ([]string, bool) { return pathNames(s) }

// pathNames reads a path as render writes it: names joined by dots, a name
// quoted when it holds a dot, a quote, a bracket or a blank, list elements
// as "[i]". The list elements are left out.
func pathNames(s string) ([]string, bool) {
	var out []string
	for i := 0; i < len(s); {
		switch {
		case s[i] == '[':
			j := strings.IndexByte(s[i:], ']')
			if j < 2 {
				return nil, false
			}
			for _, c := range s[i+1 : i+j] {
				if c < '0' || c > '9' {
					return nil, false
				}
			}
			i += j + 1
		case s[i] == '.' && len(out) > 0:
			i++
			if i == len(s) || s[i] == '.' || s[i] == '[' {
				return nil, false
			}
		case s[i] == '"':
			var b strings.Builder
			i++
			for {
				if i >= len(s) {
					return nil, false
				}
				if s[i] == '\\' && i+1 < len(s) && s[i+1] == '"' {
					b.WriteByte('"')
					i += 2
					continue
				}
				if s[i] == '"' {
					i++
					break
				}
				b.WriteByte(s[i])
				i++
			}
			out = append(out, b.String())
		default:
			j := i
			for j < len(s) && s[j] != '.' && s[j] != '[' && s[j] != '"' {
				j++
			}
			if j == i {
				return nil, false
			}
			out = append(out, s[i:j])
			i = j
		}
	}
	return out, len(out) > 0
}
