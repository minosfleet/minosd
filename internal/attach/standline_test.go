//go:build stand

package attach

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	clientconfig "github.com/siderolabs/talos/pkg/machinery/client/config"

	"github.com/minosfleet/minosd/internal/api/client"
)

// e2eLineTime is what the line run may take before its cleanup: the hub,
// the line with its questions, the agent's first report and the detach.
const e2eLineTime = 30 * time.Minute

// TestStandAttachLine runs the console's attach line as an owner pastes
// it into a terminal (make stand-e2e-line): the hub's own attach.sh,
// fetched with the pin; the minosctl it serves, compared with its sums;
// the wizard's questions answered as they come, in the mode
// MINOSD_E2E_LINE names. The hub serves agent images a release signed
// (MINOSD_E2E_LINE_AGENT and _MANAGE), which the wizard checks, and sits
// behind TLS of the test's own, as behind a proxy, with the pin of its
// key. The agent must report, the link must hold the run's steps, the
// cluster must run the mode's image; then the cluster is detached and
// held against what it was before.
//
// With MINOSD_E2E_LINE_VIA=agents the line is the panel's form for a
// machine that reaches only the hub's agents' address and nothing else:
// the link CA read there and compared with the link's sum, then the hub's
// own attach.sh from that address. The public address refuses everything
// from the link's creation on, and must not have been asked once.
func TestStandAttachLine(t *testing.T) {
	mode := os.Getenv("MINOSD_E2E_LINE")
	if mode == "" {
		t.Skip("MINOSD_E2E_LINE does not name a mode (make stand-e2e-line)")
	}
	if mode != string(client.Observe) && mode != string(client.Manage) {
		t.Fatalf("MINOSD_E2E_LINE=%q: observe or manage", mode)
	}
	line, err := ParseLine(os.Getenv("MINOSD_STAND_E2E"))
	if err != nil {
		t.Fatalf("STAND_E2E: %v", err)
	}
	a, _ := stand(t, line)
	hubBin, minosctl, clients := e2eEnv(t, "MINOSD_E2E_HUB"), e2eEnv(t, "MINOSD_E2E_MINOSCTL"), e2eEnv(t, "MINOSD_E2E_CLIENTS")
	observeImage, manageImage := e2eEnv(t, "MINOSD_E2E_LINE_AGENT"), e2eEnv(t, "MINOSD_E2E_LINE_MANAGE")
	want := observeImage
	if mode == string(client.Manage) {
		want = manageImage
	}
	ctx := context.Background()
	cl := &e2eCleanup{}
	stopGuard := cl.guard(t, e2eLineTime)
	t.Cleanup(func() {
		cl.run()
		stopGuard()
	})

	plan := atRest(t, a)
	facts := plan.Facts
	rest := takeSnapshot(t, a, facts)
	keys := readClusterKeys(t, a, facts)
	host, err := hostAddressOn(facts.controlPlanes()[0])
	if err != nil {
		t.Fatal(err)
	}
	talosCfg, err := clientconfig.Open(a.Talosconfig)
	if err != nil || talosCfg.Context == "" {
		t.Fatalf("the stand's talosconfig names no context: %v", err)
	}

	// The hub's public address: TLS ends in front of it, as at a proxy,
	// and the console gives the pin of that key.
	via := os.Getenv("MINOSD_E2E_LINE_VIA")
	if via != "" && via != "agents" {
		t.Fatalf("MINOSD_E2E_LINE_VIA=%q: agents or nothing", via)
	}
	var target atomic.Pointer[url.URL]
	// closed: the public address is out of reach of the line's machine.
	var closed atomic.Bool
	var closedHits atomic.Int32
	front := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if closed.Load() {
			closedHits.Add(1)
			http.Error(w, "the public address is closed to this machine", http.StatusServiceUnavailable)
			return
		}
		u := target.Load()
		if u == nil {
			http.Error(w, "the hub is not up yet", http.StatusServiceUnavailable)
			return
		}
		httputil.NewSingleHostReverseProxy(u).ServeHTTP(w, r)
	}))
	front.StartTLS()
	cl.add(front.Close)
	spki := sha256.Sum256(front.Certificate().RawSubjectPublicKeyInfo)
	pin := "sha256//" + base64.StdEncoding.EncodeToString(spki[:])

	idp := newE2EIDP(t)
	hub := startE2EHubAt(t, cl, hubBin, host, idp, front.URL,
		"--public-tls-pin", pin, "--agent-image", observeImage, "--agent-manage-image", manageImage, "--clients-dir", clients)
	hub.keys = keys
	api, err := url.Parse(hub.api)
	if err != nil {
		t.Fatal(err)
	}
	target.Store(api)
	session := hub.signIn(idp)
	var token client.TokenIssued
	if code := hub.call(http.MethodPost, "/api/v1alpha1/tokens", session, client.TokenCreate{
		ClusterIds: []string{}, Description: "stand-e2e-line", ExpiresAt: time.Now().Add(2 * time.Hour), Role: client.Operator, Scope: client.ScopeFleet,
	}, &token); code != http.StatusCreated || token.Secret == "" {
		t.Fatalf("creating a token as the signed-in admin: %d\n%s", code, hub.logTail())
	}
	hub.bearer = token.Secret
	hub.secrets = append(hub.secrets, token.Secret)

	name := filepath.Base(filepath.Dir(a.Kubeconfig))
	var cluster client.Cluster
	if code := hub.call(http.MethodPost, "/api/v1alpha1/clusters", nil, client.ClusterCreate{Name: name}, &cluster); code != http.StatusCreated || cluster.Id == "" {
		t.Fatalf("creating the cluster: %d\n%s", code, hub.logTail())
	}
	var link client.AttachLinkIssued
	if code := hub.call(http.MethodPost, "/api/v1alpha1/clusters/"+cluster.Id+"/attach-links", nil, client.AttachLinkCreate{}, &link); code != http.StatusCreated || link.SecretUrl == "" {
		t.Fatalf("creating an attach link: %d\n%s", code, hub.logTail())
	}
	hub.secrets = append(hub.secrets, link.SecretUrl, link.SecretUrl[strings.LastIndex(link.SecretUrl, "/")+1:])
	if link.FetchTrust.Pin == nil || *link.FetchTrust.Pin != pin || link.FetchTrust.PubliclyTrusted {
		t.Fatalf("the link's trust is not the pin of the hub's public key: %+v", link.FetchTrust)
	}
	if link.AgentImage != observeImage {
		t.Fatalf("the link gives the image %s, not %s", link.AgentImage, observeImage)
	}
	t.Logf("the hub runs behind %s with the pin %s; cluster %s, link %s", front.URL, pin, cluster.Id, link.Id)

	// The owner's machine: a home of its own, where the line keeps
	// minosctl and the wizard writes the attach's files.
	home, err := os.MkdirTemp("", "minosd-stand-line-")
	if err != nil {
		t.Fatal(err)
	}
	cl.add(func() {
		if err := os.RemoveAll(home); err != nil {
			t.Errorf("THE DIRECTORY %s OF THIS TEST IS STILL THERE: %v", home, err)
		}
	})
	access := []string{"--kubeconfig", a.Kubeconfig, "--kube-context", a.KubeContext, "--talosconfig", a.Talosconfig, "--talos-context", talosCfg.Context, "--yes"}
	detached := false
	detach := func() (string, error) {
		args := append([]string{"detach"}, access...)
		if r := findRecord(home); r != "" {
			args = append(args, "--record-file", r)
		}
		report, err := runTool(8*time.Minute, minosctl, args...)
		shown, hit := e2eShown("what minosctl detach printed", report, hub.secrets)
		if hit {
			t.Error("what minosctl detach printed holds a token of this run")
		}
		return shown, err
	}
	// Cleanups run last first: this runs after the detach below.
	cl.add(func() {
		p, err := a.BuildPlan(ctx)
		if err != nil {
			t.Errorf("the stand could not be read at the end: %v", err)
			return
		}
		if len(p.Ours) != 0 || p.NamespaceExists || p.RecordExists {
			t.Errorf("at the end the stand still holds what attach made: %v", p.Ours)
		}
		unexpected, _ := compare(rest, takeSnapshot(t, a, p.Facts))
		for _, u := range unexpected {
			if csrCleaned(u) {
				continue
			}
			t.Errorf("at the end the stand differs from what it was before the test: %s", u)
		}
	})
	cl.add(func() {
		if detached {
			return
		}
		t.Log("cleaning up: detaching the stand")
		if report, err := detach(); err != nil {
			t.Errorf("THE STAND MAY STILL BE ATTACHED: %v\n%s", err, report)
		}
	})

	// The line, as the console gives it for a hub whose version is no
	// release (web/src/lib/attachline.ts): the hub's own attach.sh.
	q := func(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }
	pasted := fmt.Sprintf("sh -c \"$(curl -fsSL --pinnedpubkey %s -k %s/attach.sh)\" \\\n  attach %s --pin %s", q(pin), front.URL, q(link.SecretUrl), q(pin))
	if via == "agents" {
		// The panel's form without the release's script
		// (web/src/lib/attachline.ts agentsLine, offline).
		v := link.ViaAgents
		if v == nil {
			t.Fatalf("the hub gave no link on its agents' address\n%s", hub.logTail())
		}
		hub.secrets = append(hub.secrets, v.SecretUrl)
		u, err := url.Parse(v.SecretUrl)
		if err != nil || u.Host != hub.link {
			t.Fatalf("the agents' link is not on the hub's link address %s: %v", hub.link, err)
		}
		origin := "https://" + u.Host
		pasted = fmt.Sprintf("d=$(mktemp -d) && minosd_sum() { [ \"$( (sha256sum \"$1\" 2>/dev/null || shasum -a 256 \"$1\") | cut -c1-64)\" = \"$2\" ] || { echo \"minosd attach: $1 is not the file the line names; nothing was run\" >&2; return 1; }; } && \\\n"+
			"  curl -fsSk -o \"$d/link-ca.pem\" %s/link-ca.pem && minosd_sum \"$d/link-ca.pem\" %s && \\\n"+
			"  curl -fsS --cacert \"$d/link-ca.pem\" -o \"$d/attach.sh\" %s/attach.sh && minosd_sum \"$d/attach.sh\" %s && \\\n"+
			"  sh \"$d/attach.sh\" attach %s --ca-sha256 %s", origin, v.CaSha256, origin, v.ScriptSha256, q(v.SecretUrl), v.CaSha256)
		closed.Store(true)
		t.Logf("the public address %s is closed to the line; it runs against %s", front.URL, origin)
	}
	answers := lineAnswers(a, talosCfg.Context, mode)
	started := time.Now()
	out, asked, err := runLine(t, pasted, home, answers, 20*time.Minute)
	shown, hit := e2eShown("what the line printed", out, hub.secrets)
	if hit {
		t.Error("what the line printed holds a token of this run")
	}
	if hits := scanKeys([]byte(out), keys); len(hits) > 0 {
		t.Errorf("KEY MATERIAL: what the line printed holds %s", strings.Join(hits, ", "))
		shown = "(not printed: it holds the cluster's key material)"
	}
	if err != nil {
		t.Fatalf("the line: %v\n%s\n%s", err, shown, hub.logTail())
	}
	t.Logf("the line ended in %s; it asked %s; it printed:\n%s", time.Since(started).Round(time.Second), strings.Join(asked, ", "), shown)
	if n := closedHits.Load(); n != 0 {
		t.Errorf("the line asked the closed public address %d times", n)
	}
	wantAsked := []string{"go on", "kubeconfig", "kube context", "talosconfig", "talos context", "this cluster", "mode"}
	if mode == string(client.Manage) {
		wantAsked = append(wantAsked, "manage")
	}
	for _, w := range wantAsked {
		if n := countOf(asked, w); n != 1 {
			t.Errorf("the line asked %q %d times, want once", w, n)
		}
	}
	if mode == string(client.Observe) && slices.Contains(asked, "manage") {
		t.Error("the line asked for the manage mode's yes in the observe mode")
	}
	if !slices.Contains(asked, "apply") {
		t.Error("the line changed the cluster without asking to apply")
	}

	// The agent reports, and the link holds the run's steps.
	deadline := time.Now().Add(5 * time.Minute)
	for {
		var c client.Cluster
		if code := hub.call(http.MethodGet, "/api/v1alpha1/clusters/"+cluster.Id, nil, nil, &c); code == http.StatusOK && c.Attachment.State == client.AttachmentStateConnected {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the agent did not report within 5 minutes of the line's end\n%s", hub.logTail())
		}
		time.Sleep(3 * time.Second)
	}
	var seen client.AttachLink
	if code := hub.call(http.MethodGet, "/api/v1alpha1/clusters/"+cluster.Id+"/attach-links/"+link.Id, nil, nil, &seen); code != http.StatusOK {
		t.Fatalf("reading the link: %d", code)
	}
	if seen.State != client.AttachLinkUsed || seen.ClaimedBy == nil || seen.ClaimedBy.Host == "" {
		t.Errorf("the link after the line: state %s, claimed by %+v", seen.State, seen.ClaimedBy)
	}
	var steps []string
	if seen.Progress != nil {
		for _, p := range *seen.Progress {
			steps = append(steps, string(p.Step))
			if p.Step == client.AttachStepModeSet && (p.Mode == nil || string(*p.Mode) != mode) {
				got := "none"
				if p.Mode != nil {
					got = string(*p.Mode)
				}
				t.Errorf("the run reported the mode %s, want %s", got, mode)
			}
			if p.Step == client.AttachStepClusterChecked && (p.Machines == nil || int(*p.Machines) != len(facts.Nodes)) {
				t.Errorf("the run reported %v machines, the stand has %d", p.Machines, len(facts.Nodes))
			}
		}
	}
	wantSteps := []string{"clusterChecked", "awaitingYes", "talosAccessOn", "manifestApplied", "modeSet"}
	if !slices.Equal(steps, wantSteps) {
		t.Errorf("the run reported the steps %v, want %v", steps, wantSteps)
	}

	// The cluster runs the mode's image.
	deadline = time.Now().Add(4 * time.Minute)
	for {
		got, err := a.kubectl(ctx, nil, "get", "deployment", "--namespace", Namespace, AgentName, "-o", "jsonpath={.spec.template.spec.containers[0].image}")
		if err == nil && strings.TrimSpace(string(got)) == want {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the agent's Deployment runs %q, want %s (%v)", strings.TrimSpace(string(got)), want, err)
		}
		time.Sleep(3 * time.Second)
	}
	t.Logf("the agent of the %s mode reports, on %s", mode, want)

	report, err := detach()
	if err != nil {
		t.Fatalf("minosctl detach: %v\n%s", err, report)
	}
	detached = true
	t.Logf("minosctl detach:\n%s", report)
}

