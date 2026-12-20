package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"

	"github.com/minosfleet/minosd/internal/api/client"
	"github.com/minosfleet/minosd/internal/describe"
	"github.com/minosfleet/minosd/internal/machinekeys"
)

// runDescribePlan compares a description's versions with the cluster as
// the hub reads it, and its files with the description the hub keeps. It
// changes nothing: an upgrade is started from the console or the API, the
// files are saved by push. With --detailed-exitcode, as Terraform's plan,
// it exits 2 when there is a change to make.
func runDescribePlan(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := newFlagSet("describe plan", "minosctl describe plan compares a description's versions with the cluster as the hub reads it, and its files with the hub's description.", stderr)
	var hub hubFlags
	var clusterID, file, values string
	var detailed bool
	hub.register(fs)
	fs.StringVar(&clusterID, "cluster-id", "", "the cluster `ID` the description is of")
	fs.StringVar(&file, "f", "", "the description `file`")
	fs.StringVar(&values, "values", "", "a YAML mapping of variables (`file`)")
	fs.BoolVar(&detailed, "detailed-exitcode", false, "exit 2 when there is a change to make, 0 when there is none")
	// With --detailed-exitcode, 2 says "a change to make": wrong usage
	// exits 1 then, as with Terraform's plan, so CI never reads a typo as
	// a change.
	usage := 2
	if slices.ContainsFunc(args, func(a string) bool {
		return a == "--detailed-exitcode" || a == "-detailed-exitcode" || strings.HasPrefix(a, "--detailed-exitcode=") || strings.HasPrefix(a, "-detailed-exitcode=")
	}) {
		usage = 1
	}
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return usage
	}
	fail := commandFail("describe plan", stderr)
	switch {
	case fs.NArg() != 0:
		return fail(usage, fmt.Errorf("unexpected argument %q", fs.Arg(0)))
	case clusterID == "":
		return fail(usage, errors.New("--cluster-id is required"))
	case file == "":
		return fail(usage, errors.New("-f is required: the description file"))
	}
	d := describeLoad(ctx, file, values, stderr)
	if d == nil {
		return 1
	}
	c, base, err := hub.apiClient()
	if err != nil {
		code := exitOf(err)
		if code == 2 {
			code = usage
		}
		return fail(code, err)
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
	code, changes := 0, false
	for _, p := range describe.PlanVersions(d, talos, kube) {
		switch p.Verdict {
		case describe.Same:
			fmt.Fprintf(stdout, "%s: %s, as the cluster runs\n", p.Kind, p.Declared)
		case describe.Upgrade:
			fmt.Fprintf(stdout, "%s: an upgrade, %s -> %s; it %s\n", p.Kind, p.Runs, p.Declared, upgradeWaits)
			changes = true
		case describe.OlderAllowed:
			fmt.Fprintf(stdout, "%s: older than the cluster runs, %s -> %s, allowed by versions.allowDowngrade; the hub does not move a cluster back: use talosctl\n", p.Kind, p.Runs, p.Declared)
		case describe.Older:
			fmt.Fprintf(stdout, "%s: %s is older than the cluster runs (%s); refused: set %s where you keep the configuration, or versions.allowDowngrade: true if you mean it\n", p.Kind, p.Declared, p.Runs, p.Runs)
			code = 1
		default:
			fmt.Fprintf(stdout, "%s: %s; the hub has no version of the cluster to compare with\n", p.Kind, p.Declared)
		}
	}
	switch lines, err := otherRoles(ctx, c, clusterID, d); {
	case err != nil:
		// The versions' and files' verdicts stand; a machine of another
		// role is then not ruled out.
		fmt.Fprintf(stdout, "machines: not compared: %v\n", err)
		if detailed && code == 0 {
			code = 1
		}
	case len(lines) > 0:
		for _, l := range lines {
			fmt.Fprintf(stdout, "machines: %s\n", l)
		}
		code = 1
	}
	u, err := localUpload(file, d)
	if err != nil {
		return fail(1, err)
	}
	kept, err := hubDescription(ctx, c, clusterID)
	switch diff := fileChanges(u, kept); {
	case errors.Is(err, errNoText):
		// A read-only token still gets the versions' verdict; under
		// --detailed-exitcode "no change" is not said of files not seen.
		fmt.Fprintf(stdout, "files: not compared: %v\n", err)
		if detailed && code == 0 {
			code = 1
		}
	case err != nil:
		return fail(1, fmt.Errorf("the files: %w", err))
	case len(diff) == 0:
		fmt.Fprintf(stdout, "files: as the hub keeps them, version %d\n", kept.Version)
	default:
		for _, l := range diff {
			fmt.Fprintf(stdout, "files: %s\n", l)
		}
		changes = true
	}
	if code == 0 && changes && detailed {
		code = 2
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

// otherRoles says, for each layer of the cluster's intent whose keys the
// agent matched to one machine that is not of the role the layer gives,
// which machine of the description it is and what it is: the layer then
// reaches no machine and the hub makes no apply request. The machine is
// named as the description names the one with those keys; the hub's
// layers are of the description it keeps, which may be older than d.
func otherRoles(ctx context.Context, c *client.ClientWithResponses, clusterID string, d *describe.Description) ([]string, error) {
	var out []string
	var cursor *client.PageParamsCursor
	for range 100 {
		resp, err := c.ListIntentLayersWithResponse(ctx, clusterID, &client.ListIntentLayersParams{Cursor: cursor})
		if err != nil {
			return nil, fmt.Errorf("could not ask the hub: %v", unwrapURLError(err))
		}
		if e := refusedCredential(resp.StatusCode()); e != nil {
			return nil, e
		}
		if resp.StatusCode() != http.StatusOK || resp.JSON200 == nil {
			return nil, fmt.Errorf("the hub answered %d to the read of the intent's layers", resp.StatusCode())
		}
		for _, l := range resp.JSON200.Items {
			if l.Matched == nil || l.Matched.State != client.IntentMatchOtherRole {
				continue
			}
			mt, err := l.Target.AsIntentLayerMatchTarget()
			if err != nil || mt.Role == nil {
				out = append(out, fmt.Sprintf("layer %s: its keys match a machine that is not of the role it gives: it reaches no machine", printable(l.Id)))
				continue
			}
			described, is := roleWords(string(*mt.Role))
			out = append(out, fmt.Sprintf("%s is described as %s and is %s: its layers reach no machine, and the hub makes no apply request; give it role: %s", describedName(d, mt.Match), described, is, otherRole(string(*mt.Role))))
		}
		if resp.JSON200.NextCursor == nil {
			return dedupe(out), nil
		}
		next := client.PageParamsCursor(*resp.JSON200.NextCursor)
		cursor = &next
	}
	return nil, errors.New("the hub's list of the intent's layers did not end")
}

// roleWords are a role and the other one, each with its article.
func roleWords(role string) (described, is string) {
	if role == describe.RoleControlPlane {
		return "a control plane", "a worker"
	}
	return "a worker", "a control plane"
}

func otherRole(role string) string {
	if role == describe.RoleControlPlane {
		return describe.RoleWorker
	}
	return describe.RoleControlPlane
}

// describedName is the name d gives the machine with the keys of m, in the
// form the hub keeps keys; the keys themselves when d names none.
func describedName(d *describe.Description, m client.IntentLayerMatch) string {
	keys := machinekeys.Keys{Hostname: deref(m.Hostname), Address: deref(m.Address), MAC: deref(m.Mac), Serial: deref(m.Serial)}
	for _, dm := range d.Machines {
		var k machinekeys.Keys
		switch dm.Match.Key {
		case "hostname":
			k.Hostname = dm.Match.Value
		case "address":
			k.Address = dm.Match.Value
		case "mac":
			k.MAC = dm.Match.Value
		case "serial":
			k.Serial = dm.Match.Value
		default:
			continue
		}
		if checked, problem := machinekeys.Check(k); problem == "" && checked == keys {
			return printable(dm.Name)
		}
	}
	var parts []string
	for _, f := range []struct{ n, v string }{{"hostname", keys.Hostname}, {"address", keys.Address}, {"mac", keys.MAC}, {"serial", keys.Serial}} {
		if f.v != "" {
			parts = append(parts, f.n+"="+f.v)
		}
	}
	return "the machine with " + printable(strings.Join(parts, ", "))
}

// dedupe keeps the first of equal lines: a machine with several layers is
// said once.
func dedupe(lines []string) []string {
	var out []string
	for _, l := range lines {
		if !slices.Contains(out, l) {
			out = append(out, l)
		}
	}
	return out
}
