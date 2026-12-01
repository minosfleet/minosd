//go:build !unix

package pki

import "io/fs"

// ownedByHub reports whether the file belongs to the user this process runs
// as. Outside Unix this package has no way to tell, and the hub is not
// released for such a system: no key file is accepted, so LoadCA always
// refuses there.
func ownedByHub(fs.FileInfo) bool { return false }
