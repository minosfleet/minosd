package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/minosfleet/minosd/internal/api/ids"
	"github.com/minosfleet/minosd/internal/attach"
)

// The attach line's wizard: minosctl attach --wizard, started by attach.sh
// with the one-time link in its environment. It claims the link for this
// run, asks for the owner's files and contexts, shows the cluster, asks
// for the mode, and then attaches exactly as minosctl attach --link does:
// every check and every write of that path is the same. Only how its
// inputs are gathered differs.

// wizardChoice is what the wizard gathered for the attach.
type wizardChoice struct {
	session *attach.LinkSession
	claimed attach.Claimed
	cluster clusterFlags
	manage  bool
}

// wizard asks on the terminal and reports the run's steps to the hub.
type wizard struct {
	ctx      context.Context
	stderr   io.Writer
	session  *attach.LinkSession
	reported bool // a report failed, and that was said once
}

// report tells the hub's panel a step; a failure is said once and the
// attach goes on.
func (w *wizard) report(p attach.Progress) {
	if w.session == nil {
		return
	}
	ctx := w.ctx
	if p.Step == attach.StepStopped {
		// A stop is said also after Ctrl-C, which cancelled the run's context.
		c, cancel := context.WithTimeout(context.WithoutCancel(w.ctx), 5*time.Second)
		defer cancel()
		ctx = c
	}
	if err := w.session.Report(ctx, p); err != nil && !w.reported {
		w.reported = true
		fmt.Fprintf(w.stderr, "(The hub's Attach panel is not told how this goes: %v. The attach goes on.)\n", err)
	}
}

// line asks one question and reads the answer typed after it.
func (w *wizard) line(prompt string) (string, error) {
	if f, ok := stdin.(*os.File); ok && isTerminal(f) {
		if err := discardTyped(f); err != nil {
			return "", errTypeAhead
		}
	}
	fmt.Fprint(w.stderr, prompt)
	// Ctrl-C while the question waits cancels the run: the wait ends at
	// once, and nothing typed after it is taken. The read left waiting ends
	// with the process.
	type typed struct {
		s   string
		err error
	}
	got := make(chan typed, 1)
	in := stdin
	go func() {
		s, err := readLine(in, 4096)
		got <- typed{s, err}
	}()
	var s string
	var err error
	select {
	case <-w.ctx.Done():
		fmt.Fprintln(w.stderr)
		return "", errWizardStopped
	case t := <-got:
		s, err = t.s, t.err
	}
	if w.ctx.Err() != nil {
		fmt.Fprintln(w.stderr)
		return "", errWizardStopped
	}
	if err != nil && s == "" {
		fmt.Fprintln(w.stderr)
		return "", attach.ErrDeclined
	}
	return strings.TrimSpace(s), nil
}

// pick shows a numbered list and returns the index of the item chosen.
// With one item, Enter takes it.
func (w *wizard) pick(title string, items []string) (int, error) {
	fmt.Fprintln(w.stderr, "\n"+title)
	for i, it := range items {
		fmt.Fprintf(w.stderr, "  %2d  %s\n", i+1, it)
	}
	prompt := fmt.Sprintf("Number (1-%d), or q to stop: ", len(items))
	if len(items) == 1 {
		prompt = "Enter takes it, q stops: "
	}
	for range 3 {
		s, err := w.line(prompt)
		if err != nil {
			return -1, err
		}
		switch {
		case s == "q":
			return -1, attach.ErrDeclined
		case s == "" && len(items) == 1:
			return 0, nil
		}
		if n, err := strconv.Atoi(s); err == nil && n >= 1 && n <= len(items) {
			return n - 1, nil
		}
		fmt.Fprintln(w.stderr, "That is not a number of the list.")
	}
	return -1, attach.ErrDeclined
}

