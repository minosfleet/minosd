//go:build stand

package attach

// The end-to-end stand test, run by "make stand-e2e": a real cluster, a real
// hub and the agent's own image, from attach to detach.
//
// On a stand (see the head of stand_test.go) whose machines pull images
// themselves (virtual machines), it
//
//   - starts a registry that lives for the test, on the address this machine
//     has in the stand's network, and has ko build the agent's image into it:
//     the image must be the one "make agent-image-build" built and checked;
//   - adds a registry mirror for that address to the configuration of every
//     machine, so that the machines pull from it over plain HTTP, and removes
//     it at the end;
//   - starts the hub, as its own process with a store of its own, with the
//     agent link on that same address and the API on the loopback address;
//   - signs in to the hub as a person does, at an identity provider that
//     runs in the test, creates a token for a program, and from then on calls
//     the API with that token;
//   - creates the cluster and a join token through the API, and runs
//     "minosctl attach --apply";
//   - waits until the API shows what the agent observed, and holds it
//     against what talosctl and kubectl read from the cluster directly;
//   - holds that the agent runs as two pods on different machines; deletes
//     the pod that holds the Lease, at least five times and on each
//     machine, and holds that the hub does not show the cluster detached
//     (a restart says no goodbye) and shows the next pod's report within
//     15 s (standtwo_test.go); with MINOSD_E2E_DRAIN=1 reboots a worker
//     with talosctl's drain, which nothing of the agent may hold;
//   - runs "minosctl detach" with the record file of the attach, holds that
//     the hub shows the cluster detached within 30 s of its end (the
//     agent's goodbye), and checks what TestStandAttachDetach checks after a
//     detach;
//   - removes the image from the machines, the mirror, the registry, the hub
//     and its files, and compares the stand with what it was at the start.
//
//	MINOSD_STAND_E2E          the lines to run on ("1.14", or "1.13,1.14")
//	MINOSD_E2E_HUB            the minosd binary
//	MINOSD_E2E_MINOSCTL       the minosctl binary
//	MINOSD_E2E_AGENT_DIGEST   the file with the digest of the agent's image, as "make agent-image-build" wrote it
//	MINOSD_E2E_KO             the ko binary; KO_CONFIG_PATH, SOURCE_DATE_EPOCH and MINOSD_VERSION are passed on to it
//	MINOSD_E2E_KO_FLAGS       the flags of the image's checked build (user, labels, annotations), as the Makefile gives them to ko
//	MINOSD_E2E_AGENT_MAIN     the package of the agent's command
//	MINOSD_E2E_PLANT          a fault the run must fail on: "view" makes the test expect a Talos version no
//	                          machine runs, "mirror" leaves the registry mirror in the configuration until
//	                          the stand was compared with its start, "log" puts the join token into what
//	                          the test read of the agent's log. Each is caught only by the check that
//	                          names what was planted. The log says "PLANT ... CAUGHT", or the run fails
//	                          with "PLANT ... NOT CAUGHT". "keys" puts 16 characters of the Kubernetes CA key's
//	                          PEM body, over its private scalar, into what the test read of the agent's log,
//	                          for the key scan; "wipe" (with MINOSD_E2E_WIPE) adds a Talos version no machine
//	                          runs to the view before the first loss; "skew" (with MINOSD_E2E_SCEN_KUBE)
//	                          makes the watcher's first reading show a kubelet newer than the API servers
//	                          (the skew watcher); "budget" (with MINOSD_E2E_SCEN_TALOS) makes the budget
//	                          watcher's first reading show the web Deployment below its budget;
//	                          "stale" (with MINOSD_E2E_SCEN_TALOS) makes the view watcher's first
//	                          reading show the hub's view of the cluster four minutes old; "ready"
//	                          (with MINOSD_E2E_SCEN_TALOS) makes the readiness check's first reading
//	                          show a machine Talos says is ready as not ready on the hub, past the
//	                          allowance; "noop"
//	                          (with MINOSD_E2E_APPLY) asks the added label's version again in
//	                          place of its revert, a request done with no change. The four of the
//	                          scenario suite (skew, budget, stale, noop, ready) may be given together,
//	                          separated by commas: each is said caught, or not, on its own
//	MINOSD_E2E_WIPE           "1": the hub loses its store twice before the detach (stande2e_wipe_test.go)
//	MINOSD_E2E_DNS            "1": CoreDNS is scaled to no pod for four minutes after the first view, and the
//	                          agent must keep reporting (standdns_test.go)
//	MINOSD_E2E_DRAIN          "1": a worker is rebooted with talosctl's drain before the detach (standtwo_test.go)
//	MINOSD_E2E_OWNER_UPGRADE  "1": the owner upgrades Talos with talosctl to a line this minosd does not
//	                          support, before the detach (standownerup_test.go)
//
// A run that is told to end (an interrupt, SIGTERM, SIGHUP) or that comes
// within twelve minutes of its -test.timeout tries to clean up first and
// then fails: Go runs no cleanup of a test that timed out or was
// signalled. For that the Makefile runs the test binary itself: under "go
// test" the go command kills an interrupted test within seconds. This path
// has not been seen working on a stand. A run that is killed outright
// cleans up nothing; docs/attach.md lists what a run can leave and how to
// remove it.
//
// After the run, the hub's store and log, the agent's log, what minosctl
// printed and what the API answered are scanned for the cluster's key
// material, read from the owner's side at the start
// (stande2e_keys_test.go).
//
// Nothing here prints a machine configuration, a join token, a token of the
// hub, a key of the cluster or the content of a Secret. The join token goes from the API's answer
// into a file of mode 0600 and is named by its path from then on.

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	clientconfig "github.com/siderolabs/talos/pkg/machinery/client/config"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"sort"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"

	"github.com/minosfleet/minosd/internal/agent/allowlist"
	"github.com/minosfleet/minosd/internal/api/client"
	"github.com/minosfleet/minosd/internal/link/content"
)

// The registry of the test: distribution, pinned by the digest of its index.
// The same pin as build/chart/stand-test.sh.
const e2eRegistryImage = "docker.io/library/registry:3.1.2@sha256:82f6ff4a7f982960c8aa51617fea3aabc485df6e55cce80d22deb1de36f1bc3c"

const (
	e2ePlanted = "v0.0.0-planted"

	// What one line may take: its body, and the room its cleanup is left
	// when the body ran out of time. "make stand-e2e" gives go test an hour
	// for each line.
	e2eBodyTime    = 45 * time.Minute
	e2eCleanupRoom = 12 * time.Minute
	e2eAdmin       = "stand-e2e-admin"
	e2eClientID    = "minosd-stand-e2e"
	e2ePublicURL   = "https://minosd-stand-e2e.invalid"
)

// e2eEnv returns a setting of the test, or fails it.
func e2eEnv(t *testing.T, name string) string {
	t.Helper()
	v := os.Getenv(name)
	if v == "" {
		t.Fatalf("%s is not set: run make stand-e2e", name)
	}
	return v
}

// TestStandEndToEnd is the test the head of this file describes.
// handOverBound is the longest from the delete of the agent's pod to the
// hub's first report of the next pod, when the pod that goes hands its
// session over: about the Lease's hand-over, the new pod's start and one
// pass of the cluster. Without the hand-over it is the hub's session
// timeout of 90 s and more.
const handOverBound = 15 * time.Second

func TestStandEndToEnd(t *testing.T) {
	var lines []Line
	for _, l := range strings.Split(os.Getenv("MINOSD_STAND_E2E"), ",") {
		line, err := ParseLine(strings.TrimSpace(l))
		if err != nil {
			if os.Getenv("MINOSD_STAND_REQUIRED") != "" {
				t.Fatalf("STAND_E2E: %v", err)
			}
			t.Skip("MINOSD_STAND_E2E does not name the lines to run on")
		}
		lines = append(lines, line)
	}
	plants, err := e2ePlants(os.Getenv("MINOSD_E2E_PLANT"))
	if err != nil {
		t.Fatalf("STAND_PLANT: %v", err)
	}
	// plant is the one plant of a run that has one; the scenario suite's
	// plants are asked of plants.
	plant := ""
	if len(plants) == 1 {
		plant = plants[0]
	}
	has := func(p string) bool { return slices.Contains(plants, p) }
	// MINOSD_E2E_FAULTS=1 (make stand-faults) adds the faults of
	// stande2e_faults_test.go between the first view and the detach.
	faults := os.Getenv("MINOSD_E2E_FAULTS") == "1"
	wipe := os.Getenv("MINOSD_E2E_WIPE") == "1"
	// MINOSD_E2E_APPLY=1 (make stand-e2e-apply) adds the manage mode
	// through the API (standapply_test.go) after the first view.
	apply := os.Getenv("MINOSD_E2E_APPLY") == "1"
	// MINOSD_E2E_UPGRADE=1 (make stand-e2e-upgrade) adds upgrade requests
	// through the API (standupgrade_test.go) after the first view.
	// MINOSD_E2E_SCEN_TALOS=1 (make stand-scenario-talos) runs instead the
	// scenario suite's Talos step (standscentalos_test.go).
	upgrade := os.Getenv("MINOSD_E2E_UPGRADE") == "1" || os.Getenv("MINOSD_E2E_SCEN_TALOS") == "1"
	// MINOSD_E2E_KUBE=1 (make stand-e2e-kube) adds upgrade requests of
	// Kubernetes through the API (standkube_test.go) after the first view.
	// MINOSD_E2E_SCEN_KUBE=1 (make stand-scenario-kube) runs instead the
	// scenario suite's Kubernetes step, on a cluster of any size
	// (standscenkube_test.go).
	kube := os.Getenv("MINOSD_E2E_KUBE") == "1" || os.Getenv("MINOSD_E2E_SCEN_KUBE") == "1"
	// MINOSD_E2E_DNS=1 (make stand-e2e-dns) takes the cluster's DNS down
	// after the first view (standdns_test.go).
	dns := os.Getenv("MINOSD_E2E_DNS") == "1"
	if has(e2ePlantSkew) && os.Getenv("MINOSD_E2E_SCEN_KUBE") != "1" {
		t.Fatal("STAND_PLANT=skew is a plant of make stand-scenario-kube")
	}
	if (has(e2ePlantBudget) || has(e2ePlantStale) || has(e2ePlantReady)) && os.Getenv("MINOSD_E2E_SCEN_TALOS") != "1" {
		t.Fatal("STAND_PLANT=budget, stale and ready are plants of make stand-scenario-talos")
	}
	if (has(e2ePlantNoop) || has(e2ePlantHand)) && !apply {
		t.Fatal("STAND_PLANT=noop and hand are plants of make stand-e2e-apply or stand-scenarios")
	}
	if plant == e2ePlantWipe && !wipe {
		t.Fatal("STAND_PLANT=wipe is a plant of make stand-wipe")
	}
	for _, p := range e2eOwnerPlants {
		if has(p) && !ownerUpgradeRun() {
			t.Fatalf("STAND_PLANT=%s is a plant of make stand-e2e-owner-upgrade", p)
		}
	}
	for _, line := range lines {
		t.Run(string(line), func(t *testing.T) {
			a, _ := stand(t, line)
			standEndToEnd(t, a, plants, faults, wipe, apply, upgrade, kube, dns)
		})
	}
}

