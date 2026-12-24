package wholeimport

import (
	"testing"
)

// Keys like does not hold come after, in their own order; a list is left
// as it is written, its elements' keys included; no value changes.
func TestOrderNodeLikeMovesOnlyWhereAKeyIsWritten(t *testing.T) {
	read := func(text string) *texts {
		ts, err := readTexts(text)
		if err != nil {
			t.Fatal(err)
		}
		return ts
	}
	n := read("version: v1alpha1\nnew: 1\nmachine:\n  b: 2\n  a: 1\n  list:\n    - q: 2\n      p: 1\n    - z: 3\n")
	like := read("version: v1alpha1\nmachine:\n  a: 0\n  list:\n    - p: 0\n      q: 0\n  b: 0\n")
	OrderNodeLike(n.docs[0], like.docs[0])
	got, err := n.write()
	if err != nil {
		t.Fatal(err)
	}
	if want := "version: v1alpha1\nmachine:\n  a: 1\n  list:\n    - q: 2\n      p: 1\n    - z: 3\n  b: 2\nnew: 1\n"; got != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
	// Two of other kinds are left as they are.
	OrderNodeLike(n.docs[0], nil)
	if again, err := n.write(); err != nil || again != got {
		t.Errorf("ordered like nothing: %v\n%s", err, again)
	}
}