// file asks for a file, offering def; the answer is read as a path, with
// ~ for the home directory.
func (w *wizard) file(what, def string) (string, error) {
	for range 3 {
		prompt := fmt.Sprintf("\nYour %s file [%s]: ", what, def)
		if def == "" {
			prompt = fmt.Sprintf("\nYour %s file: ", what)
		}
		s, err := w.line(prompt)
		if err != nil {
			return "", err
		}
		if s == "" {
			s = def
		}
		if s == "q" {
			return "", attach.ErrDeclined
		}
		if rest, ok := strings.CutPrefix(s, "~/"); ok {
			if home, err := os.UserHomeDir(); err == nil {
				s = filepath.Join(home, rest)
			}
		}
		if fi, err := os.Stat(s); err == nil && fi.Mode().IsRegular() {
			return s, nil
		}
		fmt.Fprintf(w.stderr, "%s is not a file here; type its path, or q to stop.\n", shownArg(s))
		def = ""
	}
	return "", attach.ErrDeclined
}

// defaultKubeconfig is what kubectl would read first: the first file of
// KUBECONFIG, else ~/.kube/config. It is offered, never taken unasked.
func defaultKubeconfig() string {
	for _, f := range filepath.SplitList(os.Getenv("KUBECONFIG")) {
		if f != "" {
			return f
		}
	}
	if home, err := os.UserHomeDir(); err == nil {
		return filepath.Join(home, ".kube", "config")
	}
	return ""
}

// defaultTalosconfig is what talosctl would read: TALOSCONFIG, else
// ~/.talos/config.
func defaultTalosconfig() string {
	if f := os.Getenv("TALOSCONFIG"); f != "" {
		return f
	}
	if home, err := os.UserHomeDir(); err == nil {
		return filepath.Join(home, ".talos", "config")
	}
	return ""
}

var hostRE = regexp.MustCompile(`[^A-Za-z0-9._-]`)

// runHost is the name this machine gives itself for the hub's panel.
func runHost() string {
	h, err := os.Hostname()
	if err != nil {
		return "unknown"
	}
	return hostOf(h)
}

// hostOf makes a host name of the form the hub takes: what is not a host
// name's character becomes "-", at most 253 characters.
func hostOf(h string) string {
	h = hostRE.ReplaceAllString(h, "-")
	if len(h) > 253 {
		h = h[:253]
	}
	// The hub takes a name that begins and ends with a letter or a digit.
	h = strings.Trim(h, ".-_")
	if h == "" {
		return "unknown"
	}
	return h
}

// errWizardStopped is the person's own stop.
var errWizardStopped = errors.New("stopped; nothing in the cluster was changed")

