//go:build !unix

package linkclient

import "io/fs"

// ownedByAgent reports whether the file belongs to the user this process
// runs as. Outside Unix this package has no way to tell, and the agent is
// not released for such a system: no stored identity is accepted there.
func ownedByAgent(fs.FileInfo) bool { return false }
