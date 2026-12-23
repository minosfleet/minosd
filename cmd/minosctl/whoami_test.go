package main

import (
	"context"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/getkin/kin-openapi/openapi3filter"

	"github.com/minosfleet/minosd/internal/api/client"
	"github.com/minosfleet/minosd/internal/api/httpapi"
	"github.com/minosfleet/minosd/internal/api/memory"
)

// The tokens the test hub knows: one it accepts, one it cannot check now.
// They have the form of the hub's tokens only so that a leak of one into
// the output would be found by the form as well.
const (
	goodToken        = "mt_good0000000000000000000000000000000000000000"
	uncheckableToken = "mt_down0000000000000000000000000000000000000000"
	refusedToken     = "mt_bad00000000000000000000000000000000000000000"
)

// testHub serves the API over TLS, with the in-memory implementation
// behind an authenticator that knows the tokens above, and returns its
// address and a file with its CA certificate.
func testHub(t *testing.T) (url, caFile string) {
	t.Helper()
	srv := memory.New(time.Millisecond)
	srv.PatchesStart = true
	authenticate := func(_ context.Context, in *openapi3filter.AuthenticationInput) error {
		switch in.RequestValidationInput.Request.Header.Get("Authorization") {
		case "Bearer " + goodToken:
			return nil
		case "Bearer " + uncheckableToken:
			return fmt.Errorf("test: %w", httpapi.ErrUnavailable)
		}
		return errors.New("refused")
	}
	h, err := httpapi.NewHandler(srv, httpapi.Options{Authenticate: authenticate, Auditor: srv})
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewTLSServer(h)
	t.Cleanup(ts.Close)
	caFile = filepath.Join(t.TempDir(), "hub-ca.pem")
	if err := os.WriteFile(caFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: ts.Certificate().Raw}), 0o600); err != nil {
		t.Fatal(err)
	}
	return ts.URL, caFile
}

func tokenFile(t *testing.T, value string, mode os.FileMode) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(path, []byte(value+"\n"), mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
	return path
}

func noToken(t *testing.T, what, text string) {
	t.Helper()
	for _, v := range []string{goodToken, uncheckableToken, refusedToken} {
		if strings.Contains(text, v) {
			t.Errorf("%s prints a token", what)
		}
	}
}

func TestWhoami(t *testing.T) {
	url, ca := testHub(t)
	good := tokenFile(t, goodToken, 0o600)

	t.Run("text", func(t *testing.T) {
		code, out, errOut := minosctl("whoami", "--hub-url", url, "--hub-ca-file", ca, "--token-file", good)
		if code != 0 || errOut != "" {
			t.Fatalf("exit %d, stderr %q", code, errOut)
		}
		for _, want := range []string{"Kind:", "a signed-in person", "Subject:", memory.Developer, "Roles:", "admin on every cluster", "Expires:"} {
			if !strings.Contains(out, want) {
				t.Errorf("no %q in:\n%s", want, out)
			}
		}
		noToken(t, "the text", out)
	})

	t.Run("json is the API's answer", func(t *testing.T) {
		code, out, errOut := minosctl("whoami", "--hub-url", url, "--hub-ca-file", ca, "--token-file", good, "--output", "json")
		if code != 0 || errOut != "" {
			t.Fatalf("exit %d, stderr %q", code, errOut)
		}
		var me client.Caller
		dec := json.NewDecoder(strings.NewReader(out))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&me); err != nil || me.Kind != client.CallerKindUser || me.Person == nil || len(me.Grants) != 1 {
			t.Errorf("%v: %s", err, out)
		}
		noToken(t, "the JSON", out)
	})

	// A refused credential and one the hub could not check are told apart:
	// the second is not a reason to throw the token away.
	for _, c := range []struct {
		name, token, want, not string
	}{
		{"refused", refusedToken, "did not accept the token", "could not check"},
		{"not checked", uncheckableToken, "could not check the token now", "did not accept"},
	} {
		t.Run(c.name, func(t *testing.T) {
			code, out, errOut := minosctl("whoami", "--hub-url", url, "--hub-ca-file", ca, "--token-file", tokenFile(t, c.token, 0o600))
			if code != 1 || out != "" || !strings.Contains(errOut, c.want) || strings.Contains(errOut, c.not) {
				t.Errorf("exit %d, stdout %q, stderr %q", code, out, errOut)
			}
			noToken(t, "the error", errOut)
		})
	}

	t.Run("refused before anything is sent", func(t *testing.T) {
		for _, c := range []struct {
			name string
			args []string
			code int
			want string
		}{
			{"a token file others can read", []string{"--hub-url", url, "--hub-ca-file", ca, "--token-file", tokenFile(t, goodToken, 0o644)}, 1, "can be read by others"},
			{"plain http", []string{"--hub-url", strings.Replace(url, "https:", "http:", 1), "--token-file", good}, 2, "must be https"},
			{"a path in the address", []string{"--hub-url", url + "/x", "--token-file", good}, 2, "without a user, a path"},
			{"no token file and no login", []string{"--hub-url", url}, 2, "no credential: run minosctl login"},
			{"an unknown format", []string{"--hub-url", url, "--token-file", good, "--output", "yaml"}, 2, "text or json"},
			{"two tokens in the file", []string{"--hub-url", url, "--hub-ca-file", ca, "--token-file", tokenFile(t, goodToken+" "+goodToken, 0o600)}, 1, "does not hold one token"},
			{"a hub the CA does not vouch for", []string{"--hub-url", url, "--token-file", good}, 1, "could not ask the hub"},
		} {
			code, out, errOut := minosctl(append([]string{"whoami"}, c.args...)...)
			if code != c.code || out != "" || !strings.Contains(errOut, c.want) {
				t.Errorf("%s: exit %d, stdout %q, stderr %q", c.name, code, out, errOut)
			}
			noToken(t, c.name, errOut)
		}
	})
}

