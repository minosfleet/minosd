package main

import (
	"bytes"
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

// runDescribePlan says what a push of the file would change: the fields of
// the machines' settings, against the description the hub keeps, and the
// versions, against the cluster as the hub reads it. Then the hub checks the
// file for each machine; one that cannot be given its settings makes the
// plan fail. It changes nothing: an upgrade is started from the console or
// the API, the files are saved by push. With --detailed-exitcode, as
// Terraform's plan, it exits 2 when there is a change to make.
func runDescribePlan(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := newFlagSet("describe plan", "minosctl describe plan says which settings and versions a push of a description would change, and has the hub check that every machine can take them. It exits 1 when one cannot.", stderr)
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
	// What this minosctl cannot judge without the machines is said only when
	// the hub does not judge it.
	var advice bytes.Buffer
	d := describeLoad(ctx, file, values, &advice)
	if d == nil {
		_, _ = stderr.Write(advice.Bytes())
		return 1
	}
	u, err := localUpload(file, d)
	if err != nil {
		return fail(1, err)
	}
	// What push would refuse, so that CI says it before the merge; and
	// nothing is sent to be checked, as with a push, when a hub would.
	problems := describe.SettingsProblems(d)
	if values == "" {
		if _, problems, err = describe.CheckUpload(ctx, u); err != nil {
			return fail(1, err)
		}
	}
	if len(problems) > 0 {
		fmt.Fprintf(stderr, "minosctl describe plan: a hub refuses this description; nothing was sent:\n%s\n", indent(problems))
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
	code, changes := 0, false
	kept, err := hubDescription(ctx, c, clusterID)
	switch {
	case errors.Is(err, errNoText):
		// A read-only token still gets the versions' verdict; under
		// --detailed-exitcode "no change" is not said of files not seen.
		fmt.Fprintf(stdout, "Configuration: not compared: %v\n", err)
		if detailed {
			code = 1
		}
	case err != nil:
		return fail(1, fmt.Errorf("the files: %w", err))
	default:
		changes = sayConfiguration(stdout, u, kept, d)
	}
	talos, kube := seenOf(resp.JSON200.Observed)
	for _, p := range describe.PlanVersions(d, talos, kube) {
		name := kindName(p.Kind)
		switch p.Verdict {
		case describe.Same:
			fmt.Fprintf(stdout, "%s: %s, as the cluster runs\n", name, p.Declared)
		case describe.Upgrade:
			fmt.Fprintf(stdout, "%s: %s -> %s, %s\n", name, p.Runs, p.Declared, upgradeWaits)
			changes = true
		case describe.OlderAllowed:
			fmt.Fprintf(stdout, "%s: older than the cluster runs, %s -> %s, allowed by versions.allowDowngrade; the hub does not move a cluster back: use talosctl\n", name, p.Runs, p.Declared)
		case describe.Older:
			fmt.Fprintf(stdout, "%s: %s is older than the cluster runs (%s); refused: set %s where you keep the configuration, or versions.allowDowngrade: true if you mean it\n", name, p.Declared, p.Runs, p.Runs)
			code = 1
		default:
			fmt.Fprintf(stdout, "%s: %s; the hub has no version of the cluster to compare with\n", name, p.Declared)
		}
	}
	switch wrong, repaired, err := otherRoles(ctx, c, clusterID, d); {
	case err != nil:
		// The versions' and files' verdicts stand; a machine of another
		// role is then not ruled out.
		fmt.Fprintf(stdout, "Machines: not compared: %v\n", err)
		if detailed {
			code = 1
		}
	default:
		for _, l := range wrong {
			fmt.Fprintf(stdout, "Machines: %s\n", l)
			code = 1
		}
		for _, l := range repaired {
			fmt.Fprintf(stdout, "Machines: %s\n", l)
			changes = true
		}
	}
	var ch *client.DescriptionCheck
	if err = errValues; values == "" {
		ch, err = hubCheck(ctx, c, clusterID, u)
	}
	switch {
	case errors.Is(err, errNoCheck), errors.Is(err, errValues):
		_, _ = stderr.Write(advice.Bytes())
		fmt.Fprintf(stdout, "Not checked by minosd: %v.\n", err)
	case err != nil:
		// A plan that could not be checked is not a green one.
		return fail(1, fmt.Errorf("not checked: %w", err))
	default:
		if len(ch.Problems) > 0 {
			fmt.Fprintln(stdout)
		}
		errs := sayCheck(stdout, ch, d)
		sayApplicable(stdout, ch, errs, d)
		if errs > 0 {
			code = 1
		}
	}
	if code == 0 && changes && detailed {
		code = 2
	}
	return code
}

// sayConfiguration says what a push would change of the hub's description
// kept (nil: it has none), and whether anything would.
func sayConfiguration(w io.Writer, u describe.Upload, kept *client.ClusterDescription, d *describe.Description) bool {
	files := fileChanges(u, kept)
	if len(files) == 0 {
		fmt.Fprintf(w, "Configuration: as the hub keeps it, version %d\n", kept.Version)
		return false
	}
	if kept == nil {
		fmt.Fprintf(w, "Configuration: %s\n", files[0])
		return true
	}
	was, err := describe.ParseUpload(keptUpload(kept))
	if err != nil {
		// Kept by an older hub in a form no longer read here.
		fmt.Fprintf(w, "Configuration: the fields are not compared, the hub's version %d is in a form this minosctl does not read; files: %s\n", kept.Version, strings.Join(files, ", "))
		return true
	}
	if !sayFields(w, was, d) {
		fmt.Fprintf(w, "Configuration: no field of a machine changes; files: %s\n", strings.Join(files, ", "))
	}
	return true
}

// kindName is a version's kind as a person writes it.
func kindName(kind string) string {
	if kind == "" {
		return kind
	}
	return strings.ToUpper(kind[:1]) + kind[1:]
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

// otherRoles judges the machines the hub's read of the description says
// its agent found of the other role than the kept description gives,
// against the file: a machine the file still gives the wrong role is
// wrong (its layers reach no machine, and the hub refuses every apply
// request of the cluster); one the file gives its real role, or no longer
// lists, is repaired by the push. The file's machine is the one with the
// same keys, else the one of the same name. The read is the description's, which a token limited to the
// description may make; a cluster without a description has none.
func otherRoles(ctx context.Context, c *client.ClientWithResponses, clusterID string, d *describe.Description) (wrong, repaired []string, err error) {
	r, err := c.GetClusterDescriptionWithResponse(ctx, clusterID)
	if err != nil {
		return nil, nil, fmt.Errorf("could not ask the hub: %v", unwrapURLError(err))
	}
	if e := refusedCredential(r.StatusCode()); e != nil {
		return nil, nil, e
	}
	switch {
	case r.StatusCode() == http.StatusNotFound:
		return nil, nil, nil
	case r.StatusCode() != http.StatusOK || r.JSON200 == nil:
		return nil, nil, fmt.Errorf("the hub answered %d to the read of the description", r.StatusCode())
	case r.JSON200.RoleMismatches == nil:
		// A hub that does not say roles holds no layer to one.
		return nil, nil, nil
	}
	for _, m := range *r.JSON200.RoleMismatches {
		keys := keysOf(m.Match)
		described, is := roleWords(string(m.Described))
		fm, inFile := fileMachine(d, keys)
		if !inFile && m.Name != "" {
			// Kept under its name with other keys: still the machine.
			fm, inFile = namedMachine(d, m.Name)
		}
		switch {
		case !inFile:
			name := printable(m.Name)
			if m.Name == "" {
				name = "the machine with " + keysWords(keys)
			}
			repaired = append(repaired, fmt.Sprintf("%s is %s and the hub's description says %s; this file no longer lists it: the push removes its layers", name, is, described))
		case fm.Role == string(m.Actual):
			repaired = append(repaired, fmt.Sprintf("%s is %s and the hub's description says %s; this file gives it role: %s: the push repairs it", printable(fm.Name), is, described, fm.Role))
		default:
			wrong = append(wrong, fmt.Sprintf("%s is described as %s and is %s: its layers reach no machine, and the hub refuses every apply request of the cluster; give it role: %s", printable(fm.Name), described, is, string(m.Actual)))
		}
	}
	return wrong, repaired, nil
}

// keysOf is the keys of an API match.
func keysOf(m client.IntentLayerMatch) machinekeys.Keys {
	return machinekeys.Keys{Hostname: deref(m.Hostname), Address: deref(m.Address), MAC: deref(m.Mac), Serial: deref(m.Serial)}
}

// fileMachine is the machine of d with keys, in the form the hub keeps
// keys.
func fileMachine(d *describe.Description, keys machinekeys.Keys) (describe.Machine, bool) {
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
			return dm, true
		}
	}
	return describe.Machine{}, false
}

// namedMachine is the machine of d named name.
func namedMachine(d *describe.Description, name string) (describe.Machine, bool) {
	for _, dm := range d.Machines {
		if dm.Name == name {
			return dm, true
		}
	}
	return describe.Machine{}, false
}

// keysWords are keys as the plan says them.
func keysWords(keys machinekeys.Keys) string {
	var parts []string
	for _, f := range []struct{ n, v string }{{"hostname", keys.Hostname}, {"address", keys.Address}, {"mac", keys.MAC}, {"serial", keys.Serial}} {
		if f.v != "" {
			parts = append(parts, f.n+"="+f.v)
		}
	}
	return printable(strings.Join(parts, ", "))
}

// roleWords are a role and the other one, each with its article.
func roleWords(role string) (described, is string) {
	if role == describe.RoleControlPlane {
		return "a control plane", "a worker"
	}
	return "a worker", "a control plane"
}
