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
	"time"
	"unicode/utf8"

	"github.com/minosfleet/minosd/internal/api/client"
)

const intentAbout = `minosctl intent works on the text of a cluster's intent through the hub's
API. It reads a file of patches and prints; it saves nothing, and changes
nothing in the hub or in the cluster.

  minosctl intent format --cluster-id ID -f FILE [--schema-order] [--diff]
        lay the text out: two-space indentation, one quoting style, "---"
        between documents; with --schema-order also the fields in the order
        Talos's types declare them (a comment moves with its field)
  minosctl intent rewrite --cluster-id ID -f FILE [--diff]
        move the fields Talos 1.14 took to the KubeNodeConfig document
        (machine.nodeLabels, nodeAnnotations, nodeTaints, and
        machine.kubelet.nodeIP, registerWithFQDN, skipNodeRegistration), for
        a cluster whose machines are all on Talos 1.14.0 or later

The new text goes to standard output, or with --diff the lines that change
(- the file's, + the new); the changes in words, or why the hub refuses,
go to standard error. FILE is - for standard input. The hub checks every
result against the text before it answers: the same data, every comment
still there; otherwise it refuses and the text stays as it is.

Each command takes the hub flags below (default: the login of minosctl
login).

Exit codes: 0 done (also when nothing changes); 1 refused or failed; 2
wrong usage.`

// intentTimeout bounds each command: a rewrite is validated by the hub.
const intentTimeout = 60 * time.Second

// maxIntentText is the most a text may hold, as the contract says.
const maxIntentText = 262144

func runIntent(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, intentAbout)
		return 2
	}
	switch args[0] {
	case "format":
		return runIntentFormat(ctx, "format", args[1:], stdout, stderr)
	case "rewrite":
		return runIntentFormat(ctx, "rewrite", args[1:], stdout, stderr)
	case "-h", "--help", "help":
		fmt.Fprintln(stdout, intentAbout)
		return 0
	}
	fmt.Fprintf(stderr, "minosctl intent: unknown command %q\n\n%s\n", args[0], intentAbout)
	return 2
}

