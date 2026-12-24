package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/minosfleet/minosd/internal/api/client"
)

const leadAbout = `minosctl config source shows where a cluster's configuration is managed, and
changes it.

  minosctl config source show --cluster-id ID
        where it is managed: in minosd, or in Git (its label and the CI
        token), and the last version from Git that differed, if any
  minosctl config source external --cluster-id ID --source LABEL --writer-id TOKEN-ID
        manage it from Git: a CI token created with
        minosctl token create --limit description becomes the only one
        that saves it, once it pushed files equal to the configuration in
        minosd
  minosctl config source take --cluster-id ID --etag ETAG
        accept the version from Git that differed, as config source show
        listed it with that etag; the next push of it then takes effect
  minosctl config source hub --cluster-id ID
        stop managing from Git; the CI token is deleted

Only a person who signed in changes it (minosctl login), never another
token. Each command takes the hub flags (default: the login of minosctl
login).

Exit codes: 0 done; 1 refused or failed; 2 wrong usage.`

// leadTimeout bounds each command.
const leadTimeout = 30 * time.Second

func runLead(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, leadAbout)
		return 2
	}
	switch args[0] {
	case "show", "external", "take", "hub":
		return runLeadCommand(ctx, args[0], args[1:], stdout, stderr)
	case "-h", "--help", "help":
		fmt.Fprintln(stdout, leadAbout)
		return 0
	}
	fmt.Fprintf(stderr, "minosctl config source: unknown command %q\n\n%s\n", args[0], leadAbout)
	return 2
}

func runLeadCommand(ctx context.Context, cmd string, args []string, stdout, stderr io.Writer) int {
	fs := newFlagSet("config source "+cmd, "minosctl config source "+cmd+": see minosctl config source --help.", stderr)
	var hub hubFlags
	var clusterID, source, writerID, etag string
	hub.register(fs)
	fs.StringVar(&clusterID, "cluster-id", "", "the cluster `ID`")
	if cmd == "external" {
		fs.StringVar(&source, "source", "", "a `label` of where the configuration is kept, such as \"git: org/repo\"; every viewer of the cluster reads it, so no credential")
		fs.StringVar(&writerID, "writer-id", "", "the `id` of the CI token")
	}
	if cmd == "take" {
		fs.StringVar(&etag, "etag", "", "the `etag` config source show printed with the version you accept")
	}
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	fail := commandFail("config source "+cmd, stderr)
	switch {
	case fs.NArg() != 0:
		return fail(2, fmt.Errorf("unexpected argument %q", fs.Arg(0)))
	case clusterID == "":
		return fail(2, errors.New("--cluster-id is required"))
	case cmd == "external" && (source == "" || writerID == ""):
		return fail(2, errors.New("--source and --writer-id are required"))
	case cmd == "take" && etag == "":
		return fail(2, errors.New("--etag is required: the one config source show printed with the version, so that what you accept is what you read"))
	}
	c, base, err := hub.apiClient()
	if err != nil {
		return fail(exitOf(err), err)
	}
	ctx, cancel := context.WithTimeout(ctx, leadTimeout)
	defer cancel()
	cur, err := c.GetClusterLeadWithResponse(ctx, clusterID)
	if err != nil {
		return fail(1, fmt.Errorf("could not ask the hub at %s: %v", base, unwrapURLError(err)))
	}
	if e := refusedCredential(cur.StatusCode()); e != nil {
		return fail(1, e)
	}
	switch {
	case cur.StatusCode() == http.StatusNotFound:
		return fail(1, fmt.Errorf("the hub at %s has no cluster %s", base, clusterID))
	case cur.StatusCode() == http.StatusForbidden:
		return fail(1, errors.New("you may not read this cluster (403)"))
	case cur.JSON200 == nil:
		return fail(1, fmt.Errorf("the hub answered %d%s", cur.StatusCode(), problemDetail(cur.Body)))
	}
	l := *cur.JSON200
	var body client.ClusterLeadReplace
	takeOffer := true
	switch cmd {
	case "show":
		printLead(stdout, l)
		return 0
	case "external":
		body = client.ClusterLeadReplace{By: client.LeadByExternal, Source: &source, WriterId: &writerID}
		etag = l.Etag
	case "take":
		if l.By != client.LeadByExternal || l.Source == nil || l.WriterId == nil {
			return fail(1, errors.New("the configuration is managed in minosd: there is no version from Git to accept"))
		}
		body = client.ClusterLeadReplace{By: l.By, Source: l.Source, WriterId: l.WriterId, TakeOffer: &takeOffer}
	case "hub":
		body = client.ClusterLeadReplace{By: client.LeadByHub}
		etag = l.Etag
	}
	r, err := c.ReplaceClusterLeadWithResponse(ctx, clusterID, &client.ReplaceClusterLeadParams{IfMatch: `"` + strings.Trim(etag, `"`) + `"`}, body)
	if err != nil {
		return fail(1, fmt.Errorf("could not ask the hub at %s: %v", base, unwrapURLError(err)))
	}
	if e := refusedCredential(r.StatusCode()); e != nil {
		return fail(1, e)
	}
	switch r.StatusCode() {
	case http.StatusOK:
		if r.JSON200 == nil {
			return fail(1, errors.New("the hub answered 200 without a source in it: run config source show to see whether it changed"))
		}
		printLead(stdout, *r.JSON200)
		return 0
	case http.StatusForbidden:
		return fail(1, fmt.Errorf("the hub refused (403)%s; only an operator of the cluster signed in as themselves (minosctl login) changes it, not another token", problemDetail(r.Body)))
	case http.StatusPreconditionFailed:
		if cmd == "take" {
			return fail(1, errors.New("it changed since that etag: Git sent another version, or someone changed the source. Run config source show and read the differences again"))
		}
		return fail(1, errors.New("it changed while this command ran: run it again"))
	}
	return fail(1, fmt.Errorf("the hub refused it (%d)%s", r.StatusCode(), problemDetail(r.Body)))
}

// printLead writes a lead as lines a person reads.
func printLead(w io.Writer, l client.ClusterLead) {
	if l.By == client.LeadByHub {
		fmt.Fprintln(w, "Managed in: minosd")
	} else {
		fmt.Fprintf(w, "Managed in: %s (%s)\n", printable(deref(l.Source)), l.State)
		live := "active"
		if l.WriterLive != nil && !*l.WriterLive {
			live = "deleted or expired: stop managing from Git (config source hub), or set a new token"
		}
		fmt.Fprintf(w, "CI token: %s, %s\n", printable(deref(l.WriterId)), live)
		if l.State == client.LeadPending && l.Offer == nil {
			fmt.Fprintln(w, "Waiting for the first push equal to the configuration in minosd.")
		}
	}
	if o := l.Offer; o != nil {
		taken := "not accepted"
		if o.Taken {
			taken = "accepted: its next push takes effect"
		}
		fmt.Fprintf(w, "The last version from Git differed (%s, %d differences, %s):\n", o.At.UTC().Format(time.RFC3339), o.Count, taken)
		for _, d := range o.Differences {
			fmt.Fprintf(w, "  - %s\n", printable(d))
		}
		if len(o.Differences) == 0 {
			fmt.Fprintln(w, "  (only operators of the cluster see the differences)")
		}
	}
	fmt.Fprintf(w, "Etag: %s\n", l.Etag)
}

func deref[T any](p *T) (v T) {
	if p != nil {
		v = *p
	}
	return v
}
