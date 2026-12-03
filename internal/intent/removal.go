package intent

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
)

// A removal is a field path that an intent says a machine's configuration
// does not have. Only the hub writes one, when it makes the version that
// reverts an apply (Revert): a client never sends one, and a text that holds
// a strategic-merge directive is refused as it always was (patchDirective).
// A removal is kept beside the text, not inside it, so that nothing a
// client writes can stand for one.
//
// The narrow form, and nothing else: a field of a document, never the main
// v1alpha1 document nor any other document whole, never inside a list
// element (a path of the intent never goes into one), never a field where a
// secret usually lives, never a document's identity. The agent applies it
// with Talos's own patcher as "$patch: delete" on that field; the comparison
// judges it met when the machine's configuration does not have the field.

// Removal is one field the intent removes.
type Removal struct {
	// APIVersion, Kind and Name are the document's identity as the text of
	// the reverted version wrote it: all empty for the machine
	// configuration (v1alpha1).
	APIVersion string `json:"apiVersion,omitempty"`
	Kind       string `json:"kind,omitempty"`
	Name       string `json:"name,omitempty"`
	// Names are the field names from the document's root to the field.
	Names []string `json:"names"`
}

// ErrRemoval says that a removal is not of the narrow form.
var ErrRemoval = errors.New("intent: a removal that is not a field of a document")

// RemovalPath is the path of a removal as Check names paths.
func (r Removal) RemovalPath() Path {
	doc := "v1alpha1"
	if r.Kind != "" {
		doc = r.Kind
		if r.Name != "" {
			doc += "/" + r.Name
		}
	}
	return Path{Document: doc, Path: RenderNames(r.Names)}
}

// DeleteMarker is the value a removal's leaf carries: Talos's patcher reads
// it as the deletion of the field it stands at.
func DeleteMarker() map[string]any { return map[string]any{"$patch": "delete"} }

// RemovalLeaf checks a removal and returns its leaf: the field's path, the
// document's identity, and the delete marker as its value.
func RemovalLeaf(r Removal) (Leaf, error) {
	if len(r.Names) == 0 || len(r.Names) > 64 {
		return Leaf{}, ErrRemoval
	}
	switch {
	case r.Kind == "" && (r.APIVersion != "" || r.Name != ""):
		return Leaf{}, ErrRemoval
	case r.Kind != "" && (r.APIVersion == "" || r.Kind == "v1alpha1"):
		return Leaf{}, ErrRemoval
	}
	for _, s := range []string{r.APIVersion, r.Kind, r.Name} {
		if s != "" && (!echoable(s) || strings.TrimSpace(s) != s) {
			return Leaf{}, ErrRemoval
		}
	}
	kind := r.Kind
	if kind == "" {
		kind = "v1alpha1"
	}
	if secretDocuments[r.Kind] {
		return Leaf{}, ErrRemoval
	}
	identity := map[string]bool{"version": true}
	if r.Kind != "" {
		identity = map[string]bool{"apiVersion": true, "kind": true, "name": true}
	}
	if len(r.Names) == 1 && identity[r.Names[0]] {
		return Leaf{}, ErrRemoval
	}
	segs := make([]seg, 0, len(r.Names))
	for _, n := range r.Names {
		if n == "" || !echoable(n) || strings.HasPrefix(n, "$") || n == "<<" {
			return Leaf{}, ErrRemoval
		}
		segs = append(segs, seg{name: n})
		if secretField(kind, segs) || (kind == criFragmentKind && len(segs) == 1 && n == "content") {
			// A CRI fragment is never removed by minosd: a removal would
			// delete whatever fragment the machine holds, a hand-set one
			// included (ADR 0099).
			return Leaf{}, ErrRemoval
		}
	}
	if secretAncestor(kind, r.Names) {
		// Deleting a field above a secret would delete the secret.
		return Leaf{}, ErrRemoval
	}
	p := r.RemovalPath()
	if len(p.Path) > maxPathBytes || len(p.Document) > maxDocumentBytes {
		return Leaf{}, ErrRemoval
	}
	out := Leaf{Path: p, Kind: r.Kind, Name: r.Name, Names: slices.Clone(r.Names), Value: DeleteMarker(), Identity: map[string]string{}, Remove: true}
	if r.Kind != "" {
		out.Identity["apiVersion"], out.Identity["kind"] = r.APIVersion, r.Kind
		if r.Name != "" {
			out.Identity["name"] = r.Name
		}
	}
	return out, nil
}

// secretAncestor says whether names lie above a field where a secret
// usually lives.
func secretAncestor(kind string, names []string) bool {
	for _, want := range secretFields[kind] {
		if len(names) >= len(want) {
			continue
		}
		match := true
		for i := range names {
			if want[i] != "*" && want[i] != names[i] {
				match = false
				break
			}
		}
		if match {
			return true
		}
	}
	return false
}

// related says whether one leaf's path is the other's or lies under it, in
// one document.
func related(a, b Leaf) bool {
	if a.Kind != b.Kind || a.Name != b.Name {
		return false
	}
	n := min(len(a.Names), len(b.Names))
	return slices.Equal(a.Names[:n], b.Names[:n])
}

// RemovalLeaves checks removals and returns their leaves in their order. A
// removal of the wrong form, a path named twice or more than MaxPaths give
// ErrRemoval and no leaf: nothing is compared or applied against a part of
// which a removal is refused.
func RemovalLeaves(rs []Removal) ([]Leaf, error) {
	if len(rs) > MaxPaths {
		return nil, ErrRemoval
	}
	out := make([]Leaf, 0, len(rs))
	for _, r := range rs {
		l, err := RemovalLeaf(r)
		if err != nil {
			return nil, err
		}
		// A path named twice, or one under another.
		for _, o := range out {
			if related(o, l) {
				return nil, ErrRemoval
			}
		}
		out = append(out, l)
	}
	return out, nil
}

// PartLeaves are the leaves of a part of an intent: its text's, then its
// removals'. A text this program refuses, a removal of the wrong form, or a
// removal of a path the text sets give an error. An empty text with
// removals is a part of removals only.
func PartLeaves(text string, rs []Removal) ([]Leaf, error) {
	var leaves []Leaf
	if text != "" {
		l, err := Leaves(text)
		if err != nil {
			return nil, err
		}
		leaves = l
	}
	if len(rs) == 0 {
		if text == "" {
			return nil, ErrRefused
		}
		return leaves, nil
	}
	removed, err := RemovalLeaves(rs)
	if err != nil {
		return nil, err
	}
	// A removal of a path the text sets, above one or under one: the order
	// of the two would decide.
	for _, r := range removed {
		for _, l := range leaves {
			if related(r, l) {
				return nil, ErrRemoval
			}
		}
	}
	if len(leaves)+len(removed) > MaxPaths {
		return nil, ErrRemoval
	}
	return append(leaves, removed...), nil
}

// RemovalsJSON is the stored form of removals: "" for none.
func RemovalsJSON(rs []Removal) (string, error) {
	if len(rs) == 0 {
		return "", nil
	}
	b, err := json.Marshal(rs)
	return string(b), err
}

// ParseRemovals reads the stored form; "" is none. Each removal is checked.
func ParseRemovals(js string) ([]Removal, error) {
	if js == "" {
		return nil, nil
	}
	var rs []Removal
	if err := json.Unmarshal([]byte(js), &rs); err != nil {
		return nil, ErrRemoval
	}
	if _, err := RemovalLeaves(rs); err != nil {
		return nil, err
	}
	return rs, nil
}
