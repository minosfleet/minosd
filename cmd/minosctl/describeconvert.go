package main

import (
	"context"
	"crypto/rand"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"slices"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"

	"github.com/minosfleet/minosd/internal/api/client"
	"github.com/minosfleet/minosd/internal/describe"
)

// importedEnds is what plan and push say of a description over an imported
// base.
const importedEnds = "warning: base: imported ends in the next release. minosctl describe convert writes the cluster's description over base: generated, to review and push"

// warnImported says importedEnds of a description that needs it.
func warnImported(d *describe.Description, stderr io.Writer) {
	if d.Base == describe.BaseImported {
		fmt.Fprintln(stderr, importedEnds)
	}
}

// convertPoll is how often the import is asked for, and convertWait how
// long: a little over the ten minutes after which the hub itself gives an
// agent that sent nothing up. Variables for tests.
var (
	convertPoll = 2 * time.Second
	convertWait = 11 * time.Minute
)

// runDescribeConvert writes the cluster's description over a generated
// base, from a read of its machines, in a new directory. It sends no
// description: the owner reviews the files and pushes them, over the
// version of the hub's description read before the import.
func runDescribeConvert(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := newFlagSet("describe convert", "minosctl describe convert writes the cluster's description over base: generated, from a read of its machines, to a new directory.", stderr)
	var hub hubFlags
	var clusterID, out, contract string
	hub.register(fs)
	fs.StringVar(&clusterID, "cluster-id", "", "the cluster `ID`")
	fs.StringVar(&out, "out", "", "the new `directory` to write the files to")
	fs.StringVar(&contract, "contract", "", "the Talos `line` whose defaults the settings are a difference from, as 1.13 (default: the one the cluster is closest to)")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	fail := commandFail("describe convert", stderr)
	switch {
	case fs.NArg() != 0:
		return fail(2, fmt.Errorf("unexpected argument %q", fs.Arg(0)))
	case clusterID == "" || out == "":
		return fail(2, errors.New("--cluster-id and --out are required"))
	}
	// The directory is judged before the machines are read for it.
	if err := freshDir(out); err != nil {
		return fail(1, err)
	}
	c, base, err := hub.apiClient()
	if err != nil {
		return fail(exitOf(err), err)
	}
	ctx, cancel := context.WithTimeout(ctx, convertWait)
	defer cancel()
	d, err := hubDescription(ctx, c, clusterID)
	if err != nil {
		return fail(1, fmt.Errorf("%s: %w", base, err))
	}
	if d != nil && baseOf(d) == describe.BaseGenerated {
		return fail(1, fmt.Errorf("the hub's description of the cluster (version %d) is over base: generated already: nothing to convert", d.Version))
	}
	names, differ, err := againstIntent(ctx, c, clusterID)
	if err != nil {
		return fail(1, fmt.Errorf("%s: %w", base, err))
	}
	name := func(id string) string {
		if n := names[id]; n != "" {
			return printable(n)
		}
		return printable(id)
	}
	ci, made, err := readMachines(ctx, c, clusterID, contract, stderr)
	if made != "" {
		// The read is this command's own: the hub need not keep it, nor drop
		// another for it. Also after a stop.
		defer func() {
			ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
			defer cancel()
			if r, err := c.DeleteConfigImportWithResponse(ctx, clusterID, made); err != nil || r.StatusCode() != http.StatusNoContent && r.StatusCode() != http.StatusNotFound {
				fmt.Fprintf(stderr, "the read of the machines (config import %s) stays on the hub, which drops what it holds within an hour\n", printable(made))
			}
		}()
	}
	if err != nil {
		return fail(1, fmt.Errorf("%s: %w", base, err))
	}
	prop, err := settingsProposal(ctx, c, clusterID, ci.Id, name)
	if err != nil {
		return fail(1, err)
	}
	r, err := c.GetConfigImportDescriptionWithResponse(ctx, clusterID, ci.Id)
	if err != nil {
		return fail(1, fmt.Errorf("could not ask the hub at %s: %v", base, unwrapURLError(err)))
	}
	if r.JSON200 == nil {
		return fail(1, hubSaid(r.StatusCode(), r.ApplicationproblemJSON409, "the files"))
	}
	ex := r.JSON200
	// Again: the wait was long enough for files to come.
	if err := freshDir(out); err != nil {
		return fail(1, fmt.Errorf("%w. Nothing is written", err))
	}
	if err := placeFresh(out, ex.Files); err != nil {
		return fail(1, err)
	}
	if d != nil {
		err = writeRecord(out, pulled{Hub: base, ClusterID: clusterID, Version: d.Version, Etag: d.Etag}, ex.Files)
	} else {
		err = writeExported(out, base, clusterID, ex.IntentVersion, ex.Files)
	}
	if err != nil {
		return fail(1, err)
	}

	fmt.Fprintf(stdout, "wrote the description over base: generated, contract %s, %d files, in %s\n", contractOf(prop), len(ex.Files), out)
	// The check is of the whole read: it says nothing of files that lack a part.
	if !ex.Partial {
		if n := prop.Check.Unchanged; n > 0 {
			fmt.Fprintf(stdout, "applied, it changes nothing on %d of the %d machines read\n", n, len(prop.MachineIds))
		}
		for _, m := range prop.Check.Changing {
			fmt.Fprintf(stdout, "%s: applied, it would change %d paths\n", name(m.MachineId), m.Paths)
		}
		for _, id := range prop.Check.NotChecked {
			fmt.Fprintf(stdout, "%s: the hub could not check what applying it would change\n", name(id))
		}
	}
	for _, m := range ci.Machines {
		if !m.Read {
			why := "not read"
			if m.Reason != nil {
				why = string(*m.Reason)
			}
			fmt.Fprintf(stdout, "%s: not in the description, its configuration was not read (%s): once pushed, minosd manages it no longer\n", name(m.MachineId), printable(why))
		}
	}
	// Without an intent nothing was asked of the machines.
	if ex.IntentVersion == nil {
		differ = nil
	}
	for _, l := range differ {
		fmt.Fprintf(stdout, "%s: the files hold what the machine runs, not what was asked of it\n", l)
	}
	push := "minosctl describe push"
	if d == nil && ex.IntentVersion != nil {
		push += " --replace-intent"
	}
	fmt.Fprintf(stdout, "Review the files: groups, variables, comments and layer names of an older description are not carried over. Nothing is saved on the hub until you push them: %s\n", push)
	if ex.Partial {
		var left []string
		for _, o := range ex.Omitted {
			what := printable(o.Detail)
			switch {
			case o.MachineId != nil:
				what = "machine " + name(*o.MachineId) + ": " + what
			case o.LayerId != nil:
				what = "layer " + printable(*o.LayerId) + ": " + what
			}
			left = append(left, what)
		}
		return fail(1, fmt.Errorf("the files are written, but parts are missing. Add them before a push: what the files lack goes back to Talos's defaults, and a machine they do not list is managed no longer\n  %s", strings.Join(left, "\n  ")))
	}
	return 0
}

