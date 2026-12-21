package attach

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/agent/run"
	"github.com/minosfleet/minosd/internal/auth"
)

// tokenValue is a join token of the hub's form. Its random part is what no
// output may carry; the prefix alone says nothing.
var tokenValue, _ = auth.NewSecret(auth.JoinTokenPrefix)

func tokenRandom() string { return strings.TrimPrefix(tokenValue, auth.JoinTokenPrefix) }

// TestJoinTokenFormIsTheHubs: what the hub issues is taken, with white
// space around it as a file or echo leaves it; anything else is refused by
// the same rule as the hub's, and the refusal does not quote the value.
func TestJoinTokenFormIsTheHubs(t *testing.T) {
	for range 50 {
		v, _ := auth.NewSecret(auth.JoinTokenPrefix)
		for _, raw := range []string{v, v + "\n", " " + v + "\r\n"} {
			tok, err := NewJoinToken([]byte(raw))
			if err != nil || string(tok.v) != v {
				t.Fatalf("a token the hub issues is refused or changed: %v", err)
			}
		}
	}
	rest := tokenRandom()
	for _, bad := range []string{
		"", rest, "minosd_join_", "minosd_join_" + rest[:42], tokenValue + "A", "minosd_link_" + rest,
		"minosd_join_" + rest[:42] + "=", "minosd_join_" + rest[:42] + "+", tokenValue + " " + tokenValue, "/tmp/join-token",
	} {
		_, err := NewJoinToken([]byte(bad))
		if auth.WellFormed(strings.TrimSpace(bad), auth.JoinTokenPrefix) {
			t.Errorf("%q is well formed for the hub; the case is wrong", bad)
		}
		if err == nil {
			t.Errorf("%q was taken", bad)
			continue
		}
		if bad != "" && bad != "minosd_join_" && strings.Contains(err.Error(), bad) {
			t.Errorf("the refusal quotes the value: %v", err)
		}
	}
	if _, err := ReadJoinToken(strings.NewReader(strings.Repeat("a", maxTokenFileBytes+1))); err == nil || strings.Contains(err.Error(), "aaaa") {
		t.Errorf("a long input: %v", err)
	}
}

// TestAJoinTokenIsNeverPrinted: every way Go prints a value prints the
// same words for a join token, never the token.
func TestAJoinTokenIsNeverPrinted(t *testing.T) {
	tok, err := NewJoinToken([]byte(tokenValue))
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%q", "%x", "%X", "%d", "%T %v"} {
		fmt.Fprintf(&out, verb+"\n", tok)
	}
	fmt.Fprintln(&out, tok, *tok, []*JoinToken{tok}, struct{ T *JoinToken }{tok})
	fmt.Fprintf(&out, "%v %+v\n", Params{JoinToken: tok}, Material{token: tok})
	fmt.Fprintln(&out, fmt.Errorf("wrapped: %w and %v", ErrJoinTokenForm, tok))
	b, _ := json.Marshal(map[string]any{"t": tok, "p": Params{JoinToken: tok}})
	out.Write(b)
	slog.New(slog.NewJSONHandler(&out, nil)).Info("x", "token", tok, "params", Params{JoinToken: tok})
	slog.New(slog.NewTextHandler(&out, nil)).Info("x", "token", tok)
	if strings.Contains(out.String(), tokenRandom()) {
		t.Errorf("a join token was printed:\n%s", out.String())
	}
	if !strings.Contains(out.String(), notShown) {
		t.Errorf("nothing says that a token was not shown:\n%s", out.String())
	}
}

// TestTheSecretIsKubectls: the Secret attach applies is the one kubectl
// makes from a file that holds the token, with attach's labels ("kubectl create secret
// generic ... --from-file=token=FILE --dry-run=client -o yaml", kubectl
// 1.37.1, which writes the namespace quoted only when YAML would misread it).
func TestTheSecretIsKubectls(t *testing.T) {
	want := "apiVersion: v1\nkind: Secret\nmetadata:\n  name: minosd-agent-join-token\n  namespace: minosd-system\n  labels:\n    app.kubernetes.io/part-of: minosd\n    app.kubernetes.io/managed-by: minosctl\ndata:\n  token: eA==\n"
	if got := string(kubectlJoinTokenSecret([]byte("x"))); got != want {
		t.Errorf("got:\n%s\nwant:\n%s", got, want)
	}
}

// afterFeed is a run that ends right after the join token Secret was
// applied: no command after it is answered.
type afterFeed struct {
	*fakeCluster
	cut bool
}

