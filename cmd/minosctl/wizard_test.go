package main

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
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
			b, _ := json.Marshal(attach.Claimed{LinkID: "al-0123456789abcdef01234567", ClusterID: "cl-7f7f7f7f7f7f7f7f7f7f7f7f", ClusterName: "edge", HubVersion: "v0.2.0-alpha.16", AgentManageImage: h.manageImage})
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
		"not this cluster":       {"n\n", "Is this the cluster edge"},
		"manage, then no":        {"y\nmanage\nn\n", "giving the hub the reach of cluster-admin"},
		"not a mode":             {"y\nroot\n", "is not a mode"},
		"no answer to the mode":  {"y\n", "The mode:"},
		"a list number off list": {"", "not a number of the list"},
	} {
		t.Run(name, func(t *testing.T) {
			h := newWizardHub(t, wizardServed(t, image), manage)
			s, detachArgs := withScript(t, "v1.14.5", false)
			kc, tc := wizardFiles(t, detachArgs)
			t.Setenv(attach.StateHomeEnv, t.TempDir())
			t.Setenv(attach.LinkEnv, h.link)
			typed := kc + "\n\n" + tc + "\n\n" + c.typed
			if c.typed == "" {
				typed = kc + "\n7\n7\n7\n"
			}
			asTerminal(t, typed)
			code, stdout, stderr := minosctl("attach", "--wizard", "--pin", h.pin, "--trust-agent-image", image)
			if code != 1 || !strings.Contains(stderr, c.said) || !strings.Contains(stderr, "Nothing in the cluster was changed") {
				t.Errorf("exit %d\n%s\n%s", code, stdout, stderr)
			}
			_, fetches, _, steps := h.seen()
			if fetches != 0 || !strings.HasSuffix(steps, "stopped") {
				t.Errorf("fetches %d, steps %s", fetches, steps)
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
	for _, flags := range [][]string{{"--cluster-id", "cl-7f7f7f7f7f7f7f7f7f7f7f7f"}, {"--kubeconfig", "x"}, {"--link", h.link}, {"--yes"}, {"--dry-run"}} {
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
