//go:build !linux

package talos

// Harden fails: only Linux is known to keep the process's memory from
// core files and /proc as the form needs, and the form runs on Linux only.
func Harden() error { return ErrHarden }
