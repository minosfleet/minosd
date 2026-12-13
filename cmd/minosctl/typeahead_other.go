//go:build !linux && !darwin && !freebsd && !netbsd && !openbsd && !dragonfly && !windows

package main

import (
	"errors"
	"os"
)

// flushTyped cannot drop typed input here: a terminal is then not asked.
func flushTyped(*os.File) error { return errors.New("this system cannot drop typed input") }
