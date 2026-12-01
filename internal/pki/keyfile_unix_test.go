//go:build unix

package pki

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// A key file that belongs to another user is refused, whatever its mode: its
// owner can change the mode and the content at will.
func TestLoadCARefusesAKeyFileOfAnotherUser(t *testing.T) {
	dir := t.TempDir()
	certPath, keyPath := filepath.Join(dir, "ca.crt"), filepath.Join(dir, "ca.key")
	if _, err := CreateCA(certPath, keyPath); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadCA(certPath, keyPath); err != nil {
		t.Fatalf("the hub's own key file: %v", err)
	}
	defer func() { geteuid = os.Geteuid }()
	// The file stays; the hub is another user. A test cannot give a file
	// away without being root.
	for _, uid := range []int{os.Geteuid() + 1, 0, -1} {
		if uid == os.Geteuid() {
			continue
		}
		geteuid = func() int { return uid }
		if _, err := LoadCA(certPath, keyPath); !errors.Is(err, ErrKeyFile) {
			t.Errorf("the hub runs as user %d, the file belongs to user %d: %v", uid, os.Geteuid(), err)
		}
	}
}