func (r *afterFeed) Feed(ctx context.Context, bin string, args []string, secret []byte) error {
	r.cut = true
	return r.fakeCluster.Feed(ctx, bin, args, secret)
}

func (r *afterFeed) Run(ctx context.Context, bin string, args []string, stdin []byte) ([]byte, error) {
	if r.cut {
		return nil, errors.New("connection refused")
	}
	return r.fakeCluster.Run(ctx, bin, args, stdin)
}

// TestAttachCutAfterTheJoinToken: an attach that ends right after the join
// token's Secret can be run again, and can be detached, with nothing left:
// the Secret, which holds a live token, is known for attach's.
func TestAttachCutAfterTheJoinToken(t *testing.T) {
	for _, next := range []string{"attach again", "detach"} {
		t.Run(next, func(t *testing.T) {
			f := newFakeCluster(t, "v1.14.5")
			a := f.access1()
			m, dir := writtenMaterial(t, Line114)
			r := &afterFeed{fakeCluster: f}
			a.Runner = r
			if err := a.Apply(context.Background(), m, dir, &bytes.Buffer{}); err == nil || !r.cut {
				t.Fatalf("attach returned %v; the Secret was applied: %v", err, r.cut)
			}
			a.Runner = f
			ownersCopy(t, a, dir)
			if next == "attach again" {
				m, dir := writtenMaterial(t, Line114)
				if err := a.Apply(context.Background(), m, dir, &bytes.Buffer{}); err != nil {
					t.Errorf("attach again: %v", err)
				}
				return
			}
			plan, err := a.BuildPlan(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			if err := a.Detach(context.Background(), plan, &bytes.Buffer{}); err != nil || f.nsExists || f.state(cp1).Enabled {
				t.Errorf("detach: %v; the namespace there: %v, the machine on: %v", err, f.nsExists, f.state(cp1).Enabled)
			}
		})
	}
}

// TestApplyWithATokenByValue: the token given by value goes into the
// cluster on kubectl's standard input, as the Secret the file would make,
// and nowhere else: not on a command line, not in a file of the
// directory, not in the report, not in the record.
func TestApplyWithATokenByValue(t *testing.T) {
	for _, version := range []string{"v1.13.12", "v1.14.5"} {
		t.Run(version, func(t *testing.T) {
			f := newFakeCluster(t, version)
			a := f.access1()
			line, _ := LineOf(version)
			p := testParams(t, line)
			p.JoinTokenFile = ""
			tok, err := NewJoinToken([]byte(tokenValue + "\n"))
			if err != nil {
				t.Fatal(err)
			}
			p.JoinToken = tok
			m, err := render(p, testNow)
			if err != nil {
				t.Fatal(err)
			}
			dir := filepath.Join(t.TempDir(), "out")
			if err := m.Write(dir); err != nil {
				t.Fatal(err)
			}
			var out, notices bytes.Buffer
			a.Notices = &notices
			if err := a.Apply(context.Background(), m, dir, &out); err != nil {
				t.Fatalf("apply: %v\n%s", err, out.String())
			}
			if len(f.pipes) != 0 || len(f.feeds) != 1 {
				t.Fatalf("%d pipes and %d feeds; want one feed", len(f.pipes), len(f.feeds))
			}
			if got := strings.Join(f.feeds[0].args, " "); !strings.HasSuffix(got, " apply --server-side --field-manager=minosctl -f -") {
				t.Errorf("the Secret does not go straight to the cluster: %s", got)
			}
			if !bytes.Equal(f.feeds[0].stdin, kubectlJoinTokenSecret([]byte(tokenValue))) {
				t.Errorf("kubectl was given:\n%s", f.feeds[0].stdin)
			}
			if s := f.find("v1", "Secret", JoinTokenSecret); s == nil || !s.entry().marked() {
				t.Errorf("the Secret is not in the cluster with attach's mark: %+v", s)
			}
			f.neverSaw(tokenRandom())
			all := out.String() + notices.String() + f.record
			entries, _ := os.ReadDir(dir)
			if len(entries) != 6 {
				t.Errorf("%d files in the directory, want the five and the record", len(entries))
			}
			for _, e := range entries {
				b, err := os.ReadFile(filepath.Join(dir, e.Name()))
				if err != nil {
					t.Fatal(err)
				}
				all += string(b)
			}
			if strings.Contains(all, tokenRandom()) || strings.Contains(all, base64.StdEncoding.EncodeToString([]byte(tokenValue))[:40]) {
				t.Error("the token is in the report, the record or a file of the directory")
			}
			if !strings.Contains(out.String(), "from the join token given by value") {
				t.Errorf("the report does not say where the Secret came from:\n%s", out.String())
			}
			if steps := string(m.file(FileSteps)); !strings.Contains(steps, "was not written anywhere") || !strings.Contains(steps, "--from-file=token=<join token file>") {
				t.Errorf("STEPS.md does not say where the token is:\n%s", steps)
			}
		})
	}
}

// noFeeder is a Runner that cannot carry a secret on standard input.
type noFeeder struct{ Runner }

// TestApplyWithATokenByValueNeedsAFeeder: a runner that cannot give kubectl
// the token on its standard input is refused before the cluster is
// changed.
func TestApplyWithATokenByValueNeedsAFeeder(t *testing.T) {
	f := newFakeCluster(t, "v1.14.5")
	a := f.access1()
	a.Runner = noFeeder{f}
	p := testParams(t, Line114)
	p.JoinTokenFile = ""
	p.JoinToken, _ = NewJoinToken([]byte(tokenValue))
	m, err := render(p, testNow)
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(t.TempDir(), "out")
	if err := m.Write(dir); err != nil {
		t.Fatal(err)
	}
	if err := a.Apply(context.Background(), m, dir, &bytes.Buffer{}); err == nil || !strings.Contains(err.Error(), "standard input") {
		t.Errorf("apply: %v", err)
	}
	if len(f.mutations) != 0 {
		t.Errorf("the cluster was changed: %v", f.mutations)
	}
}

// TestATokenIsGivenOneWay: a file and a value together are refused.
func TestATokenIsGivenOneWay(t *testing.T) {
	p := testParams(t, Line114)
	p.JoinToken, _ = NewJoinToken([]byte(tokenValue))
	if _, err := render(p, testNow); err == nil || !strings.Contains(err.Error(), "one way") {
		t.Errorf("render: %v", err)
	}
}

// TestToolsDoNotInheritTheJoinToken: no tool attach or detach runs gets
// the variable that may carry a join token.
func TestToolsDoNotInheritTheJoinToken(t *testing.T) {
	t.Setenv(JoinTokenEnv, tokenValue)
	for _, kv := range toolEnv() {
		if strings.HasPrefix(kv, JoinTokenEnv+"=") || strings.Contains(kv, tokenRandom()) {
			t.Errorf("a tool would inherit %s", JoinTokenEnv)
		}
	}
}

// TestTheModeRefusalSaysWhatToDo: a token file others may read is refused,
// and the message gives the command that fixes it and the other way.
func TestTheModeRefusalSaysWhatToDo(t *testing.T) {
	for _, mode := range []os.FileMode{0o644, 0o640, 0o604, 0o620} {
		p := testParams(t, Line114)
		p.JoinTokenFile = filepath.Join(t.TempDir(), "my token")
		if err := os.WriteFile(p.JoinTokenFile, []byte(tokenValue), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(p.JoinTokenFile, mode); err != nil {
			t.Fatal(err)
		}
		_, err := render(p, testNow)
		if err == nil {
			t.Fatalf("mode %04o was taken", mode)
		}
		for _, want := range []string{fmt.Sprintf("has mode %04o", mode), "Run: chmod 600 '" + p.JoinTokenFile + "'", "--join-token -"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("mode %04o: the message does not say %q: %v", mode, want, err)
			}
		}
		if strings.Contains(err.Error(), tokenRandom()) {
			t.Error("the message carries the token")
		}
	}
}

// TestNewOutDir: each run gets a new directory for its owner only, also two
// in the same second, under the cluster's directory where RecordFilesOf
// looks.
func TestNewOutDir(t *testing.T) {
	t.Setenv(StateHomeEnv, t.TempDir())
	id := "cl-" + strings.Repeat("7f", 12)
	now := time.Date(2026, 11, 25, 20, 15, 30, 0, time.UTC)
	a, err := NewOutDir(id, now)
	if err != nil {
		t.Fatal(err)
	}
	b, err := NewOutDir(id, now)
	if err != nil {
		t.Fatal(err)
	}
	root, _ := OutRoot()
	if a == b || filepath.Dir(a) != filepath.Join(root, id) || filepath.Dir(b) != filepath.Dir(a) ||
		filepath.Base(a) != "20261125T201530Z" || filepath.Base(b) != "20261125T201530Z-2" {
		t.Errorf("made %s and %s", a, b)
	}
	for _, d := range []string{a, b, filepath.Dir(a), root} {
		if fi, err := os.Stat(d); err != nil || fi.Mode().Perm() != 0o700 {
			t.Errorf("%s: %v", d, err)
		}
	}
	for _, d := range []string{a, b} {
		if err := os.WriteFile(filepath.Join(d, FileRecord), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	dir, files, err := RecordFilesOf(id)
	if err != nil || dir != filepath.Dir(a) || len(files) != 2 || files[0] != filepath.Join(a, FileRecord) || files[1] != filepath.Join(b, FileRecord) {
		t.Errorf("found %v in %s: %v", files, dir, err)
	}
	// A link in place of a record file is not followed and not passed by.
	c, _ := NewOutDir(id, now)
	if err := os.Symlink(filepath.Join(a, FileRecord), filepath.Join(c, FileRecord)); err != nil {
		t.Fatal(err)
	}
	if _, _, err := RecordFilesOf(id); err == nil || !strings.Contains(err.Error(), "not a regular file") {
		t.Errorf("a link: %v", err)
	}
	// The id becomes a path: nothing but the hub's form is taken.
	for _, bad := range []string{"..", ".", "../x", "cl-x", "", "cl-" + strings.Repeat("7f", 12) + "/.."} {
		if _, err := NewOutDir(bad, now); err == nil {
			t.Errorf("NewOutDir(%q) was taken", bad)
		}
		if _, _, err := RecordFilesOf(bad); err == nil {
			t.Errorf("RecordFilesOf(%q) was taken", bad)
		}
	}
	// A relative XDG_STATE_HOME is ignored, as the specification says.
	t.Setenv(StateHomeEnv, "relative")
	if r, err := OutRoot(); err != nil || !filepath.IsAbs(r) {
		t.Errorf("OutRoot with a relative base: %s, %v", r, err)
	}
}

// TestTheReportPeriodIsTheAgents: what attach says about when the cluster
// shows in the hub rests on the agent's own default period.
func TestTheReportPeriodIsTheAgents(t *testing.T) {
	if AgentReportPeriod != run.DefaultPeriod {
		t.Errorf("attach says %s, the agent's default is %s", AgentReportPeriod, run.DefaultPeriod)
	}
	b, err := templates.ReadFile("templates/agent.yaml.tmpl")
	if err != nil || bytes.Contains(b, []byte("snapshot-period")) {
		t.Errorf("agent.yaml sets the agent's period (%v): AgentReportPeriod must follow it", err)
	}
}

// TestFeedGivesTheSecretOnStdinOnly: a real child gets the secret on its
// standard input and nowhere else (not in its environment, with
// MINOSD_JOIN_TOKEN set here); what it prints, the secret included, never
// reaches the error, ending well or not.
func TestFeedGivesTheSecretOnStdinOnly(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh")
	}
	t.Setenv(JoinTokenEnv, tokenValue)
	for _, exit := range []int{0, 3} {
		dir := t.TempDir()
		in, env := filepath.Join(dir, "in"), filepath.Join(dir, "env")
		script := `cat > "$1"; env > "$2"; cat "$1"; cat "$1" >&2; exit ` + fmt.Sprint(exit)
		err := ExecRunner{Timeout: 30 * time.Second}.Feed(context.Background(), sh, []string{"-c", script, "sh", in, env}, []byte(tokenValue))
		if got, _ := os.ReadFile(in); string(got) != tokenValue {
			t.Errorf("exit %d: the child read %d bytes, not the secret", exit, len(got))
		}
		if got, _ := os.ReadFile(env); bytes.Contains(got, []byte(tokenRandom())) || bytes.Contains(got, []byte(JoinTokenEnv+"=")) {
			t.Errorf("exit %d: the child's environment carries the token", exit)
		}
		switch {
		case exit == 0 && err != nil:
			t.Errorf("a child that ended well: %v", err)
		case exit != 0 && err == nil:
			t.Error("a child that failed: no error")
		case err != nil && (strings.Contains(err.Error(), tokenRandom()) || !strings.Contains(err.Error(), "not shown")):
			t.Errorf("the error: %v", err)
		}
	}
}

// stubRunner answers every Run with out.
type stubRunner struct{ out string }

func (s stubRunner) Run(context.Context, string, []string, []byte) ([]byte, error) {
	return []byte(s.out), nil
}
func (stubRunner) Pipe(context.Context, string, []string, []string) error { return nil }

// TestAgentClusterID: only attach's Deployment with one container naming
// one id of the hub's form gives an id; no Deployment of attach's is
// ErrNoAgentClusterID, one of another shape ErrAgentClusterIDUnread.
func TestAgentClusterID(t *testing.T) {
	id := "cl-" + strings.Repeat("7f", 12)
	dep := func(label string, containers string) string {
		return `{"kind":"Deployment","metadata":{"name":"minosd-agent","namespace":"minosd-system","labels":{"app.kubernetes.io/managed-by":"` + label + `"}},"spec":{"template":{"spec":{"containers":[` + containers + `]}}}}`
	}
	one := func(args ...string) string {
		b, _ := json.Marshal(map[string]any{"name": "agent", "args": args})
		return string(b)
	}
	f := newFakeCluster(t, "v1.14.5")
	unread := "(unread)"
	for out, want := range map[string]string{
		dep("minosctl", one("--hub-url=https://h", "--cluster-id="+id)): id,
		"":                                      "",
		dep("someone", one("--cluster-id="+id)): "",
		dep("minosctl", one("--cluster-id="+id, "--cluster-id="+id)): unread,
		dep("minosctl", one("--cluster-id=../x")):                    unread,
		dep("minosctl", one("--hub-url=https://h")):                  unread,
		dep("minosctl", one("--cluster-id="+id)+","+one()):           unread,
		dep("minosctl", one("--cluster-id", id)):                     unread,
	} {
		a := f.access1()
		a.Runner = stubRunner{out}
		got, err := a.AgentClusterID(context.Background())
		switch want {
		case "":
			if got != "" || !errors.Is(err, ErrNoAgentClusterID) {
				t.Errorf("%s: %q, %v; want none", out, got, err)
			}
		case unread:
			if got != "" || !errors.Is(err, ErrAgentClusterIDUnread) {
				t.Errorf("%s: %q, %v; want unread", out, got, err)
			}
		default:
			if got != want || err != nil {
				t.Errorf("%s: %q, %v; want %q", out, got, err, want)
			}
		}
	}
}

// TestMarkDetached: a detach that ended well renames the runs whose files
// it took and no other: not one made between the listing and the end of
// detach. RecordFilesOf then takes only that one.
func TestMarkDetached(t *testing.T) {
	t.Setenv(StateHomeEnv, t.TempDir())
	id := "cl-" + strings.Repeat("7f", 12)
	at := time.Date(2026, 11, 25, 20, 0, 0, 0, time.UTC)
	run := func(at time.Time) string {
		d, err := NewOutDir(id, at)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(d, FileRecord), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
		return d
	}
	runs := []string{run(at), run(at)}
	_, taken, err := RecordFilesOf(id)
	if err != nil || len(taken) != 2 {
		t.Fatalf("listed %v: %v", taken, err)
	}
	later := run(at.Add(time.Hour)) // an attach while detach ran
	marked, err := MarkDetached(id, taken)
	if err != nil || len(marked) != 2 || marked[0] != runs[0]+DetachedSuffix || marked[1] != runs[1]+DetachedSuffix {
		t.Fatalf("marked %v: %v", marked, err)
	}
	if _, err := os.Stat(later); err != nil {
		t.Errorf("the later run was renamed: %v", err)
	}
	if _, files, err := RecordFilesOf(id); err != nil || len(files) != 1 || files[0] != filepath.Join(later, FileRecord) {
		t.Errorf("after the mark: %v, %v", files, err)
	}
	// Nothing but a record file of a run of this cluster is renamed.
	for _, bad := range []string{filepath.Join(t.TempDir(), FileRecord), filepath.Join(later, "STEPS.md"), runs[0] + DetachedSuffix + "/" + FileRecord} {
		if got, err := MarkDetached(id, []string{bad}); err == nil || len(got) != 0 {
			t.Errorf("%s: renamed %v", bad, got)
		}
	}
}

// TestRecordFilesOfRefusesAnotherUsersFile: a record file or a run's
// directory that belongs to another user is not taken. Only root can give
// a file away, so this runs as root (on the project's check machine).
func TestRecordFilesOfRefusesAnotherUsersFile(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("only root can give a file to another user")
	}
	id := "cl-" + strings.Repeat("7f", 12)
	for _, what := range []string{"file", "run"} {
		t.Setenv(StateHomeEnv, t.TempDir())
		d, err := NewOutDir(id, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		file := filepath.Join(d, FileRecord)
		if err := os.WriteFile(file, []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
		target := file
		if what == "run" {
			target = d
		}
		if err := os.Lchown(target, 12345, 12345); err != nil {
			t.Fatal(err)
		}
		if _, files, err := RecordFilesOf(id); err == nil || !strings.Contains(err.Error(), "belongs to another user") {
			t.Errorf("%s of another user: %v, %v", what, files, err)
		}
	}
}
