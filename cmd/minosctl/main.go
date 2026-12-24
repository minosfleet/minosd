// Command minosctl is the command-line client of minosd.
//
// It has the commands that work on a cluster with the owner's own files:
// attach, detach and manage, which switches the agent's mode; login, which
// signs a person in to a hub; whoami, which asks a hub who a token is;
// token, which manages the tokens a hub issued; intent, which formats or
// rewrites a file of patches through a hub; link-ca, which saves the hub's
// link CA certificate; and version.
package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/pem"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/minosfleet/minosd/internal/api/ids"
	"github.com/minosfleet/minosd/internal/attach"
)

// version is set at build time.
var version = "0.0.0-dev"

// newRunner makes what does the commands of attach, detach and the switch of
// the mode through the Kubernetes and Talos APIs; tests replace it. No
// kubectl and no talosctl is started.
var newRunner = func() attach.Runner { return &attach.NativeRunner{} }

const usage = `minosctl: the command-line client of minosd.

Usage:
  minosctl attach   attach a cluster to a hub: from the console's one-time link (--link),
                    or with values of your own (--apply); --dry-run says what it would do
  minosctl detach   remove from a cluster what attach created; list it with --dry-run
  minosctl manage   switch the cluster's agent to the manage mode (on) or back (off)
  minosctl login    sign in to a hub through the browser and save a token that acts as you
  minosctl whoami   ask a hub who a token is and what it may do
  minosctl token    list, create and revoke the tokens a hub issued
  minosctl config   check, render, plan, push and pull a cluster's configuration files, show or
                    change where the configuration is managed, and format patches
  minosctl link-ca  save the hub's link CA certificate, for attach --hub-ca-file, and print its fingerprint
  minosctl version  print the version

Each command explains its flags with -h.
`

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	os.Exit(run(ctx, os.Args[1:], os.Stdout, os.Stderr))
}

// Exit codes: 0 done, 1 failed or refused, 2 wrong usage.
func run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	// Nothing that looks like a join token reaches the screen, whatever
	// command writes it.
	stdout, stderr = redacting{stdout}, redacting{stderr}
	if len(args) == 0 {
		fmt.Fprint(stderr, usage)
		return 2
	}
	switch args[0] {
	case "attach":
		return runAttach(ctx, args[1:], stdout, stderr)
	case "detach":
		return runDetach(ctx, args[1:], stdout, stderr)
	case "manage":
		return runManage(ctx, args[1:], stdout, stderr)
	case "whoami":
		return runWhoami(ctx, args[1:], stdout, stderr)
	case "login":
		return runLogin(ctx, args[1:], stdout, stderr)
	case "token":
		return runToken(ctx, args[1:], stdout, stderr)
	case "config":
		return runConfig(ctx, args[1:], stdout, stderr)
	// The three former names of config's commands: people's CI calls them.
	case "intent":
		return runIntent(ctx, args[1:], stdout, stderr)
	case "describe":
		return runDescribe(ctx, args[1:], stdout, stderr)
	case "lead":
		return runLead(ctx, args[1:], stdout, stderr)
	case "link-ca":
		return runLinkCA(ctx, args[1:], stdout, stderr)
	case "version":
		fmt.Fprintln(stdout, version)
		if v, err := attach.TalosLibraryVersion(); err == nil {
			fmt.Fprintf(stdout, "Talos client library %s\n", v)
		}
		return 0
	case "-h", "--help", "help":
		fmt.Fprint(stdout, usage)
		return 0
	}
	fmt.Fprintf(stderr, "minosctl: unknown command %q\n\n%s", args[0], usage)
	return 2
}

// clusterFlags are the owner's files for one cluster, and its contexts in
// them: always named, never taken from a file's own current one.
type clusterFlags struct {
	kubeconfig, kubeContext, talosconfig, talosContext string
}

func (c *clusterFlags) register(fs *flag.FlagSet) {
	c.registerKube(fs)
	fs.StringVar(&c.talosconfig, "talosconfig", "", "your talosconfig `file` for the cluster; never taken from TALOSCONFIG or ~/.talos/config")
	fs.StringVar(&c.talosContext, "talos-context", "", "the `context` in that file; never the one the file marks as current")
}

func (c *clusterFlags) registerKube(fs *flag.FlagSet) {
	fs.StringVar(&c.kubeconfig, "kubeconfig", "", "your kubeconfig `file` for the cluster; never taken from KUBECONFIG or ~/.kube/config")
	fs.StringVar(&c.kubeContext, "kube-context", "", "the `context` in that file; never the current one")
}

func (c *clusterFlags) given() bool {
	return c.kubeconfig != "" || c.kubeContext != "" || c.talosconfig != "" || c.talosContext != ""
}

// check refuses cluster files without their contexts.
func (c *clusterFlags) check(talos bool) error {
	if c.kubeconfig == "" || c.kubeContext == "" {
		return errors.New("--kubeconfig and --kube-context are both required: the cluster is always named, never taken from a default")
	}
	if talos && (c.talosconfig == "" || c.talosContext == "") {
		return errors.New("--talosconfig and --talos-context are both required: the machines are always named, never taken from a default")
	}
	return nil
}

// access makes the Access for the flags. The returned function closes what
// the runner opened.
func (c *clusterFlags) access() (*attach.Access, func(), error) {
	abs := func(p string) string {
		if p == "" {
			return ""
		}
		if a, err := filepath.Abs(p); err == nil {
			return a
		}
		return p
	}
	r := newRunner()
	return &attach.Access{
		Kubeconfig: abs(c.kubeconfig), KubeContext: c.kubeContext,
		Talosconfig: abs(c.talosconfig), TalosContext: c.talosContext,
		Runner: r,
	}, func() {
		if cl, ok := r.(interface{ Close() error }); ok {
			_ = cl.Close()
		}
	}, nil
}

func newFlagSet(name, about string, stderr io.Writer) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {
		fmt.Fprintf(stderr, "%s\n\nFlags:\n", about)
		fs.PrintDefaults()
	}
	return fs
}

