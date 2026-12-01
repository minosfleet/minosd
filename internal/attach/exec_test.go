package attach

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"time"
)

// The runner of the stand tests: kubectl and talosctl as child processes.
// minosctl starts neither (NativeRunner); the stand tests that are not
// about minosctl's own transport run the owner's tools, as an owner would by
// hand.

// ExecRunner runs the commands as child processes.
type ExecRunner struct {
	// Timeout bounds one command; five minutes when zero.
	Timeout time.Duration
}

const (
	maxToolOutput = 64 << 20
	maxToolErr    = 2 << 10
)

// toolEnv is the environment of a child: the caller's, without the
// variables that would let a tool choose another cluster than the named
// one, and with kubectl's file of personal preferences switched off: an
// alias or a default there (deleting only after a question, for one) would
// make kubectl do something else than the command says.
func toolEnv() []string {
	var env []string
	for _, kv := range os.Environ() {
		name, _, _ := strings.Cut(kv, "=")
		switch name {
		case "KUBECONFIG", "TALOSCONFIG", "KUBECTL_EXTERNAL_DIFF", "KUBE_EDITOR", "KUBERC", "KUBECTL_KUBERC", JoinTokenEnv:
			continue
		}
		env = append(env, kv)
	}
	return append(env, "KUBERC=off")
}

// killWait is how long a command that was killed at its time limit is
// waited for. A child of the tool (a credential plugin named in a
// kubeconfig) can keep the tool's output open after the tool is gone;
// without this limit the wait would never end.
var killWait = 10 * time.Second

func (r ExecRunner) timeout() time.Duration {
	if r.Timeout > 0 {
		return r.Timeout
	}
	return 5 * time.Minute
}

// capped keeps the first n bytes written to it and counts the rest.
type capped struct {
	buf  bytes.Buffer
	n    int
	over bool
}

func (c *capped) Write(p []byte) (int, error) {
	if room := c.n - c.buf.Len(); room > 0 {
		if len(p) <= room {
			c.buf.Write(p)
		} else {
			c.buf.Write(p[:room])
			c.over = true
		}
	} else if len(p) > 0 {
		c.over = true
	}
	return len(p), nil
}

// Run implements Runner. An error names the command and carries the first
// lines the tool wrote to its error stream; the arguments hold paths and
// names only.
func (r ExecRunner) Run(ctx context.Context, bin string, args []string, stdin []byte) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, r.timeout())
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Env = toolEnv()
	cmd.WaitDelay = killWait
	if stdin != nil {
		cmd.Stdin = bytes.NewReader(stdin)
	}
	out := &capped{n: maxToolOutput}
	errOut := &capped{n: maxToolErr}
	cmd.Stdout, cmd.Stderr = out, errOut
	err := cmd.Run()
	if err == nil && out.over {
		err = errors.New("its output is larger than this program accepts")
	}
	if err != nil {
		if ctx.Err() != nil {
			err = fmt.Errorf("no answer within %s", r.timeout())
		}
		return nil, &ToolError{Bin: bin, Args: args, Err: err, Stderr: strings.TrimSpace(errOut.buf.String())}
	}
	return out.buf.Bytes(), nil
}

// Pipe implements Runner. The output of the first command goes to the
// second through a pipe of the operating system; the error streams are
// dropped, because the first command prints a Secret and nothing proves
// that neither tool would repeat it in a message.
func (r ExecRunner) Pipe(ctx context.Context, bin string, from, to []string) error {
	ctx, cancel := context.WithTimeout(ctx, r.timeout())
	defer cancel()
	pr, pw, err := os.Pipe()
	if err != nil {
		return errors.New("attach: no pipe")
	}
	first := exec.CommandContext(ctx, bin, from...)
	second := exec.CommandContext(ctx, bin, to...)
	first.Env, second.Env = toolEnv(), toolEnv()
	first.WaitDelay, second.WaitDelay = killWait, killWait
	first.Stdout, second.Stdin = pw, pr
	first.Stderr, second.Stderr = io.Discard, io.Discard
	second.Stdout = io.Discard
	err1 := first.Start()
	err2 := second.Start()
	// The children hold their own ends now.
	pw.Close()
	pr.Close()
	if err1 == nil {
		err1 = first.Wait()
	}
	if err2 == nil {
		err2 = second.Wait()
	}
	if err1 != nil {
		return &ToolError{Bin: bin, Args: from, Err: err1, Stderr: "(not shown: this command handles the join token)"}
	}
	if err2 != nil {
		return &ToolError{Bin: bin, Args: to, Err: err2, Stderr: "(not shown: this command handles the join token)"}
	}
	return nil
}

// Feed implements Feeder. Both output streams are dropped and an error
// carries none of them, as in Pipe.
func (r ExecRunner) Feed(ctx context.Context, bin string, args []string, secret []byte) error {
	ctx, cancel := context.WithTimeout(ctx, r.timeout())
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Env = toolEnv()
	cmd.WaitDelay = killWait
	cmd.Stdin = bytes.NewReader(secret)
	cmd.Stdout, cmd.Stderr = io.Discard, io.Discard
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			err = fmt.Errorf("no answer within %s", r.timeout())
		}
		return &ToolError{Bin: bin, Args: args, Err: err, Stderr: "(not shown: this command handles the join token)"}
	}
	return nil
}
