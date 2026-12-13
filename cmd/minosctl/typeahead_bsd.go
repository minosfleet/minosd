//go:build darwin || freebsd || netbsd || openbsd || dragonfly

package main

import (
	"os"

	"golang.org/x/sys/unix"
)

// flushTyped drops what was typed or pasted on the terminal f and not read
// yet (FREAD, the input queue).
func flushTyped(f *os.File) error { return unix.IoctlSetPointerInt(int(f.Fd()), unix.TIOCFLUSH, 1) }
