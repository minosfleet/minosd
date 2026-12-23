package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/minosfleet/minosd/internal/api/client"
)

const tokenAbout = `minosctl token manages the tokens a hub issued: for Terraform, CI or
scripts. It is a client of the hub's Tokens API and can do nothing that API
cannot.

  minosctl token list                  the tokens you may manage, without their values
  minosctl token create --description D --role viewer|operator|admin
        [--cluster-id ID ...] [--expires-in DURATION] [--secret-file FILE]
        [--limit description]          issue a token; its value is shown once
  minosctl token revoke ID             revoke a token

A token is created only by a person: in the browser, or with the token of
minosctl login, not with another token. It never grants more than its
creator holds. The value of a new token is printed once, on standard output,
or written only to --secret-file (a new file, mode 0600) when that is given;
it is never saved anywhere else and never printed in an error.

Each command takes the hub flags below (default: the login of minosctl
login).

Exit codes: 0 done; 1 refused or failed; 2 wrong usage.`

// tokenTimeout bounds each command.
const tokenTimeout = 30 * time.Second

func runToken(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, tokenAbout)
		return 2
	}
	switch args[0] {
	case "list":
		return runTokenList(ctx, args[1:], stdout, stderr)
	case "create":
		return runTokenCreate(ctx, args[1:], stdout, stderr)
	case "revoke":
		return runTokenRevoke(ctx, args[1:], stdout, stderr)
	case "-h", "--help", "help":
		fmt.Fprintln(stdout, tokenAbout)
		return 0
	}
	fmt.Fprintf(stderr, "minosctl token: unknown command %q\n\n%s\n", args[0], tokenAbout)
	return 2
}

// parseTokenFlags parses the flags of a token command; done is set when it is to
// exit with code.
func parseTokenFlags(fs *flag.FlagSet, args []string) (code int, done bool) {
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0, true
		}
		return 2, true
	}
	return 0, false
}

func runTokenList(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := newFlagSet("token list", "minosctl token list prints the tokens you may manage, without their values.", stderr)
	var hub hubFlags
	var output string
	hub.register(fs)
	fs.StringVar(&output, "output", "text", "`format`: text or json (the API's items)")
	if code, done := parseTokenFlags(fs, args); done {
		return code
	}
	fail := commandFail("token list", stderr)
	if fs.NArg() != 0 {
		return fail(2, fmt.Errorf("unexpected argument %q", fs.Arg(0)))
	}
	if output != "text" && output != "json" {
		return fail(2, fmt.Errorf("--output is text or json, not %q", output))
	}
	c, base, err := hub.apiClient()
	if err != nil {
		return fail(exitOf(err), err)
	}
	ctx, cancel := context.WithTimeout(ctx, tokenTimeout)
	defer cancel()
	var all []client.Token
	params := &client.ListTokensParams{PageSize: ptrTo(int32(200))}
	for page := 0; ; page++ {
		if page == 100 {
			return fail(1, errors.New("the hub keeps giving pages: stopped after 100"))
		}
		resp, err := c.ListTokensWithResponse(ctx, params)
		if err != nil {
			return fail(1, fmt.Errorf("could not ask the hub at %s: %v", base, unwrapURLError(err)))
		}
		if e := refusedCredential(resp.StatusCode()); e != nil {
			return fail(1, e)
		}
		if resp.StatusCode() != http.StatusOK || resp.JSON200 == nil {
			return fail(1, fmt.Errorf("the hub answered %d%s", resp.StatusCode(), problemDetail(resp.Body)))
		}
		all = append(all, resp.JSON200.Items...)
		if resp.JSON200.NextCursor == nil {
			break
		}
		params.Cursor = resp.JSON200.NextCursor
	}
	if output == "json" {
		if all == nil {
			all = []client.Token{}
		}
		raw, err := json.MarshalIndent(all, "", "  ")
		if err != nil {
			return fail(1, err)
		}
		fmt.Fprintln(stdout, escapeC1(string(raw)))
		return 0
	}
	tw := tabwriter.NewWriter(stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "ID\tKIND\tROLE\tSCOPE\tEXPIRES\tLAST USED\tDESCRIPTION")
	for _, t := range all {
		scope := "every cluster"
		if t.Scope == client.ScopeClusters {
			scope = strings.Join(t.ClusterIds, ",")
		}
		if t.Limit != nil {
			scope += " (" + string(*t.Limit) + " only)"
		}
		used := "never"
		if t.LastUsedAt != nil {
			used = t.LastUsedAt.UTC().Format(time.RFC3339)
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%s\n", printable(t.Id), printable(string(t.Kind)), printable(string(t.Role)), printable(scope),
			t.ExpiresAt.UTC().Format(time.RFC3339), used, printable(t.Description))
	}
	_ = tw.Flush()
	return 0
}