// e2eCleanup is what a run must undo, last first. It is run once: by the
// test's own end, or before that by a signal or by the clock (guard). Each
// step runs to its end whatever the one before it did.
type e2eCleanup struct {
	mu   sync.Mutex
	fns  []func()
	once sync.Once
}

func (c *e2eCleanup) add(fn func()) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.fns = append(c.fns, fn)
}

func (c *e2eCleanup) run() {
	c.once.Do(func() {
		for {
			c.mu.Lock()
			if len(c.fns) == 0 {
				c.mu.Unlock()
				return
			}
			fn := c.fns[len(c.fns)-1]
			c.fns = c.fns[:len(c.fns)-1]
			c.mu.Unlock()
			// A step that ends its goroutine (t.Fatal in a helper) ends
			// only itself.
			done := make(chan struct{})
			go func() {
				defer close(done)
				fn()
			}()
			<-done
		}
	})
}

// guard runs the cleanup and ends the process with a failure when the test
// is told to end, or when its body has used its time: body from now, and no
// later than e2eCleanupRoom before the deadline of go test. Go itself runs
// no cleanup in either case. The function it returns ends the guard.
func (c *e2eCleanup) guard(t *testing.T, body time.Duration) (stop func()) {
	end := time.Now().Add(body)
	if d, ok := t.Deadline(); ok && d.Add(-e2eCleanupRoom).Before(end) {
		end = d.Add(-e2eCleanupRoom)
	}
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	timer := time.NewTimer(time.Until(end))
	done := make(chan struct{})
	go func() {
		why := ""
		select {
		case <-done:
			return
		case got := <-sig:
			why = fmt.Sprintf("the test was told to end (%s)", got)
		case <-timer.C:
			why = "the test's body used its time"
		}
		fmt.Fprintf(os.Stderr, "stand-e2e: %s; cleaning up the stand before the run ends\n", why)
		c.run()
		fmt.Fprintln(os.Stderr, "stand-e2e: cleaned up, as far as the lines above say; the run FAILED")
		os.Exit(1)
	}()
	return func() {
		signal.Stop(sig)
		timer.Stop()
		close(done)
	}
}

// e2eShown returns a text for the test's log with each of the secrets
// replaced, and a note above it when one was there; hit says that one was.
// Only a secret as given is replaced: a derived form (base64) of one would
// be printed, so the secrets of a stand run are tokens of that run only.
func e2eShown(what, text string, secrets []string) (shown string, hit bool) {
	shown = text
	for _, s := range secrets {
		if s != "" && strings.Contains(shown, s) {
			shown, hit = strings.ReplaceAll(shown, s, "<a token of this run>"), true
		}
	}
	if hit {
		shown = "(" + what + " held a token of this run in clear; it is shown with each replaced)\n" + shown
	}
	return shown, hit
}

// hostAddressOn returns the address this machine has in the network of a
// node: the address of an interface whose own network holds the node. The
// registry and the agent link listen there and nowhere else. A node that is
// reached through a router has no such address, and the test refuses.
func hostAddressOn(node string) (string, error) {
	ip := net.ParseIP(node)
	if ip == nil {
		return "", fmt.Errorf("%q is not an address", node)
	}
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return "", err
	}
	for _, ad := range addrs {
		n, ok := ad.(*net.IPNet)
		if !ok || n.IP.IsLoopback() || n.IP.IsUnspecified() || !n.Contains(ip) || n.IP.Equal(ip) {
			continue
		}
		if ones, bits := n.Mask.Size(); ones == 0 || ones == bits {
			continue
		}
		return n.IP.String(), nil
	}
	return "", fmt.Errorf("no interface of this machine is in the network of %s: the stand's machines could not reach a registry or a hub here", node)
}

// freePort returns a port nothing listens on at host, as far as one look
// can tell.
func freePort(t *testing.T, host string) string {
	t.Helper()
	l, err := net.Listen("tcp", net.JoinHostPort(host, "0"))
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	_, port, _ := net.SplitHostPort(l.Addr().String())
	return port
}

// e2eIDP is the identity provider of the test: discovery, keys, an
// authorization endpoint that signs the one person in at once, and a token
// endpoint that checks the PKCE verifier. It listens on the loopback
// address.
type e2eIDP struct {
	srv *httptest.Server
	key *rsa.PrivateKey

	mu     sync.Mutex
	grants map[string][2]string // code: challenge, nonce
	// public is the hub's public address, where the provider sends the
	// browser back to; the hub's start sets it.
	public string
}

func newE2EIDP(t *testing.T) *e2eIDP {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	p := &e2eIDP{key: key, grants: map[string][2]string{}, public: e2ePublicURL}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /.well-known/openid-configuration", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"issuer": p.srv.URL, "authorization_endpoint": p.srv.URL + "/authorize", "token_endpoint": p.srv.URL + "/token",
			"jwks_uri": p.srv.URL + "/keys", "id_token_signing_alg_values_supported": []string{"RS256"},
		})
	})
	mux.HandleFunc("GET /keys", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(jose.JSONWebKeySet{Keys: []jose.JSONWebKey{{Key: &key.PublicKey, KeyID: "k1", Algorithm: "RS256", Use: "sig"}}})
	})
	mux.HandleFunc("GET /authorize", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		p.mu.Lock()
		public := p.public
		p.mu.Unlock()
		if q.Get("client_id") != e2eClientID || q.Get("redirect_uri") != public+"/auth/callback" || q.Get("code_challenge") == "" {
			http.Error(w, "not the hub of this test", http.StatusBadRequest)
			return
		}
		b := make([]byte, 16)
		_, _ = rand.Read(b)
		code := hex.EncodeToString(b)
		p.mu.Lock()
		p.grants[code] = [2]string{q.Get("code_challenge"), q.Get("nonce")}
		p.mu.Unlock()
		http.Redirect(w, r, q.Get("redirect_uri")+"?"+url.Values{"code": {code}, "state": {q.Get("state")}}.Encode(), http.StatusFound)
	})
	mux.HandleFunc("POST /token", func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			http.Error(w, "bad form", http.StatusBadRequest)
			return
		}
		p.mu.Lock()
		g, ok := p.grants[r.PostForm.Get("code")]
		delete(p.grants, r.PostForm.Get("code"))
		p.mu.Unlock()
		sum := sha256.Sum256([]byte(r.PostForm.Get("code_verifier")))
		if !ok || base64.RawURLEncoding.EncodeToString(sum[:]) != g[0] {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":"invalid_grant"}`))
			return
		}
		now := time.Now()
		payload, _ := json.Marshal(map[string]any{"iss": p.srv.URL, "aud": e2eClientID, "sub": e2eAdmin, "nonce": g[1], "iat": now.Unix(), "exp": now.Add(5 * time.Minute).Unix()})
		signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.RS256, Key: p.key}, (&jose.SignerOptions{}).WithHeader("kid", "k1"))
		if err != nil {
			http.Error(w, "no signer", http.StatusInternalServerError)
			return
		}
		jws, err := signer.Sign(payload)
		if err != nil {
			http.Error(w, "not signed", http.StatusInternalServerError)
			return
		}
		idToken, _ := jws.CompactSerialize()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "unused", "token_type": "Bearer", "expires_in": 300, "id_token": idToken})
	})
	p.srv = httptest.NewTLSServer(mux)
	t.Cleanup(p.srv.Close)
	return p
}

// e2eHub is the hub of the test and the test's way to its API.
type e2eHub struct {
	t       *testing.T
	adopted string // the text of the last import saved (standadopt_test.go)
	api     string // http://127.0.0.1:port
	ops     string
	link    string // host:port, the address agents dial
	caFile  string
	logFile string
	dir     string
	bin     string
	args    []string
	// The process that runs now; launch starts another on the same files.
	// mu guards these: the cleanup may run from the guard's goroutine while
	// a fault stops or starts the hub. Once closing is set by the cleanup,
	// launch refuses.
	mu      sync.Mutex
	cmd     *exec.Cmd
	ended   chan error
	stopped bool
	closing bool
	bearer  string
	// secrets are the tokens of the run: nothing that holds one is printed.
	secrets []string
	// keys are the forms of the cluster's key material (stande2e_keys_test.go):
	// nothing that holds one is printed, and the store and the log must
	// hold none.
	keys []keyNeedle
}

// startE2EHub starts the hub binary with a store, a link CA and a log of
// its own in a new directory. Its environment holds nothing of the test's:
// the hub reads its settings from variables named MINOSD_*.
func startE2EHub(t *testing.T, cl *e2eCleanup, bin, host string, idp *e2eIDP) *e2eHub {
	t.Helper()
	return startE2EHubAt(t, cl, bin, host, idp, e2ePublicURL)
}

// startE2EHubAt is startE2EHub with the hub's public address and settings
// of its own after the test's.
func startE2EHubAt(t *testing.T, cl *e2eCleanup, bin, host string, idp *e2eIDP, public string, extra ...string) *e2eHub {
	t.Helper()
	idp.mu.Lock()
	idp.public = public
	idp.mu.Unlock()
	// Not t.TempDir: the directory holds the join token and the key of the
	// link CA, and must go also when the run is ended by a signal.
	dir, err := os.MkdirTemp("", "minosd-stand-e2e-")
	if err != nil {
		t.Fatal(err)
	}
	cl.add(func() {
		if err := os.RemoveAll(dir); err != nil {
			t.Errorf("THE DIRECTORY %s OF THIS TEST IS STILL THERE: %v", dir, err)
		}
	})
	h := &e2eHub{t: t, dir: dir, caFile: filepath.Join(dir, "link-ca.crt"), logFile: filepath.Join(dir, "hub.log"), ended: make(chan error, 1)}
	idpCA := filepath.Join(dir, "idp-ca.pem")
	if err := os.WriteFile(idpCA, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: idp.srv.Certificate().Raw}), 0o600); err != nil {
		t.Fatal(err)
	}
	apiAddr, opsAddr := net.JoinHostPort("127.0.0.1", freePort(t, "127.0.0.1")), net.JoinHostPort("127.0.0.1", freePort(t, "127.0.0.1"))
	h.link = net.JoinHostPort(host, freePort(t, host))
	h.api, h.ops = "http://"+apiAddr, "http://"+opsAddr
	logs, err := os.OpenFile(h.logFile, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	logs.Close()
	h.bin = bin
	h.args = []string{
		"--listen", apiAddr, "--ops-listen", opsAddr, "--store-path", filepath.Join(dir, "minosd.db"),
		"--link-listen", h.link, "--link-public-address", h.link,
		"--link-ca-cert-file", h.caFile, "--link-ca-key-file", filepath.Join(dir, "link-ca.key"),
		"--public-url", public, "--oidc-issuer", idp.srv.URL, "--oidc-client-id", e2eClientID, "--oidc-ca-file", idpCA,
		"--bootstrap-admin-subject", e2eAdmin, "--drain-delay", "0s", "--shutdown-grace", "5s"}
	h.args = append(h.args, extra...)
	if err := h.launch(); err != nil {
		t.Fatal(err)
	}
	cl.add(h.stopAndScan)
	h.waitReady()
	return h
}

