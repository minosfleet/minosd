package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/getkin/kin-openapi/openapi3filter"

	"github.com/minosfleet/minosd/internal/api/httpapi"
	"github.com/minosfleet/minosd/internal/api/memory"
	"github.com/minosfleet/minosd/internal/api/server"
)

// TestMain keeps every test away from the configuration directory of the
// person who runs them: a test that wants a saved login sets its own.
func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "minosctl-test-config-")
	if err != nil {
		panic(err)
	}
	_ = os.Chmod(dir, 0o700)
	os.Setenv(configDirEnv, filepath.Join(dir, "none"))
	// No test reads a registry: one that wants a signature gives it.
	fetchSignature = func(context.Context, string) ([]byte, error) {
		return nil, errors.New("tests read no registry")
	}
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

// loginHub stands in for a hub's side of minosctl login: /auth/cli sends the
// browser straight to the loopback with a code (the real hub shows a page
// with that link first), and the exchange checks the code, the port and the
// verifier as the hub does. The rest of the API is the in-memory server,
// which accepts the issued token and nothing else.
type loginHub struct {
	url, caFile string
	ca          *x509.CertPool

	mu        sync.Mutex
	code      string
	challenge string
	port      int
	issued    []string // token values issued and not revoked
	revoked   []string // ids of login tokens revoked
	minted    []string // every token value issued, in order
	seen      []string // the Authorization header of every request
	exchanges int
	refuse    bool // the exchange answers 400
}

func newLoginHub(t *testing.T) *loginHub {
	t.Helper()
	h := &loginHub{}
	srv := memory.New(time.Millisecond)
	srv.PatchesStart = true
	authenticate := func(_ context.Context, in *openapi3filter.AuthenticationInput) error {
		got := in.RequestValidationInput.Request.Header.Get("Authorization")
		h.mu.Lock()
		defer h.mu.Unlock()
		for _, v := range h.issued {
			if got == "Bearer "+v {
				return nil
			}
		}
		return errors.New("refused")
	}
	api, err := httpapi.NewHandler(srv, httpapi.Options{Authenticate: authenticate, Auditor: srv})
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	mux.Handle("/", api)
	mux.HandleFunc("GET /auth/cli", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		port, err := strconv.Atoi(q.Get("port"))
		if err != nil || q.Get("code_challenge_method") != "S256" || len(q.Get("code_challenge")) != 43 || len(q.Get("state")) < 22 {
			http.Error(w, "bad start", http.StatusBadRequest)
			return
		}
		h.mu.Lock()
		h.code, h.challenge, h.port = "minosd_logincode_"+randomURLString(32), q.Get("code_challenge"), port
		code := h.code
		h.mu.Unlock()
		back := url.URL{Scheme: "http", Host: "127.0.0.1:" + strconv.Itoa(port), Path: "/callback",
			RawQuery: url.Values{"code": {code}, "state": {q.Get("state")}}.Encode()}
		http.Redirect(w, r, back.String(), http.StatusSeeOther)
	})
	mux.HandleFunc("POST /api/v1alpha1/login-tokens", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Code, CodeVerifier string
			Port               int
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		sum := sha256.Sum256([]byte(body.CodeVerifier))
		h.mu.Lock()
		defer h.mu.Unlock()
		h.exchanges++
		ok := !h.refuse && h.code != "" && body.Code == h.code && body.Port == h.port && base64.RawURLEncoding.EncodeToString(sum[:]) == h.challenge
		h.code = ""
		if !ok {
			w.Header().Set("Content-Type", "application/problem+json")
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, `{"status":400,"title":"Bad Request","detail":"the login code is not valid"}`)
			return
		}
		value := "minosd_token_" + randomURLString(32)
		h.issued = append(h.issued, value)
		h.minted = append(h.minted, value)
		now := time.Now().UTC().Truncate(time.Second)
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(server.TokenIssued{Id: fmt.Sprintf("tk-login-%d", len(h.minted)), Description: "minosctl login", Role: server.Admin,
			Scope: server.ScopeFleet, ClusterIds: []string{}, ExpiresAt: now.Add(12 * time.Hour), CreatedAt: now, Kind: server.Login, Secret: value})
	})
	mux.HandleFunc("DELETE /api/v1alpha1/tokens/{id}", func(w http.ResponseWriter, r *http.Request) {
		// A login token revokes itself; other ids go to the in-memory API.
		id := r.PathValue("id")
		n, err := strconv.Atoi(strings.TrimPrefix(id, "tk-login-"))
		if !strings.HasPrefix(id, "tk-login-") || err != nil {
			api.ServeHTTP(w, r)
			return
		}
		h.mu.Lock()
		defer h.mu.Unlock()
		if n < 1 || n > len(h.minted) || r.Header.Get("Authorization") != "Bearer "+h.minted[n-1] {
			w.Header().Set("Content-Type", "application/problem+json")
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = io.WriteString(w, `{"status":401,"title":"Unauthorized","detail":"no"}`)
			return
		}
		h.revoked = append(h.revoked, id)
		for i, v := range h.issued {
			if v == h.minted[n-1] {
				h.issued = append(h.issued[:i], h.issued[i+1:]...)
				break
			}
		}
		w.WriteHeader(http.StatusNoContent)
	})
	recorded := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.mu.Lock()
		h.seen = append(h.seen, r.Header.Get("Authorization"))
		h.mu.Unlock()
		mux.ServeHTTP(w, r)
	})
	ts := httptest.NewTLSServer(recorded)
	t.Cleanup(ts.Close)
	h.url = ts.URL
	h.caFile = filepath.Join(t.TempDir(), "hub-ca.pem")
	if err := os.WriteFile(h.caFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: ts.Certificate().Raw}), 0o600); err != nil {
		t.Fatal(err)
	}
	h.ca = x509.NewCertPool()
	h.ca.AddCert(ts.Certificate())
	return h
}