const attachAbout = `minosctl attach attaches a cluster to a hub, with your own kubeconfig and
talosconfig and the contexts you name in them (--kube-context,
--talos-context; never a file's current one). It talks to the Kubernetes
API and the Talos API itself: no kubectl and no talosctl is started.

Three forms:
  --link URL   the console's one-time link (Attach cluster), with --pin as the
               console shows it, or --link-ca-file. --link - asks for the
               link on a terminal without showing it, or reads it from a
               pipe or a file (then --yes is needed); --link-file FILE from a
               file of mode 0600 or stricter: a link typed on the command
               line is kept in your shell's history and shown to anyone who
               lists the processes of this machine. minosctl reads the
               cluster, prints its plan and asks; only after your yes does
               it fetch the link, which spends it. What the hub serves is
               not applied as it came: minosctl takes its values (the hub's
               address and link CA, the agent's image, the join token),
               refuses it unless it is byte for byte what this minosctl
               writes for them, and applies its own material. The
               agent's image the hub chose is taken only as minosd's
               release of this minosctl's version (any release for a
               development build), its signature read from
               the image's registry and checked, or as the image you name
               with --trust-agent-image (your own build, or a mirror).
  --apply      the same with values you give: --hub-url, --hub-ca-file,
               the join token, --agent-image. "minosctl link-ca" saves the
               file for --hub-ca-file from the hub's API. The console may
               have chosen --agent-image, so it is checked as a link's
               image is, before the cluster is read, unless you name it
               with --trust-agent-image.
  neither      writes the material into a directory and applies nothing.

Before it changes anything it prints the plan: per control plane machine the
change of its Talos configuration (without a reboot), per Kubernetes object
create or update, with kind, namespace and name. Then it asks "Apply these
changes? [y/N]" on the terminal; anything but y or yes stops it with nothing
changed. --yes answers yes (for scripts); without a terminal and without
--yes it refuses. --dry-run prints the plan and stops (with --link the link
is not fetched). No value of a secret is printed, only names.

The material goes into a new directory under ~/.local/state/minosd/attach/
CLUSTER-ID/ ($XDG_STATE_HOME/minosd/attach/CLUSTER-ID/ when that is set),
named by the time of the run, unless --out names another: one that does not
exist yet or is empty. Nothing is ever overwritten. "minosctl detach
--cluster-id ID" finds the record files of every run there. With --link or
--apply the directory is written only after your yes.

The join token, with --apply or without either form, is given one way of
three:
  --join-token-file FILE  a file of mode 0600 or stricter.
  --join-token -          asked for on a terminal without showing it, or
                          read from a pipe or a file (then --yes is
                          needed), with --apply only.
  MINOSD_JOIN_TOKEN       the environment variable, with --apply only.
--join-token VALUE also works, with --apply only, but a value on the command
line is kept in your shell's history and shown to anyone who lists the
processes of this machine. A token goes into the cluster in the request
that creates its Secret, is written to no file and is never printed.

Before it changes a machine it reads, on every control plane machine, the
form in which the configuration holds "Talos API access from Kubernetes",
and writes that into the cluster (ConfigMap minosd-system/minosd-attach-
record) and into the directory: detach puts every machine back to exactly
that. It applies what bounds the agent (its ServiceAccount, Roles,
RoleBindings and NetworkPolicy), reads them back and stops if one holds
anything else than the file, and asks the cluster whether the agent's
account may create Secrets or Leases: it stops if it may, or if the cluster
does not answer with a clean yes or no. The configuration is patched on
your machine by the Talos library of this minosctl (minosctl version names
it), which must be of the cluster's Talos line or newer; minosctl refuses
to send a configuration that differs from the machine's in anything but
the feature. The agent's Deployment is applied last.

It prints a few lines and, last, one line that says whether it attached.
--verbose prints every step on standard error; when attach fails, the
steps are printed anyway.

Usage:
  minosctl attach ( --link URL | --link - | --link-file FILE ) [--pin sha256//... | --link-ca-file FILE] [--trust-agent-image IMAGE@sha256:DIGEST] --cluster-id ID \
      --kubeconfig FILE --kube-context NAME --talosconfig FILE --talos-context NAME \
      [--agent-manage-image IMAGE@sha256:DIGEST] [--out DIR] [--yes | --dry-run] [--verbose]
  minosctl attach --cluster-id ID --hub-url https://HOST --hub-ca-file FILE \
      ( --join-token-file FILE | --join-token - ) --agent-image IMAGE@sha256:DIGEST [--trust-agent-image IMAGE@sha256:DIGEST] \
      ( --talos-line 1.13|1.14 | --kubeconfig FILE --kube-context NAME --talosconfig FILE --talos-context NAME ) \
      [--out DIR] [--apply] [--yes | --dry-run] [--verbose]`

// now is the clock that names attach's directories; tests replace it.
var now = time.Now

// stdin is what "--join-token -" reads; tests replace it.
var stdin io.Reader = os.Stdin

// shownArg is an argument as a message may name it: never one that looks
// like a join token.
func shownArg(s string) string {
	if attach.LooksLikeJoinToken(s) {
		return "(an argument that looks like a join token; not shown)"
	}
	return strconv.Quote(s)
}

// joinToken takes the join token from the one place the owner gave it.
// The variable is taken out of this process's environment whatever
// happens, so that no tool started later inherits it.
func joinToken(ctx context.Context, p *attach.Params, set map[string]bool, value string, apply bool, stderr io.Writer) (code int, err error) {
	env, inEnv := os.LookupEnv(attach.JoinTokenEnv)
	attach.UnsetJoinTokenEnv()
	inEnv = inEnv && env != ""
	var given []string
	if set["join-token-file"] {
		given = append(given, "--join-token-file")
	}
	if set["join-token"] {
		given = append(given, "--join-token")
	}
	if inEnv {
		given = append(given, attach.JoinTokenEnv)
	}
	switch {
	case len(given) == 0:
		return 2, errors.New("no join token: give --join-token-file FILE, or with --apply --join-token - (standard input) or " + attach.JoinTokenEnv)
	case len(given) > 1:
		return 2, fmt.Errorf("the join token is given more than one way (%s): give it one way only", strings.Join(given, " and "))
	case set["join-token-file"]:
		// With --apply or --dry-run the file is checked here, before the
		// cluster is read, so that a dry run says what the real run would.
		if apply {
			if err := attach.CheckTokenFile(p.JoinTokenFile); err != nil {
				return 1, fmt.Errorf("%w. Nothing in the cluster was read or changed", err)
			}
		}
		return 0, nil
	case !apply:
		return 2, fmt.Errorf("a join token given by value (%s) is taken only with --apply: without it, the steps you run by hand read the token from a file, so give --join-token-file", given[0])
	}
	var tok *attach.JoinToken
	from := given[0]
	switch {
	case inEnv:
		tok, err = attach.NewJoinToken([]byte(env))
	case value == "-":
		from = "standard input"
		if f, ok := stdin.(*os.File); ok && isTerminal(f) {
			from = "the terminal"
			raw, rerr := askHidden(ctx.Done(), f, stderr, "join token")
			if errors.Is(rerr, errTypeAhead) || errors.Is(rerr, errStopped) {
				return 1, rerr
			} else if rerr != nil {
				clear(raw)
				return 1, errors.New("the join token could not be read from the terminal")
			}
			tok, err = attach.NewJoinToken(raw)
			clear(raw)
		} else {
			in := stdin
			tok, err = untilStopped(ctx.Done(), func() (*attach.JoinToken, error) { return attach.ReadJoinToken(in) })
			if errors.Is(err, errStopped) {
				return 1, err
			}
		}
	default:
		fmt.Fprintf(stderr, "note: a join token on the command line is kept in your shell's history and shown in the list of processes; --join-token - or %s avoid that\n", attach.JoinTokenEnv)
		tok, err = attach.NewJoinToken([]byte(value))
	}
	if err != nil {
		return 1, fmt.Errorf("the join token from %s cannot be used: %w", from, err)
	}
	p.JoinToken = tok
	return 0, nil
}

