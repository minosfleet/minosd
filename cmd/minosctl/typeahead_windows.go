package main

import (
	"os"

	"golang.org/x/sys/windows"
)

// flushTyped drops what was typed or pasted on the console f and not read
// yet.
func flushTyped(f *os.File) error { return windows.FlushConsoleInputBuffer(windows.Handle(f.Fd())) }
