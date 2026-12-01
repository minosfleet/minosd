package main

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/minosfleet/minosd/internal/api/client"
)

const whoamiAbout = `minosctl whoami asks a hub who the credential is and what it may do: the
person or the token, the roles it holds on which clusters, and when it stops
working. It changes nothing.

The credential is the token minosctl login saved, or a token the hub issued
read from a file given with --token-file and --hub-url; either file must be
one only you can read (mode 0600 or stricter). Its value is sent to the hub
over TLS and printed nowhere.

Exit codes: 0 answered; 1 refused or failed: the hub did not accept the
credential, could not check it, or could not be reached; 2 wrong usage.

Usage:
  minosctl whoami [--hub-url https://HOST[:PORT] --token-file FILE] [--hub-ca-file FILE] [--output text|json]`

// whoamiTimeout bounds the whole call.
const whoamiTimeout = 30 * time.Second

func runWhoami(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := newFlagSet("whoami", whoamiAbout, stderr)
	var hub hubFlags
	var output string
	hub.register(fs)
	fs.StringVar(&output, "output", "text", "`format` of the answer: text or json (the API's own form)")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	// Every error line passes through printable: it may hold text from the
	// other end (a certificate name, a proxy's answer, the hub's detail).
	fail := commandFail("whoami", stderr)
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
	ctx, cancel := context.WithTimeout(ctx, whoamiTimeout)
	defer cancel()
	resp, err := c.GetMeWithResponse(ctx)
	if err != nil {
		return fail(1, fmt.Errorf("could not ask the hub at %s: %v", base, unwrapURLError(err)))
	}
	switch {
	case resp.StatusCode() == http.StatusOK && resp.JSON200 != nil:
	case resp.StatusCode() == http.StatusOK:
		return fail(1, errors.New("the hub answered 200 with a body that is not the API's answer to who am I"))
	case refusedCredential(resp.StatusCode()) != nil:
		return fail(1, refusedCredential(resp.StatusCode()))
	default:
		return fail(1, fmt.Errorf("the hub answered %d%s", resp.StatusCode(), problemDetail(resp.Body)))
	}
	me := resp.JSON200
	if output == "json" {
		raw, err := json.MarshalIndent(me, "", "  ")
		if err != nil {
			return fail(1, err)
		}
		fmt.Fprintln(stdout, escapeC1(string(raw)))
		return 0
	}
	printCaller(stdout, me)
	return 0
}

// hubBase checks the hub's address: https only, because a token is sent to
// it, and nothing but a scheme, a host and a port.
func hubBase(s string) (string, error) {
	if s == "" {
		return "", errors.New("--hub-url is required")
	}
	u, err := url.Parse(s)
	if err != nil || u.Host == "" {
		return "", errors.New("--hub-url is not an address of the form https://host[:port]")
	}
	if u.Scheme != "https" {
		return "", errors.New("--hub-url must be https: the token is sent to it")
	}
	if u.User != nil || (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" {
		return "", errors.New("--hub-url is https://host[:port], without a user, a path, a query or a fragment")
	}
	return "https://" + u.Host, nil
}

// maxTokenFile is the most a token file may hold, its line end included.
const maxTokenFile = 4096

// readTokenFile reads a token from a file that only its owner can read. The
// value never appears in an error.
func readTokenFile(path string) (string, error) {
	return readValueFile(path, "token", maxTokenFile)
}

// readValueFile reads one value (a token, a link) from a file that only its
// owner can read; one names the value in errors. The value never appears in
// an error.
func readValueFile(path, one string, max int) (string, error) {
	what := one + " file"
	// A FIFO or a device would block the open or never end: only a
	// regular file is opened at all.
	if fi, err := os.Stat(path); err != nil {
		return "", fmt.Errorf("cannot open the %s %s", what, path)
	} else if !fi.Mode().IsRegular() {
		return "", fmt.Errorf("the %s %s is not a regular file", what, path)
	}
	f, err := os.Open(path)
	if err != nil {
		return "", fmt.Errorf("cannot open the %s %s", what, path)
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil || !fi.Mode().IsRegular() {
		return "", fmt.Errorf("the %s %s is not a regular file", what, path)
	}
	if fi.Mode().Perm()&0o077 != 0 {
		return "", fmt.Errorf("the %s %s can be read by others (mode %04o); make it 0600", what, path, fi.Mode().Perm())
	}
	raw, err := io.ReadAll(io.LimitReader(f, int64(max)+1))
	if err != nil {
		return "", fmt.Errorf("cannot read the %s %s", what, path)
	}
	value := strings.TrimSpace(string(raw))
	if value == "" || len(raw) > max || strings.ContainsAny(value, " \t\r\n") {
		return "", fmt.Errorf("the %s %s does not hold one %s", what, path, one)
	}
	return value, nil
}

func hubHTTPClient(caFile string) (*http.Client, error) {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12}
	if caFile != "" {
		pem, err := os.ReadFile(caFile)
		if err != nil {
			return nil, fmt.Errorf("cannot read the CA file %s", caFile)
		}
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(pem) {
			return nil, fmt.Errorf("the CA file %s holds no PEM certificate", caFile)
		}
		tr.TLSClientConfig.RootCAs = pool
	}
	// A redirect would carry the token elsewhere: none is followed.
	return &http.Client{Transport: cappedTransport{tr}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}, nil
}