func runAttach(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := newFlagSet("attach", attachAbout, stderr)
	var (
		p          attach.Params
		token      string
		line       string
		out        string
		apply      bool
		verbose    bool
		c          clusterFlags
		link       string
		linkFile   string
		trust      attach.LinkTrust
		trustImage = trustFlag{max: 1}
		ask        askFlags
		walk       bool
	)
	fs.StringVar(&p.ClusterID, "cluster-id", "", "the hub's `id` of the cluster")
	fs.StringVar(&link, "link", "", "the console's one-time attach `link`, https://HOST/attach/...: fetched once, only after your yes, and checked against what this minosctl writes. - reads it from a pipe or a file, or asks for it on a terminal without showing it. A link typed here is kept in your shell's history and shown in the list of processes; - and --link-file avoid that")
	fs.StringVar(&linkFile, "link-file", "", "instead of --link: `file` with the one-time attach link, mode 0600 or stricter")
	fs.StringVar(&trust.Pin, "pin", "", "with --link: the `pin` of the hub's certificate the console shows, sha256//BASE64")
	fs.Var(&trustImage, "trust-agent-image", "the agent `image` you vouch for, pinned by digest: the link's image, or --agent-image with --apply, must be exactly it, and its signature is not read. Without it minosctl checks that minosd's release workflow signed that image")
	fs.StringVar(&trust.CAFile, "link-ca-file", "", "with --link, instead of --pin: `file` with the authority of the hub's public address (PEM). With neither, the authorities this machine trusts")
	fs.StringVar(&p.HubURL, "hub-url", "", "the `address` the agent dials: https://host[:port]")
	fs.StringVar(&p.HubCAFile, "hub-ca-file", "", "`file` with the hub's CA certificate (PEM); the agent trusts nothing else for the hub")
	fs.StringVar(&p.JoinTokenFile, "join-token-file", "", "`file` with the join token, mode 0600 or stricter")
	fs.StringVar(&token, "join-token", "", "the join `token` itself, with --apply only: - reads it from a pipe or a file, or asks for it on a terminal without showing it. A value typed here is kept in your shell's history and shown in the list of processes; - and "+attach.JoinTokenEnv+" avoid that")
	fs.StringVar(&p.AgentImage, "agent-image", "", "the agent's `image`, pinned by digest: registry/name[:tag]@sha256:...")
	fs.StringVar(&p.AgentManageImage, "agent-manage-image", "", "optional: the `image` of the agent's manage mode, pinned by digest; given, attach also writes manage.yaml, the switch to the manage mode, which it never applies (minosctl manage on does), and manage-off.yaml, the way back in one kubectl apply")
	fs.StringVar(&line, "talos-line", "", "the Talos `line` of the control plane, 1.13 or 1.14; read from the nodes when your cluster files are given")
	fs.StringVar(&out, "out", "", "`directory` to write into; it must be empty or not exist (default: a new one under ~/.local/state/minosd/attach/CLUSTER-ID/)")
	fs.BoolVar(&apply, "apply", false, "apply what was written, with your cluster files")
	fs.StringVar(&p.ConfigImport, "config-import", "", "the `setting` of config imports written into the agent's Deployment: allowed (the hub may read the machines' configuration, without Talos's secrets, when an operator asks) or forbidden. Default: what the agent already in the cluster says, else allowed")
	fs.BoolVar(&verbose, "verbose", false, "print every step on standard error")
	fs.BoolVar(&walk, "wizard", false, "the attach line's walk-through, on a terminal: the link from "+attach.LinkEnv+" (the line the hub's Attach panel gives sets it), claimed for this run; your files, contexts and the mode asked for. Scripts give --link and the files instead")
	c.register(fs)
	ask.stop = ctx.Done()
	ask.register(fs)
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	set := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { set[f.Name] = true })
	var (
		wz      *wizard
		choice  *wizardChoice
		walkEnd bool
		// linkFetched: the wizard's run has the link's manifest; from then
		// on the texts say the link is spent.
		linkFetched bool
	)
	fail := func(code int, err error, todo string) int {
		if wz != nil && !walkEnd {
			walkEnd = true
			wz.report(attach.Progress{Step: attach.StepStopped})
		}
		// A claimed link serves only the run that claimed it, which ends
		// here: before the fetch every stop says so.
		if wz != nil && wz.session != nil && !linkFetched && !strings.Contains(todo, wizardLinkGone) {
			if todo != "" {
				todo += ". "
			}
			todo += wizardLinkGone
		}
		failed(stderr, err.Error(), todo)
		return code
	}
	if fs.NArg() != 0 {
		return fail(2, fmt.Errorf("unexpected argument %s", shownArg(fs.Arg(0))), "")
	}
	// Checks of the flags given come before anything is asked or claimed: a
	// wizard's link is spent for its run by the claim.
	if err := ask.check(); err != nil {
		return fail(2, err, "")
	}
	if set["config-import"] && p.ConfigImport != attach.ConfigImportAllowed && p.ConfigImport != attach.ConfigImportForbidden {
		return fail(2, fmt.Errorf("--config-import %s is not a setting: %s or %s", shownArg(p.ConfigImport), attach.ConfigImportAllowed, attach.ConfigImportForbidden), "")
	}
	if err := trustImage.check(); err != nil {
		return fail(2, err, "")
	}
	if walk {
		for _, f := range []string{"cluster-id", "link", "link-file", "hub-url", "hub-ca-file", "join-token-file", "join-token", "agent-image", "agent-manage-image", "talos-line", "out", "apply", "yes", "dry-run", "kubeconfig", "kube-context", "talosconfig", "talos-context"} {
			if set[f] {
				return fail(2, fmt.Errorf("--%s is not given with --wizard: the wizard asks for what it needs, or the link carries it", f), "")
			}
		}
		link = os.Getenv(attach.LinkEnv)
		_ = os.Unsetenv(attach.LinkEnv)
		if link == "" {
			return fail(2, errors.New("--wizard takes the attach link from "+attach.LinkEnv+", as the attach line sets it, and it is not set"), "Copy the line from the hub's Attach panel; scripts give --link and the cluster's files")
		}
		if !ask.canAsk() {
			return fail(2, errors.New("the wizard asks its questions on a terminal, and standard input is not one"), "Run the line in a terminal; scripts give --link, the four cluster flags and --yes")
		}
		if _, inEnv := os.LookupEnv(attach.JoinTokenEnv); inEnv {
			return fail(2, fmt.Errorf("%s is set, and the link carries the join token: unset it", attach.JoinTokenEnv), "")
		}
		if err := attach.CheckLinkTrust(trust); err != nil {
			return fail(2, err, "")
		}
		wz = &wizard{ctx: ctx, stderr: stderr}
		var err error
		if choice, err = wz.gather(link, trust); err != nil {
			return fail(1, err, "Nothing in the cluster was changed")
		}
		p.ClusterID = choice.claimed.ClusterID
		c = choice.cluster
		if !ids.Cluster(p.ClusterID) {
			return fail(1, fmt.Errorf("the hub's answer to the claim names %s, which is not a cluster id of a hub", shownArg(p.ClusterID)), "Nothing in the cluster was changed")
		}
	}
	// The hub's form is checked before anything is read or run: a cluster's
	// name, or any other string, would only fail later at the hub, after the
	// files were written and perhaps applied.
	if !ids.Cluster(p.ClusterID) {
		return fail(2, fmt.Errorf("--cluster-id %s is not a cluster id of the hub: an id is %s", shownArg(p.ClusterID), ids.ClusterForm),
			"Take it from the address of the cluster's page in the hub's console (/clusters/ID/attachment) or from GET /api/v1alpha1/clusters")
	}
	if set["out"] && out == "" {
		return fail(2, errors.New("--out names no directory"), "Leave out --out, and minosctl makes a new one")
	}
	byLink := set["link"] || set["link-file"] || walk
	if byLink {
		if set["link"] && set["link-file"] {
			return fail(2, errors.New("the attach link is given two ways (--link and --link-file): give it one way only"), "")
		}
		// Everything the link carries is taken from it, and from nowhere
		// else: a value given twice could differ.
		_, inEnv := os.LookupEnv(attach.JoinTokenEnv)
		attach.UnsetJoinTokenEnv()
		for _, f := range []string{"hub-url", "hub-ca-file", "join-token-file", "join-token", "agent-image", "talos-line"} {
			if set[f] {
				return fail(2, fmt.Errorf("--%s is not given with --link: the link carries it", f), "")
			}
		}
		if inEnv {
			return fail(2, fmt.Errorf("%s is set, and --link carries the join token: unset it", attach.JoinTokenEnv), "")
		}
		var err error
		if !walk {
			if link, err = attachLink(ctx, set, link, linkFile, stderr); errors.Is(err, errStopped) {
				return fail(1, err, "")
			} else if err != nil {
				return fail(2, err, "")
			}
		}
		if err := attach.CheckLink(link); err != nil {
			return fail(2, err, "Copy the command from the console whole")
		}
		if err := attach.CheckLinkTrust(trust); err != nil {
			return fail(2, err, "")
		}
		if err := c.check(true); err != nil {
			return fail(2, err, "")
		}
		apply = true
	} else {
		if set["pin"] || set["link-ca-file"] {
			return fail(2, errors.New("--pin and --link-ca-file go with --link or --link-file"), "")
		}
		if (apply || ask.dryRun) && !c.given() {
			return fail(2, errors.New("--apply and --dry-run need --kubeconfig, --kube-context, --talosconfig and --talos-context"), "")
		}
		if c.given() {
			if err := c.check(true); err != nil {
				return fail(2, err, "")
			}
		}
		if code, err := joinToken(ctx, &p, set, token, apply || ask.dryRun, stderr); err != nil {
			return fail(code, err, "")
		}
	}
	if (apply || ask.dryRun) && !ask.canAsk() {
		return fail(2, errNoTerminal, "")
	}
	// Without a link the agent's image is given here, and it may be the
	// hub's choice too: the console's join token dialog prints it. It goes
	// into the cluster only as the release's observe agent, signed, or as
	// the owner's own, as with a link; checked before the cluster is read.
	if !byLink && apply && !ask.dryRun {
		imageSays, err := checkGivenImage(ctx, p.AgentImage, trustImage.one(), version)
		if err != nil {
			hint := ""
			var refused *imageRefused
			if errors.As(err, &refused) {
				hint = refused.hint + ". "
			}
			return fail(1, err, hint+"Nothing in the cluster was read or changed")
		}
		fmt.Fprintf(stderr, "The agent's image: %s (%s)\n", p.AgentImage, imageSays)
	}

	if !c.given() {
		if line == "" {
			return fail(2, errors.New("give --talos-line, or your cluster files so that the line is read from the nodes"), "")
		}
		l, err := attach.ParseLine(line)
		if err != nil {
			return fail(2, err, "")
		}
		p.Line = l
		return writeMaterial(p, out, verbose, stdout, stderr)
	}

	access, cleanup, err := c.access()
	if err != nil {
		return fail(1, err, "")
	}
	defer cleanup()
	detected, err := access.DetectLine(ctx)
	if err != nil {
		return fail(1, err, "")
	}
	if line != "" && line != string(detected) {
		return fail(1, fmt.Errorf("--talos-line says %s and the cluster's control plane is on Talos %s", line, detected), "")
	}
	p.Line = detected
	if !apply && !ask.dryRun {
		return writeMaterial(p, out, verbose, stdout, stderr)
	}
	// A cluster whose agent was started for another record, of this hub or
	// another, is refused before anything is fetched or changed: rolling
	// its agent to this record leaves neither working, as the agent keeps
	// the other record's identity. The same record goes on: attaching it
	// again is how an owner repairs it. What the cluster says is believed
	// only to tell clusters apart, as for detach --cluster-id.
	switch other, err := access.AgentClusterID(ctx); {
	case errors.Is(err, attach.ErrNoAgentClusterID):
	case err != nil:
		return fail(1, fmt.Errorf("whether the cluster is attached already cannot be read: %w", err),
			"If an agent of another record runs there, detach it first with minosctl detach where that record was attached. "+unfetched(byLink && !walk))
	case other != p.ClusterID:
		return fail(1, fmt.Errorf("the kube context %s names a cluster attached already as %s (its agent was started for that id), not %s: attaching it as %s would leave neither record working", c.kubeContext, other, p.ClusterID, p.ClusterID),
			"Check --kube-context. If this is the cluster you meant, detach it first: minosctl detach --cluster-id "+other+" with the same cluster flags, on the machine where "+other+" was attached (elsewhere, with --record-file). "+unfetched(byLink && !walk))
	}

	manage := false
	if wz != nil {
		if _, err := wz.confirmCluster(access, choice.claimed); err != nil {
			return fail(1, err, "Nothing in the cluster was changed. "+wizardLinkGone)
		}
		if manage, err = wz.mode(choice.claimed.AgentManageImage != ""); err != nil {
			return fail(1, err, "Nothing in the cluster was changed. "+wizardLinkGone)
		}
		access.Progress = func(step string) { wz.report(attach.Progress{Step: step}) }
	}

	fetched := false
	material := func() (*attach.Material, string, error) {
		if byLink {
			fmt.Fprintln(stderr, "Fetching the attach link (this spends it)...")
			var body []byte
			var err error
			if choice != nil {
				body, err = choice.session.Fetch(ctx)
				if errors.Is(err, attach.ErrNotServedNow) {
					// The link is claimed by this run's key: running the
					// line again cannot fetch it (fail says so).
					err = fmt.Errorf("%w; nothing was fetched or changed", attach.ErrNotServedNow)
				}
			} else {
				body, err = attach.FetchLink(ctx, link, trust)
			}
			if err != nil {
				return nil, "", err
			}
			fetched = true
			linkFetched = choice != nil
			s, tok, err := attach.ReadServed(body)
			clear(body)
			if err != nil {
				return nil, "", err
			}
			if s.ClusterID != p.ClusterID {
				return nil, "", fmt.Errorf("the link is for the cluster %s, not %s. %s", s.ClusterID, p.ClusterID, attach.LinkSpent)
			}
			// The hub chose the agent's image: it goes into the cluster only
			// as a release this project signed, or as the owner's own.
			imageSays, err := checkServedImage(ctx, s.AgentImage, trustImage.one(), version)
			if err != nil {
				return nil, "", err
			}
			// The values the hub chose, before the first change, and a
			// second yes for them.
			fmt.Fprintf(stderr, "\nThe hub's link gives:\n  the address the agent dials: %s\n", s.HubURL)
			for _, fp := range caFingerprints(s.HubCAPEM) {
				fmt.Fprintf(stderr, "  the hub's link CA, SHA-256 %s\n", fp)
			}
			fmt.Fprintf(stderr, "  the agent's image: %s (%s)\n", s.AgentImage, imageSays)
			if p.AgentManageImage != "" {
				fmt.Fprintf(stderr, "  the manage mode's image (yours, for manage.yaml): %s\n", p.AgentManageImage)
			}
			// The owner's forbidden the hub's record holds is kept when
			// no setting is given, as kubectl apply of the link keeps it.
			if !set["config-import"] && s.ConfigImport == attach.ConfigImportForbidden {
				p.ConfigImport = attach.ConfigImportForbidden
				fmt.Fprintln(stderr, "  config imports: forbidden, as the hub last heard from the agent")
			}
			fmt.Fprintln(stderr, "  a single-use join token (not shown)")
			if err := ask.ask(stderr, "Apply with these? [y/N] "); err != nil {
				return nil, "", fmt.Errorf("%w: %s", errSecondNo, attach.LinkSpent)
			}
			p.HubURL, p.HubCAPEM, p.AgentImage, p.JoinToken = s.HubURL, s.HubCAPEM, s.AgentImage, tok
		}
		m, err := attach.Render(p)
		if err != nil {
			return nil, "", spentIf(fetched, err)
		}
		dir := out
		if dir == "" {
			if dir, err = attach.NewOutDir(p.ClusterID, now()); err != nil {
				return nil, "", spentIf(fetched, err)
			}
		}
		if err := m.Write(dir); err != nil {
			return nil, "", spentIf(fetched, err)
		}
		fmt.Fprintf(stderr, "Wrote the attach material to %s.\n", dir)
		out = dir
		return m, dir, nil
	}

	fmt.Fprintf(stderr, "Reading the cluster of the kube context %s and its control plane machines...\n", c.kubeContext)
	// The steps go to standard error with --verbose, and are kept back
	// otherwise, to be shown if attach fails. What must be read is shown
	// in any case.
	var steps bytes.Buffer
	var w io.Writer = &steps
	if verbose {
		w = stderr
	}
	access.Notices = stderr
	keptImport := "" // the setting of the agent already in the cluster
	more := func(w io.Writer) {
		if byLink {
			fmt.Fprintln(w, "\nThe manifests are not shown: their values (the hub's address and link CA, the agent's image and the join token) come with the link, and fetching it spends it, so a dry run does not fetch it. What --link applies is this minosctl's own namespace.yaml and agent.yaml for those values (minosctl attach writes them), with the join token Secret; after the fetch minosctl shows the values and asks again before it changes anything.")
			return
		}
		shown := p
		if shown.ConfigImport == "" {
			shown.ConfigImport = keptImport
		}
		m, err := attach.Render(shown)
		if err != nil {
			fmt.Fprintf(w, "\nThe manifests cannot be written: %v\n", err)
			return
		}
		for _, f := range m.Files {
			if f.Name == attach.FileNamespace || f.Name == attach.FileAgent {
				fmt.Fprintf(w, "\n--- %s\n%s", f.Name, f.Content)
			}
		}
		fmt.Fprintf(w, "\n--- the join token Secret\n%s", attach.TokenSecretShown())
	}
	access.Confirm = ask.confirm(stdout, stderr, func() {
		fmt.Fprintf(stderr, "Attaching %s through the kube context %s; this takes a minute or two...\n", p.ClusterID, c.kubeContext)
	}, more)
	confirm := access.Confirm
	access.Confirm = func(plan *attach.ChangePlan) error {
		keptImport = plan.ConfigImport
		return confirm(plan)
	}
	if wz != nil {
		confirm := access.Confirm
		access.Confirm = func(plan *attach.ChangePlan) error {
			wz.report(attach.Progress{Step: attach.StepAwaitingYes})
			return confirm(plan)
		}
	}
	err = access.ApplyWhenConfirmed(ctx, p.Line, material, w)
	var refusedImage *imageRefused
	switch {
	case errors.Is(err, errDryRun):
		note := "Dry run: nothing was changed, and no directory was written."
		if byLink {
			note = "Dry run: nothing was changed, no directory was written, and the link was not fetched: it is still good."
		}
		fmt.Fprintln(stdout, "\n"+note)
		return 0
	case errors.Is(err, errSecondNo):
		return fail(1, err, "Create a new link to attach")
	case errors.As(err, &refusedImage):
		return fail(1, err, refusedImage.hint+". "+attach.LinkSpent)
	case errors.Is(err, attach.ErrDeclined):
		todo := ""
		if byLink && !walk {
			todo = "The link was not fetched: it is still good until it expires"
		}
		return fail(1, err, todo)
	case err != nil:
		stderr.Write(steps.Bytes())
		todo := "\"minosctl detach --dry-run\" lists what is in the cluster now; \"minosctl detach\" removes it"
		if fetched {
			todo += ". " + attach.LinkSpent
		}
		return fail(1, err, todo)
	}
	fmt.Fprintln(stderr, keepRecordFiles(out, p.ClusterID))
	if wz != nil {
		return wz.finish(ctx, manage, c, p.ClusterID, choice.claimed.AgentManageImage, p.AgentImage, trustImage.one() == p.AgentImage && p.AgentImage != "", out, stdout, stderr, func() { walkEnd = true })
	}
	done(stdout, attachedLine(p.ClusterID))
	return 0
}

