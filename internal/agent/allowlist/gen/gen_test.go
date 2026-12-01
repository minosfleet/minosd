package gen

import (
	"bytes"
	"testing"

	"github.com/minosfleet/minosd/internal/agent/allowlist"
)

// The committed list of the line this module is built on is what the linked
// Talos machinery gives. "make allowlist-check" does the same for every
// supported line; this one runs with every "go test".
func TestCommittedListMatchesLinkedMachinery(t *testing.T) {
	reviewed, err := allowlist.ParseReviewed(allowlist.ReviewedData())
	if err != nil {
		t.Fatal(err)
	}
	version, entries, err := Generate(reviewed)
	if err != nil {
		t.Fatal(err)
	}
	line, err := Line(version)
	if err != nil {
		t.Fatal(err)
	}
	if line != allowlist.Lines[len(allowlist.Lines)-1] {
		t.Fatalf("the module is built on the machinery of Talos %s, and the newest supported line is %s", line, allowlist.Lines[len(allowlist.Lines)-1])
	}
	committed, ok := allowlist.ListData(line)
	if !ok {
		t.Fatalf("no committed list for Talos %s", line)
	}
	old, err := allowlist.Parse(committed)
	if err != nil {
		t.Fatal(err)
	}
	d := allowlist.Compare(old, entries)
	for _, e := range d.New {
		t.Errorf("NEW path, not classified in the committed list: %s %s (%s, %s)", e.Kind, e.Path, e.Shape, e.GoType)
	}
	for _, e := range d.Gone {
		t.Errorf("in the committed list and not in the machinery: %s %s", e.Kind, e.Path)
	}
	for _, e := range d.Changed {
		t.Errorf("differs from the committed list: %s %s", e.Kind, e.Path)
	}
	if d.Empty() && !bytes.Equal(committed, allowlist.FormatList(line, version, entries)) {
		t.Error("the committed list is not the generated text; run make allowlist-gen")
	}
}

func TestLine(t *testing.T) {
	if l, err := Line("v1.14.5"); err != nil || l != "1.14" {
		t.Errorf("v1.14.5: %q %v", l, err)
	}
	for _, v := range []string{"", "v1.14", "v1.15.0-beta.0", "v1.14.5-0.20260101-abcdef", "devel"} {
		if _, err := Line(v); err == nil {
			t.Errorf("%q was taken as a released version", v)
		}
	}
}
