package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"github.com/minosfleet/minosd/internal/hub/agentsig"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/attach"
)

// A file that stands for a terminal in a test has no input queue to drop:
// tests that look at dropping replace this.
func init() { discardTyped = func(*os.File) error { return nil } }

// asTerminal makes stdin a terminal that holds what the owner types.
func asTerminal(t *testing.T, typed string) {
	t.Helper()
	f := withStdin(t, typed)
	old := isTerminal
	isTerminal = func(g *os.File) bool { return g == f }
	t.Cleanup(func() { isTerminal = old })
}

func testPlan() *attach.ChangePlan {
	return &attach.ChangePlan{What: "attach",
		Machines: []attach.MachineChange{{Address: "10.6.0.2", Name: "cp-1", Change: "add the document KubeTalosAPIAccessConfig"}},
		Objects:  []attach.ObjectChange{{Verb: "create", APIVersion: "v1", Kind: "Secret", Namespace: "minosd-system", Name: "minosd-agent-join-token"}}}
}

// TestTheQuestion: only y or yes, typed on a terminal, goes on; anything
// else, an empty line or the end of input stops with nothing changed;
// without a terminal it refuses unless --yes; --dry-run prints the plan on
// standard output and stops.
func TestTheQuestion(t *testing.T) {
	for typed, want := range map[string]error{"y\n": nil, "yes\n": nil, " YES \n": nil, "n\n": attach.ErrDeclined, "\n": attach.ErrDeclined,
		"": attach.ErrDeclined, "yess\n": attach.ErrDeclined, "y es\n": attach.ErrDeclined} {
		asTerminal(t, typed)
		var out, errOut bytes.Buffer
		started := false
		err := (&askFlags{}).confirm(&out, &errOut, func() { started = true }, nil)(testPlan())
		if !errors.Is(err, want) && !(want == nil && err == nil) || started != (want == nil) {
			t.Errorf("%q: %v, started %v", typed, err, started)
		}
		if !strings.Contains(errOut.String(), "Plan of attach:") || !strings.Contains(errOut.String(), "Apply these changes? [y/N]") || out.Len() != 0 {
			t.Errorf("%q: stdout %q, stderr %q", typed, out.String(), errOut.String())
		}
	}

	withStdin(t, "yes\n") // a file, not a terminal
	if err := (&askFlags{}).confirm(&bytes.Buffer{}, &bytes.Buffer{}, nil, nil)(testPlan()); !errors.Is(err, errNoTerminal) {
		t.Errorf("no terminal: %v", err)
	}
	var errOut bytes.Buffer
	if err := (&askFlags{yes: true}).confirm(&bytes.Buffer{}, &errOut, nil, nil)(testPlan()); err != nil || !strings.Contains(errOut.String(), "Plan of attach:") {
		t.Errorf("--yes: %v %s", err, errOut.String())
	}
	var out bytes.Buffer
	if err := (&askFlags{dryRun: true, yes: true}).confirm(&out, &bytes.Buffer{}, nil, nil)(testPlan()); !errors.Is(err, errDryRun) || !strings.Contains(out.String(), "create Secret minosd-system/minosd-agent-join-token") {
		t.Errorf("--dry-run: %v %s", err, out.String())
	}
}

// TestAttachWithoutATerminalOrYesChangesNothing: attach --apply, --link and
// detach refuse before they read the cluster when nobody can be asked.
func TestAttachWithoutATerminalOrYesChangesNothing(t *testing.T) {
	r := withRunner(t)
	withStdin(t, "")
	files := withoutFlag(clusterFiles(t), "--yes")
	full, _ := applyArgs(t)
	link := []string{"attach", "--cluster-id", "cl-7f7f7f7f7f7f7f7f7f7f7f7f", "--link", "https://hub.example/attach/minosd_attach_" + strings.Repeat("A", 43)}
	for name, args := range map[string][]string{
		"attach --apply": append(append(withoutFlag(full, "--talos-line"), files...), "--apply"),
		"attach --link":  append(link, files...),
		"detach":         append([]string{"detach"}, files...),
	} {
		code, _, stderr := minosctl(args...)
		if code != 2 || !strings.Contains(stderr, "is not a terminal") {
			t.Errorf("%s: exit %d: %s", name, code, stderr)
		}
	}
	if r.calls != 0 {
		t.Errorf("%d commands were run", r.calls)
	}
}

