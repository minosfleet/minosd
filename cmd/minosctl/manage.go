package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/minosfleet/minosd/internal/agent/signature"
	"github.com/minosfleet/minosd/internal/api/ids"
	"github.com/minosfleet/minosd/internal/attach"
)

const manageAbout = `minosctl manage on|off switches the agent of an attached cluster to the
manage mode, in which it may apply the cluster's intent to its machines when
the hub asks it to, or back to the observe mode. It works in your cluster
with your own kubeconfig and the context you name; the hub has no part in
it, and cannot switch it. It talks to the Kubernetes API itself: no kubectl
is started. No Talos configuration is changed.

on   applies what manage.yaml holds: the Role and RoleBinding
     minosd-agent-manage in minosd-system, which let the agent create
     Events there and get and patch its own Deployment by its name; the
     ClusterRole and ClusterRoleBinding minosd-agent-manage, which let it
     list and patch Nodes, list, evict and delete Pods (a delete passes
     by disruption budgets, which hold an eviction; the agent deletes only
     a Pod picked when an upgrade that paused on it is resumed), and list
     PodDisruptionBudgets, PersistentVolumes and PersistentVolumeClaims,
     for the drain of an upgrade, and get, list, create, patch and delete ClusterRoles and
     ClusterRoleBindings, escalate and bind ClusterRoles, get, list,
     create and patch CustomResourceDefinitions, get the namespace
     kube-system, and list resource.k8s.io podschedulingcontexts and
     scheduling.k8s.io workloads and podgroups; and the Role and
     RoleBinding minosd-agent-manage in kube-system, which let it get,
     create, patch and delete ConfigMaps, Secrets, ServiceAccounts,
     Services, Deployments and DaemonSets there, list ServiceAccounts,
     Services, Deployments, DaemonSets and ReplicaSets there, and update
     the ConfigMap talos-bootstrap-manifests-inventory alone. The last
     two are for the sync of the bootstrap manifests that ends a
     Kubernetes upgrade, as talosctl upgrade-k8s does. Your own inline
     and extra manifests may be of any kind, so the ClusterRole also lets
     it get, list, create, patch and delete every object of every
     namespace, Secrets included, and escalate and bind Roles. THESE
     RIGHTS HAVE THE REACH OF CLUSTER-ADMIN: whoever controls minosd can then change
     anything in this cluster; the plan says so before you answer. Each
     is read back, then the agent's Deployment with the manage image and
     --mode=manage. When that Deployment cannot be applied, cannot be
     read back, or reads back otherwise, the rights this run created are
     deleted again and those it changed are put back as they were.
off  deletes those RoleBindings, Roles, ClusterRoleBinding and ClusterRole
     by name (only with attach's mark), then applies the agent's
     Deployment as agent.yaml writes it, with the observe image.
     Without minosctl, manage-off.yaml takes the rights back in one
     kubectl apply: it empties the six objects instead of deleting them,
     and, forced, also marks and empties one of those names that is not
     attach's. attach writes it beside manage.yaml; manage on writes it
     when --agent-image names the observe image too, into a new directory
     beside attach's, after your yes and before the first right is
     applied, and prints at once the kubectl command that applies it.

The Deployment is written by this minosctl, server-side under the field
manager minosctl and taking its fields from whoever wrote them before
(--force-conflicts), with the hub's address read from the running
Deployment, the cluster id checked against --cluster-id, and the image you
give: an image is pinned by digest, and one mode's digest cannot be told
from the other's, so the image is never guessed. The console shows both
images of the hub's release.

The command you paste from the console names an image the hub chose, so
minosctl does not take it on the hub's word: before anything is read from
the cluster it reads the image's signature from its registry, and takes the
image only when minosd's release workflow signed exactly that digest as the
agent of that mode, at a release (a release build of minosctl wants its own
release). An image of your own build or mirror goes in only with
--trust-agent-image naming the same image: you vouch for it, and its
signature is not read. manage on takes the flag twice, to vouch for the
manage image and the observe image of manage-off.yaml. The console never gives that flag: type it
yourself, and do not run a pasted command that carries it.

Before it changes anything it prints the plan and asks "Apply these
changes? [y/N]" on the terminal; --yes answers yes, --dry-run prints the
plan and stops. Without a terminal and without --yes it refuses.

Usage:
  minosctl manage on  --cluster-id ID --kubeconfig FILE --kube-context NAME \
      --agent-manage-image IMAGE@sha256:DIGEST [--agent-image IMAGE@sha256:DIGEST]
      [--trust-agent-image IMAGE [--trust-agent-image IMAGE]]
      [--yes | --dry-run] [--verbose]
  minosctl manage off --cluster-id ID --kubeconfig FILE --kube-context NAME \
      --agent-image IMAGE@sha256:DIGEST [--trust-agent-image IMAGE]
      [--yes | --dry-run] [--verbose]`

