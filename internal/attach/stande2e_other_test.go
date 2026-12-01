//go:build stand && !linux

package attach

import "syscall"

// hubProcAttr puts the hub of the end-to-end test into a process group of
// its own. Only Linux can end it when the test's process is gone.
func hubProcAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{Setpgid: true}
}
