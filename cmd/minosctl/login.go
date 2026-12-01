package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/minosfleet/minosd/internal/api/client"
)

const loginAbout = `minosctl login signs you in to a hub through your browser and saves a
token of the hub that acts as you.

It listens on 127.0.0.1 at a free port and opens the browser at the hub's
sign-in (it also prints the address: open it in a browser on this computer
when none opens). After you sign in at your identity provider, the hub shows
who signed in and a link back to minosctl; follow it only if you started
this login. minosctl then exchanges the one-time code of that link, with a
secret it never sent (PKCE), for the token. Your identity provider's own
tokens stay in the hub.

The token ends at the hub's session lifetime (12 hours unless the hub says
otherwise), however much it is used or not; it stops at once when you are disabled or removed. It
is saved with mode 0600 in a directory of mode 0700: MINOSCTL_CONFIG_DIR, or
"minosctl" in your configuration directory (~/.config on Linux,
~/Library/Application Support on macOS), in one file together with the
hub's address. Other commands use it when they are given no --token-file,
and only with this hub. A new login tries to revoke the token of the
previous one on the same hub (a person with no role binding cannot, and
the old token runs to its end). Not supported on Windows.

Exit codes: 0 signed in; 1 failed or refused; 2 wrong usage.

Usage:
  minosctl login --hub-url https://HOST[:PORT] [--hub-ca-file FILE] [--no-browser]`

// loginTimeout bounds the wait for the browser.
const loginTimeout = 5 * time.Minute

// openBrowser opens u in the user's browser; tests replace it. u is always
// an https address checked by hubBase, passed as one argument and never
// through a shell.
var openBrowser = func(u string) error {
	cmd := exec.Command("xdg-open", u)
	if runtime.GOOS == "darwin" {
		cmd = exec.Command("open", u)
	}
	// The browser opener inherits nothing that may carry a join token.
	cmd.Env = withoutJoinToken(os.Environ())
	if err := cmd.Start(); err != nil {
		return err
	}
	go func() { _ = cmd.Wait() }()
	return nil
}

func runLogin(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := newFlagSet("login", loginAbout, stderr)
	var hubURL, caFile string
	var noBrowser bool
	fs.StringVar(&hubURL, "hub-url", "", "the hub's `address`: https://host[:port]")
	fs.StringVar(&caFile, "hub-ca-file", "", "`file` with the CA certificate (PEM) to trust for the hub instead of the system's; saved with the login")
	fs.BoolVar(&noBrowser, "no-browser", false, "only print the address to open, for a browser on this computer")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	fail := commandFail("login", stderr)
	if runtime.GOOS == "windows" {
		// Its check that only the owner can read the saved token relies
		// on Unix file modes.
		return fail(1, errors.New("minosctl login is not supported on Windows"))
	}
	if fs.NArg() != 0 {
		return fail(2, fmt.Errorf("unexpected argument %q", fs.Arg(0)))
	}
	base, err := hubBase(hubURL)
	if err != nil {
		return fail(2, err)
	}
	if caFile != "" {
		if caFile, err = filepath.Abs(caFile); err != nil {
			return fail(2, errors.New("--hub-ca-file cannot be made an absolute path"))
		}
	}
	httpClient, err := hubHTTPClient(caFile)
	if err != nil {
		return fail(1, err)
	}
	dir, err := configDir()
	if err != nil {
		return fail(1, err)
	}
	if err := privateDir(dir, true); err != nil {
		return fail(1, err)
	}

	ctx, cancel := context.WithTimeout(ctx, loginTimeout)
	defer cancel()
	code, port, verifier, err := browserLeg(ctx, base, noBrowser, stderr)
	if err != nil {
		return fail(1, err)
	}

	c, err := client.NewClientWithResponses(base, client.WithHTTPClient(httpClient),
		client.WithRequestEditorFn(func(_ context.Context, r *http.Request) error {
			r.Header.Set("User-Agent", "minosctl/"+version)
			return nil
		}))
	if err != nil {
		return fail(1, errors.New("cannot make a client of the hub"))
	}
	resp, err := c.ExchangeLoginCodeWithResponse(ctx, client.LoginCodeExchange{Code: code, CodeVerifier: verifier, Port: int32(port)})
	if err != nil {
		return fail(1, fmt.Errorf("could not reach the hub at %s: %v", base, unwrapURLError(err)))
	}
	if resp.StatusCode() != http.StatusOK || resp.JSON200 == nil || !strings.HasPrefix(resp.JSON200.Secret, "minosd_token_") {
		return fail(1, fmt.Errorf("the hub did not issue the token: it answered %d%s", resp.StatusCode(), problemDetail(resp.Body)))
	}
	issued := resp.JSON200

	// The previous login's token is revoked only on the hub that issued
	// it: it is never sent to another.
	previous, hadPrevious, _ := readSavedLogin()
	var previousToken string
	if hadPrevious && previous.HubURL == base {
		previousToken = previous.Token
	}
	saved, _ := json.MarshalIndent(savedLogin{HubURL: base, HubCAFile: caFile, TokenID: issued.Id, ExpiresAt: issued.ExpiresAt, Token: issued.Secret}, "", "  ")
	if err := writePrivate(filepath.Join(dir, savedLoginName), append(saved, '\n')); err != nil {
		return fail(1, fmt.Errorf("%v; the token issued (%s) is lost: revoke it in the console", err, issued.Id))
	}
	// The token file of an older minosctl is of no use any more.
	_ = os.Remove(filepath.Join(dir, "token"))
	fmt.Fprintf(stdout, "Signed in to %s. Token %s, valid until %s, saved in %s.\n", base, issued.Id, issued.ExpiresAt.UTC().Format(time.RFC3339), dir)

	// The previous login's token on this hub is of no use any more.
	if previousToken != "" && previous.TokenID != "" && previous.TokenID != issued.Id {
		revoke, err := client.NewClientWithResponses(base, client.WithHTTPClient(httpClient),
			client.WithRequestEditorFn(func(_ context.Context, r *http.Request) error {
				r.Header.Set("Authorization", "Bearer "+previousToken)
				r.Header.Set("User-Agent", "minosctl/"+version)
				return nil
			}))
		if err == nil {
			if d, err := revoke.DeleteTokenWithResponse(ctx, previous.TokenID); err == nil &&
				(d.StatusCode() == http.StatusNoContent || d.StatusCode() == http.StatusNotFound || d.StatusCode() == http.StatusUnauthorized) {
				return 0
			}
		}
		fmt.Fprintf(stderr, "minosctl login: the token of the previous login (%s) could not be revoked; it ends by itself at %s\n",
			previous.TokenID, previous.ExpiresAt.UTC().Format(time.RFC3339))
	}
	return 0
}