// unfetched is what a refusal before the fetch says of the link.
func unfetched(byLink bool) string {
	if !byLink {
		return ""
	}
	return "The link was not fetched: it is still good until it expires"
}

// maxLink is the most an attach link given in a file or on standard input
// may hold, its line end included.
const maxLink = 4096

// attachLink takes the one-time attach link from the one place the owner
// gave it: a file, standard input, or the command line, which is warned
// about. Its value is in no error.
func attachLink(ctx context.Context, set map[string]bool, link, linkFile string, stderr io.Writer) (string, error) {
	switch {
	case set["link-file"]:
		if linkFile == "" {
			return "", errors.New("--link-file names no file")
		}
		return readValueFile(linkFile, "link", maxLink)
	case link == "-":
		var raw []byte
		if f, ok := stdin.(*os.File); ok && isTerminal(f) {
			b, err := askHidden(ctx.Done(), f, stderr, "attach link")
			if errors.Is(err, errTypeAhead) || errors.Is(err, errStopped) {
				return "", err
			} else if err != nil {
				return "", errors.New("cannot read the link from the terminal")
			}
			raw = b
		} else {
			in := stdin
			b, err := untilStopped(ctx.Done(), func() ([]byte, error) { return io.ReadAll(io.LimitReader(in, maxLink+1)) })
			if errors.Is(err, errStopped) {
				return "", err
			} else if err != nil {
				return "", errors.New("cannot read the link from standard input")
			}
			raw = b
		}
		v := strings.TrimSpace(string(raw))
		if v == "" || len(raw) > maxLink || strings.ContainsAny(v, " \t\r\n") {
			return "", errors.New("standard input does not hold one attach link")
		}
		return v, nil
	}
	fmt.Fprintln(stderr, "note: an attach link on the command line is kept in your shell's history and shown in the list of processes; --link - or --link-file avoid that")
	return link, nil
}

