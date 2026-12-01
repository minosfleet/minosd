//go:build unix

package attach

import (
	"errors"
	"os"
	"syscall"
)

// ownedByMe refuses what does not belong to the user running minosctl.
func ownedByMe(fi os.FileInfo) error {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return errors.New("its owner cannot be read")
	}
	if int(st.Uid) != os.Getuid() {
		return errors.New("it belongs to another user")
	}
	return nil
}
