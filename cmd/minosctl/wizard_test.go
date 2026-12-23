package main

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/attach"
	"github.com/minosfleet/minosd/internal/link/clusterca"
)

// wizardHub is a hub of one link for the wizard: it takes a claim, then
// serves the run's signed fetch and keeps its signed reports.
type wizardHub struct {
	srv         *httptest.Server
	pin, link   string
	mu          sync.Mutex
	key         ed25519.PublicKey
	claims      int
	fetches     int
	unsigned    int
	steps       []string
	manageImage string
	kubeCA      []string // of the record, as the claim answers it
}

func newWizardHub(t *testing.T, served []byte, manageImage string) *wizardHub {
	t.Helper()
	h := &wizardHub{manageImage: manageImage}
	value := "minosd_attach_" + strings.Repeat("A", 43)
	base := "/attach/" + value
	h.srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.mu.Lock()
		defer h.mu.Unlock()
		body, _ := io.ReadAll(r.Body)
		if r.URL.EscapedPath() == base+"/claim" {
			var c struct{ PublicKey, Host string }
			_ = json.Unmarshal(body, &c)
			k, err := attach.ParseRunKey(c.PublicKey)
			if err != nil || c.Host == "" {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			h.claims++
			h.key = k
			b, _ := json.Marshal(attach.Claimed{LinkID: "al-0123456789abcdef01234567", ClusterID: "cl-7f7f7f7f7f7f7f7f7f7f7f7f", ClusterName: "edge", HubVersion: "v0.2.0-alpha.16", AgentManageImage: h.manageImage, KubernetesCA: h.kubeCA})
			w.Write(b)
			return
		}
		if h.key == nil || attach.VerifyRun(h.key, r.Method, r.URL.EscapedPath(), r.Header, body, time.Now()) != nil {
			h.unsigned++
			w.WriteHeader(http.StatusConflict)
			return
		}
		switch r.URL.EscapedPath() {
		case base:
			h.fetches++
			w.Write(served)
		case base + "/progress":
			var p attach.Progress
			_ = json.Unmarshal(body, &p)
			h.steps = append(h.steps, p.Step+p.Mode)
			w.WriteHeader(http.StatusNoContent)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(h.srv.Close)
	sum := sha256.Sum256(h.srv.Certificate().RawSubjectPublicKeyInfo)
	h.pin = "sha256//" + base64.StdEncoding.EncodeToString(sum[:])
	h.link = h.srv.URL + base
	return h
}

func (h *wizardHub) seen() (claims, fetches, unsigned int, steps string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.claims, h.fetches, h.unsigned, strings.Join(h.steps, ",")
}

// wizardFiles writes a kubeconfig and a talosconfig with the contexts the
// scripted cluster answers to, where withScript put its own files.
func wizardFiles(t *testing.T, detachArgs []string) (kubeconfig, talosconfig string) {
	t.Helper()
	for i, a := range detachArgs {
		switch a {
		case "--kubeconfig":
			kubeconfig = detachArgs[i+1]
		case "--talosconfig":
			talosconfig = detachArgs[i+1]
		}
	}
	kc := `apiVersion: v1
kind: Config
clusters:
- name: fake
  cluster: {server: "https://10.6.0.2:6443"}
users:
- name: admin@fake
  user: {}
contexts:
- name: admin@fake
  context: {cluster: fake, user: admin@fake}
`
	tc := `context: fake
contexts:
  fake:
    endpoints: [10.6.0.2]
    nodes: [10.6.0.2]
`
	if err := os.WriteFile(kubeconfig, []byte(kc), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(talosconfig, []byte(tc), 0o600); err != nil {
		t.Fatal(err)
	}
	return kubeconfig, talosconfig
}

func wizardServed(t *testing.T, image string) []byte {
	t.Helper()
	ca, err := os.ReadFile("../../internal/attach/testdata/hub-ca.pem")
	if err != nil {
		t.Fatal(err)
	}
	served, err := attach.RenderServed(attach.Served{ClusterID: "cl-7f7f7f7f7f7f7f7f7f7f7f7f", HubURL: "https://hub.example:8443", HubCAPEM: ca, AgentImage: image,
		JoinToken: "minosd_join_" + strings.Repeat("T", 43)})
	if err != nil {
		t.Fatal(err)
	}
	return served
}

// TestTheWizardClaimsAsksAndFetchesSigned walks the wizard on a terminal:
// the link from the environment is claimed, the files and contexts are
// asked for, the cluster is shown and confirmed, the mode is observe with
// Enter, and the fetch after the plan's yes is signed by the run. The
// steps reach the hub. The scripted cluster then stops attach at its first
// change, and the wizard says it stopped.
func TestTheWizardClaimsAsksAndFetchesSigned(t *testing.T) {
	image := "registry.example/minosd-agent@sha256:" + strings.Repeat("cd", 32)
	manage := "registry.example/minosd-agent-manage@sha256:" + strings.Repeat("ef", 32)
	h := newWizardHub(t, wizardServed(t, image), manage)
	h.kubeCA = clusterca.Digests(rootCA("fake")) // attached again: the same cluster
	_, detachArgs := withScript(t, "v1.14.5", false)
	kc, tc := wizardFiles(t, detachArgs)
	t.Setenv(attach.StateHomeEnv, t.TempDir())
	t.Setenv(attach.LinkEnv, h.link)
	// The kubeconfig, its one context, the talosconfig, its one context,
	// the cluster, the mode, the plan, the hub's values.
	asTerminal(t, kc+"\n\n"+tc+"\n\ny\n\ny\ny\n")
	code, stdout, stderr := minosctl("attach", "--wizard", "--pin", h.pin, "--trust-agent-image", image)
	if code != 1 {
		t.Fatalf("exit %d\n%s\n%s", code, stdout, stderr)
	}
	for _, want := range []string{"attaches the cluster edge (cl-7f7f7f7f7f7f7f7f7f7f7f7f)", "admin@fake", "https://10.6.0.2:6443", "control plane",
		"Is this the cluster edge of the hub? [y/N]", "The mode:", "Mode [observe]: ", "Apply these changes? [y/N]", "Apply with these? [y/N]"} {
		if !strings.Contains(stderr, want) {
			t.Errorf("the wizard does not say %q:\n%s", want, stderr)
		}
	}
	if os.Getenv(attach.LinkEnv) != "" {
		t.Error("the link stays in the environment")
	}
	claims, fetches, unsigned, steps := h.seen()
	if claims != 1 || fetches != 1 || unsigned != 0 {
		t.Errorf("claims %d, fetches %d, unsigned %d", claims, fetches, unsigned)
	}
	if steps != "clusterChecked,awaitingYes,stopped" {
		t.Errorf("steps: %s", steps)
	}
	if strings.Contains(stdout+stderr, strings.Repeat("A", 43)) || strings.Contains(stdout+stderr, strings.Repeat("T", 43)) {
		t.Error("the link or the join token was shown")
	}
}

// TestTheWizardStopsBeforeTheFetch: a no to the cluster, a manage without
// its second yes, or an answer that is not a mode fetches nothing and
// changes nothing; the stop reaches the hub.
func TestTheWizardStopsBeforeTheFetch(t *testing.T) {
	image := "registry.example/minosd-agent@sha256:" + strings.Repeat("cd", 32)
	manage := "registry.example/minosd-agent-manage@sha256:" + strings.Repeat("ef", 32)
	for name, c := range map[string]struct{ typed, said string }{
		// What is typed after the no is never asked for.
		"not this cluster":       {"n\n\ny\ny\ny\n", "Is this the cluster edge"},
		"manage, then no":        {"y\nmanage\nn\n", "giving the hub the reach of cluster-admin"},
		"not a mode":             {"y\nroot\n", "is not a mode"},
		"no answer to the mode":  {"y\n", "The mode:"},
		"a list number off list": {"", "not a number of the list"},
		// The record had an agent in another Kubernetes cluster.
		"a cluster that cannot be told": {"y\n\ny\ny\ny\n", "cannot tell whether this is the Kubernetes cluster that was attached as edge"},
		"another cluster":               {"y\n\ny\ny\ny\n", "this is not the Kubernetes cluster that was attached as edge"},
	} {
		t.Run(name, func(t *testing.T) {
			h := newWizardHub(t, wizardServed(t, image), manage)
			s, detachArgs := withScript(t, "v1.14.5", false)
			if name == "a cluster that cannot be told" {
				s.noRootCA = true
			}
			if name == "another cluster" || name == "a cluster that cannot be told" {
				h.kubeCA = clusterca.Digests(rootCA("theirs"))
			}
			kc, tc := wizardFiles(t, detachArgs)
			t.Setenv(attach.StateHomeEnv, t.TempDir())
			t.Setenv(attach.LinkEnv, h.link)
			typed := kc + "\n\n" + tc + "\n\n" + c.typed
			if c.typed == "" {
				typed = kc + "\n7\n7\n7\n"
			}
			asTerminal(t, typed)
			code, stdout, stderr := minosctl("attach", "--wizard", "--pin", h.pin, "--trust-agent-image", image)
			if code != 1 || !strings.Contains(stderr, c.said) || !strings.Contains(stderr, "Nothing in the cluster was changed") ||
				!strings.Contains(stderr, wizardLinkGone) || strings.Contains(stderr, "still good") {
				t.Errorf("exit %d\n%s\n%s", code, stdout, stderr)
			}
			_, fetches, _, steps := h.seen()
			if fetches != 0 || !strings.HasSuffix(steps, "stopped") {
				t.Errorf("fetches %d, steps %s", fetches, steps)
			}
			if name == "not this cluster" || strings.Contains(name, "cluster") {
				// Nothing of a cluster the person did not offer reaches the hub.
				if steps != "stopped" || strings.Contains(stderr, "The mode:") {
					t.Errorf("after the no: steps %s\n%s", steps, stderr)
				}
			}
			for _, cmd := range s.cmds {
				if strings.Contains(cmd, " apply ") || strings.Contains(cmd, " patch ") {
					t.Errorf("changed: %s", cmd)
				}
			}
		})
	}
}

// TestTheWizardRefusesWhatItDoesNotTake: the wizard takes no file, context,
// id or link flag, needs the link in its environment and a terminal, and
// claims nothing before those hold.
func TestTheWizardRefusesWhatItDoesNotTake(t *testing.T) {
	h := newWizardHub(t, nil, "")
	t.Setenv(attach.LinkEnv, h.link)
	asTerminal(t, "")
	for _, flags := range [][]string{{"--cluster-id", "cl-7f7f7f7f7f7f7f7f7f7f7f7f"}, {"--kubeconfig", "x"}, {"--link", h.link}, {"--yes"}, {"--dry-run"},
		{"--agent-manage-image", "x"}, {"--talos-line", "1.14"}, {"--out", "d"}, {"--apply"}, {"--talos-context", "x"}, {"--kube-context", "x"}, {"--talosconfig", "x"}} {
		if code, _, stderr := minosctl(append([]string{"attach", "--wizard", "--pin", h.pin}, flags...)...); code != 2 || !strings.Contains(stderr, "is not given with --wizard") {
			t.Errorf("%v: exit %d\n%s", flags, code, stderr)
		}
	}
	t.Setenv(attach.LinkEnv, "")
	if code, _, stderr := minosctl("attach", "--wizard", "--pin", h.pin); code != 2 || !strings.Contains(stderr, attach.LinkEnv) {
		t.Errorf("no link: exit %d\n%s", code, stderr)
	}
	t.Setenv(attach.LinkEnv, h.link)
	withStdin(t, "")
	if code, _, stderr := minosctl("attach", "--wizard", "--pin", h.pin); code != 2 || !strings.Contains(stderr, "on a terminal") {
		t.Errorf("no terminal: exit %d\n%s", code, stderr)
	}
	if claims, _, _, _ := h.seen(); claims != 0 {
		t.Errorf("%d claims before the checks held", claims)
	}
	_ = filepath.Join
}

// TestHostOf: the host name the run gives is always of the hub's form.
func TestHostOf(t *testing.T) {
	form := regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9._-]{0,251}[A-Za-z0-9])?$`)
	for in, want := range map[string]string{
		"laptop.local":                    "laptop.local",
		"Мой ноутбук":                     "unknown",
		"my laptop":                       "my-laptop",
		"":                                "unknown",
		"-x-":                             "x",
		strings.Repeat("a", 252) + ".b.c": strings.Repeat("a", 252),
	} {
		got := hostOf(in)
		if got != want || !form.MatchString(got) {
			t.Errorf("hostOf(%q) = %q, want %q", in, got, want)
		}
	}
}

// TestTheWizardChecksItsFlagsBeforeTheClaim: a usage error does not spend
// the link on a claim.
func TestTheWizardChecksItsFlagsBeforeTheClaim(t *testing.T) {
	h := newWizardHub(t, nil, "")
	t.Setenv(attach.LinkEnv, h.link)
	asTerminal(t, "")
	if code, _, stderr := minosctl("attach", "--wizard", "--pin", h.pin, "--config-import", "bogus"); code != 2 || !strings.Contains(stderr, "is not a setting") {
		t.Errorf("exit %d\n%s", code, stderr)
	}
	t.Setenv(attach.LinkEnv, h.link)
	t.Setenv(attach.JoinTokenEnv, "x")
	if code, _, stderr := minosctl("attach", "--wizard", "--pin", h.pin); code != 2 || !strings.Contains(stderr, attach.JoinTokenEnv) {
		t.Errorf("exit %d\n%s", code, stderr)
	}
	if claims, _, _, _ := h.seen(); claims != 0 {
		t.Errorf("claims %d", claims)
	}
}

// claimedWizard is a wizard whose run claimed the test hub's link.
func claimedWizard(t *testing.T, h *wizardHub, stderr io.Writer) *wizard {
	t.Helper()
	s, err := attach.OpenLink(h.link, attach.LinkTrust{Pin: h.pin})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Claim(context.Background(), "laptop"); err != nil {
		t.Fatal(err)
	}
	return &wizard{ctx: context.Background(), stderr: stderr, session: s}
}

// TestTheWizardsMode: observe by Enter; manage only by its name and a yes;
// nothing to choose where the hub names no manage image.
func TestTheWizardsMode(t *testing.T) {
	for name, c := range map[string]struct {
		typed     string
		canManage bool
		manage    bool
		stopped   bool
	}{
		"Enter":                      {"\n", true, false, false},
		"observe":                    {"observe\n", true, false, false},
		"manage and yes":             {"manage\ny\n", true, true, false},
		"manage and no":              {"manage\nn\n", true, false, true},
		"manage and Enter":           {"manage\n\n", true, false, true},
		"no manage image, Enter":     {"\n", false, false, false},
		"no manage image, manage, y": {"manage\ny\n", false, false, false},
	} {
		t.Run(name, func(t *testing.T) {
			asTerminal(t, c.typed)
			var out strings.Builder
			w := &wizard{ctx: context.Background(), stderr: &out}
			manage, err := w.mode(c.canManage)
			if manage != c.manage || (err != nil) != c.stopped {
				t.Errorf("manage %v, err %v\n%s", manage, err, out.String())
			}
			if !c.canManage && strings.Contains(out.String(), "Mode [observe]") {
				t.Errorf("asked for a mode it cannot give:\n%s", out.String())
			}
		})
	}
}

// TestTheWizardsFinish: the observe mode runs no switch; the manage mode
// runs manage on with the hub's checked image and the observe image, and
// tells the hub the mode only when the switch ended well. A switch that did
// not finish says the way back and reports no mode.
func TestTheWizardsFinish(t *testing.T) {
	manageImage := "registry.example/minosd-agent-manage@sha256:" + strings.Repeat("ef", 32)
	observe := "registry.example/minosd-agent@sha256:" + strings.Repeat("cd", 32)
	c := clusterFlags{kubeconfig: "/k", kubeContext: "admin@edge", talosconfig: "/t", talosContext: "edge"}
	for name, tc := range map[string]struct {
		manage, trusted bool
		code            int
		wantArgs        string
		wantSteps       string
		wantSaid        string
	}{
		"observe":                    {false, false, 0, "", "modeSetobserve", "(observe mode)"},
		"manage":                     {true, false, 0, "on --kubeconfig /k --kube-context admin@edge --cluster-id cl-1 --agent-manage-image " + manageImage + " --agent-image " + observe, "modeSetmanage", "(manage mode)"},
		"manage, vouched":            {true, true, 0, "on --kubeconfig /k --kube-context admin@edge --cluster-id cl-1 --agent-manage-image " + manageImage + " --agent-image " + observe + " --trust-agent-image " + observe, "modeSetmanage", "(manage mode)"},
		"manage unfinished, vouched": {true, true, 1, "on ", "", "--agent-image " + observe + " --trust-agent-image " + observe + "."},
		"manage unfinished":          {true, false, 1, "on ", "", "minosctl manage off --cluster-id cl-1"},
	} {
		t.Run(name, func(t *testing.T) {
			h := newWizardHub(t, nil, manageImage)
			var args []string
			old := switchToManage
			switchToManage = func(_ context.Context, a []string, _, _ io.Writer) int { args = a; return tc.code }
			t.Cleanup(func() { switchToManage = old })
			var stdout, stderr strings.Builder
			w := claimedWizard(t, h, &stderr)
			ended := false
			code := w.finish(context.Background(), tc.manage, c, "cl-1", manageImage, observe, tc.trusted, "", &stdout, &stderr, func() { ended = true })
			if code != tc.code || !ended {
				t.Errorf("code %d, ended %v", code, ended)
			}
			if got := strings.Join(args, " "); got != tc.wantArgs && !(tc.code != 0 && strings.HasPrefix(got, tc.wantArgs)) {
				t.Errorf("manage %q, want %q", got, tc.wantArgs)
			}
			if _, _, _, steps := h.seen(); steps != tc.wantSteps {
				t.Errorf("steps %q, want %q", steps, tc.wantSteps)
			}
			if said := stdout.String() + stderr.String(); !strings.Contains(said, tc.wantSaid) || tc.code != 0 && strings.Contains(said, "is attached in the observe mode") {
				t.Errorf("said:\n%s", said)
			}
		})
	}
}

// TestTheWizardStopsAtCtrlC: Ctrl-C while a question waits ends the wait
// at once, with no Enter.
func TestTheWizardStopsAtCtrlC(t *testing.T) {
	r, wp, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { r.Close(); wp.Close() })
	old := stdin
	stdin = r
	t.Cleanup(func() { stdin = old })
	ctx, cancel := context.WithCancel(context.Background())
	w := &wizard{ctx: ctx, stderr: io.Discard}
	done := make(chan error, 1)
	go func() {
		_, err := w.line("Mode [observe]: ")
		done <- err
	}()
	time.Sleep(50 * time.Millisecond)
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, errWizardStopped) {
			t.Errorf("after Ctrl-C: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Ctrl-C did not end the wait")
	}
}
