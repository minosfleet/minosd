//go:build !webui

package web

import (
	"io/fs"
	"strings"
	"testing"
)

// TestPlaceholderSaysSo: without the tag the binary carries one page, which
// says the interface is not built in and carries the marker that the
// release and image checks look for.
func TestPlaceholderSaysSo(t *testing.T) {
	if Built() {
		t.Fatal("built without the tag webui, and Built() is true")
	}
	index, err := fs.ReadFile(Files(), "index.html")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"minosd-interface-not-built", "not built into this binary"} {
		if !strings.Contains(string(index), want) {
			t.Errorf("the placeholder lacks %q", want)
		}
	}
}
