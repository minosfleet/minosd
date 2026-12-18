//go:build unix

package describe

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"

	yaml4 "go.yaml.in/yaml/v4"
)

// sops exec-file gives the bundle through a FIFO, written once.
func TestABundleIsReadFromAFIFO(t *testing.T) {
	data, err := yaml4.Marshal(bundle(t))
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "fifo")
	if err := syscall.Mkfifo(path, 0o600); err != nil {
		t.Fatal(err)
	}
	go func() {
		f, err := openForWrite(path)
		if err != nil {
			return
		}
		_, _ = f.Write(data)
		_ = f.Close()
	}()
	got, err := ReadOnce(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ParseBundle(got, "v1.14"); err != nil {
		t.Fatal(err)
	}
}

func openForWrite(path string) (*os.File, error) { return os.OpenFile(path, os.O_WRONLY, 0) }