// fakeHub serves h over TLS in place of a hub and returns its address and a
// file with its CA certificate.
func fakeHub(t *testing.T, h http.HandlerFunc) (url, caFile string) {
	t.Helper()
	ts := httptest.NewTLSServer(h)
	t.Cleanup(ts.Close)
	caFile = filepath.Join(t.TempDir(), "hub-ca.pem")
	if err := os.WriteFile(caFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: ts.Certificate().Raw}), 0o600); err != nil {
		t.Fatal(err)
	}
	return ts.URL, caFile
}

// TestWhoamiDistrustsTheOtherEnd: what comes from the other end cannot
// drive the terminal, take the token elsewhere or fill the memory.
func TestWhoamiDistrustsTheOtherEnd(t *testing.T) {
	good := tokenFile(t, goodToken, 0o600)

	t.Run("control characters from the hub are not printed", func(t *testing.T) {
		answer := `{"kind":"token","userId":"us-1","issued":{"id":"tk-1","description":"ci\u001b[2J\u0085\u009b31m"},` +
			`"grants":[],"expiresAt":"2030-01-01T00:00:00Z"}`
		url, ca := fakeHub(t, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, answer)
		})
		for _, format := range []string{"text", "json"} {
			code, out, errOut := minosctl("whoami", "--hub-url", url, "--hub-ca-file", ca, "--token-file", good, "--output", format)
			if code != 0 || !strings.Contains(out, "tk-1") {
				t.Fatalf("%s: exit %d, stdout %q, stderr %q", format, code, out, errOut)
			}
			for _, r := range out {
				if (r < 0x20 && r != '\n') || (r >= 0x7f && r < 0xa0) {
					t.Errorf("%s: the output holds the control character %U: %q", format, r, out)
				}
			}
		}
	})

	t.Run("an error line holds no control character", func(t *testing.T) {
		bad := filepath.Join(t.TempDir(), "ca\x1b[2J.pem")
		code, _, errOut := minosctl("whoami", "--hub-url", "https://hub.example.test", "--hub-ca-file", bad, "--token-file", good)
		if code != 1 || strings.ContainsRune(errOut, 0x1b) || !strings.Contains(errOut, "cannot read the CA file") {
			t.Errorf("exit %d, stderr %q", code, errOut)
		}
	})

	t.Run("a redirect is not followed", func(t *testing.T) {
		var followed atomic.Bool
		other, _ := fakeHub(t, func(http.ResponseWriter, *http.Request) { followed.Store(true) })
		url, ca := fakeHub(t, func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, other+"/api/v1alpha1/me", http.StatusFound)
		})
		code, out, errOut := minosctl("whoami", "--hub-url", url, "--hub-ca-file", ca, "--token-file", good)
		if code != 1 || out != "" || !strings.Contains(errOut, "answered 302") || followed.Load() {
			t.Errorf("exit %d, stdout %q, stderr %q, followed %v", code, out, errOut, followed.Load())
		}
	})

	t.Run("an answer over the limit is not read", func(t *testing.T) {
		url, ca := fakeHub(t, func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"kind":"user","userId":"`+strings.Repeat("u", maxAnswer)+`"}`)
		})
		code, out, errOut := minosctl("whoami", "--hub-url", url, "--hub-ca-file", ca, "--token-file", good)
		if code != 1 || out != "" || !strings.Contains(errOut, "longer than") {
			t.Errorf("exit %d, stdout %q, stderr %.200q", code, out, errOut)
		}
	})

	t.Run("a token file over the limit", func(t *testing.T) {
		code, _, errOut := minosctl("whoami", "--hub-url", "https://hub.example.test", "--token-file", tokenFile(t, strings.Repeat("A", maxTokenFile), 0o600))
		if code != 1 || !strings.Contains(errOut, "does not hold one token") {
			t.Errorf("exit %d, stderr %q", code, errOut)
		}
		// The limit itself is accepted: it fails later, at a hub that is not there.
		_, _, errOut = minosctl("whoami", "--hub-url", "https://127.0.0.1:1", "--token-file", tokenFile(t, strings.Repeat("A", maxTokenFile-1), 0o600))
		if strings.Contains(errOut, "does not hold one token") {
			t.Errorf("a token of %d bytes and a line end is refused: %q", maxTokenFile-1, errOut)
		}
	})

	t.Run("a FIFO is not opened", func(t *testing.T) {
		fifo := filepath.Join(t.TempDir(), "token")
		if err := syscall.Mkfifo(fifo, 0o600); err != nil {
			t.Skip("no FIFO here:", err)
		}
		done := make(chan string, 1)
		go func() {
			_, _, errOut := minosctl("whoami", "--hub-url", "https://hub.example.test", "--token-file", fifo)
			done <- errOut
		}()
		select {
		case errOut := <-done:
			if !strings.Contains(errOut, "not a regular file") {
				t.Errorf("stderr %q", errOut)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("minosctl whoami waits on a FIFO named as the token file")
		}
	})
}