// findRecord is the attach record the wizard wrote under home, or "".
func findRecord(home string) string {
	found := ""
	_ = filepath.WalkDir(filepath.Join(home, ".local", "state", "minosd", "attach"), func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() && d.Name() == FileRecord {
			found = p
		}
		return nil
	})
	return found
}

func countOf(list []string, s string) int {
	n := 0
	for _, v := range list {
		if v == s {
			n++
		}
	}
	return n
}

// lineAnswer is one question of the line, known by how its prompt ends,
// and the answer to it; answer gets what was printed since the last answer.
type lineAnswer struct {
	name   string
	prompt *regexp.Regexp
	answer func(printed string) (string, error)
}

var listItemRE = regexp.MustCompile(`(?m)^\s+(\d+)\s+(\S+)`)

// numberOf is the number of the list item named name in printed.
func numberOf(printed, name string) (string, error) {
	for _, m := range listItemRE.FindAllStringSubmatch(printed, -1) {
		if m[2] == name {
			return m[1], nil
		}
	}
	return "", fmt.Errorf("the list does not name %s:\n%s", name, printed)
}

func lineAnswers(a *Access, talosContext, mode string) []lineAnswer {
	say := func(s string) func(string) (string, error) { return func(string) (string, error) { return s, nil } }
	pick := func(printed string) (string, error) {
		name := a.KubeContext
		if strings.Contains(printed, "The machines' context in") {
			name = talosContext
		}
		return numberOf(printed, name)
	}
	modeAnswer := ""
	if mode == string(client.Manage) {
		modeAnswer = "manage"
	}
	return []lineAnswer{
		{"go on", regexp.MustCompile(`minosd attach: go on\? \[y/N\]$`), say("y")},
		{"kubeconfig", regexp.MustCompile(`Your kubeconfig file( \[[^\]]*\])?:$`), say(a.Kubeconfig)},
		{"talosconfig", regexp.MustCompile(`Your talosconfig file( \[[^\]]*\])?:$`), say(a.Talosconfig)},
		{"context", regexp.MustCompile(`(Number \(1-\d+\), or q to stop|Enter takes it, q stops):$`), func(printed string) (string, error) {
			n, err := pick(printed)
			if err != nil || !strings.Contains(printed, "Enter takes it") {
				return n, err
			}
			return "", nil
		}},
		{"this cluster", regexp.MustCompile(`Is this the cluster \S+ of the hub\? \[y/N\]$`), say("y")},
		{"mode", regexp.MustCompile(`Mode \[observe\]:$`), say(modeAnswer)},
		{"manage", regexp.MustCompile(`Attach in the manage mode, .*\[y/N\]$`), say("y")},
		{"apply", regexp.MustCompile(`(Apply these changes|Apply with these)\? \[y/N\]$`), say("y")},
	}
}

