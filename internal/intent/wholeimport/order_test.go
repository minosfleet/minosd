package wholeimport

import (
	"maps"
	"strings"
	"testing"
)

// An import that splits a machine's configuration into a base, a role
// layer and the machine's own: the rendering of the parts that reach a
// machine holds its values in another order (a document only control
// planes hold comes after the base's documents, a field of the role layer
// after the base's fields); put in the machine's order it is the machine's
// text again, line for line.
func TestOrderLikeGivesARenderingTheMachinesOrder(t *testing.T) {
	cp := func(host string) string {
		return "version: v1alpha1\nmachine:\n  type: controlplane\n  network:\n    hostname: " + host + "\n  certSANs:\n    - a\n" +
			"---\napiVersion: v1alpha1\nkind: TrustedRootsConfig\nname: corp\ncertificates: X\n" +
			"---\napiVersion: v1alpha1\nkind: HostnameConfig\nauto: stable\n"
	}
	w := func(host string) string {
		return "version: v1alpha1\nmachine:\n  type: worker\n  network:\n    hostname: " + host + "\n  certSANs:\n    - a\n" +
			"---\napiVersion: v1alpha1\nkind: HostnameConfig\nauto: stable\n"
	}
	ms := []Machine{{ID: "cp-1", Role: ControlPlane, Text: cp("cp-1")}, {ID: "w-1", Role: Worker, Text: w("w-1")}, {ID: "w-2", Role: Worker, Text: w("w-2")}}
	p, err := Propose(ms, identity)
	if err != nil {
		t.Fatal(err)
	}
	moved := false
	for _, m := range ms {
		var reach []Layer
		for i, part := range p.Parts {
			if part.Target.Kind == All || part.Target.Role == m.Role || part.Target.MachineID == m.ID {
				reach = append(reach, Layer{Name: string(rune('a' + i)), Text: part.Text})
			}
		}
		r, err := Render(reach)
		if err != nil {
			t.Fatal(err)
		}
		own, err := Render([]Layer{{Text: m.Text}})
		if err != nil {
			t.Fatal(err)
		}
		if r.Text != own.Text {
			moved = true
		}
		got, err := OrderLike(r.Text, own.Text)
		if err != nil {
			t.Fatal(err)
		}
		if got != own.Text {
			t.Errorf("%s in its own order:\n%s\nwant:\n%s", m.ID, got, own.Text)
		}
	}
	if !moved {
		t.Fatal("no rendering was out of its machine's order: the test shows nothing")
	}
}

// Keys like does not hold come after, in their own order; a list is left
// as it is written, its elements' keys included; a document like does not
// hold comes last; no value changes.
func TestOrderLikeMovesOnlyWhereAKeyIsWritten(t *testing.T) {
	text := "apiVersion: v1alpha1\nkind: New\nx: 1\n" +
		"---\nversion: v1alpha1\nnew: 1\nmachine:\n  b: 2\n  a: 1\n  list:\n    - q: 2\n      p: 1\n    - z: 3\n"
	like := "version: v1alpha1\nmachine:\n  a: 0\n  list:\n    - p: 0\n      q: 0\n  b: 0\n" +
		"---\napiVersion: v1alpha1\nkind: Gone\n"
	got, err := OrderLike(text, like)
	if err != nil {
		t.Fatal(err)
	}
	want := "version: v1alpha1\nmachine:\n  a: 1\n  list:\n    - q: 2\n      p: 1\n    - z: 3\n  b: 2\nnew: 1\n" +
		"---\napiVersion: v1alpha1\nkind: New\nx: 1\n"
	if got != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
	a, _, err := leavesOf([]string{text})
	if err != nil {
		t.Fatal(err)
	}
	b, _, err := leavesOf([]string{got})
	if err != nil {
		t.Fatal(err)
	}
	if !maps.Equal(a, b) {
		t.Errorf("a value changed:\n%v\n%v", a, b)
	}
	if _, err := OrderLike("- a\n", like); err == nil || !strings.Contains(err.Error(), "not a mapping") {
		t.Errorf("a list as a document: %v", err)
	}
	// An alias could name another value once keys move: refused on either side.
	for _, tx := range []string{"a: &x 1\nb: *x\n", "a:\n  b: &x {k: 1}\n"} {
		if _, err := OrderLike(tx, "b: 1\n"); err == nil || !strings.Contains(err.Error(), "anchor or alias") {
			t.Errorf("%q: %v", tx, err)
		}
		if _, err := OrderLike("b: 1\n", tx); err == nil || !strings.Contains(err.Error(), "anchor or alias") {
			t.Errorf("%q as the model: %v", tx, err)
		}
	}
}
