package auth

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"html/template"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/audit"
	"github.com/minosfleet/minosd/internal/store"
)

// The browser leg of `minosctl login` (RFC 8252, a native app with a
// loopback redirect; RFC 7636, PKCE with S256).
//
// minosctl listens on 127.0.0.1 at a port of its choice and sends the browser
// to CLILoginPath with the port, the S256 challenge of a verifier it keeps and
// a state of its own. The hub runs its usual sign-in at the identity provider;
// the provider's tokens stay in the hub. At the callback the hub records the
// sign-in, starts no browser session, and makes a one-time code bound to the
// person, the challenge and the port. It shows a page that names who signed
// in, with one link to http://127.0.0.1:<port>/callback carrying the code and
// minosctl's state: the code reaches the loopback only when the person clicks
// it, so a link to CLILoginPath sent by someone else cannot deliver a code to
// a listener on the person's machine without the person seeing it. minosctl
// then exchanges the code and the verifier through the API
// (exchangeLoginCode) for a token of the kind login.
//
// The address the browser is sent to is built here from the port alone:
// http, the literal 127.0.0.1, the port, the fixed path. No host, scheme or
// path from the request ever reaches it. One address, so that minosctl and
// the hub never disagree about IPv4 or IPv6.
const CLILoginPath = "/auth/cli"

const (
	// cliCodeTime is how long a code waits for its exchange, from the
	// moment its page is shown: time to read the page and click.
	cliCodeTime = 2 * time.Minute
	// cliCodePrefix marks a code, so that a code in a log or a paste is
	// recognised for what it is.
	cliCodePrefix = "minosd_logincode_"
	// CLICallbackPath is the path of minosctl's loopback listener.
	CLICallbackPath = "/callback"
	// LoginTokenDescription is the description of every token of the kind
	// login. It is fixed: nothing a caller without a credential sends is
	// stored.
	LoginTokenDescription = "minosctl login"
	// The bounds of the port minosctl may name: no privileged port.
	minCLIPort = 1024
	maxCLIPort = 65535
)

// maxCLICodes bounds the codes waiting at once. Each person has one at most,
// so this many people would have to sign in within cliCodeTime to reach it.
// A variable for tests.
var maxCLICodes = 1000

// cliRequest is what minosctl asked for, kept in the sign-in cookie between
// the start and the callback, and with the code afterwards.
type cliRequest struct {
	Port      int    `json:"p"`
	Challenge string `json:"c"`
	State     string `json:"t"`
}

// parseCLIRequest reads the query of CLILoginPath. Each parameter must be
// there exactly once. The challenge is S256 only (RFC 7636 4.2): the base64url
// form, without padding, of 32 bytes. The state is minosctl's own, 22 to 128
// characters of the base64url alphabet.
func parseCLIRequest(q url.Values) (cliRequest, string) {
	one := func(name string) (string, bool) {
		v, ok := q[name]
		if !ok || len(v) != 1 {
			return "", false
		}
		return v[0], true
	}
	port, ok := one("port")
	if !ok || port == "" || len(port) > 5 || strings.TrimLeft(port, "0123456789") != "" || port[0] == '0' {
		return cliRequest{}, "the port is not a number from 1024 to 65535"
	}
	n, err := strconv.Atoi(port)
	if err != nil || n < minCLIPort || n > maxCLIPort {
		return cliRequest{}, "the port is not a number from 1024 to 65535"
	}
	if m, ok := one("code_challenge_method"); !ok || m != "S256" {
		return cliRequest{}, "the challenge method is not S256"
	}
	ch, ok := one("code_challenge")
	if b, err := base64.RawURLEncoding.Strict().DecodeString(ch); !ok || err != nil || len(b) != sha256.Size || len(ch) != 43 {
		return cliRequest{}, "the challenge is not an S256 challenge"
	}
	st, ok := one("state")
	if !ok || len(st) < 22 || len(st) > 128 || strings.IndexFunc(st, notBase64URL) >= 0 {
		return cliRequest{}, "the state is not 22 to 128 characters of A-Z, a-z, 0-9, - and _"
	}
	return cliRequest{Port: n, Challenge: ch, State: st}, ""
}