func runManage(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 || (args[0] != "on" && args[0] != "off") {
		if len(args) > 0 && (args[0] == "-h" || args[0] == "--help") {
			fmt.Fprintln(stderr, manageAbout)
			return 0
		}
		failed(stderr, "give on or off: minosctl manage on|off ...", "minosctl manage -h says more")
		return 2
	}
	on := args[0] == "on"
	fs := newFlagSet("manage "+args[0], manageAbout, stderr)
	var (
		c                  clusterFlags
		ask                askFlags
		clusterID          string
		image, manageImage string
		trust              = trustFlag{max: 1}
		verbose            bool
	)
	c.registerKube(fs)
	ask.stop = ctx.Done()
	ask.register(fs)
	fs.StringVar(&clusterID, "cluster-id", "", "the hub's `id` of the cluster; it must be the one the agent in the cluster was started with")
	if on {
		fs.StringVar(&manageImage, "agent-manage-image", "", "the `image` of the agent's manage mode, pinned by digest: registry/name[:tag]@sha256:...")
		fs.StringVar(&image, "agent-image", "", "optional: the agent's `image` of the observe mode, pinned by digest; given, manage on also writes manage-off.yaml, the way back in one kubectl apply, into a new directory beside attach's")
	} else {
		fs.StringVar(&image, "agent-image", "", "the agent's `image` of the observe mode, pinned by digest: registry/name[:tag]@sha256:...")
	}
	trustUsage := "the agent `image` you vouch for, pinned by digest: the image given must be exactly it, and its signature is not read. Without it minosctl checks that minosd's release workflow signed that image"
	if on {
		trust.max = 2
		trustUsage = "an agent `image` you vouch for, pinned by digest: --agent-manage-image or --agent-image, whose signature is then not read; give it twice to vouch for both. An image not named here must be one minosd's release workflow signed"
	}
	fs.Var(&trust, "trust-agent-image", trustUsage)
	fs.BoolVar(&verbose, "verbose", false, "print every step on standard error")
	if err := fs.Parse(args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if fs.NArg() != 0 {
		failed(stderr, fmt.Sprintf("unexpected argument %s", shownArg(fs.Arg(0))), "")
		return 2
	}
	if !ids.Cluster(clusterID) {
		failed(stderr, fmt.Sprintf("--cluster-id %s is not a cluster id of the hub: an id is %s", shownArg(clusterID), ids.ClusterForm), "")
		return 2
	}
	var offImage string
	if on {
		offImage, image = image, manageImage
		if offImage != "" {
			if err := attach.ValidAgentImage(offImage); err != nil {
				failed(stderr, "--agent-image: "+err.Error(), "The console shows the images of the hub's release")
				return 2
			}
			if offImage == image {
				failed(stderr, "--agent-image names the same image as --agent-manage-image: it is the observe mode's", "The console shows the images of the hub's release")
				return 2
			}
		}
	}
	if err := attach.ValidAgentImage(image); err != nil {
		flagName := "--agent-image"
		if on {
			flagName = "--agent-manage-image"
		}
		failed(stderr, flagName+": "+err.Error(), "The console shows the images of the hub's release")
		return 2
	}
	if err := trust.check(); err != nil {
		failed(stderr, err.Error(), "")
		return 2
	}
	if t := trust.unused(image, offImage); on && t != "" {
		failed(stderr, "--trust-agent-image "+t+" is none of the images given: an image you vouch for must be exactly the one you give", "")
		return 2
	}
	for _, err := range []error{c.check(false), ask.check()} {
		if err != nil {
			failed(stderr, err.Error(), "")
			return 2
		}
	}
	if !ask.canAsk() {
		failed(stderr, errNoTerminal.Error(), "")
		return 2
	}
	// The image is checked before the cluster is read: the command was
	// pasted from the hub's console, and the hub chose the image.
	trusted := trust.of(image)
	if !on {
		// One image: an image vouched for that is not it is refused by
		// checkModeImage, with what to do, before the cluster is read.
		trusted = trust.one()
	}
	imageSays, err := checkModeImage(ctx, on, image, trusted, version)
	if err != nil {
		var refused *imageRefused
		if errors.As(err, &refused) {
			still := "Nothing in the cluster was read or changed"
			if !on {
				still += ": the agent stays as it is, in the manage mode if it is in it"
			}
			failed(stderr, err.Error(), refused.hint+". "+still)
		} else {
			failed(stderr, err.Error(), "")
		}
		return 1
	}
	fmt.Fprintf(stderr, "The agent's image: %s (%s)\n", image, imageSays)
	if offImage != "" {
		// The observe image goes into manage-off.yaml, which the owner
		// may apply with kubectl alone: checked as manage off checks it.
		// Vouched for only when --trust-agent-image names it too.
		says, err := checkModeImage(ctx, false, offImage, trust.of(offImage), version)
		if err != nil {
			var refused *imageRefused
			if errors.As(err, &refused) {
				hint := "With your own build of the observe image, compare its digest with your source and give --trust-agent-image a second time naming it; or leave out --agent-image: no manage-off.yaml is written then, and minosctl manage off takes the mode back"
				failed(stderr, err.Error(), hint+". Nothing in the cluster was read or changed")
			} else {
				failed(stderr, err.Error(), "")
			}
			return 1
		}
		fmt.Fprintf(stderr, "The observe image of manage-off.yaml: %s (%s)\n", offImage, says)
	}
	access, cleanup, err := c.access()
	if err != nil {
		failed(stderr, err.Error(), "")
		return 1
	}
	defer cleanup()
	mode := "observe"
	if on {
		mode = "manage"
	}
	var steps bytes.Buffer
	var w io.Writer = &steps
	if verbose {
		w = stderr
	} else {
		access.Notices = stderr
	}
	access.Confirm = ask.confirm(stdout, stderr, func() {
		fmt.Fprintf(stderr, "Switching the agent of %s to the %s mode...\n", clusterID, mode)
	}, nil)
	access.OffImage = offImage
	// The way back is written after the owner's yes and before the first
	// right is applied, and said at once, whatever happens next.
	access.OffReady = func(off []byte) error {
		path, err := writeManageOff(clusterID, off)
		if err != nil {
			return fmt.Errorf("manage-off.yaml, the way back, was not written: %w; leave out --agent-image to switch without it", err)
		}
		fmt.Fprintf(stdout, "The way back without minosctl, written before the switch: %s\n", access.Command("apply", "--server-side", "--field-manager="+attach.FieldManager, "--force-conflicts", "-f", path))
		return nil
	}
	err = access.SwitchMode(ctx, on, clusterID, image, w)
	switch {
	case errors.Is(err, errDryRun):
		fmt.Fprintln(stdout, "\nDry run: nothing was changed.")
		return 0
	case errors.Is(err, attach.ErrDeclined):
		failed(stderr, err.Error(), "")
		return 1
	case err != nil:
		stderr.Write(steps.Bytes())
		failed(stderr, err.Error(), "")
		return 1
	}
	if on {
		manageOnBack(stdout, clusterID, access.Kubeconfig, access.KubeContext, offImage, trust.of(offImage) != "")
		done(stdout, fmt.Sprintf("The agent of %s is in the manage mode", clusterID))
		return 0
	}
	done(stdout, fmt.Sprintf("The agent of %s is in the observe mode: minosd cannot change the cluster", clusterID))
	return 0
}

// manageOnBack prints the way back after manage on: minosctl manage off
// as a command on a line of its own, with the observe image when it was
// given, and what that command needs.
func manageOnBack(w io.Writer, clusterID, kubeconfig, kubeContext, offImage string, vouched bool) {
	image, needs, note := "OBSERVE-IMAGE@sha256:DIGEST", "it reads the observe image's signature from its registry", "OBSERVE-IMAGE is the observe image of the hub's release; the console shows it."
	switch {
	case offImage != "" && vouched:
		image, needs, note = attach.ShellQuote(offImage), "your own build: type --trust-agent-image naming it too", ""
	case offImage != "":
		image, note = attach.ShellQuote(offImage), ""
	}
	fmt.Fprintf(w, "The way back, also without the hub (%s):\n  minosctl manage off --cluster-id %s --kubeconfig %s --kube-context %s --agent-image %s\n",
		needs, clusterID, attach.ShellQuote(kubeconfig), attach.ShellQuote(kubeContext), image)
	if note != "" {
		fmt.Fprintln(w, note)
	}
}

// writeManageOff writes manage-off.yaml into a new directory of the
// cluster beside attach's, for its owner only, and returns its path.
func writeManageOff(clusterID string, content []byte) (string, error) {
	dir, err := attach.NewOutDir(clusterID, time.Now())
	if err != nil {
		// NewOutDir's advice names attach's --out, which manage on has not.
		root, rerr := attach.OutRoot()
		if rerr != nil {
			return "", rerr
		}
		return "", fmt.Errorf("no new directory could be made under %s (%s)", filepath.Join(root, clusterID), strings.TrimSuffix(err.Error(), ": give --out"))
	}
	path := filepath.Join(dir, attach.FileManageOff)
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return "", fmt.Errorf("%s cannot be created", path)
	}
	_, werr := f.Write(content)
	if cerr := f.Close(); werr == nil {
		werr = cerr
	}
	if werr != nil {
		return "", fmt.Errorf("%s cannot be written", path)
	}
	return path, nil
}

// checkModeImage checks the image manage on (on) or off puts into the
// agent's Deployment, as attach checks the image its link serves: the
// release's agent of that mode, signed, or the owner's own.
func checkModeImage(ctx context.Context, on bool, image, trusted, own string) (string, error) {
	c := imageCheck{
		image: image, trusted: trusted, own: own,
		role: signature.ObserveImage, from: "--agent-image names",
		hint:         "If you run your own build of the agent, or a mirror of it, compare its digest with your source, then type --trust-agent-image IMAGE yourself: the console never gives it",
		otherSays:    "minosctl applies only its own release's agent",
		otherRelease: "Run minosctl of the image's release (the hub's, or the earlier one you go back to), or compare the digest with that release and type --trust-agent-image IMAGE yourself; without minosctl, docs/manage.md gives the kubectl commands that take the manage mode back",
	}
	if on {
		c.role, c.from = signature.ManageImage, "--agent-manage-image names"
		c.otherRelease = "Run minosctl of the image's release (the hub's, or the earlier one you go back to), or compare the digest with that release and type --trust-agent-image IMAGE yourself; after a failed update, kubectl rollout undo deployment/minosd-agent -n minosd-system also goes back"
	}
	return checkAgentImage(ctx, c)
}
