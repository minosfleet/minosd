package attach

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"
)

// Runner does what a kubectl or a talosctl command says. NativeRunner does
// it through the APIs, with no program started; tests replace it.
type Runner interface {
	// Run runs one command and returns what it printed. stdin may be nil.
	Run(ctx context.Context, bin string, args []string, stdin []byte) ([]byte, error)
	// Pipe runs "from | to": the output of the first is the input of the
	// second. Nothing either command prints is kept or shown: the pipe
	// carries a secret.
	Pipe(ctx context.Context, bin string, from, to []string) error
}

// Feeder is a Runner that can also give one command a secret on its
// standard input. Attach gives every join token this way, from a file or
// by value, after its form was checked.
type Feeder interface {
	// Feed runs one command with secret on its standard input. Nothing the
	// command prints is read or kept: it might repeat the secret.
	Feed(ctx context.Context, bin string, args []string, secret []byte) error
}

// Access names the owner's tools and files for one cluster. Every call
// names the files; nothing falls back to a default location.
type Access struct {
	Kubectl      string // binary; "kubectl" when empty
	Talosctl     string // binary; "talosctl" when empty
	Kubeconfig   string
	KubeContext  string
	Talosconfig  string
	TalosContext string // optional; the talosconfig's own when empty
	// CacheDir is given to kubectl as --cache-dir, so that a kubectl
	// started as a program does not write to the user's own cache.
	// NativeRunner keeps its discovery cache in memory and ignores it.
	CacheDir string

	// OwnersRecord is the owner's own copy of the record of attach, read
	// from the files given with --record-file (LoadRecordFiles); nil when
	// none was given. Only detach uses it: see ownersWord.
	OwnersRecord *Record

	Runner Runner

	// Confirm, when set, is given the plan of attach or of a switch of the
	// mode after every read and before the first change; an error from it
	// (ErrDeclined) ends the operation with nothing changed. Detach's plan
	// is confirmed by its caller, between BuildPlan and Detach.
	Confirm func(*ChangePlan) error

	// Notices, when set, takes what Apply says that its reader must see
	// even when every other line it reports is not shown: a machine detach
	// will leave as it is, a machine the owner's record file does not
	// name. When nil, these go with the rest.
	Notices io.Writer

	// RolloutWait, when set, replaces the five minutes a switch of the mode
	// waits for the agent's pods to run the template it wrote.
	RolloutWait time.Duration

	// OffImage, when set on a switch to the manage mode, is the agent's
	// image of the observe mode: the switch then renders manage-off.yaml
	// with it, before anything is changed, and gives it to OffReady
	// after the owner's yes and before the first right is applied, so
	// that the way back is in the owner's hands whenever something may
	// be left to take back.
	OffImage string
	// An error from it stops the switch before anything is changed.
	OffReady func(manageOff []byte) error
	// Progress, when set, is told the steps of an attach as they end
	// (StepTalosAccessOn, StepManifestApplied): the attach line's wizard
	// passes them to the hub's panel. It changes nothing of the attach.
	Progress func(step string)

	// ConfigImport, when set (ConfigImportAllowed or ConfigImportForbidden),
	// is the owner's setting of config imports attach writes into the
	// agent's Deployment. When empty, attach keeps the setting of the
	// agent's Deployment already in the cluster, and writes the
	// material's only where there is none.
	ConfigImport string
}

// notices returns where Apply writes what must be seen.
func (a *Access) notices(w io.Writer) io.Writer {
	if a.Notices != nil {
		return a.Notices
	}
	return w
}

// check refuses an Access that would let a tool pick a file on its own.
func (a *Access) check() error {
	if a.Kubeconfig == "" || a.KubeContext == "" {
		return errors.New("--kubeconfig and --kube-context are both required: the cluster is always named, never taken from a default")
	}
	if a.Talosconfig == "" {
		return errors.New("--talosconfig is required: the cluster is always named, never taken from a default")
	}
	for _, f := range []string{a.Kubeconfig, a.Talosconfig} {
		fi, err := os.Stat(f)
		if err != nil || !fi.Mode().IsRegular() {
			return fmt.Errorf("%s is not a readable file", f)
		}
	}
	if a.Runner == nil {
		return errors.New("attach: no runner")
	}
	return nil
}

func (a *Access) kubectlBin() string {
	if a.Kubectl == "" {
		return "kubectl"
	}
	return a.Kubectl
}

func (a *Access) talosctlBin() string {
	if a.Talosctl == "" {
		return "talosctl"
	}
	return a.Talosctl
}

func (a *Access) kubectlArgs(args ...string) []string {
	// A command that waits (delete, wait) watches the cluster for as long
	// as its own --timeout; a single request must be allowed to last that
	// long. Every other request is short.
	limit := "30s"
	for _, arg := range args {
		if strings.HasPrefix(arg, "--timeout=") {
			limit = "5m"
		}
	}
	out := []string{"--kubeconfig", a.Kubeconfig, "--context", a.KubeContext, "--request-timeout", limit}
	if a.CacheDir != "" {
		out = append(out, "--cache-dir", a.CacheDir)
	}
	return append(out, args...)
}

// kubectl runs kubectl against the named cluster.
func (a *Access) kubectl(ctx context.Context, stdin []byte, args ...string) ([]byte, error) {
	return a.Runner.Run(ctx, a.kubectlBin(), a.kubectlArgs(args...), stdin)
}

func (a *Access) talosctlArgs(nodes []string, args ...string) []string {
	full := []string{"--talosconfig", a.Talosconfig}
	if a.TalosContext != "" {
		full = append(full, "--context", a.TalosContext)
	}
	if len(nodes) > 0 {
		full = append(full, "--nodes", strings.Join(nodes, ","))
	}
	return append(full, args...)
}

// talosctl runs talosctl against the given nodes of the named cluster.
func (a *Access) talosctl(ctx context.Context, nodes []string, args ...string) ([]byte, error) {
	return a.Runner.Run(ctx, a.talosctlBin(), a.talosctlArgs(nodes, args...), nil)
}

// ToolError is a failed command of kubectl or talosctl. With Native, no
// program ran: NativeRunner did what the command says through the API, and
// Stderr holds what the API answered.
type ToolError struct {
	Bin    string
	Args   []string
	Err    error
	Stderr string
	Native bool
}

func (e *ToolError) Error() string {
	msg := fmt.Sprintf("%s %s: %v", e.Bin, strings.Join(e.Args, " "), e.Err)
	if e.Native {
		api := "the Kubernetes API"
		if e.Bin == "talosctl" {
			api = "the Talos API"
		}
		msg = fmt.Sprintf("%s, doing what \"%s %s\" does: %v", api, e.Bin, strings.Join(e.Args, " "), e.Err)
	}
	if e.Stderr != "" {
		// A tool repeats what the cluster told it: nothing of that reaches
		// a terminal with its control characters.
		msg += ": " + clean(e.Stderr)
	}
	return msg
}

func (e *ToolError) Unwrap() error { return e.Err }