// withoutFlag takes a flag, and its value when it has one, out of args.
func withoutFlag(args []string, flag string) []string {
	var out []string
	for i := 0; i < len(args); i++ {
		if args[i] == flag {
			if flag != "--yes" && flag != "--apply" {
				i++
			}
			continue
		}
		out = append(out, args[i])
	}
	return out
}

// TestAttachByLinkFetchesOnlyAfterTheYes: the link is fetched once, and only
// once the plan was confirmed; a dry run or a no leaves it unfetched.
func TestAttachByLinkFetchesOnlyAfterTheYes(t *testing.T) {
	var fetches atomic.Int32
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fetches.Add(1)
		http.NotFound(w, r)
	}))
	defer srv.Close()
	sum := sha256.Sum256(srv.Certificate().RawSubjectPublicKeyInfo)
	pin := "sha256//" + base64.StdEncoding.EncodeToString(sum[:])
	link := srv.URL + "/attach/minosd_attach_" + strings.Repeat("A", 43)
	args := func(t *testing.T) []string {
		_, detachArgs := withScript(t, "v1.14.5", false)
		files := withoutFlag(withoutFlag(detachArgs[1:], "--record-file"), "--yes")
		return append([]string{"attach", "--cluster-id", "cl-7f7f7f7f7f7f7f7f7f7f7f7f", "--link", link, "--pin", pin}, files...)
	}
	code, stdout, stderr := minosctl(append(args(t), "--dry-run")...)
	if code != 0 || fetches.Load() != 0 || !strings.Contains(stdout, "Plan of attach:") || !strings.Contains(stdout, "the link was not fetched") {
		t.Fatalf("--dry-run: exit %d, %d fetches\n%s\n%s", code, fetches.Load(), stdout, stderr)
	}
	asTerminal(t, "n\n")
	code, _, stderr = minosctl(args(t)...)
	if code != 1 || fetches.Load() != 0 || !strings.Contains(stderr, "not confirmed: nothing was changed") || !strings.Contains(stderr, "The link was not fetched") {
		t.Fatalf("no: exit %d, %d fetches\n%s", code, fetches.Load(), stderr)
	}
	asTerminal(t, "y\n")
	code, _, stderr = minosctl(args(t)...)
	if code != 1 || fetches.Load() != 1 || !strings.Contains(stderr, "no such attach link") || strings.Contains(stderr, "minosd_attach_A") {
		t.Fatalf("yes: exit %d, %d fetches\n%s", code, fetches.Load(), stderr)
	}
}

// TestADryRunShowsWhatWouldBeApplied: --dry-run prints the plan and then,
// in full, the Talos patch, the record and the manifests, with the join
// token's value replaced; nothing is changed and no directory is written.
func TestADryRunShowsWhatWouldBeApplied(t *testing.T) {
	s, detachArgs := withScript(t, "v1.14.5", true)
	s.disabled = true // the feature is off: attach would switch it on
	files := withoutFlag(withoutFlag(detachArgs[1:], "--record-file"), "--yes")
	full, out := applyArgs(t)
	code, stdout, stderr := minosctl(append(append(withoutFlag(full, "--talos-line"), files...), "--dry-run")...)
	if code != 0 {
		t.Fatalf("exit %d\n%s\n%s", code, stdout, stderr)
	}
	for _, want := range []string{"Plan of attach:", "What would be applied, in full:", "--- the Talos patch 1 of 10.6.0.2", "kind: KubeTalosAPIAccessConfig",
		"--- the record of attach", "--- namespace.yaml", "--- agent.yaml", "kind: Deployment", "--- the join token Secret", "token: (the join token, not shown)"} {
		if !strings.Contains(stdout, want) {
			t.Errorf("the dry run does not say %q", want)
		}
	}
	if strings.Contains(stdout+stderr, applyTokenMarker[len("minosd_join_"):]) || strings.Contains(stdout+stderr, configMarker) {
		t.Error("the dry run shows a secret")
	}
	for _, c := range s.cmds {
		if strings.Contains(c, " apply ") || strings.Contains(c, " patch ") || strings.Contains(c, " label ") {
			t.Errorf("a dry run changed something: %s", c)
		}
	}
	if _, err := os.Stat(out); err == nil {
		t.Error("a dry run wrote the directory")
	}
}