// errSecondNo is a no to the values the hub's link gave.
var errSecondNo = errors.New("not confirmed: nothing in the cluster was changed")

// caFingerprints are the SHA-256 fingerprints of the certificates of a PEM.
func caFingerprints(pemData []byte) []string {
	var out []string
	for {
		b, rest := pem.Decode(pemData)
		if b == nil {
			return out
		}
		pemData = rest
		sum := sha256.Sum256(b.Bytes)
		var parts []string
		for _, x := range sum {
			parts = append(parts, fmt.Sprintf("%02X", x))
		}
		out = append(out, strings.Join(parts, ":"))
	}
}

// spentIf adds, to an error after the link was fetched, that it is spent.
func spentIf(fetched bool, err error) error {
	if !fetched {
		return err
	}
	return fmt.Errorf("%w. %s", err, attach.LinkSpent)
}

// writeMaterial writes the attach material and applies nothing.
func writeMaterial(p attach.Params, out string, verbose bool, stdout, stderr io.Writer) int {
	m, err := attach.Render(p)
	if err != nil {
		failed(stderr, err.Error(), "")
		return 1
	}
	if out == "" {
		if out, err = attach.NewOutDir(p.ClusterID, now()); err != nil {
			failed(stderr, err.Error(), "")
			return 1
		}
	}
	if err := m.Write(out); err != nil {
		failed(stderr, err.Error(), "")
		return 1
	}
	if verbose {
		fmt.Fprintf(stderr, "Wrote the attach material for Talos %s to %s:\n", m.Line, out)
		for _, f := range m.Files {
			fmt.Fprintf(stderr, "  %s\n", f.Name)
		}
	}
	done(stdout, fmt.Sprintf("Wrote the attach material for Talos %s to %s. Nothing was applied: %s says how; read the files first",
		m.Line, out, filepath.Join(out, attach.FileSteps)))
	return 0
}

