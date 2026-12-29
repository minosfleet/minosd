package gen

import (
	"reflect"
	"testing"

	"github.com/minosfleet/minosd/internal/agent/allowlist"
)

// Every path a supported line's list sends in clear is one the agent finds
// in the types it walks, the linked machinery's, with a shape the list
// speaks of: else the agent sends a digest where the list says clear, or a
// clear text of another form. The lists are generated from their own
// line's machinery (make allowlist-check); this holds them against the one
// the agent is built with, which may be of a newer line.
func TestTheListsAgreeWithTheTypesTheAgentWalks(t *testing.T) {
	leaves := map[string]map[string]allowlist.TypeLeaf{}
	walked := func(kind string) map[string]allowlist.TypeLeaf {
		if m, ok := leaves[kind]; ok {
			return m
		}
		m := map[string]allowlist.TypeLeaf{}
		d, err := Document(kind)
		if err != nil {
			t.Fatal(err)
		}
		ls, err := allowlist.TypeLeaves(reflect.TypeOf(d))
		if err != nil {
			t.Fatalf("%s: %v", kind, err)
		}
		for _, l := range ls {
			m[l.Path] = l
		}
		leaves[kind] = m
		return m
	}
	n := 0
	for _, line := range allowlist.Lines {
		list, err := allowlist.Load(line)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range list.Entries() {
			if e.Class != allowlist.Clear {
				continue
			}
			n++
			l, ok := walked(e.Kind)[e.Path]
			switch {
			case !ok:
				t.Errorf("%s: %s %s is clear in the list and the linked machinery has no such path", line, e.Kind, e.Path)
			case !allowlist.ShapesAgree(e.Shape, l.Shape):
				t.Errorf("%s: %s %s is %s in the list and %s (%s) in the linked machinery", line, e.Kind, e.Path, e.Shape, l.Shape, l.GoType)
			}
		}
	}
	if n < 500 {
		t.Errorf("only %d clear paths were held", n)
	}
}
