package main

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/attach"
)

// newToken returns a join token of the hub's form and its random part,
// which no output may carry.
func newToken(t *testing.T) (value, random string) {
	t.Helper()
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	random = base64.RawURLEncoding.EncodeToString(b)
	return "minosd_join_" + random, random
}

// withStdin makes "--join-token -" read from a file that holds content.
func withStdin(t *testing.T, content string) *os.File {
	t.Helper()
	p := filepath.Join(t.TempDir(), "stdin")
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(p)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.Close() })
	old := stdin
	stdin = f
	t.Cleanup(func() { stdin = old })
	return f
}

// clusterFiles returns the flags of the owner's cluster files.
func clusterFiles(t *testing.T) []string {
	t.Helper()
	dir := t.TempDir()
	kc, tc := filepath.Join(dir, "kubeconfig"), filepath.Join(dir, "talosconfig")
	for _, p := range []string{kc, tc} {
		if err := os.WriteFile(p, []byte("fixture\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return []string{"--kubeconfig", kc, "--kube-context", "admin@fake", "--talosconfig", tc, "--talos-context", "fake", "--yes"}
}

// byValue returns attach's arguments without the token file.
func byValue(t *testing.T) []string {
	t.Helper()
	args, _ := attachArgs(t)
	var out []string
	for i := 0; i < len(args); i++ {
		if args[i] == "--join-token-file" || args[i] == "--talos-line" {
			i++
			continue
		}
		out = append(out, args[i])
	}
	return append(append(out, clusterFiles(t)...), "--apply")
}

// TestAttachTakesTheTokenByValue: the token is taken from standard input,
// from the environment and from the command line, with --apply. It reaches
// the step after it is read (the first tool, which fails here) and is
// printed nowhere, with --verbose or without, also when the value is not a
// token. The variable is gone from the environment after it was read.
func TestAttachTakesTheTokenByValue(t *testing.T) {
	for _, verbose := range []bool{false, true} {
		for _, how := range []string{"stdin", "terminal", "env", "argument"} {
			for _, good := range []bool{true, false} {
				name := how
				if verbose {
					name += " verbose"
				}
				if !good {
					name += " not a token"
				}
				t.Run(name, func(t *testing.T) {
					r := withRunner(t)
					value, random := newToken(t)
					if !good {
						value = value[:len(value)-1] + "!"
						random = random[:len(random)-1]
					}
					args := byValue(t)
					if verbose {
						args = append(args, "--verbose")
					}
					switch how {
					case "stdin":
						withStdin(t, value+"\n")
						args = append(args, "--join-token", "-")
					case "terminal":
						asPastedOnATerminal(t, value)
						args = append(args, "--join-token", "-")
					case "env":
						t.Setenv(attach.JoinTokenEnv, value)
					case "argument":
						args = append(args, "--join-token", value)
					}
					code, stdout, stderr := minosctl(args...)
					if strings.Contains(stdout+stderr, random) {
						t.Errorf("the token was printed:\n%s\n%s", stdout, stderr)
					}
					if _, set := os.LookupEnv(attach.JoinTokenEnv); set {
						t.Error("the variable is still in the environment")
					}
					if code != 1 || !strings.Contains(stderr, "✗ Failed: ") || !strings.HasSuffix(stderr, ".\n") {
						t.Errorf("exit %d:\n%s", code, stderr)
					}
					if good && r.calls != 1 {
						t.Errorf("the token was not taken: %d tools were run:\n%s", r.calls, stderr)
					}
					if !good && (r.calls != 0 || !strings.Contains(stderr, "cannot be used: it does not have the form of a join token")) {
						t.Errorf("a value that is not a token: %d tools were run:\n%s", r.calls, stderr)
					}
					if note := strings.Contains(stderr, "a join token on the command line is kept in your shell's history"); note != (how == "argument") {
						t.Errorf("the note about the command line is shown: %v:\n%s", note, stderr)
					}
				})
			}
		}
	}
}

// asPastedOnATerminal makes stdin a terminal on which value is pasted
// without being shown.
func asPastedOnATerminal(t *testing.T, value string) {
	t.Helper()
	f := withStdin(t, "")
	oldT, oldR := isTerminal, readHidden
	isTerminal = func(g *os.File) bool { return g == f }
	readHidden = func(g *os.File) ([]byte, error) {
		if g != f {
			t.Error("the value was not read from the terminal")
		}
		return []byte(value), nil
	}
	t.Cleanup(func() { isTerminal, readHidden = oldT, oldR })
}

// TestAttachAsksATerminalForTheToken: "--join-token -" on a terminal asks
// for the token without showing it; a terminal that cannot be read ends
// the run before any tool.
func TestAttachAsksATerminalForTheToken(t *testing.T) {
	r := withRunner(t)
	f := withStdin(t, "")
	oldT, oldR := isTerminal, readHidden
	isTerminal = func(g *os.File) bool { return g == f }
	readHidden = func(*os.File) ([]byte, error) { return nil, errors.New("no terminal") }
	t.Cleanup(func() { isTerminal, readHidden = oldT, oldR })
	code, _, stderr := minosctl(append(byValue(t), "--join-token", "-")...)
	if code != 1 || r.calls != 0 || !strings.Contains(stderr, "Paste the join token and press Enter (it is not shown)") || !strings.Contains(stderr, "could not be read from the terminal") {
		t.Errorf("exit %d after %d tools:\n%s", code, r.calls, stderr)
	}
}

// TestNoDeviceIsATerminal: /dev/null is a device, not a terminal, so a
// command whose input is /dev/null is not asked anything.
func TestNoDeviceIsATerminal(t *testing.T) {
	f, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if isTerminal(f) {
		t.Error("/dev/null was taken for a terminal")
	}
}

// TestAttachShowsNoTokenItWasNotMeantToRead: a token typed without its
// flag, or as the value of another flag, is not repeated by a refusal.
func TestAttachShowsNoTokenItWasNotMeantToRead(t *testing.T) {
	withRunner(t)
	value, random := newToken(t)
	args, _ := attachArgs(t)
	for _, extra := range [][]string{{value}, {"--apply=" + value}} {
		code, stdout, stderr := minosctl(append(append([]string{}, args...), extra...)...)
		if code != 2 || strings.Contains(stdout+stderr, random) {
			t.Errorf("exit %d:\n%s%s", code, stdout, stderr)
		}
	}
	// Every command is behind the same mask.
	for _, cmd := range [][]string{{"detach", value}, {"detach", "--dry-run=" + value}, {"detach", "--cluster-id", value}, {"whoami", "--hub-url=" + value}} {
		code, stdout, stderr := minosctl(cmd...)
		if code == 0 || strings.Contains(stdout+stderr, random) {
			t.Errorf("%s: exit %d:\n%s%s", cmd[0], code, stdout, stderr)
		}
	}
}

// TestAttachMakesANewDirectoryEachRun: without --out every run writes into
// a new directory of its own under the cluster's directory, so the same
// command works twice in a row.
func TestAttachMakesANewDirectoryEachRun(t *testing.T) {
	withRunner(t)
	t.Setenv(attach.StateHomeEnv, t.TempDir())
	// Both runs in one second: the second gets a directory of its own all
	// the same.
	old := now
	now = func() time.Time { return time.Date(2026, 11, 25, 20, 15, 30, 0, time.UTC) }
	t.Cleanup(func() { now = old })
	args, _ := attachArgs(t)
	args = args[:len(args)-2] // without --out
	if args[len(args)-2] != "--talos-line" {
		t.Fatalf("the arguments changed: %v", args)
	}
	var dirs []string
	for range 2 {
		code, stdout, stderr := minosctl(args...)
		if code != 0 {
			t.Fatalf("exit %d:\n%s", code, stderr)
		}
		_, after, _ := strings.Cut(stdout, " to ")
		dir, _, _ := strings.Cut(after, ". Nothing was applied")
		dirs = append(dirs, dir)
		if entries, err := os.ReadDir(dir); err != nil || len(entries) != 5 {
			t.Errorf("%s holds %d entries: %v", dir, len(entries), err)
		}
	}
	root, _ := attach.OutRoot()
	want := filepath.Join(root, args[2])
	if dirs[0] == dirs[1] || filepath.Dir(dirs[0]) != want || filepath.Dir(dirs[1]) != want {
		t.Errorf("the runs wrote into %v; want two directories in %s", dirs, want)
	}
}

// TestAttachRefusesAnOutThatHoldsSomething: a directory named with --out
// that holds something is not written into, and the message says what to
// do instead.
func TestAttachRefusesAnOutThatHoldsSomething(t *testing.T) {
	withRunner(t)
	args, out := attachArgs(t)
	if err := os.MkdirAll(out, 0o700); err != nil {
		t.Fatal(err)
	}
	mine := filepath.Join(out, "mine.txt")
	if err := os.WriteFile(mine, []byte("mine"), 0o600); err != nil {
		t.Fatal(err)
	}
	code, stdout, stderr := minosctl(args...)
	if code != 1 || stdout != "" {
		t.Errorf("exit %d:\n%s", code, stdout)
	}
	for _, want := range []string{"✗ Failed: the output directory " + out + " is not empty, and nothing is overwritten", "or leave out --out and minosctl makes a new one"} {
		if !strings.Contains(stderr, want) {
			t.Errorf("stderr does not say %q:\n%s", want, stderr)
		}
	}
	if entries, _ := os.ReadDir(out); len(entries) != 1 {
		t.Errorf("the directory now holds %d entries", len(entries))
	}
}

// TestTheLastLineHasColourOnlyOnATerminal: the mark is in colour only on a
// terminal, never with NO_COLOR or TERM=dumb, never in a file or a pipe.
func TestTheLastLineHasColourOnlyOnATerminal(t *testing.T) {
	t.Setenv("NO_COLOR", "")
	t.Setenv("TERM", "xterm")
	file, err := os.Create(filepath.Join(t.TempDir(), "out"))
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	pr, pw, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer pr.Close()
	defer pw.Close()
	for _, w := range []any{&bytes.Buffer{}, file, pw} {
		if colour(w.(interface{ Write([]byte) (int, error) })) {
			t.Errorf("%T gets colour", w)
		}
	}

	old := isTerminal
	isTerminal = func(*os.File) bool { return true }
	t.Cleanup(func() { isTerminal = old })
	var buf bytes.Buffer
	if colour(&buf) || !colour(file) || !colour(redacting{file}) {
		t.Error("a terminal gets no colour, or something else does")
	}
	for _, env := range [][2]string{{"NO_COLOR", "1"}, {"TERM", "dumb"}} {
		t.Run(env[0], func(t *testing.T) {
			t.Setenv(env[0], env[1])
			if colour(file) {
				t.Errorf("%s=%s: colour", env[0], env[1])
			}
		})
	}

	// What the lines say, in either case.
	done(&buf, "Attached x.")
	failed(&buf, "it broke.", "do this")
	if got, want := buf.String(), "✓ Attached x.\n✗ Failed: it broke. do this.\n"; got != want {
		t.Errorf("got %q", got)
	}
	if err := file.Truncate(0); err != nil {
		t.Fatal(err)
	}
	if _, err := file.Seek(0, 0); err != nil {
		t.Fatal(err)
	}
	done(file, "Attached x")
	failed(file, "it broke", "")
	b, _ := os.ReadFile(file.Name())
	if string(b) != "\x1b[32m✓\x1b[0m Attached x.\n\x1b[31m✗\x1b[0m Failed: it broke.\n" {
		t.Errorf("on a terminal: %q", b)
	}
}

// TestTheAttachedLineSaysWhen: the last line of an attach that ended well
// gives the time from the agent's period.
func TestTheAttachedLineSaysWhen(t *testing.T) {
	if got, want := attachedLine("cl-1"), "Attached cl-1. It should show as connected in the hub in about 120 s; if not, see the agent's log: kubectl -n minosd-system logs deploy/minosd-agent"; got != want {
		t.Errorf("%q, want %q", got, want)
	}
}

// TestDetachIsShortUnlessAsked: a detach that ends well prints one line on
// standard output and one of progress; --verbose adds what it found and
// did, on standard error.
func TestDetachIsShortUnlessAsked(t *testing.T) {
	_, args := withScript(t, "v1.14.5", false)
	code, stdout, stderr := minosctl(args...)
	want := "✓ Detached the cluster of the kube context admin@fake, with 1 record file given with --record-file. What Talos itself made for the feature stays (the CustomResourceDefinition serviceaccounts.talos.dev, the Service default/talos and their kin; nothing uses them once the feature is off).\n"
	// The plan, the confirmation (--yes here) and one line of progress.
	if code != 0 || stdout != want || !strings.HasPrefix(stderr, "Cluster: 2 nodes") || !strings.Contains(stderr, "Would remove (created by attach") ||
		!strings.HasSuffix(stderr, "\n--yes: going on without the question.\nDetaching the cluster of the kube context admin@fake...\n") {
		t.Errorf("exit %d\nstdout:\n%s\nstderr:\n%s", code, stdout, stderr)
	}
	_, args = withScript(t, "v1.14.5", false)
	code, stdout, stderr = minosctl(append(args, "--verbose")...)
	if code != 0 || stdout != want || !strings.Contains(stderr, "Removing (created by attach, or by Talos for the agent):") || !strings.Contains(stderr, "put the Talos configuration of 10.6.0.2") {
		t.Errorf("--verbose: exit %d\nstdout:\n%s\nstderr:\n%s", code, stdout, stderr)
	}
}

// writeRun writes the record file of one run of attach into the default
// directory of the cluster, as "attach --apply" leaves it.
func writeRun(t *testing.T, id string, at time.Time) string {
	t.Helper()
	dir, err := attach.NewOutDir(id, at)
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(recordFile(t, recordJSON))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, attach.FileRecord), b, 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

// TestDetachFindsTheRecordFilesByClusterID: --cluster-id takes the record
// files attach wrote into the cluster's default directory, as if each were
// given with --record-file, only for the cluster whose agent was started
// with that id. The last line names the kube context and where the files
// came from, and the runs it took are marked so that a second detach does
// not take them again.
func TestDetachFindsTheRecordFilesByClusterID(t *testing.T) {
	t.Setenv(attach.StateHomeEnv, t.TempDir())
	id := "cl-" + strings.Repeat("7f", 12)
	run := writeRun(t, id, time.Date(2026, 11, 25, 20, 0, 0, 0, time.UTC))
	s, args := withScript(t, "v1.14.5", false)
	s.agentID = id
	args = append(withoutRecordFile(args), "--cluster-id", id)
	code, stdout, stderr := minosctl(args...)
	want := "✓ Detached the cluster of the kube context admin@fake (" + id + "), with 1 record file from " + filepath.Dir(run) + ". "
	if code != 0 || !strings.HasPrefix(stdout, want) || !s.disabled {
		t.Fatalf("exit %d, the machine changed back: %v\n%s\n%s", code, s.disabled, stdout, stderr)
	}
	if _, err := os.Stat(run + attach.DetachedSuffix); err != nil || !strings.Contains(stderr, "Marked "+run+attach.DetachedSuffix+" as detached") {
		t.Errorf("the run was not marked (%v):\n%s", err, stderr)
	}

	// The same command again: the run is taken; nothing is left to take.
	s, _ = withScript(t, "v1.14.5", false)
	s.agentID = id
	code, stdout, stderr = minosctl(args...)
	if code != 1 || strings.Contains(stdout, "✓") || len(s.changes()) != 0 ||
		!strings.Contains(stderr, "no attach-record.yaml of "+id+" in "+filepath.Dir(run)+" that a detach has not taken already") {
		t.Errorf("a second detach: exit %d, changes %v\n%s\n%s", code, s.changes(), stdout, stderr)
	}
}

// TestDetachByClusterIDRefusesAnotherCluster: the record files of one
// cluster are never taken for the cluster another kube context names, nor
// for a cluster whose agent cannot say its id: nothing is changed.
func TestDetachByClusterIDRefusesAnotherCluster(t *testing.T) {
	t.Setenv(attach.StateHomeEnv, t.TempDir())
	a, b := "cl-"+strings.Repeat("7f", 12), "cl-"+strings.Repeat("0b", 12)
	run := writeRun(t, a, time.Now())
	for name, c := range map[string]struct{ agent, says string }{
		"another cluster": {b, "the kube context admin@fake names the cluster " + b + " (its agent was started for that id), not " + a},
		"no agent":        {"", "--cluster-id cannot be checked against this cluster: the cluster holds no Deployment minosd-system/minosd-agent of attach's that names its cluster id. That is the normal state after a detach that did not finish"},
	} {
		t.Run(name, func(t *testing.T) {
			s, args := withScript(t, "v1.14.5", false)
			s.agentID = c.agent
			code, stdout, stderr := minosctl(append(withoutRecordFile(args), "--cluster-id", a)...)
			if code != 1 || stdout != "" || len(s.changes()) != 0 || s.disabled || s.namespaceGone {
				t.Errorf("exit %d, changes %v\n%s", code, s.changes(), stdout)
			}
			if !strings.Contains(stderr, c.says) || !strings.Contains(stderr, "minosctl detach: nothing was changed.") {
				t.Errorf("stderr:\n%s", stderr)
			}
			// Without the agent, the refusal names the files to give.
			if lists := strings.Contains(stderr, "the record files in "+filepath.Dir(run)+" are: --record-file "+filepath.Join(run, attach.FileRecord)); lists != (c.agent == "") {
				t.Errorf("the files are named: %v\n%s", lists, stderr)
			}
		})
	}
}

// TestDetachByClusterIDRefusesWhatItCannotTrust: a run directory that is a
// link, or a record file others may write, is refused, and nothing is
// changed.
func TestDetachByClusterIDRefusesWhatItCannotTrust(t *testing.T) {
	id := "cl-" + strings.Repeat("7f", 12)
	for name, spoil := range map[string]func(t *testing.T, run string){
		"a linked run directory": func(t *testing.T, run string) {
			elsewhere := t.TempDir()
			if err := os.Symlink(elsewhere, filepath.Join(filepath.Dir(run), "20261125T210000Z")); err != nil {
				t.Fatal(err)
			}
		},
		"a record file others may write": func(t *testing.T, run string) {
			if err := os.Chmod(filepath.Join(run, attach.FileRecord), 0o666); err != nil {
				t.Fatal(err)
			}
		},
		"a run directory others may write": func(t *testing.T, run string) {
			if err := os.Chmod(run, 0o777); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv(attach.StateHomeEnv, t.TempDir())
			run := writeRun(t, id, time.Date(2026, 11, 25, 20, 0, 0, 0, time.UTC))
			spoil(t, run)
			s, args := withScript(t, "v1.14.5", false)
			s.agentID = id
			code, stdout, stderr := minosctl(append(withoutRecordFile(args), "--cluster-id", id)...)
			if code != 1 || stdout != "" || len(s.changes()) != 0 || !strings.Contains(stderr, "nothing was changed") {
				t.Errorf("exit %d, changes %v\n%s\n%s", code, s.changes(), stdout, stderr)
			}
		})
	}
}

// TestNoChildInheritsTheJoinToken: the browser opener gets the environment
// without the variable that may carry a join token, never a nil one.
func TestNoChildInheritsTheJoinToken(t *testing.T) {
	got := withoutJoinToken([]string{"HOME=/h", attach.JoinTokenEnv + "=minosd_join_x", "PATH=/p"})
	if strings.Join(got, " ") != "HOME=/h PATH=/p" {
		t.Errorf("%v", got)
	}
	if withoutJoinToken(nil) == nil {
		t.Error("nil: the child would inherit everything")
	}
}

// TestADetachByClusterIDThatDidNotFinishSaysHowToGoOn: the agent goes
// first, so after a detach that did not finish --cluster-id can no longer
// check the cluster. The command to go on names every record file taken,
// and no run is marked.
func TestADetachByClusterIDThatDidNotFinishSaysHowToGoOn(t *testing.T) {
	t.Setenv(attach.StateHomeEnv, t.TempDir())
	id := "cl-" + strings.Repeat("7f", 12)
	run := writeRun(t, id, time.Now())
	s, args := withScript(t, "v1.14.5", false)
	s.agentID, s.stuck = id, true
	code, stdout, stderr := minosctl(append(withoutRecordFile(args), "--cluster-id", id)...)
	if code != 1 || stdout != "" {
		t.Fatalf("exit %d\n%s", code, stdout)
	}
	want := "\n  minosctl detach --kubeconfig " + args[2] + " --kube-context admin@fake --talosconfig " + args[6] + " --talos-context fake --cluster-id " + id + " --record-file " + filepath.Join(run, attach.FileRecord) + "\n"
	if !strings.Contains(stderr, want) || !strings.HasSuffix(stderr, "✗ Failed: detach is not finished. Do what is said above, then run the command above: it goes on from what is left.\n") {
		t.Errorf("stderr does not say %q:\n%s", want, stderr)
	}
	if _, err := os.Stat(run); err != nil {
		t.Errorf("the run was marked although detach did not finish: %v", err)
	}

	// The printed command, once the Secret can be deleted: the agent is gone
	// by now. It ends well and marks the run, so that a later attach of the
	// same record, which may have found the machine otherwise, is detached by
	// its own file.
	s, _ = withScript(t, "v1.14.5", false)
	s.agentID = ""
	code, stdout, stderr = minosctl(append(withoutRecordFile(args), "--cluster-id", id, "--record-file", filepath.Join(run, attach.FileRecord))...)
	if code != 0 || !strings.Contains(stdout, "✓") {
		t.Fatalf("the command to go on: exit %d\n%s\n%s", code, stdout, stderr)
	}
	if _, err := os.Stat(run + attach.DetachedSuffix); err != nil {
		t.Errorf("the run that finished the detach did not mark its record file's run: %v\n%s", err, stderr)
	}
}

// detach --cluster-id removes the agent's Role and RoleBinding in
// kube-system by their names; when one does not go, the run says so with
// the commands, and the command to go on still names every record file.
func TestDetachByClusterIDRemovesTheRoleInKubeSystem(t *testing.T) {
	t.Setenv(attach.StateHomeEnv, t.TempDir())
	id := "cl-" + strings.Repeat("7f", 12)
	writeRun(t, id, time.Date(2026, 11, 25, 20, 0, 0, 0, time.UTC))
	s, args := withScript(t, "v1.14.5", false)
	s.agentID, s.components = id, true
	args = append(withoutRecordFile(args), "--cluster-id", id)
	code, stdout, stderr := minosctl(args...)
	if code != 0 || !s.roleGone || !s.bindingGone {
		t.Fatalf("exit %d, the Role gone %v, the binding gone %v\n%s\n%s", code, s.roleGone, s.bindingGone, stdout, stderr)
	}
	deleted := 0
	for _, c := range s.changes() {
		if strings.Contains(c, " minosd-agent-components --namespace kube-system ") && strings.Contains(c, " delete ") {
			deleted++
		}
	}
	if deleted != 2 {
		t.Errorf("%d deletes in kube-system, want the RoleBinding and the Role: %v", deleted, s.changes())
	}

	// The delete of the Role refused: not finished, with the commands by
	// hand and the command to go on.
	t.Setenv(attach.StateHomeEnv, t.TempDir())
	writeRun(t, id, time.Date(2026, 11, 25, 20, 0, 0, 0, time.UTC))
	s, args = withScript(t, "v1.14.5", false)
	s.agentID, s.components, s.componentsRefused = id, true, true
	args = append(withoutRecordFile(args), "--cluster-id", id)
	code, stdout, stderr = minosctl(args...)
	for _, want := range []string{"The agent's Role or RoleBinding in kube-system is still in the cluster",
		"delete roles.v1.rbac.authorization.k8s.io minosd-agent-components --namespace kube-system", "To go on, run this"} {
		if !strings.Contains(stderr, want) {
			t.Errorf("exit %d; stderr does not say %q:\n%s", code, want, stderr)
		}
	}
	if code != 1 {
		t.Errorf("exit %d with the Role left", code)
	}
}

// TestAttachChecksTheTokenFileBeforeItReadsTheCluster: with --apply or
// --dry-run a token file that holds no join token stops minosctl before
// any tool runs, so a dry run says what the real run would; a good file
// goes on.
func TestAttachChecksTheTokenFileBeforeItReadsTheCluster(t *testing.T) {
	for _, mode := range []string{"--apply", "--dry-run"} {
		for _, good := range []bool{true, false} {
			name := mode
			if !good {
				name += " not a token"
			}
			t.Run(name, func(t *testing.T) {
				r := withRunner(t)
				content, _ := newToken(t)
				if !good {
					content = "hunter2secretpassword"
				}
				file := filepath.Join(t.TempDir(), "token")
				if err := os.WriteFile(file, []byte(content+"\n"), 0o600); err != nil {
					t.Fatal(err)
				}
				args := byValue(t)
				args = append(args[:len(args)-1], mode, "--join-token-file", file)
				code, stdout, stderr := minosctl(args...)
				if strings.Contains(stdout+stderr, "hunter2") {
					t.Errorf("the file's content was printed:\n%s\n%s", stdout, stderr)
				}
				if good && r.calls == 0 {
					t.Errorf("a good file was not taken: exit %d\n%s", code, stderr)
				}
				if !good && (code != 1 || r.calls != 0 || !strings.Contains(stderr, "Nothing in the cluster was read or changed")) {
					t.Errorf("a file that holds no token: exit %d, %d tools were run:\n%s", code, r.calls, stderr)
				}
			})
		}
	}
}

// TestDetachByClusterIDWithFilesGiven: with the agent gone, --cluster-id
// cannot be checked, but record files given by name are the owner's word:
// the detach goes on with those, and takes none of the id's unchecked.
func TestDetachByClusterIDWithFilesGiven(t *testing.T) {
	t.Setenv(attach.StateHomeEnv, t.TempDir())
	a := "cl-" + strings.Repeat("7f", 12)
	run := writeRun(t, a, time.Now())
	s, args := withScript(t, "v1.14.5", false)
	s.agentID = ""
	code, stdout, stderr := minosctl(append(args, "--cluster-id", a)...)
	if code != 0 || !strings.Contains(stdout, "✓") {
		t.Fatalf("exit %d\n%s\n%s", code, stdout, stderr)
	}
	if !strings.Contains(stderr, "--cluster-id cannot be checked against this cluster") || !strings.Contains(stderr, "only the 1 record file given with --record-file") {
		t.Errorf("stderr does not say what was taken:\n%s", stderr)
	}
	if _, err := os.Stat(run + attach.DetachedSuffix); err == nil {
		t.Error("the id's run was marked detached though it was not taken")
	}
}

// TestAnUncheckedDetachThatFoundNothingMarksNothing: the kube context names
// a cluster that was never attached, so the id cannot be checked and there
// is nothing to detach. The record files of the cluster that was meant stay
// where a later detach takes them.
func TestAnUncheckedDetachThatFoundNothingMarksNothing(t *testing.T) {
	t.Setenv(attach.StateHomeEnv, t.TempDir())
	id := "cl-" + strings.Repeat("7f", 12)
	run := writeRun(t, id, time.Now())
	s, args := withScript(t, "v1.14.5", false)
	s.agentID, s.namespaceGone, s.disabled, s.noRecord = "", true, true, true
	code, stdout, stderr := minosctl(append(withoutRecordFile(args), "--cluster-id", id, "--record-file", filepath.Join(run, attach.FileRecord))...)
	if code != 0 {
		t.Fatalf("exit %d\n%s\n%s", code, stdout, stderr)
	}
	if _, err := os.Stat(run); err != nil {
		t.Errorf("the record files of another cluster were marked as detached: %v", err)
	}
	if !strings.Contains(stderr, "are not marked as detached") {
		t.Errorf("stderr does not say so:\n%s", stderr)
	}

	// With attach's Role in kube-system still there, the run finishes a
	// detach that had taken the namespace: it was this cluster.
	s, _ = withScript(t, "v1.14.5", false)
	s.agentID, s.namespaceGone, s.disabled, s.noRecord, s.components = "", true, true, true, true
	code, stdout, stderr = minosctl(append(withoutRecordFile(args), "--cluster-id", id, "--record-file", filepath.Join(run, attach.FileRecord))...)
	if code != 0 {
		t.Fatalf("exit %d\n%s\n%s", code, stdout, stderr)
	}
	if _, err := os.Stat(run + attach.DetachedSuffix); err != nil {
		t.Errorf("the run that finished the detach did not mark its record file's run: %v\n%s", err, stderr)
	}
}
