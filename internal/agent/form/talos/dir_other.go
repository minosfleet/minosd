//go:build !unix

package talos

import "io/fs"

// The form runs on Linux only; elsewhere the directory cannot be checked,
// and is refused.
func ownerOf(fs.FileInfo) (uint64, bool) { return 0, false }

func writable(string) error { return ErrDirUnknown }
