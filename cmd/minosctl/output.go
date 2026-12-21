package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"strings"

	"golang.org/x/term"

	"github.com/minosfleet/minosd/internal/attach"
)

// How attach and detach end: one line, "✓ ..." when it was done and
// "✗ Failed: ..." when it was not, the mark in colour on a terminal.

// isTerminal reports whether f is a terminal: a device such as /dev/null
// is not one. Tests replace it.
var isTerminal = func(f *os.File) bool { return term.IsTerminal(int(f.Fd())) }

// readHidden reads one line from the terminal f without echoing it; tests
// replace it.
var readHidden = func(f *os.File) ([]byte, error) { return term.ReadPassword(int(f.Fd())) }

// discardTyped drops what is waiting on the terminal f; tests replace it.
var discardTyped = flushTyped

// errTypeAhead refuses a run when what waits on the terminal cannot be
// dropped: a line pasted after the value would answer the question.
var errTypeAhead = errors.New("what was typed after the value cannot be dropped on this terminal, so a question could be answered by it: give the value from a pipe or a file, and --yes or --dry-run")

// askHidden asks on the terminal f for one value that is not shown as it
// is pasted, and stays out of the shell's history and the list of
// processes. Whatever came after its line (more pasted lines) is dropped,
// unread: it would otherwise answer the questions that follow, or run in
// the shell once minosctl ends, all unseen.
// When stop closes first, the terminal shows again what is typed.
func askHidden(stop <-chan struct{}, f *os.File, stderr io.Writer, what string) ([]byte, error) {
	fmt.Fprintf(stderr, "Paste the %s and press Enter (it is not shown): ", what)
	shown, serr := term.GetState(int(f.Fd()))
	read := readHidden
	b, err := untilStopped(stop, func() ([]byte, error) { return read(f) })
	if errors.Is(err, errStopped) && serr == nil {
		_ = term.Restore(int(f.Fd()), shown)
	}
	fmt.Fprintln(stderr)
	if err != nil {
		return b, err
	}
	if derr := discardTyped(f); derr != nil {
		clear(b)
		return nil, errTypeAhead
	}
	return b, nil
}

// colour reports whether w gets colour: only a terminal, and never when
// NO_COLOR is set to anything (no-color.org) or TERM is dumb.
func colour(w io.Writer) bool {
	if os.Getenv("NO_COLOR") != "" || os.Getenv("TERM") == "dumb" {
		return false
	}
	if r, ok := w.(redacting); ok {
		w = r.w
	}
	f, ok := w.(*os.File)
	return ok && isTerminal(f)
}

const (
	green = "\x1b[32m"
	red   = "\x1b[31m"
	reset = "\x1b[0m"
)

func mark(w io.Writer, m, c string) string {
	if colour(w) {
		return c + m + reset
	}
	return m
}

// sentence ends s with one full stop.
func sentence(s string) string {
	s = strings.TrimSpace(s)
	s = strings.TrimRight(s, ".")
	return s + "."
}

// done writes the last line of a command that did what it was asked.
func done(w io.Writer, msg string) {
	fmt.Fprintf(w, "%s %s\n", mark(w, "✓", green), sentence(msg))
}

// failed writes the last line of a command that did not: why, and what to
// do.
func failed(w io.Writer, why, todo string) {
	line := "Failed: " + sentence(why)
	if todo != "" {
		line += " " + sentence(todo)
	}
	fmt.Fprintf(w, "%s %s\n", mark(w, "✗", red), line)
}

// joinTokenRE is what a join token or the value of a one-time attach link
// looks like in text.
var joinTokenRE = regexp.MustCompile(`minosd_(join|attach)_[A-Za-z0-9_-]+`)

// redacting passes everything on but what looks like a join token. The
// code prints no token; this stands behind it, for a token that reaches
// a message by a way nobody thought of (a value of a flag the flag
// package quotes, say).
type redacting struct{ w io.Writer }

func (r redacting) Write(p []byte) (int, error) {
	if _, err := r.w.Write(joinTokenRE.ReplaceAll(p, []byte("minosd_${1}_(not shown)"))); err != nil {
		return 0, err
	}
	return len(p), nil
}

// withoutJoinToken returns env without the variable that may carry a join
// token, for a program minosctl starts. Never nil: a nil Env would give the
// child this process's whole environment.
func withoutJoinToken(env []string) []string {
	out := []string{}
	for _, kv := range env {
		if !strings.HasPrefix(kv, attach.JoinTokenEnv+"=") {
			out = append(out, kv)
		}
	}
	return out
}
