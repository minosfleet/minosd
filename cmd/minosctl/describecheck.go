package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/minosfleet/minosd/internal/api/client"
	"github.com/minosfleet/minosd/internal/describe"
)

// errNoCheck: the hub is older than the check of a description.
var errNoCheck = errors.New("this hub is older and checks a description only when it is applied")

// errValues: a hub reads a description's files alone.
var errValues = errors.New("a hub takes no --values, so this description cannot be pushed as it is")

// hubCheck asks the hub whether every described machine can be given the
// description's settings. Nothing is saved.
func hubCheck(ctx context.Context, c *client.ClientWithResponses, clusterID string, u describe.Upload) (*client.DescriptionCheck, error) {
	r, err := c.CheckClusterDescriptionWithResponse(ctx, clusterID, writeOf(u))
	if err != nil {
		return nil, fmt.Errorf("could not ask the hub: %v", unwrapURLError(err))
	}
	// A 503 is the check that did not end, or a token the hub could not
	// check: its own words say which.
	if p := r.ApplicationproblemJSON503; p != nil && p.Detail != nil {
		return nil, fmt.Errorf("the hub: %s", printable(*p.Detail))
	}
	if e := refusedCredential(r.StatusCode()); e != nil {
		return nil, e
	}
	switch r.StatusCode() {
	case http.StatusOK:
		if r.JSON200 != nil {
			return r.JSON200, nil
		}
	case http.StatusNotFound, http.StatusMethodNotAllowed:
		// The callers have read the cluster: what is not found is the check.
		return nil, errNoCheck
	case http.StatusForbidden:
		return nil, errors.New("you may not ask the hub to check this cluster's description (403)")
	case http.StatusUnprocessableEntity:
		if p := r.ApplicationproblemJSON422; p != nil && p.Problems != nil {
			return nil, fmt.Errorf("the hub refuses the description:\n%s", problemLines(*p.Problems))
		}
	}
	return nil, fmt.Errorf("the hub answered %d to the check", r.StatusCode())
}

// problemLines are the problems a save is refused with, a line each.
func problemLines(ps []client.DescriptionProblemPart) string {
	var b strings.Builder
	for i, p := range ps {
		if i > 0 {
			b.WriteByte('\n')
		}
		b.WriteString("  ")
		if p.Where != nil {
			b.WriteString(printable(*p.Where) + ": ")
		}
		b.WriteString(printable(p.What))
	}
	return b.String()
}

// sayCheck writes what the hub's check found, and says how many of it are
// errors: with one, the version cannot be applied.
func sayCheck(w io.Writer, ch *client.DescriptionCheck, d *describe.Description) (errs int) {
	for _, p := range ch.Problems {
		if p.Severity == client.IntentValidationError {
			errs++
		}
		at := printable(p.File)
		if p.Line != nil {
			at += fmt.Sprintf(":%d", *p.Line)
		}
		if f := fieldName(deref(p.Document), deref(p.Path)); f != "" {
			at += "  " + f
		}
		fmt.Fprintf(w, "%s %s\n", printable(string(p.Severity)), at)
		text := onMachines(p.Machines, d) + ": " + printable(p.Message)
		if p.Hint != nil {
			text = strings.TrimSuffix(text, ".") + ". " + printable(*p.Hint)
		}
		for _, l := range wrapped(text, 74) {
			fmt.Fprintf(w, "      %s\n", l)
		}
	}
	if len(ch.Problems) > 0 {
		fmt.Fprintln(w)
	}
	return errs
}

// sayApplicable ends a plan: whether the version can be applied, and what
// the check could not see.
func sayApplicable(w io.Writer, ch *client.DescriptionCheck, errs int, d *describe.Description) {
	switch {
	case errs == 1:
		fmt.Fprintln(w, "1 error: this version can't be applied.")
	case errs > 1:
		fmt.Fprintf(w, "%d errors: this version can't be applied.\n", errs)
	case len(d.Machines) == 0:
		fmt.Fprintln(w, "Checked by minosd: the description lists no machine to check it for.")
	case len(ch.Unchecked) == len(d.Machines):
		fmt.Fprintln(w, "Not checked by minosd: it does not check the Talos version of these machines.")
	default:
		fmt.Fprintln(w, "Checked by minosd: this version can be applied.")
	}
	if errs == 0 && len(ch.Unchecked) > 0 && len(ch.Unchecked) < len(d.Machines) {
		fmt.Fprintf(w, "  %s: not checked, this hub does not know the Talos version.\n", onMachines(ch.Unchecked, d))
	}
	if len(ch.Unseen) > 0 {
		fmt.Fprintf(w, "  %s: checked without the machine's own documents, which the hub does not know.\n", onMachines(ch.Unseen, d))
	}
}