// TestAttachByLinkAsksAgainForTheHubsValues: after the fetch the values the
// hub chose are shown and asked about; a no then changes nothing and says
// that the link is spent.
func TestAttachByLinkAsksAgainForTheHubsValues(t *testing.T) {
	ca, err := os.ReadFile("../../internal/attach/testdata/hub-ca.pem")
	if err != nil {
		t.Fatal(err)
	}
	id := "cl-7f7f7f7f7f7f7f7f7f7f7f7f"
	image := "registry.example/minosd-agent@sha256:" + strings.Repeat("cd", 32)
	token := "minosd_join_" + strings.Repeat("T", 43)
	served, err := attach.RenderServed(attach.Served{ClusterID: id, HubURL: "https://hub.example:8443", HubCAPEM: ca, AgentImage: image, JoinToken: token})
	if err != nil {
		t.Fatal(err)
	}
	var fetches atomic.Int32
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fetches.Add(1)
		w.Write(served)
	}))
	defer srv.Close()
	sum := sha256.Sum256(srv.Certificate().RawSubjectPublicKeyInfo)
	s, detachArgs := withScript(t, "v1.14.5", false)
	files := withoutFlag(withoutFlag(detachArgs[1:], "--record-file"), "--yes")
	t.Setenv(attach.StateHomeEnv, t.TempDir())
	asTerminal(t, "y\nn\n")
	code, stdout, stderr := minosctl(append([]string{"attach", "--cluster-id", id, "--link", srv.URL + "/attach/minosd_attach_" + strings.Repeat("A", 43),
		"--pin", "sha256//" + base64.StdEncoding.EncodeToString(sum[:]), "--trust-agent-image", image}, files...)...)
	if code != 1 || fetches.Load() != 1 {
		t.Fatalf("exit %d, %d fetches\n%s\n%s", code, fetches.Load(), stdout, stderr)
	}
	for _, want := range []string{"Apply these changes? [y/N]", "the address the agent dials: https://hub.example:8443", "the agent's image: " + image + " (NOT CHECKED: taken on --trust-agent-image",
		"the hub's link CA, SHA-256 ", "Apply with these? [y/N]", "not confirmed: nothing in the cluster was changed", "is spent"} {
		if !strings.Contains(stderr, want) {
			t.Errorf("stderr does not say %q:\n%s", want, stderr)
		}
	}
	if strings.Contains(stdout+stderr, strings.Repeat("T", 43)) {
		t.Error("the join token was shown")
	}
	for _, c := range s.cmds {
		if strings.Contains(c, " apply ") || strings.Contains(c, " patch ") {
			t.Errorf("a no changed something: %s", c)
		}
	}
}