// randomURLString returns n random bytes in base64url without padding.
func randomURLString(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic("minosctl: no randomness: " + err.Error())
	}
	return base64.RawURLEncoding.EncodeToString(b)
}

// browserLeg listens on 127.0.0.1, sends the browser to the hub's sign-in
// for minosctl, and waits for the one request that brings back the code
// with this run's state. It returns the code, the port and the PKCE
// verifier, which never left this process.
func browserLeg(ctx context.Context, base string, noBrowser bool, stderr io.Writer) (code string, port int, verifier string, err error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return "", 0, "", fmt.Errorf("cannot listen on 127.0.0.1: %v", err)
	}
	port = ln.Addr().(*net.TCPAddr).Port
	host := "127.0.0.1:" + strconv.Itoa(port)

	// RFC 7636: a verifier of 32 random bytes (43 characters), and its
	// S256 challenge. The state ties the answer to this run.
	verifier = randomURLString(32)
	sum := sha256.Sum256([]byte(verifier))
	state := randomURLString(32)
	q := url.Values{"port": {strconv.Itoa(port)}, "code_challenge": {base64.RawURLEncoding.EncodeToString(sum[:])},
		"code_challenge_method": {"S256"}, "state": {state}}
	start := base + "/auth/cli?" + q.Encode()

	got := make(chan string, 1)
	mux := http.NewServeMux()
	mux.HandleFunc("/callback", func(w http.ResponseWriter, r *http.Request) {
		// Only a request to this listener by its own address: a page of
		// another site that a DNS name rebinds to 127.0.0.1 names its own
		// host.
		if r.Method != http.MethodGet || r.Host != host {
			loopbackPage(w, http.StatusBadRequest, "This is not the sign-in minosctl is waiting for.")
			return
		}
		rq := r.URL.Query()
		c := rq.Get("code")
		if len(rq["state"]) != 1 || subtle.ConstantTimeCompare([]byte(rq.Get("state")), []byte(state)) != 1 ||
			len(rq["code"]) != 1 || !strings.HasPrefix(c, "minosd_logincode_") || len(c) > 128 {
			fmt.Fprintln(stderr, "minosctl login: a request came back that is not of this sign-in; still waiting")
			loopbackPage(w, http.StatusBadRequest, "This is not the sign-in minosctl is waiting for.")
			return
		}
		select {
		case got <- c:
			// The code and the state leave the address bar and the
			// browser's history entry: the browser is sent on to a bare
			// path.
			w.Header().Set("Cache-Control", "no-store")
			w.Header().Set("Referrer-Policy", "no-referrer")
			http.Redirect(w, r, loopbackDonePath, http.StatusSeeOther)
		default:
			loopbackPage(w, http.StatusConflict, "minosctl already has a sign-in.")
		}
	})
	shown := make(chan struct{})
	var once sync.Once
	mux.HandleFunc("GET "+loopbackDonePath, func(w http.ResponseWriter, r *http.Request) {
		loopbackPage(w, http.StatusOK, "minosctl has the sign-in; the terminal says how it ended. You can close this tab.")
		once.Do(func() { close(shown) })
	})
	srv := &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = srv.Serve(ln) }()
	// The port is open only while the sign-in waits (RFC 8252, 8.3).
	defer func() {
		if code != "" {
			// Long enough for the browser to follow to the bare path.
			select {
			case <-shown:
			case <-time.After(3 * time.Second):
			}
		}
		shut, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = srv.Shutdown(shut)
	}()

	fmt.Fprintf(stderr, "Sign in to the hub in a browser on this computer:\n  %s\n", start)
	if !noBrowser {
		if err := openBrowser(start); err != nil {
			fmt.Fprintln(stderr, "No browser could be opened; open the address above yourself.")
		}
	}
	select {
	case code = <-got:
		return code, port, verifier, nil
	case <-ctx.Done():
		return "", 0, "", errors.New("no sign-in came back in time; run minosctl login again")
	}
}

// loopbackDonePath is where the browser is sent once minosctl has the code.
const loopbackDonePath = "/done"

// loopbackPage answers the browser on the loopback address.
func loopbackPage(w http.ResponseWriter, status int, text string) {
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Content-Security-Policy", "default-src 'none'; base-uri 'none'; form-action 'none'; frame-ancestors 'none'")
	h.Set("Cache-Control", "no-store")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(status)
	fmt.Fprintf(w, "<!doctype html>\n<html lang=\"en\"><head><meta charset=\"utf-8\"><title>minosctl</title></head><body><p>%s</p></body></html>\n", text)
}