// sayFields writes the fields the file sets otherwise than the hub's
// description, by layer file. some is false when no field changes.
func sayFields(w io.Writer, kept, d *describe.Description) (some bool) {
	fields, changed, gone := describe.Changes(kept, d)
	if len(fields) == 0 && len(gone) == 0 {
		return false
	}
	if len(fields) > 0 {
		verb := "change"
		if len(fields) == 1 {
			verb = "changes"
		}
		fmt.Fprintf(w, "Configuration: %s %s on %s\n", counted(len(fields), "field"), verb, counted(len(changed), "machine"))
	} else {
		fmt.Fprintln(w, "Configuration: no field changes on the machines listed")
	}
	// Columns are as wide as their file's widest name and value, to a bound.
	for i := 0; i < len(fields); {
		n := i
		names, values := 0, 0
		for ; n < len(fields) && fields[n].File == fields[i].File; n++ {
			names = max(names, min(len(fieldName(fields[n].Document, fields[n].Path)), 64))
			values = max(values, min(len(changeOf(fields[n])), 32))
		}
		fmt.Fprintf(w, "\n  %s\n", printable(fields[i].File))
		for _, f := range fields[i:n] {
			sign := "~"
			switch {
			case f.Was == "":
				sign = "+"
			case f.Is == "":
				sign = "-"
			}
			fmt.Fprintf(w, "  %s %-*s   %-*s   %s\n", sign, names, fieldName(f.Document, f.Path), values, changeOf(f), onMachines(f.Machines, d))
		}
		i = n
	}
	if len(gone) > 0 {
		fmt.Fprintf(w, "\n  no longer listed: %s\n", printable(strings.Join(gone, ", ")))
	}
	fmt.Fprintln(w)
	return true
}

// changeOf is a field's value, or its old and new one.
func changeOf(f describe.FieldChange) string {
	switch {
	case f.Was == "":
		return printable(f.Is)
	case f.Is == "":
		return printable(f.Was)
	case f.Was == f.Is:
		// Neither value is shown.
		return "changed " + describe.NotShown
	}
	return printable(f.Was + " -> " + f.Is)
}

// fieldName is a field as a person looks for it: the machine
// configuration's own fields by their path, another document's after its
// kind and name.
func fieldName(document, path string) string {
	if document == "v1alpha1" {
		document = ""
	}
	return printable(strings.TrimSpace(document + " " + path))
}

// onMachines names machines of a description, all of them by their number
// and the first few of many.
func onMachines(names []string, d *describe.Description) string {
	const most = 6
	switch {
	case len(names) > 1 && len(names) == len(d.Machines):
		return fmt.Sprintf("all %d machines", len(names))
	case len(names) > most:
		return printable(strings.Join(names[:most-1], ", ")) + fmt.Sprintf(" and %d more", len(names)-most+1)
	}
	return printable(strings.Join(names, ", "))
}

func counted(n int, what string) string {
	if n == 1 {
		return "1 " + what
	}
	return fmt.Sprintf("%d %ss", n, what)
}

// wrapped breaks a text at spaces into lines of about width.
func wrapped(text string, width int) (out []string) {
	line := ""
	for _, w := range strings.Fields(text) {
		if line != "" && len(line)+1+len(w) > width {
			out, line = append(out, line), ""
		}
		line = strings.TrimSpace(line + " " + w)
	}
	return append(out, line)
}

// keptUpload is the hub's description as files.
func keptUpload(k *client.ClusterDescription) describe.Upload {
	u := describe.Upload{File: k.File}
	for _, f := range k.Files {
		u.Files = append(u.Files, describe.UploadFile{Path: f.Path, Text: deref(f.Text)})
	}
	return u
}
