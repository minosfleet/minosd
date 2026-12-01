//go:build unix

package attach

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// TestLoadRecordFileDoesNotWaitOnAPipe: a named pipe given as the record
// file is refused without being opened, as is a link to one; opening it
// would wait for a writer for good. A link to the real file is read.
func TestLoadRecordFileDoesNotWaitOnAPipe(t *testing.T) {
	_, a, _, _ := attached(t, "v1.14.5")
	good, err := a.OwnersRecord.manifest()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	pipe, toPipe, file, toFile := filepath.Join(dir, "pipe"), filepath.Join(dir, "to-pipe"), filepath.Join(dir, "file"), filepath.Join(dir, "to-file")
	if err := syscall.Mkfifo(pipe, 0o600); err != nil {
		t.Skipf("no named pipe here: %v", err)
	}
	if err := os.WriteFile(file, good, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(pipe, toPipe); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(file, toFile); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{pipe, toPipe} {
		done := make(chan error, 1)
		go func() { _, err := LoadRecordFile(p); done <- err }()
		select {
		case err := <-done:
			if err == nil || !strings.Contains(err.Error(), "it is not a regular file") {
				t.Errorf("%s: %v", p, err)
			}
		case <-time.After(3 * time.Second):
			// Let the reader go, so that the test ends.
			if w, err := os.OpenFile(p, os.O_WRONLY|syscall.O_NONBLOCK, 0); err == nil {
				w.Close()
			}
			t.Errorf("%s: reading the record file waits on a pipe", p)
		}
	}
	if r, err := LoadRecordFile(toFile); err != nil || len(r.Machines) != 1 {
		t.Errorf("a link to the file: %v", err)
	}
}
