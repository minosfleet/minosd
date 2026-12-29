//go:build linux

package talos

import "golang.org/x/sys/unix"

// The system's calls, as Harden makes them; a test replaces them to show a
// refusal it cannot bring about.
var (
	setrlimit = unix.Setrlimit
	getrlimit = unix.Getrlimit
	prctl     = unix.Prctl
	prctlInt  = unix.PrctlRetInt
)

// Harden keeps the process's memory out of others' reach as far as Linux
// lets a process do it for itself, and is called before any key exists:
//
//   - no core file: RLIMIT_CORE 0, soft and hard, so no later change of
//     the process raises it again;
//   - not dumpable (PR_SET_DUMPABLE 0): the files of /proc/<pid> that show
//     its memory, environment and maps are root's, and a process of the
//     same user cannot attach to it.
//
// Each is read back; when either cannot be set or does not hold, Harden
// fails and the agent does not start. What this does not keep out: a
// process with CAP_SYS_PTRACE, root on the machine with SELinux permissive
// (Talos's default) included; nor swap, which the container's own limit
// closes.
func Harden() error {
	none := unix.Rlimit{Cur: 0, Max: 0}
	if setrlimit(unix.RLIMIT_CORE, &none) != nil {
		return ErrHarden
	}
	if prctl(unix.PR_SET_DUMPABLE, 0, 0, 0, 0) != nil {
		return ErrHarden
	}
	var got unix.Rlimit
	if getrlimit(unix.RLIMIT_CORE, &got) != nil || got.Cur != 0 || got.Max != 0 {
		return ErrHarden
	}
	if v, err := prctlInt(unix.PR_GET_DUMPABLE, 0, 0, 0, 0); err != nil || v != 0 {
		return ErrHarden
	}
	return nil
}