func runIntentFormat(ctx context.Context, cmd string, args []string, stdout, stderr io.Writer) int {
	about := "minosctl intent format prints a file of patches laid out as the hub lays it out, or with --schema-order also in Talos's order."
	if cmd == "rewrite" {
		about = "minosctl intent rewrite prints a file of patches with the fields Talos 1.14 took to KubeNodeConfig moved there."
	}
	fs := newFlagSet("intent "+cmd, about, stderr)
	var hub hubFlags
	var clusterID, file, output string
	var schemaOrder, diff bool
	hub.register(fs)
	fs.StringVar(&clusterID, "cluster-id", "", "the cluster `ID` the text is for")
	fs.StringVar(&file, "f", "", "the `file` of patches; - for standard input")
	fs.BoolVar(&diff, "diff", false, "print the lines that change instead of the new text")
	fs.StringVar(&output, "output", "text", "`format`: text, or json (the API's answer)")
	if cmd == "format" {
		fs.BoolVar(&schemaOrder, "schema-order", false, "also put the fields in the order Talos's types declare them")
	}
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	fail := commandFail("intent "+cmd, stderr)
	switch {
	case fs.NArg() != 0:
		return fail(2, fmt.Errorf("unexpected argument %q", fs.Arg(0)))
	case clusterID == "":
		return fail(2, errors.New("--cluster-id is required"))
	case file == "":
		return fail(2, errors.New("-f is required: the file of patches, or - for standard input"))
	case output != "text" && output != "json":
		return fail(2, fmt.Errorf("--output is text or json, not %q", output))
	case diff && output == "json":
		return fail(2, errors.New("--diff prints text; leave it out with --output json"))
	}
	text, err := readPatches(ctx, file)
	if err != nil {
		return fail(1, err)
	}
	action := client.IntentFormatLayout
	switch {
	case cmd == "rewrite":
		action = client.IntentFormatRewrite
	case schemaOrder:
		action = client.IntentFormatSchemaOrder
	}

	c, base, err := hub.apiClient()
	if err != nil {
		return fail(exitOf(err), err)
	}
	ctx, cancel := context.WithTimeout(ctx, intentTimeout)
	defer cancel()
	resp, err := c.FormatIntentTextWithResponse(ctx, clusterID, client.IntentFormatRequest{Patches: text, Action: action})
	if err != nil {
		return fail(1, fmt.Errorf("could not ask the hub at %s: %v", base, unwrapURLError(err)))
	}
	// This operation answers 503 also when its validation took longer than
	// the hub allows, not only when the token could not be checked: the
	// hub's own detail says which.
	if resp.StatusCode() == http.StatusServiceUnavailable {
		if d := problemDetail(resp.Body); d != "" {
			return fail(1, fmt.Errorf("the hub answered 503%s", d))
		}
	}
	if e := refusedCredential(resp.StatusCode()); e != nil {
		return fail(1, e)
	}
	switch {
	case resp.StatusCode() == http.StatusOK && resp.JSON200 != nil:
	case resp.StatusCode() == http.StatusUnprocessableEntity && resp.ApplicationproblemJSON422 != nil && resp.ApplicationproblemJSON422.Refused != nil:
		for _, p := range *resp.ApplicationproblemJSON422.Refused {
			where := ""
			if p.Path != nil {
				where = " " + printable(*p.Path)
			}
			fmt.Fprintf(stderr, "line %d%s: %s\n", p.Line, where, p.Reason)
		}
		failed(stderr, "the hub refuses this text as a save would", "fix the parts above first")
		return 1
	case resp.StatusCode() == http.StatusNotFound:
		return fail(1, fmt.Errorf("the hub has no cluster %s", printable(clusterID)))
	default:
		return fail(1, fmt.Errorf("the hub answered %d%s", resp.StatusCode(), problemDetail(resp.Body)))
	}
	f := resp.JSON200
	if output == "json" {
		raw, err := json.MarshalIndent(f, "", "  ")
		if err != nil {
			return fail(1, err)
		}
		if _, err := fmt.Fprintln(stdout, escapeC1(string(raw))); err != nil {
			return fail(1, fmt.Errorf("the answer could not be written: %v", err))
		}
		if len(f.Refusals) > 0 {
			return 1
		}
		return 0
	}
	if len(f.Refusals) > 0 {
		for _, r := range f.Refusals {
			fmt.Fprintln(stderr, lineOf(r.Line)+printable(r.Message))
		}
		failed(stderr, "the hub leaves the text as it is", "")
		return 1
	}
	if f.Patches == nil {
		return fail(1, errors.New("the hub answered without a text and without a reason"))
	}
	for _, ch := range f.Changes {
		fmt.Fprintln(stderr, lineOf(ch.Line)+printable(ch.Message))
	}
	if f.Validation != nil {
		for _, l := range f.Validation.Lines {
			for _, p := range l.Problems {
				fmt.Fprintf(stderr, "Talos %s, %s: %s%s\n", l.Line, p.Severity, lineOf(p.Line), printable(p.Message))
			}
		}
	}
	result := *f.Patches
	if diff {
		lines := lineDiff(text, *f.Patches)
		if lines == nil && text != *f.Patches {
			fmt.Fprintln(stderr, "The texts are too long to compare here: the new text follows instead of the difference.")
		} else {
			var changed strings.Builder
			for _, l := range lines {
				if l[0] != ' ' {
					changed.WriteString(l + "\n")
				}
			}
			result = changed.String()
		}
	}
	if _, err := io.WriteString(stdout, result); err != nil {
		return fail(1, fmt.Errorf("the text could not be written: %v", err))
	}
	if len(f.Changes) == 0 {
		done(stderr, "Nothing to change")
	} else if cmd == "rewrite" {
		done(stderr, fmt.Sprintf("Rewritten for Talos %s: %s; nothing is saved", valueOr(f.TalosLine, "?"), changes(len(f.Changes))))
	} else {
		done(stderr, fmt.Sprintf("Formatted: %s; nothing is saved", changes(len(f.Changes))))
	}
	return 0
}

