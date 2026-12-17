package observe

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A reader is opened for the context that was named, and for no other: a
// file that does not hold it gives no reader, whatever context the file
// calls current.
func TestOpenTalosNamesItsContext(t *testing.T) {
	file := filepath.Join(t.TempDir(), "talosconfig")
	// A credential file of the right form with nothing real in it.
	cfg := "context: other\ncontexts:\n  other:\n    endpoints:\n      - 127.0.0.1\n"
	if err := os.WriteFile(file, []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	if r, err := OpenTalos(context.Background(), file, "minosd-stand1", nil, nil); err == nil {
		r.Close()
		t.Fatal("a reader was opened for a context the file does not hold")
	}
	r, err := OpenTalos(context.Background(), file, "other", nil, nil)
	if err != nil {
		t.Fatalf("the context the file holds: %v", err)
	}
	r.Close()

	if _, err := OpenTalos(context.Background(), filepath.Join(t.TempDir(), "missing"), "", nil, nil); err == nil {
		t.Fatal("a reader was opened without a credential file")
	}
	if err := os.WriteFile(file, []byte("LEAK-not-a-talosconfig: [\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenTalos(context.Background(), file, "", nil, nil); err == nil || strings.Contains(err.Error(), "LEAK") {
		t.Fatalf("a file that is not a talosconfig: %v", err)
	}
}