// browser replaces openBrowser with one that follows the address to the end,
// as a browser would, and records the last answer (-1 when it failed). It
// never calls t from its goroutine, which may outlive minosctl's run; the
// test waits for it at its end.
func browser(t *testing.T, ca *x509.CertPool, before func(start string)) (answers func() []int) {
	t.Helper()
	var mu sync.Mutex
	statuses := &[]int{}
	c := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: ca}}}
	var wg sync.WaitGroup
	old := openBrowser
	openBrowser = func(u string) error {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if before != nil {
				before(u)
			}
			status := -1
			if resp, err := c.Get(u); err == nil {
				_ = resp.Body.Close()
				status = resp.StatusCode
				// The address bar ends on a bare path, without the code.
				if resp.Request.URL.Path != loopbackDonePath || resp.Request.URL.RawQuery != "" {
					status = -2
				}
			}
			mu.Lock()
			*statuses = append(*statuses, status)
			mu.Unlock()
		}()
		return nil
	}
	t.Cleanup(func() {
		wg.Wait()
		openBrowser = old
	})
	// answers waits for the browser to finish and returns what it got.
	return func() []int {
		wg.Wait()
		mu.Lock()
		defer mu.Unlock()
		return append([]int(nil), *statuses...)
	}
}

func configIn(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "minosctl")
	t.Setenv(configDirEnv, dir)
	return dir
}

func noValue(t *testing.T, what, text string, values ...string) {
	t.Helper()
	for _, v := range values {
		if v != "" && strings.Contains(text, v) {
			t.Errorf("%s prints a token", what)
		}
	}
}

