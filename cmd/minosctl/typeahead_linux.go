package main

import (
	"os"

	"golang.org/x/sys/unix"
)

// flushTyped drops what was typed or pasted on the terminal f and not read
// yet.
func flushTyped(f *os.File) error { return unix.IoctlSetInt(int(f.Fd()), unix.TCFLSH, unix.TCIFLUSH) }