// launch starts the hub process on the files of h: the first time, and
// again after stop on the same store, CA, addresses and log.
func (h *e2eHub) launch() error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closing {
		return errors.New("the hub is not started again: the test is cleaning up")
	}
	logs, err := os.OpenFile(h.logFile, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return err
	}
	defer logs.Close()
	cmd := exec.Command(h.bin, h.args...)
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + h.dir, "TMPDIR=" + h.dir}
	cmd.Dir = h.dir
	cmd.Stdout, cmd.Stderr = logs, logs
	cmd.SysProcAttr = hubProcAttr()
	ended := make(chan error, 1)
	// The kernel ends the hub when the thread that started it ends, so that
	// thread is kept for as long as the hub runs.
	started := make(chan error, 1)
	go func() {
		runtime.LockOSThread()
		if err := cmd.Start(); err != nil {
			started <- err
			return
		}
		started <- nil
		ended <- cmd.Wait()
	}()
	if err := <-started; err != nil {
		return fmt.Errorf("the hub did not start: %w", err)
	}
	h.cmd, h.ended, h.stopped = cmd, ended, false
	return nil
}

// waitReady waits for the hub's /readyz, or fails the test. The hub says
// ready only once its public listener and its agent link serve, so the
// test's first call after it is answered.
func (h *e2eHub) waitReady() {
	t := h.t
	t.Helper()
	h.mu.Lock()
	ended := h.ended
	h.mu.Unlock()
	deadline := time.Now().Add(60 * time.Second)
	for {
		select {
		case err := <-ended:
			ended <- err
			t.Fatalf("the hub ended at its start: %v\n%s", err, h.logTail())
		default:
		}
		if resp, err := http.Get(h.ops + "/readyz"); err == nil {
			resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return
			}
		}
		if time.Now().After(deadline) {
			h.stop()
			t.Fatalf("the hub did not become ready:\n%s", h.logTail())
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// signal sends sig to the hub that runs now; it refuses when the hub was
// stopped or the test is cleaning up.
func (h *e2eHub) signal(sig syscall.Signal) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.cmd == nil || h.stopped || h.closing {
		return errors.New("the hub does not run")
	}
	return h.cmd.Process.Signal(sig)
}

// crash ends the hub with SIGKILL, as the kernel or a power cut would: it
// closes nothing. launch starts it again on the same store.
func (h *e2eHub) crash() error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.cmd == nil || h.stopped || h.closing {
		return errors.New("the hub does not run")
	}
	if err := h.cmd.Process.Kill(); err != nil {
		return err
	}
	h.stopped = true
	err := <-h.ended
	h.ended <- err
	return nil
}

// stop ends the hub as an operator would, and waits for it.
func (h *e2eHub) stop() {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.cmd == nil || h.stopped {
		return
	}
	h.stopped = true
	// A hub that a fault left stopped by SIGSTOP would not see SIGTERM.
	_ = h.cmd.Process.Signal(syscall.SIGCONT)
	_ = h.cmd.Process.Signal(syscall.SIGTERM)
	select {
	case err := <-h.ended:
		h.ended <- err
	case <-time.After(20 * time.Second):
		_ = h.cmd.Process.Kill()
		h.t.Error("the hub did not end within 20 seconds of SIGTERM and was killed")
	}
}

// stopAndScan ends the hub and looks for the run's tokens and the
// cluster's key material where they must not be: none is in the hub's log,
// and the store holds the tokens' hashes only.
func (h *e2eHub) stopAndScan() {
	h.mu.Lock()
	h.closing = true
	h.mu.Unlock()
	h.stop()
	h.scanFiles("at the end")
	if h.t.Failed() {
		h.t.Logf("the hub's log, its last lines:\n%s", h.logTail())
	}
}

// storeFiles returns the files of the hub's store: the database and its
// write-ahead log and shared memory, each inside the test's own directory.
func (h *e2eHub) storeFiles() []string {
	files, _ := filepath.Glob(filepath.Join(h.dir, "minosd.db*"))
	return files
}

// scanFiles looks for the run's tokens and the cluster's key material in
// the store's files and the hub's log. It prints which file holds which
// kind, never a value.
func (h *e2eHub) scanFiles(when string) {
	files := h.storeFiles()
	if len(files) == 0 {
		h.t.Errorf("the key scan %s: the hub's store has no file in %s", when, h.dir)
	}
	size := 0
	for _, f := range append(files, h.logFile) {
		b, err := os.ReadFile(f)
		if err != nil {
			h.t.Errorf("%s cannot be read: %v", filepath.Base(f), err)
			continue
		}
		size += len(b)
		for i, s := range h.secrets {
			if bytes.Contains(b, []byte(s)) {
				h.t.Errorf("%s holds secret %d of this run in clear (the hub's tokens and the join tokens, in the order they were made)", filepath.Base(f), i+1)
			}
		}
		for _, hit := range scanKeys(b, h.keys) {
			h.t.Errorf("KEY MATERIAL: %s holds %s", filepath.Base(f), hit)
		}
	}
	h.t.Logf("the key scan %s: %d files of the hub, %d bytes, against %d forms of the cluster's keys and %d tokens", when, len(files)+1, size, len(h.keys), len(h.secrets))
}

// handOverAfter reads the hub's log for the first hand-over it took at or
// after since, and the first session it granted at or after that; zero
// times when there is none. Only the time and the message of each line are
// read, and nothing of the log is returned.
func (h *e2eHub) handOverAfter(since time.Time) (handedOver, granted time.Time) {
	b, err := os.ReadFile(h.logFile)
	if err != nil {
		h.t.Errorf("reading the hub's log: %v", err)
		return
	}
	for _, line := range strings.Split(string(b), "\n") {
		var rec struct {
			Time time.Time `json:"time"`
			Msg  string    `json:"msg"`
		}
		if json.Unmarshal([]byte(line), &rec) != nil || rec.Time.Before(since) {
			continue
		}
		switch {
		case handedOver.IsZero() && strings.Contains(rec.Msg, "gave up the Lease and ended its session"):
			handedOver = rec.Time
		case !handedOver.IsZero() && strings.HasPrefix(rec.Msg, "link: a session was granted"):
			return handedOver, rec.Time
		}
	}
	return handedOver, time.Time{}
}

// logTail returns the last lines of the hub's log for the test's log. The
// hub logs no credential and no request body; the lines are held against
// the run's tokens all the same before they are returned.
func (h *e2eHub) logTail() string {
	b, _ := os.ReadFile(h.logFile)
	lines := strings.Split(strings.TrimSpace(string(b)), "\n")
	if len(lines) > 40 {
		lines = lines[len(lines)-40:]
	}
	text := strings.Join(lines, "\n")
	if hits := scanKeys([]byte(text), h.keys); len(hits) > 0 {
		h.t.Errorf("KEY MATERIAL: the hub's log holds %s", strings.Join(hits, ", "))
		return "(the hub's log is not printed: it holds the cluster's key material)"
	}
	shown, hit := e2eShown("the hub's log", text, h.secrets)
	if hit {
		h.t.Error("the hub's log holds a token of this run in clear")
	}
	return shown
}