func notBase64URL(r rune) bool {
	return !(r >= 'A' && r <= 'Z' || r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-' || r == '_')
}

// loopbackURL is where the person's click sends the code: built from the port
// alone.
func loopbackURL(req cliRequest, code string) string {
	u := url.URL{Scheme: "http", Host: "127.0.0.1:" + strconv.Itoa(req.Port), Path: CLICallbackPath}
	u.RawQuery = url.Values{"code": {code}, "state": {req.State}}.Encode()
	return u.String()
}

// cliLogin starts the browser leg of `minosctl login`.
func (s *SignIn) cliLogin(w http.ResponseWriter, r *http.Request) {
	noStore(w)
	req, why := parseCLIRequest(r.URL.Query())
	if why != "" {
		s.svc.log.InfoContext(r.Context(), "minosctl sign-in refused: "+why)
		writeProblem(w, r, http.StatusBadRequest, "the sign-in request of minosctl is not valid; run minosctl login again")
		return
	}
	s.begin(w, r, pending{CLI: &req})
}

// cliCodes holds the codes waiting for their exchange, in this process's
// memory only, under the hash of their value: never in the store, never
// listed, never in an answer but the one page and its link. A person has one
// code at most: a new sign-in for minosctl replaces their older code, so
// that nobody can fill the slots alone.
type cliCodes struct {
	mu     sync.Mutex
	m      map[string]cliCode
	byUser map[string]string // user id to the hash of their code
}

type cliCode struct {
	userID string
	req    cliRequest
	until  time.Time
}

// put makes a code for userID and req. It returns "" when maxCLICodes are
// waiting already.
func (c *cliCodes) put(userID string, req cliRequest, now time.Time) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	for h, e := range c.m {
		if !now.Before(e.until) {
			c.forget(h, e)
		}
	}
	if old, ok := c.byUser[userID]; ok {
		c.forget(old, c.m[old])
	}
	if len(c.m) >= maxCLICodes {
		return ""
	}
	value, hash := NewSecret(cliCodePrefix)
	c.m[hash] = cliCode{userID: userID, req: req, until: now.Add(cliCodeTime)}
	c.byUser[userID] = hash
	return value
}

// waiting reports whether a code of the user waits for its exchange at now.
func (c *cliCodes) waiting(userID string, now time.Time) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	h, ok := c.byUser[userID]
	return ok && now.Before(c.m[h].until)
}

// take returns the code's entry and forgets it, whatever is done with it
// afterwards: a code is tried once.
func (c *cliCodes) take(value string, now time.Time) (cliCode, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	h := HashSecret(value)
	e, ok := c.m[h]
	if ok {
		c.forget(h, e)
	}
	if !ok || !now.Before(e.until) {
		return cliCode{}, false
	}
	return e, true
}

// forget removes the code under hash h, whose entry is e. The caller holds
// the lock.
func (c *cliCodes) forget(h string, e cliCode) {
	delete(c.m, h)
	if c.byUser[e.userID] == h {
		delete(c.byUser, e.userID)
	}
}

// ErrLoginCodeRefused is the one error for a code that does not work: unknown,
// used, expired, for another port, with a verifier that does not match, or of
// a person who is disabled or gone. Why is logged, never returned.
var ErrLoginCodeRefused = errors.New("auth: the login code is not valid")

// LoginCodeRefusedDetail is the one detail of the hub's refusal of a code. A
// body the contract refuses is answered by the validator before, and leaves
// the code waiting.
const LoginCodeRefusedDetail = "the login code is not valid: it is unknown, used, expired, or not for this verifier and port; run minosctl login again"