// attachedLine is the last line of an attach that ended well.
func attachedLine(clusterID string) string {
	return fmt.Sprintf("Attached %s. It should show as connected in the hub in about %d s; if not, see the agent's log: kubectl -n %s logs deploy/%s", clusterID, int(connectedWithin.Seconds()), attach.Namespace, attach.AgentName)
}

// connectedWithin is how long a cluster takes to show as connected in the
// hub after attach: its agent enrols when it starts, and the hub has its
// first report about one period after that (seen on the stands: 1.5 to 2
// minutes), so two periods.
var connectedWithin = 2 * attach.AgentReportPeriod

// keepRecordFiles is said after "attach --apply": which record files the
// owner has to keep for detach, and how detach finds them. A run that found
// no machine without attach's form wrote none.
func keepRecordFiles(out, clusterID string) string {
	find := fmt.Sprintf("\"minosctl detach --record-file FILE\" needs every %s of this cluster", attach.FileRecord)
	if dir, _, err := attach.RecordFilesOf(clusterID); err == nil && filepath.Dir(out) == dir {
		find = fmt.Sprintf("\"minosctl detach --cluster-id %s\" finds every %s in %s", clusterID, attach.FileRecord, dir)
	}
	file := filepath.Join(out, attach.FileRecord)
	if fi, err := os.Stat(file); err == nil && fi.Mode().IsRegular() {
		return fmt.Sprintf("Keep %s: %s.", file, find)
	}
	return fmt.Sprintf("This run wrote no %s (no machine needed it); keep those of earlier runs: %s.", attach.FileRecord, find)
}

const detachAbout = `minosctl detach removes from a cluster what attach created, with your own
kubeconfig and talosconfig files. It needs no hub, and works on every Talos
version. It removes only what the attach inventory names in the namespace
minosd-system, and the ReplicaSets and pods Kubernetes made for the agent's
Deployment: each is deleted by its kind, its name and that namespace. If
the namespace does not carry the label of attach, detach changes nothing
and exits with 1.

A name is necessary and not enough. An object under a name of the inventory
is attach's only with attach's mark, the label
app.kubernetes.io/managed-by=minosctl. A ReplicaSet or a pod is the agent's
only with the name Kubernetes generates for attach's Deployment
(minosd-agent-<hash>, minosd-agent-<hash>-<5 characters>), the labels
attach gives the agent's pods, and pod-template-hash equal to the hash in
its name. Anything else, also under such a name or one that begins with
minosd-agent-, is listed as not attach's and left, and no command is
printed that deletes it. A label alone makes no object attach's either.

The Talos configuration of each control plane machine is put back to
exactly what the record of "attach --apply" says it held before, where the
machine still holds what attach wrote. That record is a ConfigMap in the
cluster, which whoever may update ConfigMaps in minosd-system can edit. So
detach acts on it for a machine only where your own copy says the same:
give the file attach-record.yaml, which "attach --apply" wrote into its
--out directory, with --record-file. If attach ran more than once, give
every such file, each with its own --record-file: a later run writes only
the machines it decided about itself. Without the file, or where the two
differ, the machine is not changed, and "attach wrote nothing here" is not
taken for an answer about a machine that holds what attach writes. Without
a record (attach by hand) it is not changed either: detach never switches
off a feature it cannot prove it switched on, and prints the patch to
apply by hand. It asks only the control plane machines through the Talos
API. Where it does not change the Talos configuration back (a machine that
does not answer or refuses the change, no record, no record file, a
talosctl of another line than the machine) it removes the rest, says which
machines are left, keeps the record for a second run, and exits with 1. A machine on which attach
wrote nothing, because the feature was on before it, is left as it is and
keeps nothing in the cluster.

The agent goes first and is waited for: its Deployment, and every
ReplicaSet and pod of the agent's own, whether or not something still
owns it. While one of these is in the cluster, detach says that the agent
may still be running and exits with 1. It asks for the delete of a bounded
number of such ReplicaSets and pods in one run: if something makes them
again, it says so, takes away what the agent works with and exits with 1.
From an object the attach inventory names, detach removes a finalizer that
would keep its delete from ending, after it asked for the delete, and says
so; it removes none from any other object. An object that does not go does not stop the rest: the Talos
configuration is put back all the same, and detach then lists what is left
with the commands to clear it, and exits with 1.

Anything in the namespace that is not attach's is listed and left,
whatever it carries, and then the namespace stays. While the
namespace attach created is in the cluster, detach is not done: it exits
with 1, says what keeps the namespace, and prints what can be done. If the
namespace loses attach's label while detach runs, detach changes nothing
after it has seen that, neither an object nor a machine.
--dry-run lists what would be done and what Talos leaves behind, and
changes nothing.

--cluster-id ID takes every attach-record.yaml that "attach --apply" wrote
for that cluster into its default directory (~/.local/state/minosd/attach/
ID/, or under $XDG_STATE_HOME), as if each were given with --record-file;
runs whose directory ends with .detached are skipped. It refuses, and
changes nothing, when the agent's Deployment in the cluster was not started
with that id or is not there (after a detach that did not finish, give the
files with --record-file: detach prints the command), when it finds no
record file, and when a directory or a file there belongs to someone else,
may be written by others, or is a link. After a detach that ended well the
runs whose files it took are renamed to end with .detached.

Without --dry-run it prints a few lines and, last, one line that says
whether it detached. --verbose prints what it finds and does on standard
error; when detach does not end well, that is printed anyway.

Usage:
  minosctl detach --kubeconfig FILE --kube-context NAME --talosconfig FILE --talos-context NAME \
      [--cluster-id ID] [--record-file FILE ...] [--dry-run | --yes] [--verbose]`

