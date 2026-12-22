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

const leadAbout = `minosctl lead says who leads a cluster's configuration, and changes it.

  minosctl lead show --cluster-id ID
        who leads: the hub, or an external writer (its source and token),
        and the writer's last version that differed, if any
  minosctl lead external --cluster-id ID --source LABEL --writer-id TOKEN-ID
        move the lead to an external writer: a token created with
        minosctl token create --limit description. The lead stays pending
        until that token pushes a description equal to the hub's
  minosctl lead take --cluster-id ID --etag ETAG
        take the version the writer sent that differed, as lead show
        listed it with that etag; the writer's next push of it then moves
        the lead
  minosctl lead hub --cluster-id ID
        take the lead back to the hub; the writer's token is deleted

Only a person who signed in changes the lead (minosctl login), never
another token. Each command takes the hub flags (default: the login of
minosctl login).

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
	fmt.Fprintf(stderr, "minosctl lead: unknown command %q\n\n%s\n", args[0], leadAbout)
	return 2
}

func runLeadCommand(ctx context.Context, cmd string, args []string, stdout, stderr io.Writer) int {
	fs := newFlagSet("lead "+cmd, "minosctl lead "+cmd+": see minosctl lead --help.", stderr)
	var hub hubFlags
	var clusterID, source, writerID, etag string
	hub.register(fs)
	fs.StringVar(&clusterID, "cluster-id", "", "the cluster `ID`")
	if cmd == "external" {
		fs.StringVar(&source, "source", "", "a `label` of where the writer keeps the configuration, such as \"git: org/repo\"; every viewer of the cluster reads it, so no credential")
		fs.StringVar(&writerID, "writer-id", "", "the `id` of the writer's token")
	}
	if cmd == "take" {
		fs.StringVar(&etag, "etag", "", "the `etag` lead show printed with the offer you take")
	}
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	fail := commandFail("lead "+cmd, stderr)
	switch {
	case fs.NArg() != 0:
		return fail(2, fmt.Errorf("unexpected argument %q", fs.Arg(0)))
	case clusterID == "":
		return fail(2, errors.New("--cluster-id is required"))
	case cmd == "external" && (source == "" || writerID == ""):
		return fail(2, errors.New("--source and --writer-id are required"))
	case cmd == "take" && etag == "":
		return fail(2, errors.New("--etag is required: the one lead show printed with the offer, so that what you take is what you read"))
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
			return fail(1, errors.New("the hub leads this cluster: there is no writer's version to take"))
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
			return fail(1, errors.New("the hub answered 200 with no lead in it: run lead show to see whether it changed"))
		}
		printLead(stdout, *r.JSON200)
		return 0
	case http.StatusForbidden:
		return fail(1, fmt.Errorf("the hub refused (403)%s; the lead is changed by an operator of the cluster signed in as themselves (minosctl login), not by another token", problemDetail(r.Body)))
	case http.StatusPreconditionFailed:
		if cmd == "take" {
			return fail(1, errors.New("the lead changed since that etag: the writer sent another version, or someone changed the lead. Run lead show and read the offer again"))
		}
		return fail(1, errors.New("the lead changed while this command ran: run it again"))
	}
	return fail(1, fmt.Errorf("the hub refused it (%d)%s", r.StatusCode(), problemDetail(r.Body)))
}

// printLead writes a lead as lines a person reads.
func printLead(w io.Writer, l client.ClusterLead) {
	if l.By == client.LeadByHub {
		fmt.Fprintln(w, "Led by: this hub")
	} else {
		fmt.Fprintf(w, "Led by: %s (%s)\n", printable(deref(l.Source)), l.State)
		live := "live"
		if l.WriterLive != nil && !*l.WriterLive {
			live = "gone: take the lead back to the hub"
		}
		fmt.Fprintf(w, "Writer: token %s, %s\n", printable(deref(l.WriterId)), live)
		if l.State == client.LeadPending && l.Offer == nil {
			fmt.Fprintln(w, "Waiting for the writer's first version equal to the hub's.")
		}
	}
	if o := l.Offer; o != nil {
		taken := "not taken"
		if o.Taken {
			taken = "taken: its next push moves the lead"
		}
		fmt.Fprintf(w, "The writer's last version differed (%s, %d differences, %s):\n", o.At.UTC().Format(time.RFC3339), o.Count, taken)
		for _, d := range o.Differences {
			fmt.Fprintf(w, "  - %s\n", printable(d))
		}
		if len(o.Differences) == 0 {
			fmt.Fprintln(w, "  (operators of the cluster read the differences)")
		}
	}
	fmt.Fprintf(w, "Etag: %s\n", l.Etag)
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}