func TestLogin(t *testing.T) {
	h := newLoginHub(t)
	dir := configIn(t)
	answers := browser(t, h.ca, nil)

	code, out, errOut := minosctl("login", "--hub-url", h.url, "--hub-ca-file", h.caFile)
	if code != 0 || !strings.Contains(out, "Signed in to "+h.url) {
		t.Fatalf("exit %d, stdout %q, stderr %q", code, out, errOut)
	}
	if !strings.Contains(errOut, h.url+"/auth/cli?") {
		t.Errorf("the address to open is not printed: %q", errOut)
	}
	if got := answers(); len(got) != 1 || got[0] != http.StatusOK {
		t.Errorf("the browser's last answers: %v", got)
	}
	h.mu.Lock()
	token := h.issued[0]
	h.mu.Unlock()
	noValue(t, "login", out+errOut, token)

	for path, want := range map[string]os.FileMode{dir: 0o700, filepath.Join(dir, "login.json"): 0o600} {
		fi, err := os.Stat(path)
		if err != nil || fi.Mode().Perm() != want {
			t.Errorf("%s: %v, want mode %04o", path, err, want)
		}
	}
	if saved := readSaved(t, dir); saved.Token != token || saved.HubURL != h.url {
		t.Error("login.json does not hold the issued token with its hub")
	}

	// The other commands use the saved login.
	code, out, errOut = minosctl("whoami")
	if code != 0 || !strings.Contains(out, "a signed-in person") {
		t.Errorf("whoami: exit %d, stdout %q, stderr %q", code, out, errOut)
	}
	code, out, errOut = minosctl("token", "create", "--description", "ci", "--role", "viewer", "--expires-in", "24h")
	secret := strings.TrimSpace(out)
	if code != 0 || !strings.HasPrefix(secret, "minosd_token_") || strings.Count(out, "\n") != 1 || !strings.Contains(errOut, "not shown again") {
		t.Fatalf("token create: exit %d, a value on stdout %v, stderr %q", code, strings.HasPrefix(secret, "minosd_token_"), errOut)
	}
	noValue(t, "token create's stderr", errOut, secret, token)
	code, out, errOut = minosctl("token", "list")
	if code != 0 || !strings.Contains(out, "ci") || !strings.Contains(out, "viewer") {
		t.Errorf("token list: exit %d, stdout %q, stderr %q", code, out, errOut)
	}
	noValue(t, "token list", out+errOut, secret, token)
	var id string
	for _, line := range strings.Split(out, "\n") {
		if f := strings.Fields(line); len(f) > 0 && strings.HasPrefix(f[0], "tk-") {
			id = f[0]
		}
	}
	// Two ids are refused, with a flag between them too; the flags may
	// follow the id.
	for _, args := range [][]string{{id, "tk-2"}, {id, "--timeout-of-nothing"}, {}} {
		if code, out, errOut = minosctl(append([]string{"token", "revoke"}, args...)...); code != 2 || out != "" {
			t.Errorf("token revoke %q: exit %d, stdout %q, stderr %q", args, code, out, errOut)
		}
	}
	code, out, errOut = minosctl("token", "revoke", id, "--hub-url", h.url)
	if code != 0 || !strings.Contains(out, "revoked") {
		t.Errorf("token revoke: exit %d, stdout %q, stderr %q", code, out, errOut)
	}
	code, _, errOut = minosctl("token", "revoke", id)
	if code != 1 || !strings.Contains(errOut, "404") {
		t.Errorf("token revoke a second time: exit %d, stderr %q", code, errOut)
	}

	// The saved token goes to its own hub only.
	code, out, errOut = minosctl("whoami", "--hub-url", "https://other.example")
	if code != 2 || out != "" || !strings.Contains(errOut, "not sent to another hub") {
		t.Errorf("whoami at another hub: exit %d, stdout %q, stderr %q", code, out, errOut)
	}
	// A token file needs its hub named.
	code, _, errOut = minosctl("whoami", "--token-file", tokenFile(t, token, 0o600))
	if code != 2 || !strings.Contains(errOut, "needs --hub-url") {
		t.Errorf("whoami with a token file and no hub: exit %d, stderr %q", code, errOut)
	}

	// A second login replaces the token and revokes the first.
	if code, _, errOut := minosctl("login", "--hub-url", h.url, "--hub-ca-file", h.caFile); code != 0 || errOut == "" || strings.Contains(errOut, "could not be revoked") {
		t.Errorf("a second login: exit %d, stderr %q", code, errOut)
	}
	h.mu.Lock()
	second := h.minted[len(h.minted)-1]
	revoked := slices.Clone(h.revoked)
	h.mu.Unlock()
	if readSaved(t, dir).Token != second {
		t.Error("the second login did not replace the token")
	}
	if !slices.Equal(revoked, []string{"tk-login-1"}) {
		t.Errorf("revoked %v, want the first login's token", revoked)
	}
	if code, _, errOut := minosctl("whoami", "--hub-url", h.url, "--hub-ca-file", h.caFile, "--token-file", tokenFile(t, token, 0o600)); code != 1 || !strings.Contains(errOut, "401") {
		t.Errorf("the first login's token after the second: exit %d, stderr %q", code, errOut)
	}
}

func readSaved(t *testing.T, dir string) savedLogin {
	t.Helper()
	var saved savedLogin
	b, err := os.ReadFile(filepath.Join(dir, "login.json"))
	if err != nil || json.Unmarshal(b, &saved) != nil {
		t.Fatalf("login.json cannot be read: %v", err)
	}
	return saved
}