// An agent image the link serves that is not a signed release, and that
// the owner did not name, stops attach after the fetch and before the
// second question: nothing in the cluster changes.
func TestAttachByLinkRefusesAnImageItCannotCheck(t *testing.T) {
	ca, err := os.ReadFile("../../internal/attach/testdata/hub-ca.pem")
	if err != nil {
		t.Fatal(err)
	}
	id := "cl-7f7f7f7f7f7f7f7f7f7f7f7f"
	unsigned := "registry.example/minosd-agent@sha256:" + strings.Repeat("cd", 32)
	for _, c := range []struct {
		name, image, own, bundle string
		fetchErr                 error
		yes                      bool
		says                     []string
	}{
		{name: "no signature", image: unsigned, own: "0.0.0-dev", fetchErr: agentsig.ErrNoSignature,
			says: []string{"holds no signature", "--trust-agent-image"}},
		{name: "no signature, --yes", image: unsigned, own: "0.0.0-dev", fetchErr: agentsig.ErrNoSignature, yes: true,
			says: []string{"holds no signature", "--trust-agent-image"}},
		{name: "another release's agent", image: alpha4Observe, own: "v0.2.0-alpha.11", bundle: alpha4ObserveBundle,
			says: []string{"another release's agent", "take minosctl of its release", "--trust-agent-image"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			old := version
			version = c.own
			t.Cleanup(func() { version = old })
			served, err := attach.RenderServed(attach.Served{ClusterID: id, HubURL: "https://hub.example:8443", HubCAPEM: ca, AgentImage: c.image, JoinToken: "minosd_join_" + strings.Repeat("T", 43)})
			if err != nil {
				t.Fatal(err)
			}
			srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write(served) }))
			defer srv.Close()
			sum := sha256.Sum256(srv.Certificate().RawSubjectPublicKeyInfo)
			registryGives(t, c.bundle, c.fetchErr)
			_, detachArgs := withScript(t, "v1.14.5", false)
			files := withoutFlag(withoutFlag(detachArgs[1:], "--record-file"), "--yes")
			if c.yes {
				files = append(files, "--yes")
			}
			t.Setenv(attach.StateHomeEnv, t.TempDir())
			asTerminal(t, "y\ny\n")
			code, stdout, stderr := minosctl(append([]string{"attach", "--cluster-id", id, "--link", srv.URL + "/attach/minosd_attach_" + strings.Repeat("A", 43),
				"--pin", "sha256//" + base64.StdEncoding.EncodeToString(sum[:])}, files...)...)
			if code == 0 {
				t.Fatalf("attached\n%s\n%s", stdout, stderr)
			}
			for _, want := range c.says {
				if !strings.Contains(stderr, want) {
					t.Errorf("stderr does not say %q:\n%s", want, stderr)
				}
			}
			// Said once each, and no way out through detach: nothing was done.
			for _, once := range []string{"Nothing in the cluster was changed", "is spent"} {
				if n := strings.Count(stderr, once); n != 1 {
					t.Errorf("stderr says %q %d times:\n%s", once, n, stderr)
				}
			}
			if strings.Contains(stderr, "minosctl detach") {
				t.Errorf("a refusal before any change points to detach:\n%s", stderr)
			}
			// The refusal comes before the second question, so before the
			// first change: the scripted runner cannot show an apply here,
			// it is no Feeder.
			if strings.Contains(stderr, "Apply with these?") {
				t.Error("the owner was asked to apply an image that was refused")
			}
		})
	}
}

// TestAttachRefusesAClusterAttachedAsAnotherRecord: a cluster whose agent
// was started for another record is refused before the link is fetched or
// anything changes, by link and by --apply, dry run or not; the same
// record goes on, as attaching it again repairs it.
func TestAttachRefusesAClusterAttachedAsAnotherRecord(t *testing.T) {
	var fetches atomic.Int32
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fetches.Add(1)
		http.NotFound(w, r)
	}))
	defer srv.Close()
	sum := sha256.Sum256(srv.Certificate().RawSubjectPublicKeyInfo)
	pin := "sha256//" + base64.StdEncoding.EncodeToString(sum[:])
	link := srv.URL + "/attach/minosd_attach_" + strings.Repeat("A", 43)
	id, other := "cl-7f7f7f7f7f7f7f7f7f7f7f7f", "cl-"+strings.Repeat("0b", 12)
	for _, byLink := range []bool{true, false} {
		for _, dry := range []bool{true, false} {
			s, detachArgs := withScript(t, "v1.14.5", false)
			s.agentID = other
			files := withoutFlag(withoutFlag(detachArgs[1:], "--record-file"), "--yes")
			args := append([]string{"attach", "--cluster-id", id, "--link", link, "--pin", pin}, files...)
			if !byLink {
				full, _ := applyArgs(t)
				args = append(append(withoutFlag(full, "--talos-line"), files...), "--apply")
			}
			if dry {
				args = append(args, "--dry-run")
			} else {
				asTerminal(t, "y\n")
			}
			code, stdout, stderr := minosctl(args...)
			if code != 1 || fetches.Load() != 0 || len(s.changes()) != 0 || strings.Contains(stdout, "Plan of attach:") {
				t.Errorf("link %v, dry run %v: exit %d, %d fetches, changes %v\n%s\n%s", byLink, dry, code, fetches.Load(), s.changes(), stdout, stderr)
			}
			for _, want := range []string{"names a cluster attached already as " + other, "minosctl detach --cluster-id " + other} {
				if !strings.Contains(stderr, want) {
					t.Errorf("link %v, dry run %v: stderr does not say %q:\n%s", byLink, dry, want, stderr)
				}
			}
			if says := strings.Contains(stderr, "The link was not fetched"); says != byLink {
				t.Errorf("link %v: says the link was not fetched: %v", byLink, says)
			}
		}
	}

	// Attach's Deployment whose id cannot be read: refused as well.
	s, detachArgs := withScript(t, "v1.14.5", false)
	s.agentID = "../x"
	files := withoutFlag(withoutFlag(detachArgs[1:], "--record-file"), "--yes")
	code, stdout, stderr := minosctl(append(append([]string{"attach", "--cluster-id", id, "--link", link, "--pin", pin}, files...), "--dry-run")...)
	if code != 1 || fetches.Load() != 0 || strings.Contains(stdout, "Plan of attach:") || !strings.Contains(stderr, "whose agent it is cannot be read") {
		t.Errorf("an unread id: exit %d, %d fetches\n%s\n%s", code, fetches.Load(), stdout, stderr)
	}

	// The same record: the plan is made, as for a cluster with no agent.
	s, detachArgs = withScript(t, "v1.14.5", false)
	s.agentID = id
	files = withoutFlag(withoutFlag(detachArgs[1:], "--record-file"), "--yes")
	code, stdout, stderr = minosctl(append(append([]string{"attach", "--cluster-id", id, "--link", link, "--pin", pin}, files...), "--dry-run")...)
	if code != 0 || fetches.Load() != 0 || !strings.Contains(stdout, "Plan of attach:") {
		t.Errorf("the same record: exit %d, %d fetches\n%s\n%s", code, fetches.Load(), stdout, stderr)
	}
}