// signIn signs the one person of the test in, as a browser would: the hub
// sends it to the provider, the provider sends it back with a code, and the
// hub answers the callback with a session cookie. The public address of the
// hub is not one the test can dial, so the callback is sent to the listener
// with the path and query the provider gave. It returns the session cookie.
func (h *e2eHub) signIn(idp *e2eIDP) *http.Cookie {
	h.t.Helper()
	browser := idp.srv.Client()
	browser.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	browser.Timeout = 30 * time.Second
	step := func(rawURL string, cookie *http.Cookie) *http.Response {
		h.t.Helper()
		req, err := http.NewRequest(http.MethodGet, rawURL, nil)
		if err != nil {
			h.t.Fatal("sign-in: a step has no address")
		}
		if cookie != nil {
			req.AddCookie(&http.Cookie{Name: cookie.Name, Value: cookie.Value})
		}
		resp, err := browser.Do(req)
		if err != nil {
			h.t.Fatalf("sign-in: a step failed: %v", errNoURL(err))
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		return resp
	}
	named := func(resp *http.Response, name string) *http.Cookie {
		for _, c := range resp.Cookies() {
			if c.Name == name {
				return c
			}
		}
		return nil
	}
	login := step(h.api+"/auth/login?return_to=/", nil)
	pending := named(login, "__Host-minosd-signin")
	if login.StatusCode != http.StatusSeeOther || pending == nil {
		h.t.Fatalf("sign-in: /auth/login answered %d", login.StatusCode)
	}
	atIDP := step(login.Header.Get("Location"), nil)
	back, err := url.Parse(atIDP.Header.Get("Location"))
	if err != nil || atIDP.StatusCode != http.StatusFound || back.Path != "/auth/callback" {
		h.t.Fatalf("sign-in: the provider answered %d", atIDP.StatusCode)
	}
	callback := step(h.api+back.Path+"?"+back.RawQuery, pending)
	session := named(callback, "__Host-minosd-session")
	if session == nil {
		h.t.Fatalf("sign-in: the callback answered %d and set no session\n%s", callback.StatusCode, h.logTail())
	}
	return session
}

// errNoURL drops the address from an error of the HTTP client: an address
// of the sign-in carries its code and state.
func errNoURL(err error) error {
	if ue, ok := err.(*url.Error); ok {
		return ue.Err
	}
	return err
}

// call sends one request to the API and decodes a JSON answer into out,
// when out is given. It returns the status. Neither the body sent nor the
// answer is logged: two of the answers carry a secret.
func (h *e2eHub) call(method, path string, session *http.Cookie, body, out any) int {
	h.t.Helper()
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			h.t.Fatal(err)
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, h.api+path, rd)
	if err != nil {
		h.t.Fatal(err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	switch {
	case session != nil:
		req.AddCookie(&http.Cookie{Name: session.Name, Value: session.Value})
	case h.bearer != "":
		req.Header.Set("Authorization", "Bearer "+h.bearer)
	}
	resp, err := (&http.Client{Timeout: 30 * time.Second}).Do(req)
	if err != nil {
		h.t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		h.t.Fatalf("%s %s: the answer cannot be read", method, path)
	}
	if out != nil && resp.StatusCode < 300 {
		freshTarget(out)
		if err := json.Unmarshal(raw, out); err != nil {
			h.t.Fatalf("%s %s: the answer (%d) is not the JSON of the contract", method, path, resp.StatusCode)
		}
	}
	return resp.StatusCode
}

// e2eTruth is what talosctl and kubectl read from the cluster directly.
type e2eTruth struct {
	nodes      []Node            // every machine, with its Talos version
	kubelet    map[string]string // node name: kubelet version
	kubernetes string            // the API server's version
	etcd       int               // etcd members, as a control plane machine lists them
}

func readE2ETruth(t *testing.T, a *Access, facts *Facts) *e2eTruth {
	t.Helper()
	tr := &e2eTruth{kubelet: map[string]string{}}
	for _, n := range facts.Nodes {
		if n.Address == "" {
			t.Fatalf("node %s has no address talosctl could ask", n.Name)
		}
		// What the machine says it runs: the tag under "Server:", not the
		// version of the talosctl that asks.
		n.Talos = ""
		server := false
		for _, l := range outLines(mustTalosctl(t, a, []string{n.Address}, "version", "--short")) {
			l = strings.TrimSpace(l)
			if l == "Server:" {
				server = true
			} else if v, ok := strings.CutPrefix(l, "Tag:"); ok && server {
				n.Talos = strings.TrimSpace(v)
			}
		}
		if n.Talos == "" {
			t.Fatalf("talosctl did not say which Talos %s runs", n.Address)
		}
		tr.nodes = append(tr.nodes, n)
	}
	var list struct {
		Items []struct {
			Metadata struct {
				Name string `json:"name"`
			} `json:"metadata"`
			Status struct {
				NodeInfo struct {
					KubeletVersion string `json:"kubeletVersion"`
				} `json:"nodeInfo"`
			} `json:"status"`
		} `json:"items"`
	}
	if err := json.Unmarshal(mustKubectl(t, a, nil, "get", "nodes", "-o", "json"), &list); err != nil {
		t.Fatal("the list of nodes cannot be read")
	}
	for _, it := range list.Items {
		tr.kubelet[it.Metadata.Name] = it.Status.NodeInfo.KubeletVersion
	}
	var version struct {
		ServerVersion struct {
			GitVersion string `json:"gitVersion"`
		} `json:"serverVersion"`
	}
	if err := json.Unmarshal(mustKubectl(t, a, nil, "version", "-o", "json"), &version); err != nil || version.ServerVersion.GitVersion == "" {
		t.Fatal("kubectl did not say which Kubernetes the cluster runs")
	}
	tr.kubernetes = version.ServerVersion.GitVersion
	cps := facts.controlPlanes()
	// One line per member under one line of headings.
	if lines := outLines(mustTalosctl(t, a, cps[:1], "etcd", "members")); len(lines) > 1 {
		tr.etcd = len(lines) - 1
	}
	if tr.etcd == 0 {
		t.Fatal("talosctl listed no etcd member")
	}
	return tr
}

// bare drops the "v" a version may begin with: Talos and Kubernetes write
// it, and the contract does not say whether the hub does.
func bare(v string) string { return strings.TrimPrefix(v, "v") }

// checkE2EView holds what the API shows of the cluster against the truth.
// It returns what differs.
func checkE2EView(tr *e2eTruth, c *client.Cluster, machines []client.Machine, h *client.ClusterHealth) (wrong []string) {
	bad := func(format string, args ...any) { wrong = append(wrong, fmt.Sprintf(format, args...)) }
	if c.Observed == nil {
		return []string{"the cluster has no observed view"}
	}
	if c.Attachment.State != client.AttachmentStateConnected || c.Attachment.Mode != client.Observe {
		bad("the attachment is %q in the mode %q; an agent that just reported is %q, and this version only observes (%q)",
			c.Attachment.State, c.Attachment.Mode, client.AttachmentStateConnected, client.Observe)
	}
	o := c.Observed
	cps, ready := 0, 0
	versions := map[string]bool{}
	for _, n := range tr.nodes {
		if n.ControlPlane {
			cps++
		}
		versions[bare(n.Talos)] = true
	}
	if int(o.Machines.Total) != len(tr.nodes) || int(o.Machines.ControlPlane) != cps || int(o.Machines.Worker) != len(tr.nodes)-cps {
		bad("the cluster counts %d machines, %d control plane and %d workers; the cluster has %d, %d and %d",
			o.Machines.Total, o.Machines.ControlPlane, o.Machines.Worker, len(tr.nodes), cps, len(tr.nodes)-cps)
	}
	var got, want []string
	for _, v := range o.TalosVersions {
		got = append(got, bare(v))
	}
	for v := range versions {
		want = append(want, v)
	}
	sort.Strings(got)
	sort.Strings(want)
	if strings.Join(got, ",") != strings.Join(want, ",") {
		bad("the cluster's Talos versions are %v; talosctl says %v", o.TalosVersions, want)
	}
	if o.KubernetesVersion == nil || bare(*o.KubernetesVersion) != bare(tr.kubernetes) {
		bad("the cluster's Kubernetes version is %v; kubectl says %s", deref(o.KubernetesVersion), tr.kubernetes)
	}
	if o.Health != client.HealthStatusHealthy {
		bad("the cluster's health is %q; talosctl health passed just before", o.Health)
	}
	if len(machines) != len(tr.nodes) {
		bad("the API lists %d machines; the cluster has %d", len(machines), len(tr.nodes))
	}
	for _, n := range tr.nodes {
		var m *client.Machine
		for i := range machines {
			if contains(machines[i].Addresses, n.Address) {
				m = &machines[i]
			}
		}
		if m == nil {
			bad("no machine of the API is %s (%s)", n.Name, n.Address)
			continue
		}
		role := client.Worker
		if n.ControlPlane {
			role = client.Controlplane
		}
		if m.Role != role {
			bad("machine %s has the role %q, want %q", n.Name, m.Role, role)
		}
		if bare(m.Versions.Talos) != bare(n.Talos) {
			bad("machine %s runs Talos %s by the API; talosctl says %s", n.Name, m.Versions.Talos, n.Talos)
		}
		if m.Versions.Kubelet == nil || bare(*m.Versions.Kubelet) != bare(tr.kubelet[n.Name]) {
			bad("machine %s runs the kubelet %v by the API; kubectl says %s", n.Name, deref(m.Versions.Kubelet), tr.kubelet[n.Name])
		}
		// A machine is named by its host name when that has the form of
		// one (Talos names the node after it), else by the address it was
		// read at, the node's InternalIP (n.Address, read from the Node),
		// which stands first among its addresses either way.
		wantName := n.Address
		if allowlist.HasForm(allowlist.FormatHostname, n.Name) {
			wantName = n.Name
		}
		if m.Hostname != wantName {
			bad("machine %s is called %q by the API; want %q", n.Name, m.Hostname, wantName)
		}
		if len(m.Addresses) == 0 || m.Addresses[0] != n.Address {
			bad("machine %s has the addresses %v by the API; the first should be its node's InternalIP, %s", n.Name, m.Addresses, n.Address)
		}
		if !m.Ready {
			bad("machine %s is not ready by the API; talosctl health passed just before", n.Name)
		} else {
			ready++
		}
	}
	if int(o.Machines.Ready) != ready {
		bad("the cluster counts %d ready machines; the machines listed ready are %d", o.Machines.Ready, ready)
	}
	if h.Status != client.HealthStatusHealthy {
		bad("the health of the cluster is %q; talosctl health passed just before", h.Status)
	}
	if h.ObservedAt == nil {
		bad("the health of the cluster has no time of observation")
	}
	if len(h.EtcdMembers) != tr.etcd {
		bad("the API lists %d etcd members; talosctl lists %d", len(h.EtcdMembers), tr.etcd)
	}
	// talosctl health passed just before: every member is named by its own
	// control plane and healthy.
	for _, m := range h.EtcdMembers {
		if m.MachineId == nil || m.Healthy == nil || !*m.Healthy {
			bad("etcd member %s: machine %v, healthy %v by the API; talosctl health passed just before", m.MemberId, m.MachineId, m.Healthy)
		}
	}
	return wrong
}

func deref(s *string) string {
	if s == nil {
		return "(none)"
	}
	return *s
}

// mirrorPatches returns the configuration document that makes a machine
// pull the images of registry over plain HTTP from that same address, and
// the patch that deletes the document again. The document is the same on
// both supported lines of Talos.
func mirrorPatches(registry string) (add, remove []byte) {
	head := "apiVersion: v1alpha1\nkind: RegistryMirrorConfig\nname: " + registry + "\n"
	return []byte(head + "endpoints:\n    - url: http://" + registry + "\n"), []byte(head + "$patch: delete\n")
}

// mirrorsOf returns the names of the registry mirror documents in a parsed
// machine configuration.
func mirrorsOf(config any) []string {
	var names []string
	docs, _ := config.([]any)
	for _, d := range docs {
		if m, ok := d.(map[string]any); ok && m["kind"] == "RegistryMirrorConfig" {
			names = append(names, fmt.Sprint(m["name"]))
		}
	}
	return names
}

// patchMachine applies one patch to one machine without a reboot. What
// talosctl prints is not relayed: it works on the full configuration.
func patchMachine(a *Access, node string, patch []byte) error {
	return a.applyChange(context.Background(), node, &change{Patches: [][]byte{patch}})
}

// imagesOf returns the references of the images a machine holds that come
// from registry.
func imagesOf(a *Access, node, registry string) ([]string, error) {
	out, err := a.talosctl(context.Background(), []string{node}, "image", "list")
	if err != nil {
		return nil, err
	}
	var refs []string
	for _, l := range outLines(out) {
		for _, f := range strings.Fields(l) {
			if strings.HasPrefix(f, registry+"/") {
				refs = append(refs, f)
			}
		}
	}
	return refs, nil
}

// imageLines returns the lines of a machine's list of images that name the
// agent's image in any form, for the log: what the cleanup could not match.
func imageLines(a *Access, node, digest string) []string {
	out, err := a.talosctl(context.Background(), []string{node}, "image", "list")
	if err != nil {
		return nil
	}
	var lines []string
	for _, l := range outLines(out) {
		if strings.Contains(l, "minosd-agent") || strings.Contains(l, strings.TrimPrefix(digest, "sha256:")) {
			lines = append(lines, strings.TrimSpace(l))
		}
	}
	return lines
}

// runTool runs one of the built binaries with the environment kubectl and
// talosctl get, and returns what it printed. minosctl prints no secret.
func runTool(timeout time.Duration, bin string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Env = toolEnv()
	cmd.WaitDelay = killWait
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	err := cmd.Run()
	if ctx.Err() != nil {
		err = fmt.Errorf("no end within %s", timeout)
	}
	return out.String(), err
}

func standEndToEnd(t *testing.T, a *Access, plants []string, faults, wipe, apply, upgrade, kube, dns bool) {
	plant := ""
	if len(plants) == 1 {
		plant = plants[0]
	}
	has := func(p string) bool { return slices.Contains(plants, p) }
	ctx := context.Background()
	hubBin, minosctl := e2eEnv(t, "MINOSD_E2E_HUB"), e2eEnv(t, "MINOSD_E2E_MINOSCTL")
	ko, koMain := e2eEnv(t, "MINOSD_E2E_KO"), e2eEnv(t, "MINOSD_E2E_AGENT_MAIN")
	built, err := os.ReadFile(e2eEnv(t, "MINOSD_E2E_AGENT_DIGEST"))
	if err != nil {
		t.Fatalf("the digest of the agent's image cannot be read: run make agent-image-build")
	}
	digest := strings.TrimSpace(string(built))

	// A plant must be caught by the check it names, and by nothing else
	// before it. The scenario suite's plants, which may come together,
	// each say what caught them in scenCaught; a plant that comes alone
	// says it in caught.
	caught := ""
	scenCaught := map[string]string{}
	cl := &e2eCleanup{}
	for _, p := range plants {
		t.Cleanup(func() {
			by := caught
			if slices.Contains(e2eScenarioPlants, p) || by == "" {
				by = scenCaught[p]
			}
			if by == "" {
				t.Errorf("PLANT %s NOT CAUGHT", p)
			} else {
				t.Logf("PLANT %s CAUGHT by %s", p, by)
			}
		})
	}

	body := e2eBodyTime
	if faults {
		body += e2eFaultsTime
	}
	if wipe {
		body += e2eWipeTime
	}
	if apply {
		body += e2eApplyTime
	}
	if os.Getenv("MINOSD_E2E_SETTINGS_FORM") == "1" {
		body += e2eHandTime
	}
	// MINOSD_E2E_MATRIX=1 (make stand-e2e-apply-matrix) runs the apply
	// matrix (standmatrix_test.go) at the start of the apply phase.
	matrix := apply && os.Getenv("MINOSD_E2E_MATRIX") == "1"
	if matrix {
		body += e2eMatrixTime
	}
	if upgrade {
		body += e2eUpgradeTime
	}
	if kube {
		body += e2eKubeTime
	}
	if dns {
		body += e2eDNSTime
	}
	drain := drainRun()
	if drain {
		body += e2eDrainTime
	}
	// The owner's own upgrade of Talos (make stand-e2e-owner-upgrade):
	// owner holds what the detach's comparisons need of it once it ran.
	ownerRun := ownerUpgradeRun()
	if ownerRun {
		body += e2eOwnerUpTime
	}
	var owner *ownerUp
	// expected is the snapshot s as detach must leave it: with the owner's
	// upgrade laid over it when there was one.
	expected := func(s *snapshot) *snapshot {
		if owner == nil {
			return s
		}
		return expectedAfterUpgrade(s, owner.pre, owner.post)
	}
	// churn says whether a difference from the start is what a phase that
	// reboots machines or upgrades Kubernetes changes, as Talos does it, or
	// what CoreDNS going and coming changes; and, in any run, a certificate
	// request Kubernetes's cleaner removed.
	// oneCP: the stand has one control plane (set once its facts are read).
	oneCP := false
	virtualIP := os.Getenv("MINOSD_E2E_VIRTUAL_IP")
	linkRequests := map[string]bool{} // filled by the apply phase (e2eApplyRun.linkRequests)
	churn := func(u string) bool {
		return csrCleaned(u) || ownRequest(u, linkRequests) || (virtualIP != "" && endpointStamps(u)) || ((upgrade || kube || drain || ownerRun) && rebootChurn(u)) || ((kube || os.Getenv("MINOSD_E2E_SCEN_TALOS") == "1") && kubeChurn(u)) || (dns && dnsChurn(u)) || (apply && taintChurn(u)) ||
			// The apply phase's API server flag, on a stand of one control
			// plane (standapply_test.go, step 1c).
			(apply && oneCP && apiServerChurn(u)) ||
			// The matrix changes the API server's certificate names and
			// gives them back: Talos issues the certificates again and
			// makes the control plane's static pods again.
			(matrix && matrixChurn(u)) ||
			(os.Getenv("MINOSD_E2E_SCEN_KUBE") == "1" && (kubeMinorChurn(u) || drainedChurn(u))) ||
			(os.Getenv("MINOSD_E2E_SCEN_KUBE") == "1" && os.Getenv("MINOSD_E2E_SCEN_TALOS") == "1" && talosMinorSyncChurn(u))
	}
	stopGuard := cl.guard(t, body)
	t.Cleanup(func() {
		cl.run()
		stopGuard()
	})

	// The stand as it is found: the test leaves it like this.
	plan := atRest(t, a)
	facts := plan.Facts
	oneCP = len(facts.controlPlanes()) == 1
	nodeControllerTaintsGone(t, a, "the snapshot of the stand as it is found", 3*time.Minute)
	rest := takeSnapshot(t, a, facts)
	keys := readClusterKeys(t, a, facts)
	host, err := hostAddressOn(facts.controlPlanes()[0])
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range facts.Nodes {
		if n.Address == "" {
			t.Fatalf("node %s has no address: its configuration could not be given the mirror", n.Name)
		}
		// A mirror for an address of this machine can only be what an
		// earlier run left: the agent's image would be pulled through it.
		for _, name := range mirrorsOf(rest.configs[n.Address]) {
			if h, _, _ := net.SplitHostPort(name); h == host {
				t.Fatalf("the configuration of %s holds a registry mirror for %s: an earlier run did not clean up; remove the document first", n.Address, name)
			}
		}
	}
	if out, err := exec.Command("docker", "ps", "-a", "--filter", "name=^minosd-registry-", "--format", "{{.Names}}").Output(); err != nil {
		t.Fatalf("docker cannot be asked for its containers: %v", err)
	} else if left := strings.Fields(string(out)); len(left) > 0 {
		t.Fatalf("containers of an earlier run are still there: %v; if no other run is using them, remove each with make stand-e2e-registry-rm REGISTRY=NAME", left)
	}
	registry := net.JoinHostPort(host, freePort(t, host))
	image := registry + "/minosd-agent@" + digest
	mirrorAdd, mirrorRemove := mirrorPatches(registry)
	t.Logf("this machine is %s in the stand's network; the registry of the test will be %s", host, registry)

	// At the very end: the stand is what it was, and holds no image of the
	// test. With the plant "mirror" the mirror is still there when this
	// runs; it is taken out afterwards.
	removeMirror := func() {
		for _, n := range facts.Nodes {
			var answer machineConfigAnswer
			out, err := a.talosctl(ctx, []string{n.Address}, "get", "machineconfig", "v1alpha1", "-o", "json")
			if err != nil || json.Unmarshal(out, &answer) != nil {
				t.Errorf("THE STAND MAY STILL HOLD THE REGISTRY MIRROR OF THIS TEST on %s: its configuration cannot be read", n.Address)
				continue
			}
			docs, err := parseConfig(answer.Spec)
			if err != nil {
				t.Errorf("THE STAND MAY STILL HOLD THE REGISTRY MIRROR OF THIS TEST on %s: its configuration cannot be parsed", n.Address)
				continue
			}
			if !contains(mirrorsOf(docs), registry) {
				continue
			}
			if err := patchMachine(a, n.Address, mirrorRemove); err != nil {
				t.Errorf("THE STAND STILL HOLDS THE REGISTRY MIRROR OF THIS TEST on %s: %v", n.Address, err)
			}
		}
	}
	var agentNodes []string // the machines the agent's pod ran on
	cl.add(func() {
		if plant == e2ePlantMirror {
			defer removeMirror()
		}
		p, err := a.BuildPlan(ctx)
		if err != nil {
			t.Errorf("the stand could not be read at the end: %v", err)
			return
		}
		end := takeSnapshot(t, a, p.Facts)
		unexpected, _ := compare(expected(rest), end)
		for _, u := range unexpected {
			// The upgrade phase reboots every machine: the pods of
			// kube-system are made again and the static pods' mirrors
			// change, as after any reboot. Those are said, not failed;
			// anything else still fails.
			if churn(u) {
				t.Logf("at the end the stand differs from its start, as after a reboot, an upgrade or CoreDNS scaled down and back: %s", u)
				continue
			}
			t.Errorf("at the end the stand differs from what it was before the test: %s", u)
		}
		for _, n := range facts.Nodes {
			if contains(mirrorsOf(end.configs[n.Address]), registry) {
				if plant == e2ePlantMirror {
					caught = "the look for the test's registry mirror at the end"
				}
				t.Errorf("at the end the configuration of %s still holds the registry mirror %s of this test", n.Address, registry)
			}
		}
		for _, n := range facts.Nodes {
			if refs, err := imagesOf(a, n.Address, registry); err != nil {
				t.Errorf("the images of %s cannot be listed at the end: %v", n.Address, err)
			} else if len(refs) > 0 {
				t.Errorf("THE STAND STILL HOLDS IMAGES OF THIS TEST on %s: %v", n.Address, refs)
			}
		}
		logCSRs(t, a, unexpected)
		t.Logf("at the end: %d objects and the configuration of %d machines, compared with the start: %d differences", len(end.objects), len(end.configs), len(unexpected))
	})
	if plant != e2ePlantMirror {
		cl.add(removeMirror)
	}
	// Before that: the image the machines pulled goes. A machine the
	// agent's pod ran on has pulled it: if its list shows no image of the
	// test's registry, the list names it in a form this test does not
	// know, and "nothing found" would not mean "nothing left".
	cl.add(func() {
		removed := 0
		for _, n := range facts.Nodes {
			refs, err := imagesOf(a, n.Address, registry)
			if err != nil {
				t.Errorf("the images of %s cannot be listed: %v", n.Address, err)
			}
			if len(refs) == 0 && contains(agentNodes, n.Address) {
				t.Errorf("THE STAND MAY STILL HOLD THE AGENT'S IMAGE on %s: the agent's pod ran there, and its list of images shows none of %s. The lines that name the image: %q",
					n.Address, registry, imageLines(a, n.Address, digest))
			}
			for _, ref := range refs {
				if _, err := a.talosctl(ctx, []string{n.Address}, "image", "remove", ref); err != nil {
					t.Errorf("THE STAND STILL HOLDS THE IMAGE %s on %s: %v", ref, n.Address, err)
				} else {
					removed++
				}
			}
		}
		t.Logf("removed %d images of the test's registry from the machines; the agent's pod ran on %v", removed, agentNodes)
	})

	// The registry, on the stand's network only, with its storage inside the
	// container: both go with "docker rm".
	run := make([]byte, 4)
	if _, err := rand.Read(run); err != nil {
		t.Fatal(err)
	}
	container := "minosd-registry-" + hex.EncodeToString(run)
	cl.add(func() {
		if out, err := exec.Command("docker", "rm", "--force", "--volumes", container).CombinedOutput(); err != nil && !strings.Contains(string(out), "No such container") {
			t.Errorf("THE CONTAINER %s OF THIS TEST IS STILL THERE: %v: %s", container, err, out)
		}
	})
	if out, err := exec.Command("docker", "run", "--detach", "--name", container, "--network", "host",
		"--env", "REGISTRY_HTTP_ADDR="+registry, "--env", "REGISTRY_HTTP_DEBUG_ADDR="+net.JoinHostPort("127.0.0.1", freePort(t, "127.0.0.1")),
		"--env", "OTEL_TRACES_EXPORTER=none", e2eRegistryImage).CombinedOutput(); err != nil {
		t.Fatalf("the registry did not start: %v: %s", err, out)
	}
	for deadline := time.Now().Add(60 * time.Second); ; time.Sleep(500 * time.Millisecond) {
		if resp, err := http.Get("http://" + registry + "/v2/"); err == nil {
			resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				break
			}
		}
		if time.Now().After(deadline) {
			out, _ := exec.Command("docker", "logs", "--tail", "20", container).CombinedOutput()
			t.Fatalf("the registry does not answer on %s:\n%s", registry, out)
		}
	}

	// ko builds the agent's image into it, as "make agent-image-build" built
	// it into a directory: the two must be one image.
	koArgs := append([]string{"build", "--bare", "--sbom=none", "--insecure-registry"}, strings.Fields(os.Getenv("MINOSD_E2E_KO_FLAGS"))...)
	push := exec.Command(ko, append(koArgs, koMain)...)
	push.Dir = filepath.Join("..", "..")
	push.Env = append(os.Environ(), "KO_DOCKER_REPO="+registry+"/minosd-agent")
	var pushErr bytes.Buffer
	push.Stderr = &pushErr
	ref, err := push.Output()
	if err != nil {
		t.Fatalf("ko did not build the agent's image into the registry: %v\n%s", err, pushErr.String())
	}
	if got := strings.TrimSpace(string(ref)); !strings.HasSuffix(got, "@"+digest) {
		t.Fatalf("ko built %s into the registry; make agent-image-build built and checked %s", got, digest)
	}
	t.Logf("the agent's image is in the registry: %s", image)
	// The manage mode's image, built the same way into the same registry.
	manageImage := ""
	if apply || upgrade || kube || ownerRun {
		manageBuilt, err := os.ReadFile(e2eEnv(t, "MINOSD_E2E_MANAGE_DIGEST"))
		if err != nil {
			t.Fatalf("the digest of the manage image cannot be read: run make agent-manage-image-build")
		}
		manageDigest := strings.TrimSpace(string(manageBuilt))
		args := append([]string{"build", "--bare", "--sbom=none", "--insecure-registry"}, strings.Fields(os.Getenv("MINOSD_E2E_MANAGE_KO_FLAGS"))...)
		pushManage := exec.Command(ko, append(args, koMain)...)
		pushManage.Dir = filepath.Join("..", "..")
		pushManage.Env = append(os.Environ(), "KO_DOCKER_REPO="+registry+"/minosd-agent-manage", "KO_CONFIG_PATH="+e2eEnv(t, "MINOSD_E2E_MANAGE_KO_CONFIG"))
		var manageErr bytes.Buffer
		pushManage.Stderr = &manageErr
		ref, err := pushManage.Output()
		if err != nil {
			t.Fatalf("ko did not build the manage image into the registry: %v\n%s", err, manageErr.String())
		}
		if got := strings.TrimSpace(string(ref)); !strings.HasSuffix(got, "@"+manageDigest) {
			t.Fatalf("ko built %s into the registry; make agent-manage-image-build built and checked %s", got, manageDigest)
		}
		manageImage = registry + "/minosd-agent-manage@" + manageDigest
		t.Logf("the manage image is in the registry: %s", manageImage)
	}

	// The machines pull from it.
	for _, n := range facts.Nodes {
		if err := patchMachine(a, n.Address, mirrorAdd); err != nil {
			t.Fatal(err)
		}
	}

	// The hub.
	idp := newE2EIDP(t)
	hub := startE2EHub(t, cl, hubBin, host, idp)
	hub.keys = keys
	joinTokenFile := filepath.Join(hub.dir, "join-token")
	// show returns what a tool or a log said, for the test's log, unless it
	// holds a token of the run: then the run fails and the text stays out.
	show := func(what, text string) string {
		if hits := scanKeys([]byte(text), keys); len(hits) > 0 {
			if plant == e2ePlantKeys && what == "the agent's log" {
				caught = "the key scan of the agent's log"
			}
			t.Errorf("KEY MATERIAL: %s holds %s", what, strings.Join(hits, ", "))
			return "(" + what + " is not printed: it holds the cluster's key material)"
		}
		shown, hit := e2eShown(what, text, hub.secrets)
		if hit {
			if plant == e2ePlantLog && what == "the agent's log" {
				caught = "the scan of the agent's log before it is printed"
			}
			t.Errorf("%s holds a token of this run in clear", what)
		}
		return shown
	}
	session := hub.signIn(idp)
	var token client.TokenIssued
	if code := hub.call(http.MethodPost, "/api/v1alpha1/tokens", session, client.TokenCreate{
		ClusterIds: []string{}, Description: "stand-e2e", ExpiresAt: time.Now().Add(2 * time.Hour), Role: client.Operator, Scope: client.ScopeFleet,
	}, &token); code != http.StatusCreated || token.Secret == "" {
		t.Fatalf("creating a token as the signed-in admin: %d\n%s", code, hub.logTail())
	}
	hub.bearer = token.Secret
	hub.secrets = append(hub.secrets, token.Secret)
	t.Logf("the hub runs: API %s, agent link %s; signed in at the test's provider, and from here on the API is called with a token of the role operator", hub.api, hub.link)

	name := filepath.Base(filepath.Dir(a.Kubeconfig))
	var cluster client.Cluster
	if code := hub.call(http.MethodPost, "/api/v1alpha1/clusters", nil, client.ClusterCreate{Name: name}, &cluster); code != http.StatusCreated || cluster.Id == "" {
		t.Fatalf("creating the cluster: %d\n%s", code, hub.logTail())
	}
	if cluster.Observed != nil {
		t.Error("a cluster no agent reported on has an observed view")
	}
	var join client.JoinTokenIssued
	if code := hub.call(http.MethodPost, "/api/v1alpha1/clusters/"+cluster.Id+"/join-tokens", nil,
		client.JoinTokenCreate{ExpiresAt: time.Now().Add(30 * time.Minute)}, &join); code != http.StatusCreated || join.Secret == "" {
		t.Fatalf("creating a join token: %d\n%s", code, hub.logTail())
	}
	hub.secrets = append(hub.secrets, join.Secret)
	if err := os.WriteFile(joinTokenFile, []byte(join.Secret), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Logf("the API created cluster %s (%s), attachment %q, and join token %s", cluster.Id, cluster.Name, cluster.Attachment.State, join.Id)

	// What attach must leave as it was: the cluster with the mirror in it.
	plan, err = a.BuildPlan(ctx)
	if err != nil {
		t.Fatal(err)
	}
	nodeControllerTaintsGone(t, a, "the snapshot before attach", 3*time.Minute)
	before := takeSnapshot(t, a, plan.Facts)
	for _, n := range facts.Nodes {
		if !contains(mirrorsOf(before.configs[n.Address]), registry) {
			t.Fatalf("the configuration of %s does not hold the registry mirror after the patch", n.Address)
		}
	}
	// The cluster is healthy by Talos's own check before the agent looks at
	// it: the view is held against that.
	if err := health(a, plan.Facts, false); err != nil {
		t.Fatalf("talosctl health before attach: %v", err)
	}
	truth := readE2ETruth(t, a, plan.Facts)
	if plant == e2ePlantView {
		truth.nodes[0].Talos = e2ePlanted
	}

	// Attach, with the owner's own tools, as the documentation says.
	// minosctl talks to both APIs itself, with the contexts named: the
	// talosconfig's context is the one the stand's file names, given as the
	// owner gives it. Nobody is asked: --yes.
	talosCfg, err := clientconfig.Open(a.Talosconfig)
	if err != nil || talosCfg.Context == "" {
		t.Fatalf("the stand's talosconfig names no context: %v", err)
	}
	access := []string{"--kubeconfig", a.Kubeconfig, "--kube-context", a.KubeContext, "--talosconfig", a.Talosconfig,
		"--talos-context", talosCfg.Context, "--yes"}
	record := filepath.Join(hub.dir, "attach", FileRecord)
	detach := func() (string, error) {
		args := append([]string{"detach"}, access...)
		if _, err := os.Stat(record); err == nil {
			args = append(args, "--record-file", record)
		}
		report, err := runTool(8*time.Minute, minosctl, args...)
		return show("what minosctl detach printed", report), err
	}
	detached := false
	cl.add(func() {
		if detached {
			return
		}
		t.Log("cleaning up: detaching the stand")
		if report, err := detach(); err != nil {
			t.Errorf("THE STAND MAY STILL BE ATTACHED: %v\n%s", err, report)
		}
	})
	attachTo := func(clusterID, joinFile, out string) error {
		started := time.Now()
		args := []string{"attach", "--cluster-id", clusterID, "--hub-url", "https://" + hub.link,
			"--hub-ca-file", hub.caFile, "--join-token-file", joinFile, "--agent-image", image, "--trust-agent-image", image, "--out", out, "--apply"}
		if manageImage != "" {
			args = append(args, "--agent-manage-image", manageImage)
		}
		report, err := runTool(8*time.Minute, minosctl, append(args, access...)...)
		report = show("what minosctl attach printed", report)
		// A record that this attach wrote is the one the cleanup's detach
		// needs, also when the attach failed after writing it.
		if _, statErr := os.Stat(filepath.Join(out, FileRecord)); statErr == nil {
			record = filepath.Join(out, FileRecord)
		}
		if err != nil {
			return fmt.Errorf("minosctl attach --apply: %v\n%s", err, report)
		}
		t.Logf("minosctl attach --apply, %s:\n%s", time.Since(started).Round(time.Second), report)
		return nil
	}
	started := time.Now()
	if err := attachTo(cluster.Id, joinTokenFile, filepath.Dir(record)); err != nil {
		t.Fatal(err)
	}
	attached := time.Now()

	// The agent's log, when the view does not come or is wrong: it holds no
	// secret, and the test looks for the join token in it all the same.
	// Whatever is returned was held against the tokens first (show).
	agentLog := func() string {
		out, err := a.kubectl(ctx, nil, "logs", "--namespace", Namespace, "--selector", "app.kubernetes.io/name="+AgentName, "--tail=200")
		if err != nil {
			return fmt.Sprintf("(the agent's log cannot be read: %v)", err)
		}
		text := string(out)
		if plant == e2ePlantLog {
			text += "planted by the test: " + join.Secret + "\n"
		}
		if plant == e2ePlantKeys {
			text += "planted by the test: " + string(plantedKey(t, keys)) + "\n"
			// The plant is real key material: whatever the scan says, its
			// text is never returned to be printed.
			_ = show("the agent's log", text)
			return "(the agent's log holds the planted key and is not printed)"
		}
		return show("the agent's log", text)
	}
	// The whole log of every pod of the agent, for the key scan: read and
	// held against the keys and the tokens, never printed.
	scanAgentLog := func(when string) {
		out, err := a.kubectl(ctx, nil, "logs", "--namespace", Namespace, "--selector", "app.kubernetes.io/name="+AgentName, "--all-containers", "--tail=-1")
		if err != nil {
			t.Errorf("the key scan %s: the agent's log cannot be read: %v", when, err)
			return
		}
		_ = show("the agent's log", string(out))
		t.Logf("the key scan %s: the agent's log, %d bytes", when, len(out))
	}
	pods := func() string {
		out, _ := a.kubectl(ctx, nil, "get", "pods", "--namespace", Namespace, "-o", "wide")
		events, _ := a.kubectl(ctx, nil, "get", "events", "--namespace", Namespace, "--sort-by=.lastTimestamp", "-o", "custom-columns=TYPE:.type,REASON:.reason,OBJECT:.involvedObject.name,MESSAGE:.message")
		return show("the list of the agent's pods and events", string(out)+string(events))
	}

	// The view.
	var (
		machines      client.MachinePage
		clusterHealth client.ClusterHealth
	)
	for deadline := time.Now().Add(5 * time.Minute); ; time.Sleep(2 * time.Second) {
		if code := hub.call(http.MethodGet, "/api/v1alpha1/clusters/"+cluster.Id, nil, nil, &cluster); code != http.StatusOK {
			t.Fatalf("reading the cluster: %d", code)
		}
		if cluster.Observed != nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the API shows no view of the cluster %s after attach.\nThe pods and events:\n%s\nThe agent's log:\n%s\nThe hub's log:\n%s",
				time.Since(attached).Round(time.Second), pods(), agentLog(), hub.logTail())
		}
	}
	seen := time.Now()
	// The agent runs as two pods, placed on different machines.
	two := &twoPodsRun{a: a, hub: hub, clusterID: cluster.Id, facts: facts, cleanup: cl, pods: pods, agentLog: agentLog, show: show}
	twoPodsPlacedApart(t, two)
	// Where the agent's pods ran: those machines pulled the image.
	agentNodes = strings.Fields(string(mustKubectl(t, a, nil, "get", "pods", "--namespace", Namespace,
		"--selector", "app.kubernetes.io/name="+AgentName, "-o", "jsonpath={.items[*].status.hostIP}")))
	if len(agentNodes) == 0 {
		t.Error("the agent reported, and no pod of it names the machine it runs on")
	}
	t.Logf("the API shows the cluster's view %s after minosctl attach began and %s after it ended",
		seen.Sub(started).Round(time.Second), seen.Sub(attached).Round(time.Second))
	if code := hub.call(http.MethodGet, "/api/v1alpha1/clusters/"+cluster.Id+"/machines", nil, nil, &machines); code != http.StatusOK {
		t.Fatalf("listing the machines: %d", code)
	}
	if code := hub.call(http.MethodGet, "/api/v1alpha1/clusters/"+cluster.Id+"/health", nil, nil, &clusterHealth); code != http.StatusOK {
		t.Fatalf("reading the health: %d", code)
	}
	// What the API showed. A read of the API returns no secret.
	for _, v := range []any{cluster, machines.Items, clusterHealth} {
		b, _ := json.MarshalIndent(v, "", "  ")
		t.Logf("the API shows:\n%s", show("the API's answer", string(b)))
	}
	for _, w := range checkE2EView(truth, &cluster, machines.Items, &clusterHealth) {
		if plant == e2ePlantView && strings.Contains(w, e2ePlanted) {
			caught = "the comparison of the API's view with talosctl"
		}
		t.Errorf("the API's view of the cluster is not what the cluster says: %s", w)
	}
	if cluster.Attachment.AttachedAt == nil || cluster.Attachment.LastSeenAt == nil {
		t.Errorf("the attachment of a cluster whose agent reported has no times: state %q", cluster.Attachment.State)
	}
	// The agent's version: the one its image was built with, which it says
	// in its Hello, when that has the form of a version; none otherwise.
	if built := os.Getenv("MINOSD_VERSION"); content.IsVersion(built) {
		if got := deref(cluster.Attachment.AgentVersion); got != built {
			t.Errorf("the API shows the agent's version %q; its image was built as %q", got, built)
		}
	} else if cluster.Attachment.AgentVersion != nil {
		t.Errorf("the API shows the agent's version %q; its image was built as %q, which is not a version", *cluster.Attachment.AgentVersion, built)
	}
	t.Logf("the API shows the agent's version %q (the image was built as %q)", deref(cluster.Attachment.AgentVersion), os.Getenv("MINOSD_VERSION"))
	// The owner's intent: the agent compares every machine with it, and
	// only states come back.
	// Where the owner's own inline manifest holds a private key or is larger
	// than an intent, no configuration of a control plane is taken:
	// MINOSD_E2E_NO_IMPORT is the reason, privateKey or tooLarge.
	noImport := os.Getenv("MINOSD_E2E_NO_IMPORT")
	if noImport != "" {
		e2eNoImport(t, hub, cluster.Id, machines.Items, noImport, 4*time.Minute)
	} else {
		e2eIntent(t, hub, cluster.Id, machines.Items, 4*time.Minute)
	}
	// The system components, and no pod template on the way.
	e2eComponents(t, a, hub, cluster.Id, truth.kubernetes, 4*time.Minute)
	// The settings the manage mode may change, and no secret on the way.
	e2eSettings(t, hub, cluster.Id, len(machines.Items), 4*time.Minute)
	// The whole configuration read through a config import, and no key
	// of the cluster in the hub's answers or files.
	if noImport == "" {
		e2eConfigImport(t, hub, cluster.Id, len(machines.Items), 4*time.Minute)
	}
	// The cluster's DNS down (make stand-e2e-dns).
	if dns {
		e2eDNS(t, &e2eDNSRun{a: a, facts: plan.Facts, hub: hub, clusterID: cluster.Id, cleanup: cl, pods: pods, agentLog: agentLog, show: show})
	}
	// The manage mode through the API (make stand-e2e-apply).
	if apply {
		e2eApply(t, &e2eApplyRun{a: a, facts: plan.Facts, hub: hub, clusterID: cluster.Id, out: filepath.Dir(record), cleanup: cl,
			show: show, pods: pods, agentLog: agentLog, manageImage: manageImage, plantNoop: has(e2ePlantNoop),
			plantHand: has(e2ePlantHand), caught: scenCaught, matrix: matrix,
			// MINOSD_E2E_SETTINGS_FORM=1 (make stand-e2e-settings-form)
			// runs the settings form's walk (standsettingsform_test.go) in
			// place of the phase's own steps.
			settingsForm: os.Getenv("MINOSD_E2E_SETTINGS_FORM") == "1",
			// MINOSD_E2E_MIDRUN=1 (make stand-midrun).
			midRun:    os.Getenv("MINOSD_E2E_MIDRUN") == "1",
			virtualIP: virtualIP, linkRequests: linkRequests})

		for _, n := range strings.Fields(string(mustKubectl(t, a, nil, "get", "pods", "--namespace", Namespace,
			"--selector", "app.kubernetes.io/name="+AgentName, "-o", "jsonpath={.items[*].status.hostIP}"))) {
			if !contains(agentNodes, n) {
				agentNodes = append(agentNodes, n)
			}
		}
	}
	// Upgrade requests through the API (make stand-e2e-upgrade). Before
	// Kubernetes, as the scenario walk orders them (make stand-scenarios):
	// Talos first, then Kubernetes one minor up on the new Talos.
	if upgrade && os.Getenv("MINOSD_E2E_SCEN_TALOS") == "1" {
		e2eScenTalos(t, &e2eScenTalosRun{a: a, hub: hub, clusterID: cluster.Id, out: filepath.Dir(record), cleanup: cl, pods: pods, agentLog: agentLog,
			plantBudget: has(e2ePlantBudget), plantStale: has(e2ePlantStale), plantReady: has(e2ePlantReady), caught: scenCaught})
		// The cluster now runs the new Talos line: from here on the test
		// uses that line's talosctl, as its owner would (an older one
		// does not know the Kubernetes versions of the new line).
		if parts := strings.Split(strings.TrimPrefix(os.Getenv("MINOSD_E2E_TALOS_TO"), "v"), "."); kube && len(parts) >= 2 {
			next := os.Getenv("MINOSD_TALOSCTL_" + parts[0] + parts[1])
			if next == "" {
				t.Fatalf("the Kubernetes step after the Talos step needs TALOSCTL_%s%s, the talosctl of the line the cluster now runs", parts[0], parts[1])
			}
			t.Logf("the Kubernetes step runs talosctl %s, of the Talos line the cluster now runs", next)
			a.Talosctl = next
		}
	} else if upgrade {
		e2eUpgrade(t, &e2eUpgradeRun{a: a, hub: hub, clusterID: cluster.Id, out: filepath.Dir(record), cleanup: cl, pods: pods, agentLog: agentLog})
		for _, n := range strings.Fields(string(mustKubectl(t, a, nil, "get", "pods", "--namespace", Namespace,
			"--selector", "app.kubernetes.io/name="+AgentName, "-o", "jsonpath={.items[*].status.hostIP}"))) {
			if !contains(agentNodes, n) {
				agentNodes = append(agentNodes, n)
			}
		}
	}
	// Upgrade requests of Kubernetes through the API (make stand-e2e-kube).
	if kube && os.Getenv("MINOSD_E2E_SCEN_KUBE") == "1" {
		e2eScenKube(t, &e2eScenKubeRun{a: a, hub: hub, clusterID: cluster.Id, out: filepath.Dir(record), cleanup: cl, pods: pods, agentLog: agentLog,
			plantSkew: has(e2ePlantSkew), caught: scenCaught})
	} else if kube {
		e2eKube(t, &e2eKubeRun{a: a, hub: hub, clusterID: cluster.Id, out: filepath.Dir(record), cleanup: cl, pods: pods, agentLog: agentLog, show: show})
	}
	// The agent's log is read and held against the tokens on every run; it
	// is printed when the run failed.
	if log := agentLog(); t.Failed() {
		t.Logf("the agent's log:\n%s", log)
	}

	// Faults from outside (make stand-faults, stande2e_faults_test.go), and
	// the view held against the cluster again after them.
	if faults {
		ran := standFaults(t, &faultRun{a: a, facts: plan.Facts, hub: hub, clusterID: cluster.Id, joinID: join.Id, agentLog: agentLog, pods: pods})
		for _, n := range ran {
			if !contains(agentNodes, n) {
				agentNodes = append(agentNodes, n)
			}
		}
		if code := hub.call(http.MethodGet, "/api/v1alpha1/clusters/"+cluster.Id, nil, nil, &cluster); code != http.StatusOK {
			t.Fatalf("reading the cluster after the faults: %d", code)
		}
		if code := hub.call(http.MethodGet, "/api/v1alpha1/clusters/"+cluster.Id+"/machines", nil, nil, &machines); code != http.StatusOK {
			t.Fatalf("listing the machines after the faults: %d", code)
		}
		if code := hub.call(http.MethodGet, "/api/v1alpha1/clusters/"+cluster.Id+"/health", nil, nil, &clusterHealth); code != http.StatusOK {
			t.Fatalf("reading the health after the faults: %d", code)
		}
		for _, w := range checkE2EView(truth, &cluster, machines.Items, &clusterHealth) {
			t.Errorf("after the faults the API's view of the cluster is not what the cluster says: %s", w)
		}
		if log := agentLog(); t.Failed() {
			t.Logf("the agent's log after the faults:\n%s", log)
		}
	}

	// The hub loses its store, twice (make stand-wipe), and the cluster is
	// attached again each time.
	if wipe {
		cluster.Id = standWipe(&wipeRun{t: t, a: a, facts: plan.Facts, hub: hub, idp: idp, name: name, truth: truth, before: before,
			attach: attachTo, detach: detach, scanAgentLog: scanAgentLog, plant: plant, caught: &caught}, cluster.Id)
		// The hub that came after knows the cluster by another id.
		two.clusterID = cluster.Id
		for _, n := range strings.Fields(string(mustKubectl(t, a, nil, "get", "pods", "--namespace", Namespace,
			"--selector", "app.kubernetes.io/name="+AgentName, "-o", "jsonpath={.items[*].status.hostIP}"))) {
			if !contains(agentNodes, n) {
				agentNodes = append(agentNodes, n)
			}
		}
	}

	readCluster := func(what string) {
		t.Helper()
		if code := hub.call(http.MethodGet, "/api/v1alpha1/clusters/"+cluster.Id, nil, nil, &cluster); code != http.StatusOK {
			t.Fatalf("reading the cluster %s: %d", what, code)
		}
	}
	// The pod that holds the Lease is deleted, gracefully, as a drain or a
	// rollout does, again and again: a restart says no goodbye, and the
	// pod that goes hands its session over, so the next pod (the standby
	// or a new one) is granted one at once: the hub shows its report
	// within handOverBound of the delete, not after the hub's session
	// timeout.
	twoPodsHandOvers(t, two)
	// The owner's own reboot of a worker with talosctl's drain (make
	// stand-e2e-drain): nothing of the agent holds it.
	if drain {
		twoPodsDrain(t, two)
	}
	for _, p := range two.list() {
		if !contains(agentNodes, p.address) {
			agentNodes = append(agentNodes, p.address)
		}
	}
	// The owner upgrades Talos with talosctl to a line this minosd does not
	// support; the detach follows at once.
	if ownerRun {
		owner = e2eOwnerUpgrade(t, &ownerUpRun{a: a, facts: plan.Facts, hub: hub, clusterID: cluster.Id, out: filepath.Dir(record),
			pods: pods, agentLog: agentLog, has: has, caught: scenCaught})
		for _, n := range strings.Fields(string(mustKubectl(t, a, nil, "get", "pods", "--namespace", Namespace,
			"--selector", "app.kubernetes.io/name="+AgentName, "-o", "jsonpath={.items[*].status.hostIP}"))) {
			if !contains(agentNodes, n) {
				agentNodes = append(agentNodes, n)
			}
		}
	}

	// Detach, with the owner's record file.
	scanAgentLog("before the detach")
	if _, err := os.Stat(record); err != nil {
		t.Fatalf("minosctl attach --apply wrote no %s", FileRecord)
	}
	detachStarted := time.Now()
	var report string
	if owner != nil {
		report = ownerUpDetach(t, a, plan.Facts, owner, detach, has, scenCaught)
	} else {
		detachDuringATry(t, a, plan.Facts, detach)
		report, err = detach()
		if err != nil {
			t.Fatalf("minosctl detach: %v\n%s", err, report)
		}
	}
	detached = true
	detachEnded := time.Now()
	t.Logf("minosctl detach:\n%s", report)
	// The agent said goodbye while detach deleted its Deployment: the hub
	// shows the cluster detached by its owner at once, not disconnected
	// after its silence of five minutes.
	for deadline := detachEnded.Add(30 * time.Second); ; time.Sleep(time.Second) {
		readCluster("after detach")
		if cluster.Attachment.State == client.AttachmentStateDetached {
			t.Logf("the hub shows the cluster detached by its owner %s after minosctl detach began and %s after it ended",
				time.Since(detachStarted).Round(time.Second), time.Since(detachEnded).Round(time.Second))
			break
		}
		if time.Now().After(deadline) {
			t.Errorf("the hub shows the cluster %q 30 s after minosctl detach ended, want detached: the agent's goodbye did not arrive.\nThe hub's log:\n%s",
				cluster.Attachment.State, hub.logTail())
			break
		}
	}
	if strings.Contains(report, "THE AGENT MAY STILL BE RUNNING") {
		t.Error("detach says the agent may still be running")
	}

	// The checks of TestStandAttachDetach after a detach.
	if has(e2ePlantOwnerHealth) {
		if err := health(a, plan.Facts, true); err != nil {
			scenCaught[e2ePlantOwnerHealth] = "talosctl health after detach"
			t.Errorf("talosctl health after detach, a machine that does not exist planted: %v", err)
		}
	}
	if err := health(a, plan.Facts, false); err != nil {
		t.Errorf("talosctl health after detach: %v", err)
	}
	plan, err = a.BuildPlan(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Ours) != 0 || plan.NamespaceExists || plan.RecordExists {
		t.Errorf("after detach: objects %v, namespace %v, record %v", plan.Ours, plan.NamespaceExists, plan.RecordExists)
	}
	for _, c := range plan.Config {
		if !c.Feature.equal(absent()) || c.State.Enabled {
			t.Errorf("after detach the configuration of %s holds the feature as %s; before attach it was absent", c.Node, c.Feature)
		}
	}
	after := takeSnapshot(t, a, plan.Facts)
	if has(e2ePlantOwnerConfig) {
		plantDocument(after, plan.Facts.Nodes[0].Address)
	}
	unexpected, remains := compare(expected(before), after)
	for _, r := range remains {
		t.Logf("stays, as the inventory says: %s", r)
	}
	for _, u := range unexpected {
		if churn(u) {
			t.Logf("after detach the cluster differs from the snapshot before attach, as after a reboot, an upgrade or CoreDNS scaled down and back: %s", u)
			continue
		}
		if has(e2ePlantOwnerConfig) && strings.HasPrefix(u, "the configuration of "+plan.Facts.Nodes[0].Address+" ") {
			scenCaught[e2ePlantOwnerConfig] = "the comparison after detach with the configuration before attach and the owner's upgrade"
		}
		t.Errorf("after detach the cluster differs from the snapshot before attach: %s", u)
	}
	logCSRs(t, a, unexpected)
	left := marks(after)
	for _, m := range left {
		t.Errorf("after detach an object carries a mark of minosd: %s", m)
	}
	t.Logf("after detach: %d kinds, %d objects; %d differences beyond what Talos leaves, %d marks of minosd", len(after.resources), len(after.objects), len(unexpected), len(left))

	// The hub's side of the detach: the cluster is forgotten.
	if code := hub.call(http.MethodDelete, "/api/v1alpha1/clusters/"+cluster.Id, nil, nil, nil); code != http.StatusNoContent {
		t.Errorf("deleting the cluster in the hub: %d", code)
	}
	if code := hub.call(http.MethodGet, "/api/v1alpha1/clusters/"+cluster.Id, nil, nil, nil); code != http.StatusNotFound {
		t.Errorf("reading the deleted cluster: %d, want 404", code)
	}
}