// TestLoginAtAnotherHub: a login at hub B never sends hub A's token to B,
// also not to revoke it; A's token stays as A issued it.
func TestLoginAtAnotherHub(t *testing.T) {
	a, b := newLoginHub(t), newLoginHub(t)
	configIn(t)
	browser(t, a.ca, nil)
	if code, _, errOut := minosctl("login", "--hub-url", a.url, "--hub-ca-file", a.caFile); code != 0 {
		t.Fatalf("login at A: %d %q", code, errOut)
	}
	// B's ids differ from A's, as they would: otherwise the id of A's
	// token would match B's new one and no revoke would be tried at all.
	b.mu.Lock()
	b.minted = append(b.minted, "not-a-token")
	b.mu.Unlock()
	browser(t, b.ca, nil)
	if code, _, errOut := minosctl("login", "--hub-url", b.url, "--hub-ca-file", b.caFile); code != 0 {
		t.Fatalf("login at B: %d %q", code, errOut)
	}
	a.mu.Lock()
	aToken := a.minted[0]
	a.mu.Unlock()
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, h := range b.seen {
		if strings.Contains(h, aToken) {
			t.Error("hub B was sent hub A's token")
		}
	}
}

// TestSavedLoginRefused: a saved login that does not hold a hub and its
// token together, or that others can read, is refused and nothing is sent.
func TestSavedLoginRefused(t *testing.T) {
	// A value of the form minosctl checks, which the hub would accept.
	const savedToken = "minosd_token_saved000000000000000000000000000000000"
	h := newLoginHub(t)
	h.mu.Lock()
	h.issued = append(h.issued, savedToken)
	h.mu.Unlock()
	for name, c := range map[string]struct {
		json string
		mode os.FileMode
		want string
	}{
		"the older form: the token in its own file": {`{"hubUrl":%q,"tokenId":"tk-1","expiresAt":"2030-01-01T00:00:00Z"}`, 0o600, "does not hold a hub and its token"},
		"a token without a hub":                     {`{"token":"` + savedToken + `"}`, 0o600, "does not hold a hub and its token"},
		"a hub address with a path":                 {`{"hubUrl":"%s/x","token":"` + savedToken + `"}`, 0o600, "names no hub address"},
		"a file others can read":                    {`{"hubUrl":%q,"token":"` + savedToken + `"}`, 0o644, "can be read by others"},
	} {
		t.Run(name, func(t *testing.T) {
			dir := configIn(t)
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			body := c.json
			if strings.Contains(body, "%") {
				body = fmt.Sprintf(body, h.url)
			}
			if err := os.WriteFile(filepath.Join(dir, "login.json"), []byte(body), c.mode); err != nil {
				t.Fatal(err)
			}
			_ = os.Chmod(filepath.Join(dir, "login.json"), c.mode)
			// What an older minosctl kept beside it.
			if err := os.WriteFile(filepath.Join(dir, "token"), []byte(savedToken+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			h.mu.Lock()
			before := len(h.seen)
			h.mu.Unlock()
			code, out, errOut := minosctl("whoami", "--hub-ca-file", h.caFile)
			h.mu.Lock()
			sent := len(h.seen) - before
			h.mu.Unlock()
			if code == 0 || out != "" || !strings.Contains(errOut, c.want) || sent != 0 {
				t.Errorf("exit %d, stdout %q, stderr %q, requests sent %d", code, out, errOut, sent)
			}
			noValue(t, name, errOut, savedToken)
		})
	}
}

func TestTokenCreateToAFile(t *testing.T) {
	h := newLoginHub(t)
	configIn(t)
	browser(t, h.ca, nil)
	if code, _, errOut := minosctl("login", "--hub-url", h.url, "--hub-ca-file", h.caFile); code != 0 {
		t.Fatalf("login: %d %q", code, errOut)
	}
	path := filepath.Join(t.TempDir(), "ci-token")
	code, out, errOut := minosctl("token", "create", "--description", "ci", "--role", "viewer", "--secret-file", path)
	fi, err := os.Stat(path)
	if code != 0 || out != "" || err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("exit %d, stdout %q, stderr %q, file %v", code, out, errOut, err)
	}
	b, _ := os.ReadFile(path)
	noValue(t, "token create to a file", errOut, strings.TrimSpace(string(b)))
	// An existing file is never overwritten, and nothing is issued.
	code, _, errOut = minosctl("token", "create", "--description", "ci", "--role", "viewer", "--secret-file", path)
	if code != 1 || !strings.Contains(errOut, "must not exist") {
		t.Errorf("a second create to the same file: exit %d, stderr %q", code, errOut)
	}
}

func TestLoginRefused(t *testing.T) {
	// A request to the loopback that is not the hub's answer of this run is
	// refused, and the login waits on for the real one.
	for _, c := range []struct {
		name  string
		stray func(port, state string) (host, query string)
	}{
		{"a request back without this run's state", func(port, _ string) (string, string) {
			return "127.0.0.1:" + port, "code=minosd_logincode_x&state=not-this-one"
		}},
		{"a request back by another host name (DNS rebinding)", func(port, state string) (string, string) {
			return "rebound.example:" + port, "code=minosd_logincode_x&state=" + url.QueryEscape(state)
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := newLoginHub(t)
			configIn(t)
			var stray atomic.Int32
			browser(t, h.ca, func(start string) {
				u, _ := url.Parse(start)
				port := u.Query().Get("port")
				host, query := c.stray(port, u.Query().Get("state"))
				r, _ := http.NewRequest(http.MethodGet, "http://127.0.0.1:"+port+"/callback?"+query, nil)
				r.Host = host
				if resp, err := http.DefaultClient.Do(r); err == nil {
					_ = resp.Body.Close()
					stray.Store(int32(resp.StatusCode))
				}
			})
			code, out, errOut := minosctl("login", "--hub-url", h.url, "--hub-ca-file", h.caFile)
			if code != 0 || !strings.Contains(out, "Signed in") {
				t.Errorf("exit %d, stdout %q, stderr %q", code, out, errOut)
			}
			if got := stray.Load(); got != http.StatusBadRequest {
				t.Errorf("the stray request got %d", got)
			}
			h.mu.Lock()
			n := h.exchanges
			h.mu.Unlock()
			if n != 1 {
				t.Errorf("%d exchanges, want 1", n)
			}
		})
	}
	t.Run("the hub refuses the code: nothing is saved", func(t *testing.T) {
		h := newLoginHub(t)
		h.refuse = true
		dir := configIn(t)
		browser(t, h.ca, nil)
		code, _, errOut := minosctl("login", "--hub-url", h.url, "--hub-ca-file", h.caFile)
		if code != 1 || !strings.Contains(errOut, "did not issue the token") {
			t.Errorf("exit %d, stderr %q", code, errOut)
		}
		if _, err := os.Stat(filepath.Join(dir, "login.json")); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("a token file exists after a refused login: %v", err)
		}
	})
	t.Run("a configuration directory others can enter", func(t *testing.T) {
		h := newLoginHub(t)
		dir := configIn(t)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		_ = os.Chmod(dir, 0o755)
		browser(t, h.ca, nil)
		code, _, errOut := minosctl("login", "--hub-url", h.url, "--hub-ca-file", h.caFile)
		if code != 1 || !strings.Contains(errOut, "make it 0700") {
			t.Errorf("exit %d, stderr %q", code, errOut)
		}
	})
	t.Run("plain http", func(t *testing.T) {
		configIn(t)
		code, _, errOut := minosctl("login", "--hub-url", "http://hub.example")
		if code != 2 || !strings.Contains(errOut, "must be https") {
			t.Errorf("exit %d, stderr %q", code, errOut)
		}
	})
}