// TestALinePastedBeforeTheQuestionDoesNotAnswerIt: what waits on the
// terminal when the question is asked (a "y" pasted after a link or a
// token) is dropped, and only what is typed after it answers.
func TestALinePastedBeforeTheQuestionDoesNotAnswerIt(t *testing.T) {
	asTerminal(t, "y\n")
	old := discardTyped
	discardTyped = func(*os.File) error {
		stdin = strings.NewReader("") // what a dropped queue leaves
		return nil
	}
	t.Cleanup(func() { discardTyped = old })
	var a askFlags
	if err := a.question(io.Discard); !errors.Is(err, attach.ErrDeclined) {
		t.Errorf("the pasted line answered the question: %v", err)
	}
}

// TestATerminalThatCannotDropTypedInputIsNotAsked: where typed input
// cannot be dropped, neither the value nor the question is asked for.
func TestATerminalThatCannotDropTypedInputIsNotAsked(t *testing.T) {
	asTerminal(t, "y\n")
	old := discardTyped
	discardTyped = func(*os.File) error { return errors.New("no") }
	t.Cleanup(func() { discardTyped = old })
	var a askFlags
	if err := a.question(io.Discard); !errors.Is(err, errTypeAhead) {
		t.Errorf("asked anyway: %v", err)
	}
	f := stdin.(*os.File)
	oldR := readHidden
	readHidden = func(*os.File) ([]byte, error) { return []byte("value"), nil }
	t.Cleanup(func() { readHidden = oldR })
	if b, err := askHidden(nil, f, io.Discard, "link"); !errors.Is(err, errTypeAhead) || b != nil {
		t.Errorf("the value was taken: %q %v", b, err)
	}
}

// TestWhatFollowsAHiddenValueIsDropped: the queue is dropped after the
// hidden line was read, not before.
func TestWhatFollowsAHiddenValueIsDropped(t *testing.T) {
	f := withStdin(t, "")
	var order []string
	oldR, oldD := readHidden, discardTyped
	readHidden = func(*os.File) ([]byte, error) { order = append(order, "read"); return []byte("v"), nil }
	discardTyped = func(*os.File) error { order = append(order, "drop"); return nil }
	t.Cleanup(func() { readHidden, discardTyped = oldR, oldD })
	if _, err := askHidden(nil, f, io.Discard, "token"); err != nil || !slices.Equal(order, []string{"read", "drop"}) {
		t.Errorf("%v %v", order, err)
	}
}

