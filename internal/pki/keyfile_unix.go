//go:build unix

package pki

import (
	"io/fs"
	"os"
	"syscall"
)

// geteuid is os.Geteuid; a test replaces it to stand for another user.
var geteuid = os.Geteuid

// ownedByHub reports whether the file belongs to the user this process runs
// as (the effective user). A file whose owner cannot be read is not the
// hub's.
func ownedByHub(fi fs.FileInfo) bool {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return false
	}
	euid := geteuid()
	return euid >= 0 && uint64(st.Uid) == uint64(euid)
}
