//go:build devtool

package main

import (
	"archive/zip"
	"os"
	"path/filepath"
	"testing"
)

func archive(t *testing.T, entries map[string]os.FileMode) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "a.zip")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	w := zip.NewWriter(f)
	for name, mode := range entries {
		h := &zip.FileHeader{Name: name}
		h.SetMode(mode)
		e, err := w.CreateHeader(h)
		if err != nil {
			t.Fatal(err)
		}
		if !mode.IsDir() {
			if _, err := e.Write([]byte("content of " + name)); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	return path
}

// The files under the prefixes are written, an executable stays one, and
// the rest of the archive is left.
func TestUnpackWritesWhatWasAskedFor(t *testing.T) {
	dir := t.TempDir()
	a := archive(t, map[string]os.FileMode{"bin/tool": 0o755, "include/": os.ModeDir | 0o755, "include/x/y.proto": 0o644, "readme.txt": 0o644})
	if err := unpack(a, dir, []string{"bin/tool", "include/"}); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Stat(filepath.Join(dir, "bin", "tool")); err != nil || fi.Mode().Perm()&0o100 == 0 {
		t.Errorf("bin/tool: %v, %v; want an executable file", fi, err)
	}
	if b, err := os.ReadFile(filepath.Join(dir, "include", "x", "y.proto")); err != nil || string(b) != "content of include/x/y.proto" {
		t.Errorf("include/x/y.proto: %q, %v", b, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "readme.txt")); err == nil {
		t.Error("a file outside the prefixes was written")
	}
	if err := unpack(a, dir, []string{"lib/"}); err == nil {
		t.Error("an archive without the files asked for was unpacked without an error")
	}
}

// Nothing is written outside the directory, whatever the archive names.
func TestUnpackStaysInsideItsDirectory(t *testing.T) {
	for _, name := range []string{"../escaped", "bin/../../escaped", "/tmp/unpackzip-escaped", "bin/./tool", `bin\..\..\escaped`} {
		parent := t.TempDir()
		dir := filepath.Join(parent, "into")
		if err := os.Mkdir(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		a := archive(t, map[string]os.FileMode{name: 0o644})
		if err := unpack(a, dir, []string{"", "bin/", "../", "/"}); err == nil {
			t.Errorf("%q was unpacked", name)
		}
		if left, _ := os.ReadDir(parent); len(left) != 1 {
			t.Errorf("%q: something was written beside the directory: %v", name, left)
		}
		if in, _ := os.ReadDir(dir); len(in) != 0 {
			t.Errorf("%q: something was written: %v", name, in)
		}
	}
	// A link in the archive is not followed and not made.
	dir := t.TempDir()
	a := archive(t, map[string]os.FileMode{"bin/link": os.ModeSymlink | 0o777})
	if err := unpack(a, dir, []string{"bin/"}); err == nil {
		t.Error("a symbolic link was unpacked")
	}
}