// recordFileFlags writes "--record-file FILE" for each file, quoted for a
// shell.
func recordFileFlags(files []string) string {
	var b []string
	for _, f := range files {
		b = append(b, "--record-file "+attach.ShellQuote(f))
	}
	return strings.Join(b, " ")
}

// rerunDetach is the command that goes on with a detach that did not
// finish: the same cluster files and tools, the record files by name, and
// the cluster's id, so that the run that finishes marks its record files.
func rerunDetach(a *attach.Access, clusterID string, files []string) string {
	args := []string{"minosctl detach", "--kubeconfig " + attach.ShellQuote(a.Kubeconfig), "--kube-context " + attach.ShellQuote(a.KubeContext),
		"--talosconfig " + attach.ShellQuote(a.Talosconfig)}
	if a.TalosContext != "" {
		args = append(args, "--talos-context "+attach.ShellQuote(a.TalosContext))
	}
	args = append(args, "--cluster-id "+attach.ShellQuote(clusterID))
	if len(files) > 0 {
		args = append(args, recordFileFlags(files))
	}
	return strings.Join(args, " ")
}

// recordFilesN says how many record files, in words.
func recordFilesN(n int) string {
	if n == 1 {
		return "1 record file"
	}
	return fmt.Sprintf("%d record files", n)
}

// fileList is a flag that may be given more than once.
type fileList []string

func (l *fileList) String() string { return strings.Join(*l, ",") }

func (l *fileList) Set(v string) error {
	if v == "" {
		return errors.New("a file name is needed")
	}
	*l = append(*l, v)
	return nil
}

