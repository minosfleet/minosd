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

// textAbout is what both commands on a text say of themselves.
const textAbout = `

The new text goes to standard output, or with --diff the lines that change
(- the file's, + the new); the changes in words, or why the hub refuses,
go to standard error. FILE is - for standard input. Nothing is saved. The
hub checks every result against the text before it answers: the same data,
every comment still there; otherwise it refuses and the text stays as it is.

Exit codes: 0 done (also when nothing changes); 1 refused or failed; 2
wrong usage.`

// intentTimeout bounds each command: a migration is validated by the hub.
const intentTimeout = 60 * time.Second

// maxIntentText is the most a text may hold, as the contract says.
const maxIntentText = 262144

func runIntentFormat(ctx context.Context, cmd string, args []string, stdout, stderr io.Writer) int {
	about := `minosctl config format formats a file of patches: two-space indentation, one
quoting style, "---" between documents; with --schema-order also the fields
in the order Talos's types declare them (a comment moves with its field).`
	if cmd == "migrate" {
		about = `minosctl config migrate moves the fields Talos 1.14 replaced to the
KubeNodeConfig document (machine.nodeLabels, nodeAnnotations, nodeTaints,
and machine.kubelet.nodeIP, registerWithFQDN, skipNodeRegistration), for a
cluster whose machines all run Talos 1.14.0 or later.`
	}
	fs := newFlagSet("config "+cmd, about+textAbout, stderr)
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
	fail := commandFail("config "+cmd, stderr)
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
	case cmd == "migrate":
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
			fmt.Fprintf(stderr, "line %d%s: %s%s\n", p.Line, where, p.Reason, refusalHint(p.Reason))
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
	} else if cmd == "migrate" {
		done(stderr, fmt.Sprintf("Migrated to Talos %s: %s; nothing is saved", valueOr(f.TalosLine, "?"), changes(len(f.Changes))))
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

// refusalHint is what an owner can do about a refused part, where the
// reason's word alone does not say it; "" for the rest, and for a word of
// a newer hub, which is printed as it is.
func refusalHint(r client.IntentRefusalReason) string {
	if r == client.AgentDocument {
		return " (names starting with minosd-agent are kept for the minosd agent; give the document another name)"
	}
	return ""
}