// maxAnswer is the most of an answer minosctl reads: who am I is a few
// kilobytes even with a thousand clusters in a grant.
const maxAnswer = 1 << 20

// cappedTransport stops reading an answer after maxAnswer bytes, with an
// error, so that a hub, or whatever answers in its place, cannot make
// minosctl hold an endless body in memory.
type cappedTransport struct{ next http.RoundTripper }

func (c cappedTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	resp, err := c.next.RoundTrip(r)
	if err != nil {
		return nil, err
	}
	resp.Body = &cappedBody{rc: resp.Body, left: maxAnswer}
	return resp, nil
}

type cappedBody struct {
	rc   io.ReadCloser
	left int64
}

var errAnswerTooLong = fmt.Errorf("the hub's answer is longer than %d bytes", maxAnswer)

func (b *cappedBody) Read(p []byte) (int, error) {
	if b.left <= 0 {
		// One byte more tells a body of exactly the limit from a longer one.
		var one [1]byte
		n, err := b.rc.Read(one[:])
		if n > 0 {
			return 0, errAnswerTooLong
		}
		if err == nil {
			err = io.ErrNoProgress
		}
		return 0, err
	}
	if int64(len(p)) > b.left {
		p = p[:b.left]
	}
	n, err := b.rc.Read(p)
	b.left -= int64(n)
	return n, err
}

func (b *cappedBody) Close() error { return b.rc.Close() }

// unwrapURLError drops the method and address net/http puts around an error:
// the address is said once by the caller.
func unwrapURLError(err error) error {
	var ue *url.Error
	if errors.As(err, &ue) {
		return ue.Err
	}
	return err
}

// problemDetail returns ": detail" from problem details, cut short, or "".
func problemDetail(body []byte) string {
	var p struct {
		Detail string `json:"detail"`
	}
	if json.Unmarshal(body, &p) != nil || p.Detail == "" {
		return ""
	}
	d := p.Detail
	if len(d) > 200 {
		d = d[:200] + "..."
	}
	return ": " + printable(d)
}

// escapeC1 writes the C1 control characters (U+0080 to U+009F), which JSON
// allows raw in a string and some terminals obey, as \u escapes. They can
// only be inside strings of the JSON, where the escape means the same.
func escapeC1(s string) string {
	var b strings.Builder
	for _, r := range s {
		if r >= 0x80 && r <= 0x9f {
			fmt.Fprintf(&b, "\\u%04x", r)
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

// printable replaces control characters, so that text the hub sends cannot
// move the cursor or recolour the terminal.
func printable(s string) string {
	return strings.Map(func(r rune) rune {
		if r < 0x20 || (r >= 0x7f && r < 0xa0) {
			return ' '
		}
		return r
	}, s)
}

func printCaller(w io.Writer, me *client.Caller) {
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	row := func(k, v string) { fmt.Fprintf(tw, "%s:\t%s\n", k, printable(v)) }
	switch me.Kind {
	case client.CallerKindUser:
		row("Kind", "a signed-in person")
	case client.CallerKindToken:
		row("Kind", "a token the hub issued")
	default:
		row("Kind", string(me.Kind))
	}
	row("User", me.UserId)
	if p := me.Person; p != nil {
		row("Issuer", p.Issuer)
		row("Subject", p.Subject)
		if p.DisplayName != nil {
			row("Name", *p.DisplayName)
		}
		if p.Email != nil {
			row("Email", *p.Email)
		}
		if len(p.Groups) == 0 {
			row("Groups", "(none)")
		} else {
			row("Groups", strings.Join(p.Groups, ", "))
		}
	}
	if t := me.Issued; t != nil {
		row("Token", t.Id+" ("+t.Description+")")
	}
	row("Expires", me.ExpiresAt.UTC().Format(time.RFC3339))
	if len(me.Grants) == 0 {
		row("Roles", "none: this credential may do nothing yet")
	} else {
		for i, g := range me.Grants {
			k := ""
			if i == 0 {
				k = "Roles"
			}
			where := "every cluster"
			if g.Scope == client.ScopeClusters {
				where = "clusters " + strings.Join(g.ClusterIds, ", ")
			}
			if k == "" {
				fmt.Fprintf(tw, "\t%s on %s\n", printable(string(g.Role)), printable(where))
			} else {
				row(k, string(g.Role)+" on "+where)
			}
		}
	}
	_ = tw.Flush()
}