// freshTarget zeroes what out points to: json.Unmarshal leaves every field
// the answer does not name as it was, so a value read again in a loop
// would keep an earlier answer's reason or holds.
func freshTarget(out any) {
	if v := reflect.ValueOf(out); v.Kind() == reflect.Pointer && !v.IsNil() {
		v.Elem().SetZero()
	}
}

// kubeletRequest is a certificate request a node's kubelet made.
type kubeletRequest struct {
	name, node string
	created    time.Time
}

// kubeletRequests reads the cluster's certificate requests and names the
// node each is for, from the subject of the request itself: the requestor
// of a kubelet's first one is only the bootstrap token.
func kubeletRequests(t *testing.T, a *Access) []kubeletRequest {
	t.Helper()
	var list struct {
		Items []struct {
			Metadata struct {
				Name              string    `json:"name"`
				CreationTimestamp time.Time `json:"creationTimestamp"`
			} `json:"metadata"`
			Spec struct {
				Request []byte `json:"request"`
			} `json:"spec"`
		} `json:"items"`
	}
	if err := json.Unmarshal(mustKubectl(t, a, nil, "get", "csr", "-o", "json"), &list); err != nil {
		t.Fatalf("the certificate requests cannot be read: %v", err)
	}
	var out []kubeletRequest
	for _, i := range list.Items {
		block, _ := pem.Decode(i.Spec.Request)
		if block == nil {
			continue
		}
		req, err := x509.ParseCertificateRequest(block.Bytes)
		if err != nil {
			continue
		}
		if node, ok := strings.CutPrefix(req.Subject.CommonName, "system:node:"); ok {
			out = append(out, kubeletRequest{i.Metadata.Name, node, i.Metadata.CreationTimestamp})
		}
	}
	return out
}

// logCSRs says who asked for each certificate signing request among the
// differences, for which signer, when, and how it stands: a CSR is made by
// a kubelet or another client of the cluster, and the log tells whose.
func logCSRs(t *testing.T, a *Access, differences []string) {
	t.Helper()
	for _, u := range differences {
		if strings.Contains(u, "certificatesigningrequests.certificates.k8s.io") {
			t.Logf("the cluster's certificate signing requests:\n%s", mustKubectl(t, a, nil, "get", "csr", "-o",
				"custom-columns=NAME:.metadata.name,REQUESTOR:.spec.username,SIGNER:.spec.signerName,CREATED:.metadata.creationTimestamp,CONDITIONS:.status.conditions[*].type"))
			for _, c := range kubeletRequests(t, a) {
				t.Logf("%s is for the node %s", c.name, c.node)
			}
			return
		}
	}
}