func changes(n int) string {
	if n == 1 {
		return "1 change"
	}
	return fmt.Sprintf("%d changes", n)
}

func lineOf(line *int32) string {
	if line == nil {
		return ""
	}
	return fmt.Sprintf("line %d: ", *line)
}

func valueOr(s *string, or string) string {
	if s == nil {
		return or
	}
	return *s
}

// readPatches reads a file of patches, or standard input for "-", at most
// the contract's bound.
func readPatches(ctx context.Context, file string) (string, error) {
	r := stdin
	if file != "-" {
		f, err := os.Open(file)
		if err != nil {
			return "", fmt.Errorf("cannot open %s", file)
		}
		defer f.Close()
		r = f
	}
	raw, err := untilStopped(ctx.Done(), func() ([]byte, error) { return io.ReadAll(io.LimitReader(r, maxIntentText+1)) })
	if errors.Is(err, errStopped) {
		return "", err
	} else if err != nil {
		return "", fmt.Errorf("cannot read %s", file)
	}
	if len(raw) > maxIntentText {
		return "", fmt.Errorf("%s holds more than %d bytes, the most a text may hold", file, maxIntentText)
	}
	if strings.TrimSpace(string(raw)) == "" {
		return "", fmt.Errorf("%s is empty", file)
	}
	if file == "-" {
		file = "standard input"
	}
	return sentText(file, raw)
}

// sentText is the text of a file that goes to a hub, refused when it is not
// UTF-8: JSON carries no other, and its encoder would put U+FFFD in the
// place of each byte it cannot carry instead of saying so. The refusal
// names the file and nothing of its content, which may hold a secret.
func sentText(name string, raw []byte) (string, error) {
	if !utf8.Valid(raw) {
		return "", fmt.Errorf("%s is not UTF-8 text: save it as UTF-8 first", name)
	}
	return string(raw), nil
}

// maxDiffCells bounds the comparison of lineDiff, lines left times lines
// right after the common ends, as the console bounds its own (a variable
// for a test).
var maxDiffCells = 4_000_000

// lineDiff is the lines of after against before, each with its mark: " "
// kept, "-" removed, "+" added; the longest common subsequence of the
// lines, after the common start and end are taken off. It is nil when the
// texts are too long to compare.
func lineDiff(before, after string) []string {
	split := func(s string) []string {
		out := strings.Split(strings.ReplaceAll(s, "\r\n", "\n"), "\n")
		if len(out) > 0 && out[len(out)-1] == "" {
			out = out[:len(out)-1]
		}
		return out
	}
	a, b := split(before), split(after)
	start := 0
	for start < len(a) && start < len(b) && a[start] == b[start] {
		start++
	}
	endA, endB := len(a), len(b)
	for endA > start && endB > start && a[endA-1] == b[endB-1] {
		endA--
		endB--
	}
	n, m := endA-start, endB-start
	if n*m > maxDiffCells {
		return nil
	}
	lcs := make([][]int, n+1)
	for i := range lcs {
		lcs[i] = make([]int, m+1)
	}
	for i := n - 1; i >= 0; i-- {
		for j := m - 1; j >= 0; j-- {
			if a[start+i] == b[start+j] {
				lcs[i][j] = lcs[i+1][j+1] + 1
			} else {
				lcs[i][j] = max(lcs[i+1][j], lcs[i][j+1])
			}
		}
	}
	var out []string
	for _, l := range a[:start] {
		out = append(out, "  "+l)
	}
	i, j := 0, 0
	for i < n || j < m {
		switch {
		case i < n && j < m && a[start+i] == b[start+j]:
			out = append(out, "  "+a[start+i])
			i++
			j++
		case i < n && (j == m || lcs[i+1][j] >= lcs[i][j+1]):
			out = append(out, "- "+a[start+i])
			i++
		default:
			out = append(out, "+ "+b[start+j])
			j++
		}
	}
	for _, l := range a[endA:] {
		out = append(out, "  "+l)
	}
	return out
}
