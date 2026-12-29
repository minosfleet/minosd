//go:build unix

package talos

import (
	"errors"
	"io/fs"
	"syscall"

	"golang.org/x/sys/unix"
)

// access is the system's, as writable asks it; a test replaces it to show
// the answers it cannot bring about (a read-only file system).
var access = unix.Access

// ownerOf is the user that owns a file.
func ownerOf(fi fs.FileInfo) (uint64, bool) {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, false
	}
	return uint64(st.Uid), true
}

// writable asks the system whether the agent may make a file in dir.
func writable(dir string) error {
	switch err := access(dir, unix.W_OK|unix.X_OK); {
	case err == nil:
		return nil
	case errors.Is(err, unix.EROFS):
		return ErrDirReadOnly
	case errors.Is(err, unix.EACCES), errors.Is(err, unix.EPERM):
		return ErrDirNoWrite
	default:
		return ErrDirUnknown
	}
}