// A link whose manifest says the owner forbade config imports: with no
// --config-import, the second question names the setting kept; given
// one, the owner's flag stands and nothing is said of the hub's.
func TestAttachByLinkKeepsAForbiddenImport(t *testing.T) {
	ca, err := os.ReadFile("../../internal/attach/testdata/hub-ca.pem")
	if err != nil {
		t.Fatal(err)
	}
	id := "cl-7f7f7f7f7f7f7f7f7f7f7f7f"
	image := "registry.example/minosd-agent@sha256:" + strings.Repeat("cd", 32)
	served, err := attach.RenderServed(attach.Served{ClusterID: id, HubURL: "https://hub.example:8443", HubCAPEM: ca, AgentImage: image,
		JoinToken: "minosd_join_" + strings.Repeat("T", 43), ConfigImport: attach.ConfigImportForbidden})
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write(served) }))
	defer srv.Close()
	sum := sha256.Sum256(srv.Certificate().RawSubjectPublicKeyInfo)
	for _, flagGiven := range []bool{false, true} {
		_, detachArgs := withScript(t, "v1.14.5", false)
		files := withoutFlag(withoutFlag(detachArgs[1:], "--record-file"), "--yes")
		t.Setenv(attach.StateHomeEnv, t.TempDir())
		asTerminal(t, "y\ny\n")
		out := filepath.Join(t.TempDir(), "material")
		args := []string{"attach", "--cluster-id", id, "--link", srv.URL + "/attach/minosd_attach_" + strings.Repeat("A", 43),
			"--pin", "sha256//" + base64.StdEncoding.EncodeToString(sum[:]), "--trust-agent-image", image, "--out", out}
		if flagGiven {
			args = append(args, "--config-import", attach.ConfigImportAllowed)
		}
		// The scripted runner is no Feeder: attach stops at its first
		// change, after the material is written.
		code, stdout, stderr := minosctl(append(args, files...)...)
		if code == 0 {
			t.Fatalf("attached\n%s\n%s", stdout, stderr)
		}
		want := `"--config-import=forbidden"`
		if flagGiven {
			want = `"--config-import=allowed"`
		}
		if file, err := os.ReadFile(filepath.Join(out, attach.FileAgent)); err != nil || !bytes.Contains(file, []byte(want)) {
			t.Errorf("flag given %v: agent.yaml does not say %s: %v\n%s", flagGiven, want, err, stderr)
		}
		if says := strings.Contains(stderr, "config imports: forbidden"); says == flagGiven {
			t.Errorf("flag given %v: the setting said %v\n%s", flagGiven, says, stderr)
		}
	}
}

// told is a writer that says when want was written to it.
type told struct {
	bytes.Buffer
	want string
	seen chan struct{}
	once sync.Once
}

func (w *told) Write(p []byte) (int, error) {
	n, err := w.Buffer.Write(p)
	if strings.Contains(w.String(), w.want) {
		w.once.Do(func() { close(w.seen) })
	}
	return n, err
}