// A token limited to the description is an operator token of one cluster;
// anything else is wrong usage, refused before the hub is asked.
func TestTokenCreateLimitIsForOneClustersOperator(t *testing.T) {
	configIn(t)
	for name, args := range map[string][]string{
		"a viewer":      {"--role", "viewer", "--cluster-id", "cl-1", "--limit", "description"},
		"every cluster": {"--role", "operator", "--limit", "description"},
		"two clusters":  {"--role", "operator", "--cluster-id", "cl-1", "--cluster-id", "cl-2", "--limit", "description"},
		"another limit": {"--role", "operator", "--cluster-id", "cl-1", "--limit", "intent"},
	} {
		code, _, errOut := minosctl(append([]string{"token", "create", "--description", "ci"}, args...)...)
		if code != 2 || !strings.Contains(errOut, "--limit description is for an operator token of one cluster") {
			t.Errorf("%s: exit %d, stderr %q", name, code, errOut)
		}
	}
}

// A token's value is shown once: when it could not be written, the command
// fails and names the token to revoke.
func TestTokenCreateThatCannotBeWritten(t *testing.T) {
	h := newLoginHub(t)
	configIn(t)
	browser(t, h.ca, nil)
	if code, _, errOut := minosctl("login", "--hub-url", h.url, "--hub-ca-file", h.caFile); code != 0 {
		t.Fatalf("login: %d %q", code, errOut)
	}
	var errOut bytes.Buffer
	code := run(context.Background(), []string{"token", "create", "--description", "ci", "--role", "viewer"}, noSpace{}, &errOut)
	if code != 1 || !strings.Contains(errOut.String(), "revoke it with minosctl token revoke tk-") {
		t.Errorf("exit %d %s", code, errOut.String())
	}
}