// ExchangeLoginCode turns a code of the browser leg into a token of the kind
// login for the person who signed in. The code is used up by this call
// whatever its outcome. The token lasts as long as a browser session at most
// (Config.SessionLifetime). It returns the token's secret value, which exists
// nowhere else, and its row.
func (s *SignIn) ExchangeLoginCode(ctx context.Context, code, verifier string, port int) (secret string, row store.Token, err error) {
	refuse := func(why string) (string, store.Token, error) {
		s.svc.log.InfoContext(ctx, "login code refused", "reason", why)
		if s.svc.OnRefused != nil {
			s.svc.OnRefused("login code")
		}
		return "", store.Token{}, ErrLoginCodeRefused
	}
	if !wellFormed(code, cliCodePrefix) {
		return refuse("not the form of a login code")
	}
	now := s.svc.now()
	e, ok := s.codes.take(code, now)
	if !ok {
		return refuse("unknown, used or expired login code")
	}
	if port != e.req.Port {
		return refuse("the login code was issued for another port")
	}
	if len(verifier) < 43 || len(verifier) > 128 {
		return refuse("the verifier is not 43 to 128 characters")
	}
	sum := sha256.Sum256([]byte(verifier))
	if subtle.ConstantTimeCompare([]byte(base64.RawURLEncoding.EncodeToString(sum[:])), []byte(e.req.Challenge)) != 1 {
		return refuse("the verifier does not match the challenge of the login code")
	}

	now = now.Truncate(time.Microsecond)
	value, hash := NewSecret(TokenPrefix)
	row = store.Token{Kind: store.TokenKindLogin, ID: "tk-" + randomHex(16), SecretHash: hash, Description: LoginTokenDescription,
		Role: Admin.String(), Scope: "fleet", ClusterIds: "[]", ExpiresAt: store.Micros(now.Add(s.svc.cfg.SessionLifetime)),
		CreatedAt: store.Micros(now), CreatedBy: e.userID}
	why := ""
	err = s.svc.store.Write(ctx, func(q store.Queries) error {
		why = ""
		u, err := q.GetUser(ctx, e.userID)
		switch {
		case errors.Is(err, store.ErrNotFound):
			why = "the user of the login code is gone"
			return nil
		case err != nil:
			return err
		case u.Disabled:
			why = "the user of the login code is disabled"
			return nil
		}
		return q.InsertToken(ctx, row)
	})
	if err != nil {
		return "", store.Token{}, err
	}
	if why != "" {
		return refuse(why)
	}
	src, ua := RequestClient(ctx)
	if err := s.audit.Record(ctx, audit.Entry{ActorKind: audit.ActorUser, ActorID: row.CreatedBy, Action: "exchangeLoginCode", ResourceType: "tokens",
		ResourceID: row.ID, Outcome: audit.OutcomeSuccess, Status: http.StatusOK, SourceAddress: src, UserAgent: ua, RequestID: requestID(ctx)}); err != nil {
		// A token that leaves no trail is not issued.
		_ = s.svc.store.Write(ctx, func(q store.Queries) error { _, err := q.DeleteToken(ctx, row.ID); return err })
		return "", store.Token{}, err
	}
	s.events.Publish(server.ResourceKindToken, row.ID, server.Created, "")
	return value, row, nil
}

// requestClientKey is under which the hub puts the source address and the
// User-Agent of a request into its context, for audit entries made outside
// the API's generic audit.
type requestClientKey struct{}

type requestClient struct{ source, userAgent string }

// WithRequestClient returns a context that carries the source address of the
// request, as proxies reads it (ClientAddress), and its User-Agent.
func WithRequestClient(ctx context.Context, r *http.Request, proxies TrustedProxies) context.Context {
	return context.WithValue(ctx, requestClientKey{}, requestClient{source: proxies.ClientAddress(r), userAgent: r.UserAgent()})
}

// RequestClient returns what WithRequestClient put into ctx.
func RequestClient(ctx context.Context) (source, userAgent string) {
	c, _ := ctx.Value(requestClientKey{}).(requestClient)
	return c.source, c.userAgent
}

var cliPage = template.Must(template.New("cli").Parse(`<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<meta name="color-scheme" content="light dark">
<title>Sign in minosctl · minosd</title>
</head>
<body>
<main>
<h1>Sign in minosctl</h1>
<p>You signed in as <strong>{{.Who}}</strong>. A <code>minosctl login</code> on this computer, listening on port {{.Port}}, asks for a token that acts as you.</p>
<p>Continue only if you started <code>minosctl login</code> just now. Otherwise close this page: nothing is issued.</p>
<p><a href="{{.Link}}">Continue to minosctl</a></p>
<p>The link works once, within two minutes.</p>
</main>
</body>
</html>
`))

// showCLIPage answers the callback of a minosctl sign-in: the page with the
// one link that carries the code to the loopback listener.
func (s *SignIn) showCLIPage(w http.ResponseWriter, who string, req cliRequest, code string) {
	h := w.Header()
	h.Set("Content-Type", "text/html; charset=utf-8")
	h.Set("Content-Security-Policy", pagePolicy)
	h.Set("Cache-Control", "no-store")
	h.Set("Referrer-Policy", "no-referrer")
	w.WriteHeader(http.StatusOK)
	// html/template takes an http URL in an href as it is, escaped for the
	// attribute.
	_ = cliPage.Execute(w, struct {
		Who, Link string
		Port      int
	}{who, loopbackURL(req, code), req.Port})
}
