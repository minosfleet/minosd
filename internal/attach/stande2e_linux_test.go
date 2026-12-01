//go:build stand && linux

package attach

import "syscall"

// hubProcAttr puts the hub of the end-to-end test into a process group of
// its own, so that a signal sent to the test's group does not end it before
// the test has detached, and has the kernel end it when the test's process
// is gone without having stopped it: with SIGKILL, because a hub frozen by
// SIGSTOP would hold SIGTERM pending and live on.
func hubProcAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{Setpgid: true, Pdeathsig: syscall.SIGKILL}
}