// freshDir refuses a directory that holds anything but hidden entries, or
// the record of a pull.
func freshDir(dir string) error {
	es, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, e := range es {
		if e.Name() == pulledFile || !describe.Hidden(e.Name()) {
			return fmt.Errorf("%s holds %s: convert into a new directory, so that the files you have stay", dir, printable(e.Name()))
		}
	}
	return nil
}

// baseOf is the base a kept description names; "" when its file is not
// read as one.
func baseOf(d *client.ClusterDescription) string {
	for _, f := range d.Files {
		if f.Path == d.File && f.Text != nil {
			var doc struct {
				Spec struct {
					Base string `yaml:"base"`
				} `yaml:"spec"`
			}
			if yaml.Unmarshal([]byte(*f.Text), &doc) == nil {
				return doc.Spec.Base
			}
		}
	}
	return ""
}

// againstIntent reads how the machines stand against the cluster's intent
// now: every machine's host name by its id, and a line for each machine
// that does not match it, or is not known to.
func againstIntent(ctx context.Context, c *client.ClientWithResponses, clusterID string) (names map[string]string, differ []string, err error) {
	names = map[string]string{}
	var cursor *string
	for {
		r, err := c.ListIntentReportsWithResponse(ctx, clusterID, &client.ListIntentReportsParams{Cursor: cursor})
		if err != nil {
			return nil, nil, fmt.Errorf("could not ask the hub: %v", unwrapURLError(err))
		}
		if r.JSON200 == nil {
			return nil, nil, hubSaid(r.StatusCode(), nil, "the comparison of its machines")
		}
		for _, m := range r.JSON200.Items {
			names[m.MachineId] = m.Hostname
			who := printable(m.Hostname)
			if who == "" {
				who = printable(m.MachineId)
			}
			n := 0
			for _, p := range m.Paths {
				if p.State != client.IntentMatches {
					n++
				}
			}
			switch {
			case m.Comparison != client.Current:
				differ = append(differ, who+": not compared with the cluster's intent")
			case n > 0:
				differ = append(differ, fmt.Sprintf("%s: %d paths differ from the cluster's intent", who, n))
			}
		}
		if cursor = r.JSON200.NextCursor; cursor == nil {
			slices.Sort(differ)
			return names, differ, nil
		}
	}
}

