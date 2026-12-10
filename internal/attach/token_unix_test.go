//go:build unix

package attach

import (
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// TestATokenFileThatIsAPipeIsNotOpened: a FIFO named as the join token
// file is refused before it is opened, which would wait for a writer.
func TestATokenFileThatIsAPipeIsNotOpened(t *testing.T) {
	fifo := filepath.Join(t.TempDir(), "token")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Skip("no FIFO here:", err)
	}
	done := make(chan error, 1)
	go func() { done <- CheckTokenFile(fifo) }()
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "regular file") {
			t.Errorf("a FIFO: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the token file check waits on a FIFO")
	}
}
