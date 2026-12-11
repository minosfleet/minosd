package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"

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
     list and patch Nodes, list Pods and evict Pods, for the drain of an
     upgrade, and get, list, create, patch and delete ClusterRoles and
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
     Kubernetes upgrade, as talosctl upgrade-k8s does. THESE RIGHTS ARE
     CLOSE TO CLUSTER-ADMIN: whoever controls minosd can then change
     anything in this cluster; the plan says so before you answer. Each
     is read back, then the agent's Deployment with the manage image and
     --mode=manage. When that Deployment cannot be applied, cannot be
     read back, or reads back otherwise, the rights this run created are
     deleted again and those it changed are put back as they were.
off  deletes those RoleBindings, Roles, ClusterRoleBinding and ClusterRole
     by name (only with attach's mark), then applies the agent's
     Deployment as agent.yaml writes it, with the observe image.
     Without minosctl, the manage-off.yaml that attach writes beside
     manage.yaml takes the rights back in one kubectl apply: it empties
     the six objects instead of deleting them, and, forced, also marks
     and empties one of those names that is not attach's.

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
signature is not read. The console never gives that flag: type it
yourself, and do not run a pasted command that carries it.

Before it changes anything it prints the plan and asks "Apply these
changes? [y/N]" on the terminal; --yes answers yes, --dry-run prints the
plan and stops. Without a terminal and without --yes it refuses.

Usage:
  minosctl manage on  --cluster-id ID --kubeconfig FILE --kube-context NAME \
      --agent-manage-image IMAGE@sha256:DIGEST [--trust-agent-image IMAGE]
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
		trustImage         string
		verbose            bool
	)
	c.registerKube(fs)
	ask.register(fs)
	fs.StringVar(&clusterID, "cluster-id", "", "the hub's `id` of the cluster; it must be the one the agent in the cluster was started with")
	if on {
		fs.StringVar(&manageImage, "agent-manage-image", "", "the `image` of the agent's manage mode, pinned by digest: registry/name[:tag]@sha256:...")
	} else {
		fs.StringVar(&image, "agent-image", "", "the agent's `image` of the observe mode, pinned by digest: registry/name[:tag]@sha256:...")
	}
	fs.StringVar(&trustImage, "trust-agent-image", "", "the agent `image` you vouch for, pinned by digest: the image given must be exactly it, and its signature is not read. Without it minosctl checks that minosd's release workflow signed that image")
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
	if on {
		image = manageImage
	}
	if err := attach.ValidAgentImage(image); err != nil {
		flagName := "--agent-image"
		if on {
			flagName = "--agent-manage-image"
		}
		failed(stderr, flagName+": "+err.Error(), "The console shows the images of the hub's release")
		return 2
	}
	if trustImage != "" {
		if err := attach.ValidAgentImage(trustImage); err != nil {
			failed(stderr, "--trust-agent-image: "+err.Error(), "")
			return 2
		}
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
	imageSays, err := checkModeImage(ctx, on, image, trustImage, version)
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
	}
	access.Confirm = ask.confirm(stdout, stderr, func() {
		fmt.Fprintf(stderr, "Switching the agent of %s to the %s mode...\n", clusterID, mode)
	}, nil)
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
		done(stdout, fmt.Sprintf("The agent of %s is in the manage mode. The way back, also without the hub: minosctl manage off --cluster-id %s --kubeconfig ... --kube-context ... --agent-image ...", clusterID, clusterID))
		return 0
	}
	done(stdout, fmt.Sprintf("The agent of %s is in the observe mode: minosd cannot change the cluster", clusterID))
	return 0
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