// readMachines asks for a read of the cluster's machines and waits for it.
// made is the import it made, also when the read did not come.
func readMachines(ctx context.Context, c *client.ClientWithResponses, clusterID, contract string, stderr io.Writer) (ci *client.ConfigImport, made string, err error) {
	var body client.ConfigImportCreate
	if contract != "" {
		line := client.TalosLine(strings.TrimPrefix(contract, "v"))
		body.Contract = &line
	}
	key := rand.Text()
	r, err := c.CreateConfigImportWithResponse(ctx, clusterID, &client.CreateConfigImportParams{IdempotencyKey: &key}, body)
	if err != nil {
		return nil, "", fmt.Errorf("could not ask the hub: %v", unwrapURLError(err))
	}
	if r.JSON201 == nil {
		if p := r.ApplicationproblemJSON422; p != nil && p.Detail != nil {
			return nil, "", fmt.Errorf("the hub refused to read the machines: %s", printable(*p.Detail))
		}
		return nil, "", hubSaid(r.StatusCode(), nil, "a read of its machines")
	}
	ci = r.JSON201
	made = ci.Id
	fmt.Fprintln(stderr, "the cluster's agent is asked to read its machines; waiting")
	for ci.State == client.ConfigImportStatePending || ci.State == client.ConfigImportStateReading {
		select {
		case <-ctx.Done():
			return nil, made, errors.New("the cluster's agent has not sent its read: is it connected? Nothing is written; try again")
		case <-time.After(convertPoll):
		}
		r, err := c.GetConfigImportWithResponse(ctx, clusterID, ci.Id)
		switch {
		case err != nil:
			return nil, made, fmt.Errorf("could not ask the hub: %v", unwrapURLError(err))
		case r.JSON200 == nil:
			return nil, made, hubSaid(r.StatusCode(), nil, "the read of its machines")
		}
		ci = r.JSON200
	}
	if ci.State != client.ConfigImportStateReady {
		why := string(ci.State)
		if ci.Failure != nil {
			why = string(*ci.Failure)
		}
		if ci.Failure != nil && *ci.Failure == client.ConfigImportFailureImportForbidden {
			why += ": its owner forbids config imports in the cluster"
		}
		return nil, made, fmt.Errorf("the machines were not read (%s): nothing is written", printable(why))
	}
	return ci, made, nil
}

// settingsProposal reads what the import proposes as settings; an error
// names each machine that has none, and why.
func settingsProposal(ctx context.Context, c *client.ClientWithResponses, clusterID, id string, name func(string) string) (*client.ConfigImportProposal, error) {
	form := client.IntentFormSettings
	r, err := c.GetConfigImportProposalWithResponse(ctx, clusterID, id, &client.GetConfigImportProposalParams{Form: &form})
	if err != nil {
		return nil, fmt.Errorf("could not ask the hub: %v", unwrapURLError(err))
	}
	p := r.JSON200
	if p == nil {
		return nil, hubSaid(r.StatusCode(), r.ApplicationproblemJSON409, "the settings of its machines")
	}
	var why []string
	if s := p.Settings; s == nil {
		why = append(why, "the hub does not know this form: upgrade it")
	} else if s.State != client.ConfigImportSettingsReady {
		for _, m := range orNone(s.Without) {
			word := "its agent sends none: upgrade the agent"
			if m.Reason != nil {
				word = *m.Reason
			}
			why = append(why, name(m.MachineId)+": "+printable(word))
		}
		if cs := orNone(s.Contracts); len(cs) > 0 {
			why = append(why, fmt.Sprintf("the machines are closest to different Talos lines (%s): name one with --contract", printable(fmt.Sprint(cs))))
		}
		if len(why) == 0 {
			why = append(why, printable(string(s.State)))
		}
	}
	for _, x := range p.RefusedParts {
		word := string(x.Reason)
		for _, r := range x.Refused {
			word += fmt.Sprintf("; %s (%s)", deref(r.Path), r.Reason)
		}
		why = append(why, "the hub would refuse a part: "+printable(word))
	}
	if len(why) > 0 {
		return nil, fmt.Errorf("the machines give no settings to describe; nothing is written:\n  %s", strings.Join(why, "\n  "))
	}
	return p, nil
}

// orNone is a list an answer may leave out.
func orNone[T any](l *[]T) []T {
	if l == nil {
		return nil
	}
	return *l
}

// contractOf is the Talos line a proposal's settings are a difference from.
func contractOf(p *client.ConfigImportProposal) string {
	if p.Contract == nil {
		return "unknown"
	}
	return printable(string(*p.Contract))
}

// hubSaid is the error of an answer that is not the one asked for.
func hubSaid(status int, conflict *client.ConfigImportProblem, what string) error {
	if e := refusedCredential(status); e != nil {
		return e
	}
	switch {
	case status == http.StatusForbidden:
		return fmt.Errorf("you may not read %s: operators and admins of the cluster may (403)", what)
	case conflict != nil && conflict.Detail != nil:
		return fmt.Errorf("the hub gives no answer for %s: %s", what, printable(*conflict.Detail))
	case status == http.StatusNotFound:
		return fmt.Errorf("the hub does not give %s: no such cluster, or an older hub (404)", what)
	}
	return fmt.Errorf("the hub answered %d for %s", status, what)
}