// gather runs the wizard up to the attach: the claim, the files and
// contexts, the cluster shown and confirmed, the mode.
func (w *wizard) gather(link string, trust attach.LinkTrust) (*wizardChoice, error) {
	s, err := attach.OpenLink(link, trust)
	if err != nil {
		return nil, err
	}
	fmt.Fprintf(w.stderr, "Claiming the attach link at %s for this run...\n", s.Hub())
	claimed, err := s.Claim(w.ctx, runHost())
	if err != nil {
		return nil, err
	}
	w.session = s
	if !ids.Cluster(claimed.ClusterID) {
		return nil, fmt.Errorf("the hub's answer to the claim names %s, which is not a cluster id of a hub", shownArg(claimed.ClusterID))
	}
	ch := &wizardChoice{session: s, claimed: claimed}
	hubVersion := claimed.HubVersion
	if hubVersion == "" {
		hubVersion = "a version it does not say"
	}
	fmt.Fprintf(w.stderr, "The hub at %s (%s) attaches the cluster %s (%s). The link now serves this run only.\n",
		s.Hub(), hubVersion, claimed.ClusterName, claimed.ClusterID)
	if claimed.HubVersion != "" && version != "" && claimed.HubVersion != version {
		fmt.Fprintf(w.stderr, "This minosctl is %s; the hub's own is %s. The attach line fetches the hub's.\n", version, claimed.HubVersion)
	}

	// Kubernetes.
	kubeconfig, err := w.file("kubeconfig", defaultKubeconfig())
	if err != nil {
		return nil, err
	}
	kctx, err := attach.KubeContexts(kubeconfig)
	if err != nil {
		return nil, err
	}
	if len(kctx) == 0 {
		return nil, fmt.Errorf("the kubeconfig %s has no context", kubeconfig)
	}
	var items []string
	for _, k := range kctx {
		server := k.Server
		if server == "" {
			server = "(no cluster in the file)"
		}
		items = append(items, fmt.Sprintf("%-32s %s", k.Name, server))
	}
	i, err := w.pick("The cluster's context in "+kubeconfig+":", items)
	if err != nil {
		return nil, err
	}
	ch.cluster.kubeconfig, ch.cluster.kubeContext = kubeconfig, kctx[i].Name

	// Talos.
	talosconfig, err := w.file("talosconfig", defaultTalosconfig())
	if err != nil {
		return nil, err
	}
	tctx, err := attach.TalosContexts(talosconfig)
	if err != nil {
		return nil, err
	}
	if len(tctx) == 0 {
		return nil, fmt.Errorf("the talosconfig %s has no context", talosconfig)
	}
	items = items[:0]
	for _, t := range tctx {
		items = append(items, fmt.Sprintf("%-32s %s", t.Name, strings.Join(t.Endpoints, ", ")))
	}
	if i, err = w.pick("The machines' context in "+talosconfig+":", items); err != nil {
		return nil, err
	}
	ch.cluster.talosconfig, ch.cluster.talosContext = talosconfig, tctx[i].Name
	return ch, nil
}

// confirmCluster shows the cluster the two contexts reach, and asks
// whether it is the one.
func (w *wizard) confirmCluster(a *attach.Access, claimed attach.Claimed) (*attach.Facts, error) {
	fmt.Fprintln(w.stderr, "\nReading the cluster and its machines...")
	f, err := a.Overview(w.ctx)
	if err != nil {
		return nil, err
	}
	fmt.Fprintf(w.stderr, "\nThe cluster, its control plane on Talos %s:\n", f.Line)
	fmt.Fprintf(w.stderr, "  %-13s %-28s %-18s %s\n", "ROLE", "MACHINE", "ADDRESS", "TALOS")
	var talos string
	for _, n := range f.Nodes {
		role := "worker"
		if n.ControlPlane {
			role = "control plane"
			if talos == "" {
				talos = n.Talos
			}
		}
		fmt.Fprintf(w.stderr, "  %-13s %-28s %-18s %s\n", role, n.Name, n.Address, n.Talos)
	}
	other, err := a.OtherCluster(w.ctx, claimed.KubernetesCA)
	if err != nil {
		return nil, fmt.Errorf("cannot tell whether this is the Kubernetes cluster that was attached as %s: %w. Use a kubeconfig that may read it, or attach with a join token", claimed.ClusterName, err)
	}
	if other {
		return nil, fmt.Errorf("this is not the Kubernetes cluster that was attached as %s: its CA certificate is another. Choose the right context, or attach this cluster under a record of its own: a cluster made anew, or one whose CA was replaced while it was detached, needs one too", claimed.ClusterName)
	}
	if err := w.yes(fmt.Sprintf("\nIs this the cluster %s of the hub? [y/N] ", claimed.ClusterName)); err != nil {
		return nil, err
	}
	// Only the cluster the person said is the hub's is told to the hub.
	w.report(attach.Progress{Step: attach.StepClusterChecked, Machines: len(f.Nodes), TalosVersion: talos})
	return f, nil
}

// yes asks a question that only y or yes answers.
func (w *wizard) yes(prompt string) error {
	s, err := w.line(prompt)
	if err != nil {
		return err
	}
	switch strings.ToLower(s) {
	case "y", "yes":
		return nil
	}
	return errWizardStopped
}

