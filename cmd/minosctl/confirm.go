package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/minosfleet/minosd/internal/attach"
)

// Before attach, detach or the switch of the mode changes anything, the plan
// is printed and the owner is asked on the terminal. --yes answers yes for
// a script; --dry-run prints the plan and stops.

// askFlags are --yes and --dry-run.
type askFlags struct {
	yes, dryRun bool
	// stop ends the wait for an answer as a no: the end of the run's
	// context, which Ctrl-C brings.
	stop <-chan struct{}
}

func (a *askFlags) register(fs *flag.FlagSet) {
	fs.BoolVar(&a.yes, "yes", false, "change the cluster without asking: the plan is printed and taken as confirmed (for scripts)")
	fs.BoolVar(&a.dryRun, "dry-run", false, "print the plan and change nothing")
}

// check refuses nothing: the two flags never conflict, as --dry-run wins
// over --yes.
func (a *askFlags) check() error { return nil }

// errNoTerminal is the refusal to change a cluster when nobody can be asked.
var errNoTerminal = errors.New("standard input is not a terminal, so the plan cannot be confirmed here: give --yes to change the cluster without the question, or --dry-run to see the plan")

// errDryRun ends an operation after its plan was printed.
var errDryRun = errors.New("dry run: nothing was changed")

// canAsk reports whether the question can be asked, or need not be.
func (a *askFlags) canAsk() bool {
	if a.yes || a.dryRun {
		return true
	}
	f, ok := stdin.(*os.File)
	return ok && isTerminal(f)
}

// confirm returns the Confirm of an operation. The plan goes to stdout for a
// dry run and to stderr otherwise; the answer is read from the terminal.
// started is called once the plan was confirmed.
// A dry run prints the plan and then, in full, what would be applied: the
// texts of the plan and what more writes.
func (a *askFlags) confirm(stdout, stderr io.Writer, started func(), more func(io.Writer)) func(*attach.ChangePlan) error {
	return func(p *attach.ChangePlan) error {
		if a.dryRun {
			p.Print(stdout)
			fmt.Fprintln(stdout, "\nWhat would be applied, in full:")
			p.PrintTexts(stdout)
			if more != nil {
				more(stdout)
			}
			return errDryRun
		}
		p.Print(stderr)
		if err := a.question(stderr); err != nil {
			return err
		}
		if started != nil {
			started()
		}
		return nil
	}
}

// question asks for the yes on the terminal, or takes --yes for it.
func (a *askFlags) question(stderr io.Writer) error {
	return a.ask(stderr, "Apply these changes? [y/N] ")
}

// ask asks one question on the terminal; --yes answers it.
func (a *askFlags) ask(stderr io.Writer, prompt string) error {
	if a.yes {
		fmt.Fprintln(stderr, "\n--yes: going on without the question.")
		return nil
	}
	if !a.canAsk() {
		return errNoTerminal
	}
	// Only a key pressed after the question answers it: lines pasted
	// before are dropped unread.
	if f, ok := stdin.(*os.File); ok && isTerminal(f) {
		if err := discardTyped(f); err != nil {
			return errTypeAhead
		}
	}
	fmt.Fprint(stderr, "\n"+prompt)
	in := stdin
	answer, err := untilStopped(a.stop, func() (string, error) { return readLine(in, 64) })
	if err != nil && answer == "" {
		fmt.Fprintln(stderr)
		return attach.ErrDeclined
	}
	switch strings.ToLower(strings.TrimSpace(answer)) {
	case "y", "yes":
		return nil
	}
	return attach.ErrDeclined
}

// errStopped ends a run that was stopped (Ctrl-C) while it waited for input.
var errStopped = errors.New("stopped: nothing was changed")

// untilStopped waits for read, which reads standard input, and no longer
// than until stop closes: a blocked read does not see a context's end. The
// read left waiting ends with the process, and what it gets is dropped.
func untilStopped[T any](stop <-chan struct{}, read func() (T, error)) (T, error) {
	type result struct {
		v   T
		err error
	}
	stopped := func() bool {
		select {
		case <-stop:
			return true
		default:
			return false
		}
	}
	got := make(chan result, 1)
	if !stopped() {
		go func() {
			v, err := read()
			got <- result{v, err}
		}()
		select {
		case <-stop:
		case r := <-got:
			if !stopped() {
				return r.v, r.err
			}
		}
	}
	var none T
	return none, errStopped
}

// readLine reads one line, byte by byte so that nothing of the next line is
// taken, and at most max bytes.
func readLine(r io.Reader, max int) (string, error) {
	var b strings.Builder
	one := make([]byte, 1)
	for b.Len() < max {
		n, err := r.Read(one)
		if n == 1 {
			if one[0] == '\n' {
				return b.String(), nil
			}
			b.WriteByte(one[0])
		}
		if err != nil {
			return b.String(), err
		}
	}
	return b.String(), nil
}