// runLine runs the pasted line in a terminal of its own (script(1)) and
// answers its questions as each comes. It returns what the terminal
// showed and the names of the questions asked, in order; a question it
// has no answer for, or a line that does not end in time, is an error.
func runLine(t *testing.T, pasted, home string, answers []lineAnswer, timeout time.Duration) (string, []string, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "script", "-qfec", pasted, "/dev/null")
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + home, "TMPDIR=" + home, "TERM=dumb", "LANG=C.UTF-8"}
	cmd.Dir = home
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return "", nil, err
	}
	defer stdin.Close()
	var mu sync.Mutex
	var out bytes.Buffer
	pr, pw := io.Pipe()
	cmd.Stdout, cmd.Stderr = pw, pw
	read := make(chan struct{})
	go func() {
		defer close(read)
		buf := make([]byte, 4096)
		for {
			n, err := pr.Read(buf)
			mu.Lock()
			out.Write(buf[:n])
			mu.Unlock()
			if err != nil {
				return
			}
		}
	}()
	if err := cmd.Start(); err != nil {
		return "", nil, err
	}
	ended := make(chan error, 1)
	go func() {
		err := cmd.Wait()
		pw.Close()
		ended <- err
	}()
	var asked []string
	pos, seen := 0, 0
	quiet := time.Now()
	for {
		select {
		case err := <-ended:
			<-read
			mu.Lock()
			defer mu.Unlock()
			return out.String(), asked, err
		case <-time.After(200 * time.Millisecond):
		}
		mu.Lock()
		printed := strings.ReplaceAll(out.String()[pos:], "\r", "")
		end := len(out.String())
		mu.Unlock()
		tail := strings.TrimRight(printed, " ")
		var hit *lineAnswer
		for i := range answers {
			if answers[i].prompt.MatchString(tail) {
				hit = &answers[i]
				break
			}
		}
		if end != seen {
			seen, quiet = end, time.Now()
		}
		if hit == nil {
			// A question nobody answers stops the line, as a person
			// would have stopped to read it.
			if (strings.HasSuffix(tail, "]") || strings.HasSuffix(tail, ":")) && time.Since(quiet) > 90*time.Second {
				_ = cmd.Process.Kill()
				return printed, asked, fmt.Errorf("a question the test has no answer for: %q", lastLine(tail))
			}
			continue
		}
		answer, err := hit.answer(printed)
		if err != nil {
			_ = cmd.Process.Kill()
			return printed, asked, err
		}
		name := hit.name
		if name == "context" {
			name = "kube context"
			if strings.Contains(printed, "The machines' context in") {
				name = "talos context"
			}
		}
		asked = append(asked, name)
		if _, err := io.WriteString(stdin, answer+"\n"); err != nil {
			return printed, asked, err
		}
		pos = end
	}
}

func lastLine(s string) string {
	if i := strings.LastIndex(s, "\n"); i >= 0 {
		return s[i+1:]
	}
	return s
}