// mode asks for the mode: observe with Enter, manage only by its name and
// a second yes that says what it grants.
func (w *wizard) mode(canManage bool) (bool, error) {
	fmt.Fprintln(w.stderr, `
The mode:
  observe  the hub reads the cluster and changes nothing in it (Enter)
  manage   the hub may apply configuration and upgrade Talos, Kubernetes
           and the agent (signed releases only). It becomes the cluster's
           point of management and its security boundary, with the reach
           of cluster-admin; adds the ClusterRole and Role
           minosd-agent-manage. Either mode can be switched later, also
           without the hub.`)
	if !canManage {
		fmt.Fprintln(w.stderr, "This hub names no manage image: the cluster is attached in the observe mode; minosctl manage on switches it later.")
		return false, nil
	}
	s, err := w.line("Mode [observe]: ")
	if err != nil {
		return false, err
	}
	switch strings.ToLower(s) {
	case "", "observe", "o":
		return false, nil
	case "manage":
	default:
		return false, fmt.Errorf("%s is not a mode: observe or manage. %w", shownArg(s), errWizardStopped)
	}
	if err := w.yes("Attach in the manage mode, giving the hub the reach of cluster-admin in this cluster? [y/N] "); err != nil {
		return false, err
	}
	return true, nil
}

// switchToManage is minosctl manage, which the wizard runs after the
// attach when the person chose the manage mode; tests watch it.
var switchToManage = runManage

// wizardLinkGone is what a stop after the claim says of the link.
const wizardLinkGone = "The link stays claimed by this run, which has ended: create a new one in the hub's Attach panel, and run its line"

// finish ends an attach the wizard started: in the manage mode it switches
// the agent as minosctl manage on does, with the hub's manage image checked
// by its release signature and manage-off.yaml written; then it says the
// mode to the hub and where this minosctl is.
//
// A switch that did not finish may have granted the manage mode's rights:
// it reports no mode, and says the way back and the way on.
func (w *wizard) finish(ctx context.Context, manage bool, c clusterFlags, clusterID, manageImage, observeImage string, observeTrusted bool, out string, stdout, stderr io.Writer, ended func()) int {
	mode := "observe"
	if manage {
		mode = "manage"
		fmt.Fprintln(stderr, "\nAttached in the observe mode; now the switch to the manage mode you chose.")
		args := []string{"on", "--kubeconfig", c.kubeconfig, "--kube-context", c.kubeContext, "--cluster-id", clusterID, "--agent-manage-image", manageImage}
		if observeImage != "" {
			args = append(args, "--agent-image", observeImage)
			if observeTrusted {
				// The owner vouched for the observe image on attach; the
				// manage image is still checked by its release signature.
				args = append(args, "--trust-agent-image", observeImage)
			}
		}
		if code := switchToManage(ctx, args, stdout, stderr); code != 0 {
			ended()
			back := ""
			if observeImage != "" {
				vouch := ""
				if observeTrusted {
					vouch = " --trust-agent-image " + observeImage
				}
				back = fmt.Sprintf(" If it granted anything, this takes it back: minosctl manage off --cluster-id %s --kubeconfig %s --kube-context %s --agent-image %s%s.",
					clusterID, attach.ShellQuote(c.kubeconfig), attach.ShellQuote(c.kubeContext), observeImage, vouch)
			}
			fmt.Fprintf(stderr, "The cluster is attached; the switch to the manage mode did not finish, and the lines above say how far it went.%s To switch again: minosctl manage on --kubeconfig %s --kube-context %s --cluster-id %s --agent-manage-image %s\n",
				back, attach.ShellQuote(c.kubeconfig), attach.ShellQuote(c.kubeContext), clusterID, manageImage)
			return code
		}
	}
	ended()
	w.report(attach.Progress{Step: attach.StepModeSet, Mode: mode})
	if exe, err := os.Executable(); err == nil {
		fmt.Fprintf(stderr, "\nThis minosctl is kept at %s; copy it onto your PATH to run minosctl detach or manage later.\n", exe)
	}
	done(stdout, attachedLine(clusterID)+" ("+mode+" mode)")
	return 0
}
