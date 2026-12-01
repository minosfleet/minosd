//go:build webui

package web

import (
	"bytes"
	"io/fs"
	"os"
	"strings"
	"testing"
)

// TestTheWholeBuildIsEmbedded: every file of dist/ except Vite's manifest is
// in the binary, byte for byte, and nothing else is. The embed pattern
// leaves out names that start with "." or "_".
func TestTheWholeBuildIsEmbedded(t *testing.T) {
	if !Built() {
		t.Fatal("built with the tag webui, and Built() is false")
	}
	disk := os.DirFS("dist")
	onDisk := map[string]bool{}
	err := fs.WalkDir(disk, ".", func(name string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if name == ".vite" {
			return fs.SkipDir
		}
		if d.IsDir() {
			return nil
		}
		onDisk[name] = true
		embedded, err := fs.ReadFile(Files(), name)
		if err != nil {
			t.Errorf("dist/%s is not embedded: %v", name, err)
			return nil
		}
		want, err := fs.ReadFile(disk, name)
		if err != nil {
			return err
		}
		if !bytes.Equal(embedded, want) {
			t.Errorf("dist/%s differs from its embedded copy: the binary was built before the interface", name)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	_ = fs.WalkDir(Files(), ".", func(name string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() && !onDisk[name] {
			t.Errorf("%s is embedded and not in dist/", name)
		}
		return err
	})
	if index, _ := fs.ReadFile(Files(), "index.html"); strings.Contains(string(index), "minosd-interface-not-built") {
		t.Error("the embedded index.html is the page that says the interface is not built in")
	}
}