func runDetach(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := newFlagSet("detach", detachAbout, stderr)
	var (
		c           clusterFlags
		ask         askFlags
		verbose     bool
		clusterID   string
		recordFiles fileList
	)
	c.register(fs)
	fs.Var(&recordFiles, "record-file", "your own copy of the record of attach: the `file` "+attach.FileRecord+" that \"attach --apply\" wrote into its --out directory. Give the flag once for every such file, if attach ran more than once. Without it no Talos configuration is changed")
	fs.StringVar(&clusterID, "cluster-id", "", "the hub's `id` of the cluster: takes every "+attach.FileRecord+" that \"attach --apply\" wrote for it into its default directory, ~/.local/state/minosd/attach/ID/, as if each were given with --record-file, skipping runs marked .detached. Refused when the cluster's agent was not started with this id or is gone, or no record file is found; the runs it took are renamed to end with .detached after a detach that ended well")
	ask.stop = ctx.Done()
	ask.register(fs)
	fs.BoolVar(&verbose, "verbose", false, "print what detach finds and does on standard error")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	nothing := func(err error) int {
		fmt.Fprintf(stderr, "minosctl detach: %v\n", err)
		fmt.Fprintln(stderr, "minosctl detach: nothing was changed.")
		failed(stderr, "nothing was changed", "See the lines above")
		return 1
	}
	if fs.NArg() != 0 {
		failed(stderr, fmt.Sprintf("unexpected argument %s", shownArg(fs.Arg(0))), "")
		return 2
	}
	named := false
	fs.Visit(func(f *flag.Flag) { named = named || f.Name == "cluster-id" })
	if named && !ids.Cluster(clusterID) {
		failed(stderr, fmt.Sprintf("--cluster-id %s is not a cluster id of the hub: an id is %s", shownArg(clusterID), ids.ClusterForm), "")
		return 2
	}
	if err := c.check(true); err != nil {
		failed(stderr, err.Error(), "")
		return 2
	}
	if err := ask.check(); err != nil {
		failed(stderr, err.Error(), "")
		return 2
	}
	if !ask.canAsk() {
		failed(stderr, errNoTerminal.Error(), "")
		return 2
	}
	access, cleanup, err := c.access()
	if err != nil {
		failed(stderr, err.Error(), "")
		return 1
	}
	defer cleanup()
	// Where the owner's record files come from, for the last line.
	from := fmt.Sprintf("with %s given with --record-file", recordFilesN(len(recordFiles)))
	if len(recordFiles) == 0 {
		from = "with no record file"
	}
	var taken []string // what --cluster-id took, to be marked
	if clusterID != "" {
		dir, found, err := attach.RecordFilesOf(clusterID)
		if err != nil {
			return nothing(err)
		}
		// The files of one cluster are not taken for another: the cluster
		// the kube context names must be the one whose id was given, by
		// what its agent was started with.
		got, err := access.AgentClusterID(ctx)
		if errors.Is(err, attach.ErrNoAgentClusterID) && len(recordFiles) > 0 {
			// The files given by name are the owner's word for this
			// cluster; those of the id are not taken unchecked.
			fmt.Fprintf(stderr, "--cluster-id cannot be checked against this cluster (%v): the record files of %s in %s are not taken; only the %s given with --record-file.\n", err, clusterID, dir, recordFilesN(len(recordFiles)))
		} else if errors.Is(err, attach.ErrNoAgentClusterID) {
			there := "no record file of " + clusterID + " is in " + dir + " that a detach has not taken already"
			if len(found) > 0 {
				there = "the record files in " + dir + " are: " + recordFileFlags(found)
			}
			return nothing(fmt.Errorf("--cluster-id cannot be checked against this cluster: %w. That is the normal state after a detach that did not finish: it removes the agent first. If this kube context is the cluster %s, give its record files with --record-file beside --cluster-id; %s", err, clusterID, there))
		}
		if err != nil && !errors.Is(err, attach.ErrNoAgentClusterID) {
			return nothing(err)
		}
		if err == nil && got != clusterID {
			return nothing(fmt.Errorf("the kube context %s names the cluster %s (its agent was started for that id), not %s: the record files of %s are not for this cluster. Check --kube-context and --cluster-id", c.kubeContext, got, clusterID, clusterID))
		}
		switch {
		case err != nil:
			// Unchecked: only the files given are used (said above). Those of
			// them that are the id's own runs are done with when this ends well.
			for _, f := range recordFiles {
				if abs, err := filepath.Abs(f); err == nil && slices.Contains(found, abs) {
					taken = append(taken, abs)
				}
			}
		case len(found) == 0:
			return nothing(fmt.Errorf("no %s of %s in %s that a detach has not taken already. Give the record files with --record-file, or leave out --cluster-id to detach without them (no Talos configuration is then changed)", attach.FileRecord, clusterID, dir))
		default:
			taken = found
			fmt.Fprintf(stderr, "Taking %d %s of %s from %s.\n", len(found), attach.FileRecord, clusterID, dir)
			for _, f := range found {
				if !slices.Contains(recordFiles, f) {
					recordFiles = append(recordFiles, f)
				}
			}
			from = fmt.Sprintf("with %s from %s", recordFilesN(len(found)), dir)
			if len(recordFiles) > len(found) {
				from += fmt.Sprintf(" and %d more given with --record-file", len(recordFiles)-len(found))
			}
		}
	}
	if len(recordFiles) > 0 {
		// Read before anything is asked of the cluster: a file that cannot
		// be used, or two that contradict each other, are not the same as
		// no file.
		own, err := attach.LoadRecordFiles(recordFiles)
		if err != nil {
			return nothing(err)
		}
		access.OwnersRecord = own
	}

	plan, err := access.BuildPlan(ctx)
	if err != nil {
		return nothing(err)
	}
	if ask.dryRun {
		plan.Print(stdout, true)
		fmt.Fprintln(stdout, "\nDry run: nothing was changed.")
		return 0
	}
	// The plan, then the question: nothing is changed before the yes.
	plan.Print(stderr, true)
	if err := ask.question(stderr); err != nil {
		failed(stderr, err.Error(), "")
		return 1
	}

	// What detach finds and does goes to standard error with --verbose,
	// and is kept back otherwise, to be shown if detach does not end well:
	// what it says then refers to it.
	var steps bytes.Buffer
	var w io.Writer = &steps
	if verbose {
		w = stderr
	} else {
		access.Notices = stderr
	}
	name := "the cluster of the kube context " + c.kubeContext
	if clusterID != "" {
		name += " (" + clusterID + ")"
	}
	fmt.Fprintf(stderr, "Detaching %s...\n", name)
	plan.Print(w, false)
	fmt.Fprintln(w)
	if err := access.Detach(ctx, plan, w); err != nil {
		stderr.Write(steps.Bytes())
		fmt.Fprintf(stderr, "minosctl detach: %v\n", err)
		var left *attach.ConfigLeftError
		var objects *attach.ObjectsLeftError
		var foreign *attach.ForeignNamespaceError
		if errors.As(err, &foreign) {
			fmt.Fprintf(stderr, "minosctl detach: nothing was changed.\n\n%s", foreign.WayOut())
			failed(stderr, "nothing was changed: the namespace "+attach.Namespace+" is not attach's", "See the lines above")
			return 1
		}
		known := false
		if errors.As(err, &objects) {
			known = true
			fmt.Fprintf(stderr, "minosctl detach: not finished. Objects of attach are still in the cluster, and the namespace with them; the Talos configuration was dealt with as said above.\n\n%s", objects.ByHand())
		}
		if errors.As(err, &left) {
			known = true
			fmt.Fprintf(stderr, "minosctl detach: not finished. What could be removed is removed; the machines named above are not known to be back as they were before attach.\n\n%s", attach.ByHandPatches)
		}
		var outside *attach.OutsideLeftError
		if errors.As(err, &outside) {
			known = true
			fmt.Fprintf(stderr, "minosctl detach: not finished. The agent's Role or RoleBinding in kube-system is still in the cluster.\n%s", outside.ByHand())
		}
		var clusterWide *attach.ClusterWideLeftError
		if errors.As(err, &clusterWide) {
			known = true
			fmt.Fprintf(stderr, "minosctl detach: not finished. The manage mode's ClusterRole or ClusterRoleBinding is still in the cluster.\n%s", clusterWide.ByHand())
		}
		var kept *attach.NamespaceLeftError
		if errors.As(err, &kept) {
			known = true
			fmt.Fprintf(stderr, "minosctl detach: not finished. The namespace attach created is still in the cluster.\n\n%s", kept.WayOut())
		}
		if !known {
			fmt.Fprintln(stderr, "minosctl detach: not finished. Run it again: it goes on from what is left.")
		}
		if clusterID != "" {
			// The agent's Deployment may be gone now, and with it what
			// --cluster-id checks: the next run names the files.
			fmt.Fprintf(stderr, "\nTo go on, run this; it names every record file this run took, because --cluster-id alone cannot check a cluster whose agent is gone:\n  %s\n", rerunDetach(access, clusterID, recordFiles))
			failed(stderr, "detach is not finished", "Do what is said above, then run the command above: it goes on from what is left")
			return 1
		}
		failed(stderr, "detach is not finished", "Do what is said above, then run \"minosctl detach\" again: it goes on from what is left")
		return 1
	}
	if !verbose {
		for _, n := range plan.Notices() {
			fmt.Fprintf(stderr, "note: %s\n", n)
		}
	}
	if clusterID != "" && len(taken) > 0 && !plan.FoundAttach() {
		// Nothing of attach's was there, and the id could not be checked:
		// the kube context may name another cluster.
		fmt.Fprintf(stderr, "note: nothing of attach's was found in this cluster, so the record files of %s are not marked as detached. Check that the kube context %s names that cluster.\n", clusterID, c.kubeContext)
	} else if clusterID != "" {
		// A later detach --cluster-id takes only what a later attach
		// writes.
		marked, err := attach.MarkDetached(clusterID, taken)
		for _, d := range marked {
			fmt.Fprintf(stderr, "Marked %s as detached: \"detach --cluster-id\" no longer takes it.\n", d)
		}
		if err != nil {
			fmt.Fprintf(stderr, "note: %v. Rename it yourself to a name that ends with %s, or a later \"minosctl detach --cluster-id %s\" takes its record file again.\n", err, attach.DetachedSuffix, clusterID)
		}
	}
	done(stdout, fmt.Sprintf("Detached %s, %s. What Talos itself made for the feature stays (the CustomResourceDefinition %s, the Service %s/%s and their kin; nothing uses them once the feature is off)",
		name, from, attach.RemainCRD, attach.RemainServiceNS, attach.RemainService))
	return 0
}