// TestCtrlCEndsAWaitForInput: Ctrl-C, which main turns into the end of the
// run's context, ends each wait for standard input at once, with exit 1
// and nothing changed: the question before a change, a value typed unseen,
// and a value or a text read from a pipe that stays open.
func TestCtrlCEndsAWaitForInput(t *testing.T) {
	s, detach := withScript(t, "v1.14.7", false)
	files := detach[1:9]
	attachArgs := append([]string{"attach", "--cluster-id", "cl-7f7f7f7f7f7f7f7f7f7f7f7f"}, files...)
	joinArgs := append(slices.Clone(attachArgs), "--apply", "--yes", "--join-token", "-")
	linkArgs := append(slices.Clone(attachArgs), "--yes", "--link", "-")
	for _, c := range []struct {
		name     string
		args     []string
		terminal bool
		waits    string // written just before the wait; "" for a pipe
	}{
		{"the question", withoutFlag(detach, "--yes"), true, "Apply these changes? [y/N]"},
		{"a join token typed", joinArgs, true, "Paste the join token"},
		{"a link typed", linkArgs, true, "Paste the attach link"},
		{"a join token from a pipe", joinArgs, false, ""},
		{"a link from a pipe", linkArgs, false, ""},
		{"patches from a pipe", []string{"config", "format", "--cluster-id", "cl-1", "-f", "-"}, false, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			r, w, err := os.Pipe()
			if err != nil {
				t.Fatal(err)
			}
			oldIn, oldT, oldR, oldD := stdin, isTerminal, readHidden, discardTyped
			stdin = r
			isTerminal = func(f *os.File) bool { return c.terminal && f == r }
			readHidden = func(f *os.File) ([]byte, error) { s, err := readLine(f, 64); return []byte(s), err }
			discardTyped = func(*os.File) error { return nil }
			t.Cleanup(func() { stdin, isTerminal, readHidden, discardTyped = oldIn, oldT, oldR, oldD; r.Close() })
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			out := &told{want: c.waits, seen: make(chan struct{})}
			ended := make(chan int, 1)
			go func() { ended <- run(ctx, c.args, io.Discard, out) }()
			if c.waits != "" {
				select {
				case <-out.seen:
				case code := <-ended:
					t.Fatalf("ended with %d before it waited: %s", code, out.String())
				case <-time.After(10 * time.Second):
					t.Fatal("it never asked")
				}
			} else {
				select {
				case code := <-ended:
					t.Fatalf("ended with %d before it waited: %s", code, out.String())
				case <-time.After(200 * time.Millisecond):
				}
			}
			cancel()
			select {
			case code := <-ended:
				if code != 1 || !strings.Contains(out.String(), "nothing was changed") || len(s.changes()) != 0 {
					t.Errorf("exit %d, changes %v: %s", code, s.changes(), out.String())
				}
			case <-time.After(3 * time.Second):
				t.Error("Ctrl-C did not end the wait")
				w.Close()
				<-ended
			}
			w.Close()
		})
	}
}

// withAgent is a cluster with attach's agent in it, listed among the
// objects of its namespace, with a setting of config imports.
type withAgent struct {
	*scripted
	id, setting string
}

func (r *withAgent) Run(ctx context.Context, bin string, args []string, stdin []byte) ([]byte, error) {
	agent := object("apps/v1", "Deployment", "minosd-agent",
		map[string]any{"labels": map[string]string{"app.kubernetes.io/part-of": "minosd", "app.kubernetes.io/managed-by": "minosctl"}},
		map[string]any{"spec": map[string]any{"template": map[string]any{"spec": map[string]any{"containers": []any{
			map[string]any{"name": "agent", "args": []string{"--hub-url=https://hub.example", "--cluster-id=" + r.id, "--config-import=" + r.setting}}}}}}})
	cmd := strings.Join(args, " ")
	switch {
	case strings.Contains(cmd, " api-resources "):
		return []byte("deployments.apps\nsecrets\n"), nil
	case strings.Contains(cmd, " get deployments.apps --namespace minosd-system -o json"):
		return json.Marshal(map[string]any{"apiVersion": "v1", "kind": "List", "items": []any{agent}})
	case strings.Contains(cmd, " get deployments.v1.apps minosd-agent "):
		return json.Marshal(agent)
	}
	return r.scripted.Run(ctx, bin, args, stdin)
}

// TestADryRunShowsTheImportSettingThatIsKept: attaching again keeps the
// setting of config imports of the agent in the cluster, and the dry run
// shows the Deployment with it; a setting given stands.
func TestADryRunShowsTheImportSettingThatIsKept(t *testing.T) {
	for _, given := range []string{"", attach.ConfigImportAllowed} {
		s, detachArgs := withScript(t, "v1.14.5", false)
		newRunner = func() attach.Runner {
			return &withAgent{scripted: s, id: "cl-" + strings.Repeat("7f", 12), setting: attach.ConfigImportForbidden}
		}
		full, _ := applyArgs(t)
		args := append(withoutFlag(full, "--talos-line"), withoutFlag(withoutFlag(detachArgs[1:], "--record-file"), "--yes")...)
		want := attach.ConfigImportForbidden
		if given != "" {
			args, want = append(args, "--config-import", given), given
		}
		code, stdout, stderr := minosctl(append(args, "--dry-run")...)
		if code != 0 || strings.Count(stdout, `"--config-import=`) != 1 || !strings.Contains(stdout, `"--config-import=`+want+`"`) {
			t.Errorf("given %q: exit %d, the dry run does not show %s alone\n%s\n%s", given, code, want, stdout, stderr)
		}
	}
}