// clusterIDs is a repeated --cluster-id.
type clusterIDs []string

func (c *clusterIDs) String() string     { return strings.Join(*c, ",") }
func (c *clusterIDs) Set(v string) error { *c = append(*c, v); return nil }

func runTokenCreate(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := newFlagSet("token create", "minosctl token create issues a token. Its value is shown once.", stderr)
	var hub hubFlags
	var description, role, secretFile, limit string
	var clusters clusterIDs
	var expiresIn time.Duration
	hub.register(fs)
	fs.StringVar(&description, "description", "", "what the token is for (required)")
	fs.StringVar(&role, "role", "", "`role`: viewer, operator or admin (required)")
	fs.Var(&clusters, "cluster-id", "a cluster the token covers; repeat it for more (default: every cluster)")
	fs.DurationVar(&expiresIn, "expires-in", 30*24*time.Hour, "how long the token works, at most 366 days (8784h)")
	fs.StringVar(&limit, "limit", "", "`description`: the token may only read the cluster and push its description (an operator token for one cluster)")
	fs.StringVar(&secretFile, "secret-file", "", "write the value to this new `file` (mode 0600) instead of standard output")
	if code, done := parseTokenFlags(fs, args); done {
		return code
	}
	fail := commandFail("token create", stderr)
	if fs.NArg() != 0 {
		return fail(2, fmt.Errorf("unexpected argument %q", fs.Arg(0)))
	}
	if description == "" {
		return fail(2, errors.New("--description is required"))
	}
	r := client.Role(role)
	if r != client.Viewer && r != client.Operator && r != client.Admin {
		return fail(2, errors.New("--role is viewer, operator or admin"))
	}
	if expiresIn <= 0 {
		return fail(2, errors.New("--expires-in must be more than zero"))
	}
	if limit != "" && (limit != string(client.TokenLimitDescription) || r != client.Operator || len(clusters) != 1) {
		return fail(2, errors.New("--limit description is for an operator token of one cluster: --role operator --cluster-id ID"))
	}
	body := client.TokenCreate{Description: description, Role: r, Scope: client.ScopeFleet, ClusterIds: []string{},
		ExpiresAt: time.Now().Add(expiresIn).UTC().Truncate(time.Second)}
	if len(clusters) > 0 {
		body.Scope, body.ClusterIds = client.ScopeClusters, clusters
	}
	if limit != "" {
		l := client.TokenLimit(limit)
		body.Limit = &l
	}
	// The file is made before the token, so that a value is never issued
	// with nowhere to go.
	var out *os.File
	if secretFile != "" {
		f, err := os.OpenFile(secretFile, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err != nil {
			return fail(1, fmt.Errorf("cannot make the new file %s (it must not exist yet)", secretFile))
		}
		out = f
		defer func() {
			if out != nil {
				_ = out.Close()
				_ = os.Remove(secretFile)
			}
		}()
	}
	c, base, err := hub.apiClient()
	if err != nil {
		return fail(exitOf(err), err)
	}
	ctx, cancel := context.WithTimeout(ctx, tokenTimeout)
	defer cancel()
	resp, err := c.CreateTokenWithResponse(ctx, nil, body)
	if err != nil {
		return fail(1, fmt.Errorf("could not ask the hub at %s: %v; if the token was issued, find it with minosctl token list and revoke it", base, unwrapURLError(err)))
	}
	if e := refusedCredential(resp.StatusCode()); e != nil {
		return fail(1, e)
	}
	if resp.StatusCode() == http.StatusForbidden {
		return fail(1, fmt.Errorf("the hub refused (403)%s; a token is created only by a person (a browser session or minosctl login), with no more than they hold", problemDetail(resp.Body)))
	}
	if resp.StatusCode() != http.StatusCreated || resp.JSON201 == nil || resp.JSON201.Secret == "" {
		return fail(1, fmt.Errorf("the hub answered %d%s", resp.StatusCode(), problemDetail(resp.Body)))
	}
	t := resp.JSON201
	if out != nil {
		_, werr := out.WriteString(t.Secret + "\n")
		cerr := out.Close()
		if werr != nil || cerr != nil {
			return fail(1, fmt.Errorf("token %s was issued but %s could not be written; revoke it with minosctl token revoke %s", t.Id, secretFile, t.Id))
		}
		out = nil
		fmt.Fprintf(stderr, "Token %s issued, valid until %s; its value is in %s.\n", t.Id, t.ExpiresAt.UTC().Format(time.RFC3339), secretFile)
		return 0
	}
	fmt.Fprintf(stderr, "Token %s issued, valid until %s. Its value follows; it is not shown again:\n", t.Id, t.ExpiresAt.UTC().Format(time.RFC3339))
	if _, err := fmt.Fprintln(stdout, t.Secret); err != nil {
		return fail(1, fmt.Errorf("token %s was issued but its value could not be written (%v); revoke it with minosctl token revoke %s", t.Id, err, t.Id))
	}
	return 0
}

func runTokenRevoke(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := newFlagSet("token revoke", "minosctl token revoke ID revokes a token: it stops working at once.", stderr)
	var hub hubFlags
	hub.register(fs)
	if code, done := parseTokenFlags(fs, args); done {
		return code
	}
	fail := commandFail("token revoke", stderr)
	id := fs.Arg(0)
	// The flags may follow the id, as the usage line shows it.
	if fs.NArg() > 1 {
		if code, done := parseTokenFlags(fs, fs.Args()[1:]); done {
			return code
		}
		if fs.NArg() > 0 {
			id = ""
		}
	}
	if id == "" {
		return fail(2, errors.New("name one token: minosctl token revoke ID"))
	}
	// An id, never a token's value: a value given here by mistake would be
	// sent in the URL and could land in a log.
	if strings.HasPrefix(id, "minosd_") || len(id) > 64 {
		return fail(2, errors.New("that is not a token id (tk-...); a token's value is never sent as an id"))
	}
	c, base, err := hub.apiClient()
	if err != nil {
		return fail(exitOf(err), err)
	}
	ctx, cancel := context.WithTimeout(ctx, tokenTimeout)
	defer cancel()
	resp, err := c.DeleteTokenWithResponse(ctx, id)
	if err != nil {
		return fail(1, fmt.Errorf("could not ask the hub at %s: %v", base, unwrapURLError(err)))
	}
	if e := refusedCredential(resp.StatusCode()); e != nil {
		return fail(1, e)
	}
	switch resp.StatusCode() {
	case http.StatusNoContent:
		fmt.Fprintf(stdout, "Token %s revoked.\n", printable(id))
		return 0
	case http.StatusNotFound:
		return fail(1, fmt.Errorf("no token %s that you may manage (404)", printable(id)))
	}
	return fail(1, fmt.Errorf("the hub answered %d%s", resp.StatusCode(), problemDetail(resp.Body)))
}

func ptrTo[T any](v T) *T { return &v }
