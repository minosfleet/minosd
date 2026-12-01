//go:build !unix

package attach

import (
	"errors"
	"os"
)

// ownedByMe cannot tell the owner of a file on this system, and refuses:
// "detach --cluster-id" is not taken here, and --record-file is.
func ownedByMe(os.FileInfo) error {
	return errors.New("this system does not let minosctl check who owns it; give the record files with --record-file")
}
