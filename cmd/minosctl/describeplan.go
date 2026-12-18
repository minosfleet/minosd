package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"

	"github.com/minosfleet/minosd/internal/api/client"
	"github.com/minosfleet/minosd/internal/describe"
)

// runDescribePlan compares a description's versions with the cluster as
// the hub reads it. It changes nothing: an upgrade is started from the
// console or the API.
func runDescribePlan(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := newFlagSet("describe plan", "minosctl describe plan compares a description's versions with the cluster as the hub reads it.", stderr)
	var hub hubFlags
	var clusterID, file, values string
	hub.register(fs)
	fs.StringVar(&clusterID, "cluster-id", "", "the cluster `ID` the description is of")
	fs.StringVar(&file, "f", "", "the description `file`")
	fs.StringVar(&values, "values", "", "a YAML mapping of variables (`file`)")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	fail := commandFail("describe plan", stderr)
	switch {
	case fs.NArg() != 0:
		return fail(2, fmt.Errorf("unexpected argument %q", fs.Arg(0)))
	case clusterID == "":
		return fail(2, errors.New("--cluster-id is required"))
	case file == "":
		return fail(2, errors.New("-f is required: the description file"))
	}
	d := describeLoad(ctx, file, values, stderr)
	if d == nil {
		return 1
	}
	c, base, err := hub.apiClient()
	if err != nil {
		return fail(exitOf(err), err)
	}
	ctx, cancel := context.WithTimeout(ctx, intentTimeout)
	defer cancel()
	resp, err := c.GetClusterWithResponse(ctx, clusterID)
	if err != nil {
		return fail(1, fmt.Errorf("could not ask the hub at %s: %v", base, unwrapURLError(err)))
	}
	if e := refusedCredential(resp.StatusCode()); e != nil {
		return fail(1, e)
	}
	switch {
	case resp.StatusCode() == http.StatusNotFound:
		return fail(1, fmt.Errorf("the hub has no cluster %s", printable(clusterID)))
	case resp.StatusCode() != http.StatusOK || resp.JSON200 == nil:
		return fail(1, fmt.Errorf("the hub answered %d", resp.StatusCode()))
	}
	talos, kube := seenOf(resp.JSON200.Observed)
	code := 0
	for _, p := range describe.PlanVersions(d, talos, kube) {
		switch p.Verdict {
		case describe.Same:
			fmt.Fprintf(stdout, "%s: %s, as the cluster runs\n", p.Kind, p.Declared)
		case describe.Upgrade:
			fmt.Fprintf(stdout, "%s: an upgrade, %s -> %s\n", p.Kind, p.Runs, p.Declared)
		case describe.OlderAllowed:
			fmt.Fprintf(stdout, "%s: older than the cluster runs, %s -> %s, allowed by versions.allowDowngrade; the hub does not move a cluster back: use talosctl\n", p.Kind, p.Runs, p.Declared)
		case describe.Older:
			fmt.Fprintf(stdout, "%s: %s is older than the cluster runs (%s); refused: set %s where you keep the configuration, or versions.allowDowngrade: true if you mean it\n", p.Kind, p.Declared, p.Runs, p.Runs)
			code = 1
		default:
			fmt.Fprintf(stdout, "%s: %s; the hub has no version of the cluster to compare with\n", p.Kind, p.Declared)
		}
	}
	return code
}

// seenOf is what the hub's read of a cluster says of each kind.
func seenOf(o *client.ClusterObserved) (talos, kube describe.Seen) {
	if o == nil {
		return talos, kube
	}
	talos.Versions = o.TalosVersions
	if o.KubernetesVersions != nil {
		kube.Versions = *o.KubernetesVersions
	} else if o.KubernetesVersion != nil {
		kube.Versions = []string{*o.KubernetesVersion}
	}
	if o.Behind != nil {
		for _, b := range *o.Behind {
			switch b.Kind {
			case client.UpgradeKindTalos:
				talos.Upgraded = b.Expected
			case client.UpgradeKindKubernetes:
				kube.Upgraded = b.Expected
			}
		}
	}
	return talos, kube
}
