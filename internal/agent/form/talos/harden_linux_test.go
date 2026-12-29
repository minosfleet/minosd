//go:build linux

package talos

import (
	"bufio"
	"errors"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"golang.org/x/sys/unix"
)

// childOf starts this test binary again as the child of a test, with the
// group gid when one is given (the test then runs as root), and returns it
// once the child says it is ready.
func childOf(t *testing.T, test string, gid int) (*exec.Cmd, io.WriteCloser) {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^"+test+"$")
	cmd.Env = append(os.Environ(), "MINOSD_FORM_HARDEN_CHILD=1")
	if gid >= 0 {
		cmd.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: 0, Gid: uint32(gid)}}
	}
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { in.Close(); _ = cmd.Wait() })
	line, err := bufio.NewReader(out).ReadString('\n')
	if err != nil || strings.TrimSpace(line) != "ready" {
		t.Fatalf("the child did not get ready: %q, %v", line, err)
	}
	go func() { _, _ = io.Copy(io.Discard, out) }()
	return cmd, in
}

// childBody is what the child runs: Harden, then it says ready and waits
// for its standard input to close.
func childBody(t *testing.T, harden bool) bool {
	if os.Getenv("MINOSD_FORM_HARDEN_CHILD") == "" {
		return false
	}
	if harden {
		if err := Harden(); err != nil {
			os.Stdout.WriteString("failed\n")
			os.Exit(3)
		}
	}
	os.Stdout.WriteString("ready\n")
	_, _ = io.Copy(io.Discard, os.Stdin)
	os.Exit(0)
	return true
}

// coreLimit reads the child's limit of core files from /proc, as the
// kernel shows it to its parent: "0 0" when soft and hard are 0.
func coreLimit(t *testing.T, pid int) string {
	t.Helper()
	b, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/limits")
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range strings.Split(string(b), "\n") {
		if strings.HasPrefix(l, "Max core file size") {
			f := strings.Fields(strings.TrimPrefix(l, "Max core file size"))
			if len(f) >= 2 {
				return f[0] + " " + f[1]
			}
		}
	}
	t.Fatal("no core limit in the child's limits")
	return ""
}

// ownerOfProc is the owner of /proc/<pid>, user and group, as the kernel
// gives it: root's for a process that is not dumpable (proc(5): the
// task's dump owner), the process's own otherwise.
func ownerOfProc(t *testing.T, pid int) (uint32, uint32) {
	t.Helper()
	var st unix.Stat_t
	if err := unix.Stat("/proc/"+strconv.Itoa(pid)+"/status", &st); err != nil {
		t.Fatal(err)
	}
	return st.Uid, st.Gid
}

// The process the form starts in is not dumpable and makes no core file,
// as the kernel shows it from outside: the child's /proc files are root's
// although the child is not (as root, the child runs with another group,
// and the files' group is the one that tells), and its core limit is 0,
// soft and hard. The same child without Harden is shown as its own: the
// check sees what it looks for.
func TestHardenClosesCoreFilesAndProc(t *testing.T) {
	if childBody(t, os.Getenv("MINOSD_FORM_HARDEN_SKIP") == "") {
		return
	}
	gid := -1
	wantUID, wantGID := uint32(os.Geteuid()), uint32(os.Getegid())
	if os.Geteuid() == 0 {
		gid, wantGID = 65534, 65534
	} else if wantUID == 0 {
		t.Fatal("cannot tell root from the child's user")
	}
	hard, _ := childOf(t, "TestHardenClosesCoreFilesAndProc", gid)
	if u, g := ownerOfProc(t, hard.Process.Pid); u != 0 || g != 0 {
		t.Errorf("the hardened child's /proc is %d:%d's: it is dumpable", u, g)
	}
	if got := coreLimit(t, hard.Process.Pid); got != "0 0" {
		t.Errorf("the hardened child's core limit is %q", got)
	}
	t.Setenv("MINOSD_FORM_HARDEN_SKIP", "1")
	plain, _ := childOf(t, "TestHardenClosesCoreFilesAndProc", gid)
	if u, g := ownerOfProc(t, plain.Process.Pid); u != wantUID || g != wantGID {
		t.Errorf("the plain child's /proc is %d:%d's, want %d:%d: the check is not looking", u, g, wantUID, wantGID)
	}
	if got := coreLimit(t, plain.Process.Pid); got == "0 0" {
		t.Logf("the plain child's core limit is already %q where this runs: the limit's part is not shown red here", got)
	}
}

// When the system refuses either setting, or it does not hold when read
// back, Harden fails and says so.
func TestHardenFailsClosed(t *testing.T) {
	defer func() {
		setrlimit, getrlimit, prctl, prctlInt = unix.Setrlimit, unix.Getrlimit, unix.Prctl, unix.PrctlRetInt
	}()
	stub := func() {
		setrlimit = func(int, *unix.Rlimit) error { return nil }
		getrlimit = func(_ int, r *unix.Rlimit) error { *r = unix.Rlimit{}; return nil }
		prctl = func(int, uintptr, uintptr, uintptr, uintptr) error { return nil }
		prctlInt = func(int, uintptr, uintptr, uintptr, uintptr) (int, error) { return 0, nil }
	}
	stub()
	if err := Harden(); err != nil {
		t.Fatalf("all set: %v", err)
	}
	for name, breaks := range map[string]func(){
		"the core limit refused":  func() { setrlimit = func(int, *unix.Rlimit) error { return unix.EPERM } },
		"dumpable refused":        func() { prctl = func(int, uintptr, uintptr, uintptr, uintptr) error { return unix.EPERM } },
		"the core limit not held": func() { getrlimit = func(_ int, r *unix.Rlimit) error { r.Max = 1; return nil } },
		"dumpable not held":       func() { prctlInt = func(int, uintptr, uintptr, uintptr, uintptr) (int, error) { return 1, nil } },
		"dumpable not readable": func() {
			prctlInt = func(int, uintptr, uintptr, uintptr, uintptr) (int, error) { return 0, unix.EINVAL }
		},
	} {
		stub()
		breaks()
		if err := Harden(); !errors.Is(err, ErrHarden) {
			t.Errorf("%s: %v", name, err)
		}
	}
}
