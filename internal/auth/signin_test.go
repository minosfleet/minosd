package auth_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"

	"github.com/minosfleet/minosd/internal/auth"
	"github.com/minosfleet/minosd/internal/hub"
	"github.com/minosfleet/minosd/internal/obs"
	"github.com/minosfleet/minosd/internal/store"
	"github.com/minosfleet/minosd/internal/store/sqlite"
)

// The sign-in is tested against an identity provider that runs in the test:
// an HTTPS server with discovery, keys, an authorization endpoint and a
// token endpoint that checks PKCE and the client secret. Nothing leaves the
// machine.

const (
	publicURL    = "https://minosd.example.test"
	clientID     = "minosd-test"
	clientSecret = "client-secret-known-only-to-the-test-6f1d"
	bootstrap    = "the-first-admin"
)

// idp is the identity provider of the tests.
type idp struct {
	t   *testing.T
	srv *httptest.Server

	mu sync.Mutex
	// key signs the ID tokens and is published as keyID, one of keys, at
	// the jwks_uri, which answers wrongly as keysWrong says. algs are the
	// signing algorithms the discovery document lists.
	key       any
	keyID     string
	keysWrong string
	algs      []string
	// who signs in next: the claims of the ID token besides the standard
	// ones.
	subject string
	extra   map[string]any
	// what the provider does wrong next, when a test wants it to.
	wrong string
	// grants are the authorization codes given out and not yet used.
	grants map[string]grant
	// issued holds every ID token and access token given out, so that a
	// test can look for them where they must not be.
	issued []string
	down   bool
	// slow is how long the discovery document takes to be answered, and
	// discovered counts the requests for it.
	slow       time.Duration
	discovered int
	// endSession, when set, is the end_session_endpoint the discovery
	// document advertises.
	endSession string
	// offline makes the discovery document list offline_access;
	// scopes holds the scope of every authorization request.
	offline bool
	scopes  []string
	// refreshes are the refresh tokens given out and not yet used, with
	// the subject each stands for; refreshWrong is what the provider does
	// wrong at the next refreshes; refreshed counts refresh requests.
	refreshes    map[string]string
	refreshWrong string
	refreshed    int
	// onRefresh, when set, runs before a refresh is answered.
	onRefresh func()
	release   chan struct{}
	// revoked holds the tokens sent to the revocation endpoint;
	// revokeTo, when set, is where that endpoint redirects with 307.
	revoked  []string
	revokeTo string
	// tokenTo, when set, is where the token endpoint redirects with 307.
	tokenTo string
}

type grant struct{ challenge, nonce, subject string }

func newIDP(t *testing.T) *idp {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	p := &idp{t: t, key: key, keyID: "k1", algs: []string{"RS256"}, grants: map[string]grant{}, subject: "alice", refreshes: map[string]string{}, release: make(chan struct{})}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /.well-known/openid-configuration", func(w http.ResponseWriter, _ *http.Request) {
		p.mu.Lock()
		p.discovered++
		slow := p.slow
		p.mu.Unlock()
		time.Sleep(slow)
		if p.isDown() {
			http.Error(w, "down", http.StatusBadGateway)
			return
		}
		doc := map[string]any{
			"issuer": p.srv.URL, "authorization_endpoint": p.srv.URL + "/authorize", "token_endpoint": p.srv.URL + "/token",
			"jwks_uri": p.srv.URL + "/keys",
		}
		p.mu.Lock()
		doc["id_token_signing_alg_values_supported"] = p.algs
		if p.endSession != "" {
			doc["end_session_endpoint"] = p.endSession
		}
		if p.offline {
			doc["scopes_supported"] = []string{"openid", "profile", "email", "groups", "offline_access"}
			doc["revocation_endpoint"] = p.srv.URL + "/revoke"
		}
		p.mu.Unlock()
		_ = json.NewEncoder(w).Encode(doc)
	})
	mux.HandleFunc("GET /keys", p.serveKeys)
	mux.HandleFunc("GET /authorize", p.authorize)
	mux.HandleFunc("POST /token", p.token)
	mux.HandleFunc("POST /revoke", func(w http.ResponseWriter, r *http.Request) {
		p.mu.Lock()
		to := p.revokeTo
		p.mu.Unlock()
		if to != "" {
			http.Redirect(w, r, to, http.StatusTemporaryRedirect)
			return
		}
		id, secret, _ := r.BasicAuth()
		if r.ParseForm() != nil || id != clientID || secret != clientSecret || r.PostForm.Get("token_type_hint") != "refresh_token" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		p.mu.Lock()
		p.revoked = append(p.revoked, r.PostForm.Get("token"))
		delete(p.refreshes, r.PostForm.Get("token"))
		p.mu.Unlock()
	})
	p.srv = httptest.NewTLSServer(mux)
	t.Cleanup(p.srv.Close)
	t.Cleanup(func() { close(p.release) }) // before Close: a hanging refresh ends
	return p
}

// serveKeys answers the key set: the public half of p.key, or p.key itself
// when it is a shared secret, which no provider should publish.
func (p *idp) serveKeys(w http.ResponseWriter, _ *http.Request) {
	p.mu.Lock()
	jwk, wrong := jose.JSONWebKey{Key: p.key, KeyID: p.keyID, Use: "sig"}, p.keysWrong
	p.mu.Unlock()
	switch wrong {
	case "unavailable":
		http.Error(w, "the provider's own words, never logged", http.StatusServiceUnavailable)
		return
	case "no answer":
		panic(http.ErrAbortHandler) // the connection is closed
	case "not a key set":
		_, _ = w.Write([]byte("<html>the provider's own words, never logged</html>"))
		return
	case "a broken key":
		_, _ = w.Write([]byte(`{"keys":[{"kty":"RSA","kid":"k2","n":"!","e":"AQAB"}]}`))
		return
	}
	if k, ok := jwk.Key.(*rsa.PrivateKey); ok {
		jwk.Key = &k.PublicKey
	}
	_ = json.NewEncoder(w).Encode(jose.JSONWebKeySet{Keys: []jose.JSONWebKey{jwk}})
}

// rotate gives the provider a new signing key, as keyID "k2".
func (p *idp) rotate() {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		p.t.Fatal(err)
	}
	p.set(func(p *idp) { p.key, p.keyID = key, "k2" })
}

func (p *idp) isDown() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.down
}

func (p *idp) set(fn func(p *idp)) {
	p.mu.Lock()
	defer p.mu.Unlock()
	fn(p)
}

// authorize is the page a person signs in on: here it signs p.subject in at
// once and sends the browser back with a code.
func (p *idp) authorize(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	for name, want := range map[string]string{"response_type": "code", "client_id": clientID, "redirect_uri": publicURL + auth.CallbackPath, "code_challenge_method": "S256"} {
		if q.Get(name) != want {
			p.t.Errorf("authorization request: %s is %q, want %q", name, q.Get(name), want)
		}
	}
	if !strings.Contains(" "+q.Get("scope")+" ", " openid ") || q.Get("state") == "" || q.Get("nonce") == "" || len(q.Get("code_challenge")) != 43 {
		p.t.Errorf("authorization request lacks openid, state, nonce or a PKCE challenge: scope %q, %s, code_challenge of %d characters", q.Get("scope"), redacted(r.URL.String()), len(q.Get("code_challenge")))
	}
	if strings.Contains(r.URL.RawQuery, clientSecret) || q.Get("client_secret") != "" {
		p.t.Error("the client secret is in the authorization request, which passes through the browser")
	}
	p.mu.Lock()
	p.scopes = append(p.scopes, q.Get("scope"))
	code := "code-" + randomText()
	p.grants[code] = grant{challenge: q.Get("code_challenge"), nonce: q.Get("nonce"), subject: p.subject}
	wrong := p.wrong
	p.mu.Unlock()
	back := url.Values{"code": {code}, "state": {q.Get("state")}}
	if wrong == "error" {
		back = url.Values{"error": {"access_denied"}, "error_description": {"the person said no"}, "state": {q.Get("state")}}
	}
	http.Redirect(w, r, q.Get("redirect_uri")+"?"+back.Encode(), http.StatusFound)
}

func (p *idp) token(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return
	}
	p.mu.Lock()
	to := p.tokenTo
	p.mu.Unlock()
	if to != "" {
		http.Redirect(w, r, to, http.StatusTemporaryRedirect)
		return
	}
	id, secret, basic := r.BasicAuth()
	if !basic {
		id, secret = r.PostForm.Get("client_id"), r.PostForm.Get("client_secret")
	}
	if r.PostForm.Get("grant_type") == "refresh_token" {
		p.refresh(w, r, id, secret)
		return
	}
	p.mu.Lock()
	g, ok := p.grants[r.PostForm.Get("code")]
	delete(p.grants, r.PostForm.Get("code")) // a code is used once
	wrong, extra := p.wrong, p.extra
	p.mu.Unlock()
	sum := sha256.Sum256([]byte(r.PostForm.Get("code_verifier")))
	if !ok || id != clientID || secret != clientSecret || r.PostForm.Get("grant_type") != "authorization_code" ||
		r.PostForm.Get("redirect_uri") != publicURL+auth.CallbackPath || base64.RawURLEncoding.EncodeToString(sum[:]) != g.challenge {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":"invalid_grant","error_description":"code, client or verifier refused"}`))
		return
	}
	now := time.Now()
	claims := map[string]any{"iss": p.srv.URL, "aud": clientID, "sub": g.subject, "nonce": g.nonce, "iat": now.Unix(), "exp": now.Add(5 * time.Minute).Unix()}
	for k, v := range extra {
		claims[k] = v
	}
	p.answer(w, claims, wrong, g.subject)
}

// answer signs an ID token with claims, breaks it as wrong says, and sends
// the token response with a new refresh token for subject.
func (p *idp) answer(w http.ResponseWriter, claims map[string]any, wrong, subject string) {
	now := time.Now()
	p.mu.Lock()
	key, keyID := p.key, p.keyID
	p.mu.Unlock()
	alg := jose.RS256
	if _, shared := key.([]byte); shared {
		alg = jose.HS256
	}
	switch wrong {
	case "nonce":
		claims["nonce"] = "another-nonce"
	case "no nonce":
		delete(claims, "nonce")
	case "audience":
		claims["aud"] = "another-client"
	case "expired":
		claims["exp"] = now.Add(-time.Minute).Unix()
	case "issuer":
		claims["iss"] = "https://another-issuer.example.test"
	case "no subject":
		claims["sub"] = ""
	case "signature":
		other, err := rsa.GenerateKey(rand.Reader, 2048)
		if err != nil {
			p.t.Fatal(err)
		}
		key = other
	}
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: alg, Key: key}, (&jose.SignerOptions{}).WithHeader("kid", keyID))
	if err != nil {
		p.t.Fatal(err)
	}
	payload, _ := json.Marshal(claims)
	jws, err := signer.Sign(payload)
	if err != nil {
		p.t.Fatal(err)
	}
	idToken, _ := jws.CompactSerialize()
	if wrong == "unsigned" {
		header := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"none"}`))
		idToken = header + "." + base64.RawURLEncoding.EncodeToString(payload) + "."
	}
	access, refresh := "access-"+randomText(), "refresh-"+randomText()
	p.mu.Lock()
	p.issued = append(p.issued, idToken, access, refresh)
	p.refreshes[refresh] = subject
	p.mu.Unlock()
	resp := map[string]any{"access_token": access, "refresh_token": refresh, "token_type": "Bearer", "expires_in": 300, "id_token": idToken}
	if wrong == "no id token" {
		delete(resp, "id_token")
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(resp)
}

// refresh answers a refresh request (RFC 6749 6): the refresh token is used
// once and replaced; the new ID token carries the claims p.extra has now.
func (p *idp) refresh(w http.ResponseWriter, r *http.Request, id, secret string) {
	p.mu.Lock()
	p.refreshed++
	subject, ok := p.refreshes[r.PostForm.Get("refresh_token")]
	delete(p.refreshes, r.PostForm.Get("refresh_token"))
	wrong, extra, before := p.refreshWrong, p.extra, p.onRefresh
	p.mu.Unlock()
	if before != nil {
		before()
	}
	if r.PostForm.Get("nonce") != "" || r.PostForm.Get("code") != "" {
		p.t.Error("a refresh request carries a nonce or a code")
	}
	refuse := func(status int, code string) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = fmt.Fprintf(w, `{"error":%q,"error_description":"the provider's own words, never logged"}`, code)
	}
	switch {
	case wrong == "hang":
		select {
		case <-p.release:
		case <-r.Context().Done():
		case <-time.After(30 * time.Second):
		}
		return
	case wrong == "unavailable":
		refuse(http.StatusServiceUnavailable, "temporarily_unavailable")
		return
	case wrong == "invalid_grant" || !ok || id != clientID || secret != clientSecret:
		refuse(http.StatusBadRequest, "invalid_grant")
		return
	}
	now := time.Now()
	claims := map[string]any{"iss": p.srv.URL, "aud": clientID, "sub": subject, "iat": now.Unix(), "exp": now.Add(5 * time.Minute).Unix()}
	for k, v := range extra {
		claims[k] = v
	}
	if wrong == "subject" {
		claims["sub"] = "someone-else"
	}
	p.answer(w, claims, wrong, subject)
}

func randomText() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

// stand is a hub with sign-in at the test's identity provider.
type stand struct {
	t      *testing.T
	idp    *idp
	hub    *httptest.Server
	api    *hub.API
	store  store.Store
	dbPath string
	logs   *syncBuffer
	// browser reaches the hub and the provider and follows no redirect:
	// the test is the browser.
	browser *http.Client
	// opts made the hub; restart makes another from them.
	opts hub.APIOptions
}

// restart replaces the hub with a new one over the same store and provider,
// as after a restart of the process: nothing kept in memory is left.
func (s *stand) restart() {
	s.t.Helper()
	api, err := hub.NewAPI(s.opts)
	if err != nil {
		s.t.Fatal(err)
	}
	s.hub.Close()
	s.hub = httptest.NewServer(api.Handler)
	s.api = api
	s.t.Cleanup(s.hub.Close)
}

type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

func newStand(t *testing.T) *stand {
	t.Helper()
	ctx := context.Background()
	p := newIDP(t)
	dir := t.TempDir()
	secretFile := filepath.Join(dir, "client-secret")
	if err := os.WriteFile(secretFile, []byte(clientSecret+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	st, err := sqlite.Open(ctx, filepath.Join(dir, "minosd.db"))
	if err != nil {
		t.Fatal(err)
	}
	logs := &syncBuffer{}
	log, err := obs.NewLogger(logs, "debug")
	if err != nil {
		t.Fatal(err)
	}
	tracing, _ := obs.NewTracing(ctx, "", "test")
	// The hub's client is a copy: the server hands out one client, and the
	// browser's below follows no redirect, which must not hold for the hub.
	hubClient := *p.srv.Client()
	opts := hub.APIOptions{
		Store: st, Log: log, Metrics: obs.NewMetrics("test"), Tracing: tracing,
		Auth: auth.Config{Issuer: p.srv.URL, BootstrapAdminSubject: bootstrap, SessionLifetime: 2 * time.Hour, SessionIdle: time.Hour, GroupsMaxAge: time.Hour},
		OIDC: auth.OIDCConfig{Issuer: p.srv.URL, ClientID: clientID, ClientSecretFile: secretFile, PublicURL: publicURL,
			Scopes: []string{"profile", "email", "groups"}, HTTPClient: &hubClient, OfflineAccess: true},
	}
	api, err := hub.NewAPI(opts)
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(api.Handler)
	t.Cleanup(func() {
		ts.Close()
		_ = st.Close()
	})
	browser := p.srv.Client()
	browser.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &stand{t: t, idp: p, hub: ts, api: api, store: st, dbPath: filepath.Join(dir, "minosd.db"), logs: logs, browser: browser, opts: opts}
}

// get sends one request as the browser would, with the given cookies.
func (s *stand) do(method, rawURL string, cookies ...*http.Cookie) *http.Response {
	s.t.Helper()
	req, err := http.NewRequest(method, rawURL, nil)
	if err != nil {
		s.t.Fatal(err)
	}
	for _, c := range cookies {
		req.AddCookie(&http.Cookie{Name: c.Name, Value: c.Value})
	}
	resp, err := s.browser.Do(req)
	if err != nil {
		s.t.Fatal(err)
	}
	s.t.Cleanup(func() { _ = resp.Body.Close() })
	return resp
}

func cookieNamed(resp *http.Response, name string) *http.Cookie {
	for _, c := range resp.Cookies() {
		if c.Name == name {
			return c
		}
	}
	return nil
}

// redacted describes an address for a failure message without the values of
// its query: scheme, host and path, and the names of the parameters present.
// A failing test never prints a token or a one-time value, so that a
// regression cannot carry a real one into a CI log.
func redacted(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Sprintf("an address that does not parse (%d bytes)", len(raw))
	}
	names := make([]string, 0, len(u.Query()))
	for name := range u.Query() {
		names = append(names, name)
	}
	sort.Strings(names)
	where := url.URL{Scheme: u.Scheme, Host: u.Host, Path: u.Path}
	return fmt.Sprintf("%q with parameters %v", where.String(), names)
}

// hint says whether a sign-out address carries id_token_hint and, when the
// expected token is known, whether the hint is that token; never its value.
func hint(raw, idToken string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return "id_token_hint unknown: the address does not parse"
	}
	q := u.Query()
	switch {
	case !q.Has("id_token_hint"):
		return "id_token_hint absent"
	case idToken == "":
		return "id_token_hint present"
	default:
		return fmt.Sprintf("id_token_hint present, the session's ID token: %v", q.Get("id_token_hint") == idToken)
	}
}

// flow is one sign-in, step by step.
type flow struct {
	login    *http.Response // the hub's answer to /auth/login
	pending  *http.Cookie   // the sign-in cookie it set
	atIDP    *http.Response // the provider's answer to the authorization request
	back     *url.URL       // where the provider sends the browser
	callback *http.Response // the hub's answer to the callback
	session  *http.Cookie   // the session cookie, when the sign-in succeeded
}

// start runs a sign-in up to the point where the provider sends the browser
// back to the hub.
func (s *stand) start(returnTo string) *flow {
	s.t.Helper()
	f := &flow{}
	f.login = s.do(http.MethodGet, s.hub.URL+auth.LoginPath+"?return_to="+url.QueryEscape(returnTo))
	if f.login.StatusCode != http.StatusSeeOther {
		s.t.Fatalf("login: %d", f.login.StatusCode)
	}
	f.pending = cookieNamed(f.login, "__Host-minosd-signin")
	if f.pending == nil {
		s.t.Fatal("login set no sign-in cookie")
	}
	f.atIDP = s.do(http.MethodGet, f.login.Header.Get("Location"))
	if f.atIDP.StatusCode != http.StatusFound {
		s.t.Fatalf("the provider answered %d", f.atIDP.StatusCode)
	}
	back, err := url.Parse(f.atIDP.Header.Get("Location"))
	if err != nil || !strings.HasPrefix(back.String(), publicURL+auth.CallbackPath+"?") {
		s.t.Fatalf("the provider sends the browser to %s", redacted(f.atIDP.Header.Get("Location")))
	}
	f.back = back
	return f
}

// finish sends the browser to the hub's callback.
func (s *stand) finish(f *flow, cookies ...*http.Cookie) *flow {
	s.t.Helper()
	if cookies == nil {
		cookies = []*http.Cookie{f.pending}
	}
	f.callback = s.do(http.MethodGet, s.hub.URL+auth.CallbackPath+"?"+f.back.RawQuery, cookies...)
	f.session = cookieNamed(f.callback, auth.SessionCookie)
	return f
}

func (s *stand) signIn() *flow {
	s.t.Helper()
	f := s.finish(s.start("/"))
	if f.callback.StatusCode != http.StatusSeeOther || f.session == nil || f.session.Value == "" {
		s.t.Fatalf("sign-in: %d, session cookie %v; log:\n%s", f.callback.StatusCode, f.session, s.logs)
	}
	return f
}

// api calls the API with a session cookie and returns the status.
func (s *stand) api_(method, path string, session *http.Cookie, header ...string) int {
	s.t.Helper()
	req, _ := http.NewRequest(method, s.hub.URL+path, nil)
	if session != nil {
		req.AddCookie(&http.Cookie{Name: session.Name, Value: session.Value})
	}
	for i := 0; i+1 < len(header); i += 2 {
		req.Header.Set(header[i], header[i+1])
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		s.t.Fatal(err)
	}
	_ = resp.Body.Close()
	return resp.StatusCode
}

func (s *stand) userOf(subject string) store.User {
	s.t.Helper()
	var u store.User
	if err := s.store.Read(context.Background(), func(q store.Queries) (err error) {
		u, err = q.GetUserByIdentity(context.Background(), s.idp.srv.URL, subject)
		return err
	}); err != nil {
		s.t.Fatalf("user %s: %v", subject, err)
	}
	return u
}

func (s *stand) auditOf(action string) []store.AuditEvent {
	s.t.Helper()
	var out []store.AuditEvent
	_ = s.store.Read(context.Background(), func(q store.Queries) error {
		all, err := q.ListAuditEvents(context.Background(), store.AuditFromStart(false, 1000))
		for _, e := range all {
			if e.Action == action {
				out = append(out, e)
			}
		}
		return err
	})
	return out
}

func TestSignIn(t *testing.T) {
	s := newStand(t)
	s.idp.set(func(p *idp) {
		p.extra = map[string]any{"email": "alice@example.test", "name": "Alice A.", "groups": []string{"platform", "everyone"}}
	})
	f := s.finish(s.start("/clusters?sort=name"))

	t.Run("the browser is sent to the provider with a state, a nonce and a PKCE challenge", func(t *testing.T) {
		to, err := url.Parse(f.login.Header.Get("Location"))
		if err != nil || !strings.HasPrefix(to.String(), s.idp.srv.URL+"/authorize?") {
			t.Fatalf("login redirects to %s", redacted(f.login.Header.Get("Location")))
		}
		// The provider's handler checks the parameters; here, that the
		// values differ from one sign-in to the next.
		again, _ := url.Parse(s.start("/").login.Header.Get("Location"))
		for _, name := range []string{"state", "nonce", "code_challenge"} {
			if to.Query().Get(name) == again.Query().Get(name) {
				t.Errorf("%s is the same in two sign-ins", name)
			}
		}
		if f.login.Header.Get("Cache-Control") != "no-store" || f.callback.Header.Get("Cache-Control") != "no-store" {
			t.Error("an answer of the sign-in may be cached")
		}
	})

	t.Run("the cookies are for this host only, over TLS only, and not for scripts", func(t *testing.T) {
		for _, c := range []*http.Cookie{f.pending, f.session} {
			if c == nil {
				t.Fatal("a cookie is missing")
			}
			if !strings.HasPrefix(c.Name, "__Host-") || !c.HttpOnly || !c.Secure || c.SameSite != http.SameSiteLaxMode || c.Path != "/" || c.Domain != "" {
				t.Errorf("cookie %s: HttpOnly %v, Secure %v, SameSite %v, Path %q, Domain %q", c.Name, c.HttpOnly, c.Secure, c.SameSite, c.Path, c.Domain)
			}
		}
		if f.session.MaxAge != int((2 * time.Hour).Seconds()) {
			t.Errorf("the session cookie lives %d s, the session 2 h", f.session.MaxAge)
		}
		if gone := cookieNamed(f.callback, "__Host-minosd-signin"); gone == nil || gone.MaxAge >= 0 || gone.Value != "" {
			t.Errorf("the callback does not remove the sign-in cookie: %+v", gone)
		}
	})

	t.Run("the session cookie is opaque: no token is in it or anywhere in the answer", func(t *testing.T) {
		if strings.Count(f.session.Value, ".") != 0 || !strings.HasPrefix(f.session.Value, "minosd_session_") {
			t.Errorf("the session cookie does not look like a random value of the hub: it has %d dots", strings.Count(f.session.Value, "."))
		}
		var answer bytes.Buffer
		_ = f.callback.Write(&answer)
		for _, token := range s.idp.issued {
			if strings.Contains(answer.String(), token) || strings.Contains(f.session.Value, token) {
				t.Error("a token of the provider is in the hub's answer to the browser")
			}
		}
	})

	t.Run("the browser goes on to where it wanted to go, on this hub", func(t *testing.T) {
		if f.callback.StatusCode != http.StatusSeeOther || f.callback.Header.Get("Location") != "/clusters?sort=name" {
			t.Errorf("callback: %d to %s", f.callback.StatusCode, redacted(f.callback.Header.Get("Location")))
		}
		for _, elsewhere := range []string{"https://evil.example/", "//evil.example/", `/\evil.example`, "evil", "/ok\r\nSet-Cookie: x=y", "http:evil"} {
			g := s.finish(s.start(elsewhere))
			if got := g.callback.Header.Get("Location"); got != "/" {
				t.Errorf("after a sign-in that asked to go to %q the browser is sent to %s", elsewhere, redacted(got))
			}
		}
	})

	t.Run("the person is known to the hub, and has no access", func(t *testing.T) {
		u := s.userOf("alice")
		if !u.Email.Valid || u.Email.String != "alice@example.test" || u.DisplayName.String != "Alice A." || !u.LastSignInAt.Valid || u.Disabled {
			t.Errorf("user: %+v", u)
		}
		for _, path := range []string{"/api/v1alpha1/clusters", "/api/v1alpha1/users", "/api/v1alpha1/events", "/api/v1alpha1/tokens"} {
			if got := s.api_(http.MethodGet, path, f.session); got != http.StatusForbidden {
				t.Errorf("GET %s as a person without a role binding: %d, want 403", path, got)
			}
		}
		if got := s.api_(http.MethodGet, "/api/v1alpha1/clusters", nil); got != http.StatusUnauthorized {
			t.Errorf("without the cookie: %d", got)
		}
	})

	t.Run("the sign-in is in the audit log", func(t *testing.T) {
		entries := s.auditOf("signIn")
		u := s.userOf("alice")
		if len(entries) == 0 || entries[0].ActorKind != "user" || entries[0].ActorID.String != u.ID || entries[0].Outcome != "success" || !entries[0].RequestID.Valid {
			t.Errorf("audit entries of the sign-in: %+v", entries)
		}
	})

	t.Run("a group of the provider gives access through a role binding, for as long as the person is in it", func(t *testing.T) {
		ctx := context.Background()
		if err := s.store.Write(ctx, func(q store.Queries) error {
			return q.InsertRoleBinding(ctx, store.RoleBinding{ID: "rb-platform", SubjectKind: "group", SubjectID: "platform", Role: "viewer", Scope: "fleet", ClusterIds: "[]", Etag: "1"})
		}); err != nil {
			t.Fatal(err)
		}
		if got := s.api_(http.MethodGet, "/api/v1alpha1/clusters", f.session); got != http.StatusOK {
			t.Errorf("a member of a group with a role binding: %d", got)
		}
		if got := s.api_(http.MethodGet, "/api/v1alpha1/users", f.session); got != http.StatusForbidden {
			t.Errorf("a viewer reads users: %d", got)
		}
		// At the next sign-in the provider no longer lists the group.
		s.idp.set(func(p *idp) { p.extra = map[string]any{"groups": []string{"everyone"}} })
		next := s.signIn()
		for name, c := range map[string]*http.Cookie{"the new session": next.session, "the session from before": f.session} {
			if got := s.api_(http.MethodGet, "/api/v1alpha1/clusters", c); got != http.StatusForbidden {
				t.Errorf("%s, after the person left the group: %d", name, got)
			}
		}
		if u := s.userOf("alice"); u.Email.Valid {
			t.Errorf("the e-mail address of the last sign-in is kept though the provider sent none: %+v", u.Email)
		}
	})

	t.Run("the bootstrap admin manages access without a role binding", func(t *testing.T) {
		s.idp.set(func(p *idp) { p.subject, p.extra = bootstrap, nil })
		admin := s.signIn()
		if got := s.api_(http.MethodGet, "/api/v1alpha1/users", admin.session); got != http.StatusOK {
			t.Errorf("the bootstrap admin reads users: %d", got)
		}
		s.idp.set(func(p *idp) { p.subject = "alice" })
	})

	t.Run("a sign-in in a browser that has a session ends that session", func(t *testing.T) {
		first := s.signIn()
		g := s.start("/")
		g.callback = s.do(http.MethodGet, s.hub.URL+auth.CallbackPath+"?"+g.back.RawQuery, g.pending, first.session)
		second := cookieNamed(g.callback, auth.SessionCookie)
		if second == nil || second.Value == first.session.Value {
			t.Fatalf("the second sign-in gave no new session: %+v", second)
		}
		if got := s.api_(http.MethodGet, "/api/v1alpha1/clusters", first.session); got != http.StatusUnauthorized {
			t.Errorf("the session the browser had before: %d, want 401", got)
		}
		if got := s.api_(http.MethodGet, "/api/v1alpha1/clusters", second); got == http.StatusUnauthorized {
			t.Errorf("the new session: %d", got)
		}
	})

	t.Run("sign-out ends the session", func(t *testing.T) {
		g := s.signIn()
		resp := s.do(http.MethodPost, s.hub.URL+auth.LogoutPath, g.session)
		gone := cookieNamed(resp, auth.SessionCookie)
		if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != auth.SignedOutPath || gone == nil || gone.MaxAge >= 0 {
			t.Errorf("sign-out: %d, cookie %+v", resp.StatusCode, gone)
		}
		if got := s.api_(http.MethodGet, "/api/v1alpha1/clusters", g.session); got != http.StatusUnauthorized {
			t.Errorf("the session after sign-out: %d", got)
		}
		if resp := s.do(http.MethodPost, s.hub.URL+auth.LogoutPath); resp.StatusCode != http.StatusSeeOther {
			t.Errorf("sign-out without a session: %d", resp.StatusCode)
		}
		if resp := s.do(http.MethodGet, s.hub.URL+auth.LogoutPath, g.session); resp.StatusCode != http.StatusMethodNotAllowed {
			t.Errorf("sign-out with GET: %d", resp.StatusCode)
		}
		if len(s.auditOf("signOut")) != 1 {
			t.Errorf("audit entries of the sign-out: %+v", s.auditOf("signOut"))
		}
	})

	t.Run("nothing secret is in the log or in the database", func(t *testing.T) {
		g := s.signIn()
		secrets := map[string]string{"the client secret": clientSecret, "the session cookie": g.session.Value, "the first session cookie": f.session.Value}
		for i, token := range s.idp.issued {
			secrets[fmt.Sprintf("token %d of the provider", i)] = token
		}
		for name, raw := range map[string]string{"the sign-in cookie": f.pending.Value, "another sign-in cookie": g.pending.Value} {
			b, _ := base64.RawURLEncoding.DecodeString(raw)
			var pend map[string]string
			_ = json.Unmarshal(b, &pend)
			for k, v := range pend {
				if k != "r" && len(v) > 8 {
					secrets[name+", "+k] = v
				}
			}
		}
		for _, loc := range []*url.URL{f.back, g.back} {
			secrets["an authorization code"] = loc.Query().Get("code")
		}
		logs := s.logs.String()
		if !strings.Contains(logs, `"operation":"signInCallback"`) {
			t.Fatalf("the log has no line of the callback, so searching it proves nothing:\n%s", logs)
		}
		var db []byte
		for _, suffix := range []string{"", "-wal"} {
			b, err := os.ReadFile(s.dbPath + suffix)
			if err != nil && suffix == "" {
				t.Fatal(err)
			}
			db = append(db, b...)
		}
		if !bytes.Contains(db, []byte(auth.HashSecret(g.session.Value))) {
			t.Fatal("the database does not hold the hash of the session, so searching it proves nothing")
		}
		for name, v := range secrets {
			if v == "" {
				t.Fatalf("%s is empty: the test has nothing to look for", name)
			}
			if strings.Contains(logs, v) {
				t.Errorf("%s is in the hub's log", name)
			}
			if bytes.Contains(db, []byte(v)) {
				t.Errorf("%s is in the database", name)
			}
		}
	})
}

// TestSignInRefused: whatever is wrong with a sign-in, there is no session,
// and the browser is told only that it failed.
func TestSignInRefused(t *testing.T) {
	s := newStand(t)
	refused := func(t *testing.T, f *flow, wantStatus int) {
		t.Helper()
		if f.callback.StatusCode != wantStatus {
			t.Errorf("callback: %d, want %d", f.callback.StatusCode, wantStatus)
		}
		if f.session != nil && f.session.Value != "" {
			t.Errorf("a session was started: %+v", f.session)
		}
		var body bytes.Buffer
		_, _ = body.ReadFrom(f.callback.Body)
		if !strings.Contains(body.String(), "sign-in failed; go back to minosd and sign in again") || f.callback.Header.Get("Content-Type") != "application/problem+json" {
			t.Errorf("the answer: %s %s", f.callback.Header.Get("Content-Type"), body.String())
		}
	}

	for name, wrong := range map[string]string{
		"an ID token with another nonce":      "nonce",
		"an ID token without a nonce":         "no nonce",
		"an ID token for another client":      "audience",
		"an expired ID token":                 "expired",
		"an ID token of another issuer":       "issuer",
		"an ID token without a subject":       "no subject",
		"an ID token signed with another key": "signature",
		"an ID token that is not signed":      "unsigned",
		"an answer without an ID token":       "no id token",
		"an error from the provider":          "error",
	} {
		t.Run(name, func(t *testing.T) {
			s.idp.set(func(p *idp) { p.wrong = wrong })
			defer s.idp.set(func(p *idp) { p.wrong = "" })
			f := s.finish(s.start("/"))
			want := http.StatusBadRequest
			if wrong == "no id token" {
				want = http.StatusBadGateway
			}
			refused(t, f, want)
		})
	}

	// unspent reports whether the provider still holds the code of a
	// sign-in: the hub has not tried to exchange it.
	unspent := func(f *flow) bool {
		var ok bool
		s.idp.set(func(p *idp) { _, ok = p.grants[f.back.Query().Get("code")] })
		return ok
	}

	t.Run("a callback in a browser that did not start the sign-in", func(t *testing.T) {
		f := s.start("/")
		refused(t, s.finish(f, []*http.Cookie{}...), http.StatusBadRequest)
		if !unspent(f) {
			t.Error("the hub exchanged the code of a sign-in this browser did not start")
		}
	})

	t.Run("a callback with the state of another sign-in", func(t *testing.T) {
		mine, theirs := s.start("/"), s.start("/")
		// The attacker's code and state, in the victim's browser.
		refused(t, s.finish(theirs, mine.pending), http.StatusBadRequest)
		// The verifier and the nonce would have stopped this sign-in too.
		// That the state did is seen by the code: the hub refused before
		// it took the code to the provider.
		if !unspent(theirs) {
			t.Error("the hub exchanged a code that came with another sign-in's state")
		}
	})

	t.Run("a callback without a state", func(t *testing.T) {
		f := s.start("/")
		q := f.back.Query()
		q.Del("state")
		f.back.RawQuery = q.Encode()
		refused(t, s.finish(f), http.StatusBadRequest)
		if !unspent(f) {
			t.Error("the hub exchanged a code that came without a state")
		}
	})

	t.Run("a callback with a sign-in cookie that is not one", func(t *testing.T) {
		f := s.start("/")
		refused(t, s.finish(f, &http.Cookie{Name: "__Host-minosd-signin", Value: "bm90LWpzb24"}), http.StatusBadRequest)
	})

	t.Run("the same callback a second time", func(t *testing.T) {
		f := s.finish(s.start("/"))
		if f.session == nil {
			t.Fatal("the first callback did not sign in")
		}
		refused(t, s.finish(f), http.StatusBadRequest)
	})

	t.Run("a disabled user", func(t *testing.T) {
		s.signIn()
		ctx := context.Background()
		u := s.userOf("alice")
		u.Disabled = true
		if err := s.store.Write(ctx, func(q store.Queries) error { _, err := q.UpdateUser(ctx, u); return err }); err != nil {
			t.Fatal(err)
		}
		refused(t, s.finish(s.start("/")), http.StatusForbidden)
		denied := 0
		for _, e := range s.auditOf("signIn") {
			if e.Outcome == "denied" && e.ActorID.String == u.ID {
				denied++
			}
		}
		if denied != 1 {
			t.Errorf("%d audit entries of the denied sign-in, want 1", denied)
		}
	})

	t.Run("the client secret file is gone", func(t *testing.T) {
		// Covered by configuration: the file is read at each sign-in.
		other := newStand(t)
		if err := os.Remove(filepath.Join(filepath.Dir(other.dbPath), "client-secret")); err != nil {
			t.Fatal(err)
		}
		resp := other.do(http.MethodGet, other.hub.URL+auth.LoginPath)
		if resp.StatusCode != http.StatusInternalServerError {
			t.Errorf("login without the client secret file: %d", resp.StatusCode)
		}
		if strings.Contains(other.logs.String(), clientSecret) {
			t.Error("the client secret is in the log")
		}
	})

	// A signature nobody could check is not a wrong one: the person is told
	// to try later, as when the provider is down.
	t.Run("the provider's keys cannot be read", func(t *testing.T) {
		other := newStand(t)
		other.idp.set(func(p *idp) { p.keysWrong = "unavailable" })
		refused(t, other.finish(other.start("/")), http.StatusServiceUnavailable)
		if logs := other.logs.String(); !strings.Contains(logs, "the ID token could not be checked") || strings.Contains(logs, "never logged") {
			t.Errorf("the log does not say that the keys cannot be read, or quotes the provider")
		}
		other.idp.set(func(p *idp) { p.keysWrong = "" })
		other.signIn()
	})

	// Whoever reads the key set could sign with a shared secret in it.
	t.Run("an ID token signed with a shared secret the provider lists and publishes", func(t *testing.T) {
		other := newStand(t)
		other.idp.set(func(p *idp) {
			p.key, p.algs = []byte("a shared secret of the test, 32 bytes or more"), []string{"HS256", "none", "RS256"}
		})
		refused(t, other.finish(other.start("/")), http.StatusBadRequest)
	})

	t.Run("the provider is down", func(t *testing.T) {
		other := newStand(t)
		other.idp.set(func(p *idp) { p.down = true })
		if resp := other.do(http.MethodGet, other.hub.URL+auth.LoginPath); resp.StatusCode != http.StatusServiceUnavailable {
			t.Errorf("login while the provider is down: %d", resp.StatusCode)
		}
	})
}

// TestASessionInUseIsNotIdle: the idle limit is how long a session lasts
// without a request, also when it is as short as the pause between two
// records of a session's last use, or shorter: requests closer together than
// the limit keep the session.
func TestASessionInUseIsNotIdle(t *testing.T) {
	for _, tc := range []struct{ idle, between time.Duration }{
		{30 * time.Second, 20 * time.Second},
		{time.Minute, 20 * time.Second},
		{90 * time.Second, 50 * time.Second},
	} {
		t.Run(tc.idle.String(), func(t *testing.T) {
			s := newStand(t)
			s.opts.Auth.SessionIdle = tc.idle
			s.restart()
			c := &clock{at: time.Now().UTC()}
			auth.SetNow(s.api.SignIn, c.now)
			session := s.signIn().session
			for i := range 6 {
				c.add(tc.between)
				if got := s.api_(http.MethodGet, "/api/v1alpha1/me", session); got != http.StatusOK {
					t.Fatalf("request %d, %s after the one before: %d, want 200", i+1, tc.between, got)
				}
			}
			c.add(tc.idle)
			if got := s.api_(http.MethodGet, "/api/v1alpha1/me", session); got != http.StatusUnauthorized {
				t.Errorf("after the idle limit without a request: %d, want 401", got)
			}
		})
	}
}

// TestSignInConfiguration: a configuration that would weaken sign-in is
// refused when the hub starts.
func TestSignInConfiguration(t *testing.T) {
	st, err := sqlite.Open(context.Background(), filepath.Join(t.TempDir(), "minosd.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	log := slog.New(slog.DiscardHandler)
	good := auth.OIDCConfig{Issuer: "https://idp.example.test", ClientID: "minosd", PublicURL: "https://minosd.example.test"}
	build := func(svcCfg auth.Config, c auth.OIDCConfig) error {
		svc, err := auth.NewService(svcCfg, st, log)
		if err != nil {
			return err
		}
		_, err = auth.NewSignIn(svc, c, nil, nil)
		return err
	}
	svcCfg := auth.Config{Issuer: good.Issuer, SessionLifetime: time.Hour, SessionIdle: time.Hour, GroupsMaxAge: time.Hour}
	if err := build(svcCfg, good); err != nil {
		t.Fatalf("a good configuration is refused: %v", err)
	}
	for name, change := range map[string]func(c *auth.OIDCConfig, s *auth.Config){
		"an issuer over plain HTTP": func(c *auth.OIDCConfig, s *auth.Config) {
			c.Issuer, s.Issuer = "http://idp.example.test", "http://idp.example.test"
		},
		"a public URL over plain HTTP":          func(c *auth.OIDCConfig, _ *auth.Config) { c.PublicURL = "http://minosd.example.test" },
		"a public URL with a path":              func(c *auth.OIDCConfig, _ *auth.Config) { c.PublicURL = "https://example.test/minosd" },
		"a public URL with credentials":         func(c *auth.OIDCConfig, _ *auth.Config) { c.PublicURL = "https://user:pw@minosd.example.test" },
		"no client id":                          func(c *auth.OIDCConfig, _ *auth.Config) { c.ClientID = "" },
		"no issuer":                             func(c *auth.OIDCConfig, s *auth.Config) { c.Issuer, s.Issuer = "", "" },
		"another issuer than the service's":     func(c *auth.OIDCConfig, _ *auth.Config) { c.Issuer = "https://other.example.test" },
		"a bootstrap admin without an issuer":   func(c *auth.OIDCConfig, s *auth.Config) { s.Issuer, s.BootstrapAdminSubject = "", "someone" },
		"sessions that never end":               func(_ *auth.OIDCConfig, s *auth.Config) { s.SessionLifetime = 0 },
		"sessions that never go idle":           func(_ *auth.OIDCConfig, s *auth.Config) { s.SessionIdle = 0 },
		"groups that are believed for ever":     func(_ *auth.OIDCConfig, s *auth.Config) { s.GroupsMaxAge = 0 },
		"a file of authorities that is not one": func(c *auth.OIDCConfig, _ *auth.Config) { c.CAFile = filepath.Join(t.TempDir(), "missing.pem") },
	} {
		c, s := good, svcCfg
		change(&c, &s)
		if err := build(s, c); err == nil {
			t.Errorf("%s is accepted", name)
		}
	}
}

// TestLogsHoldNoCredential: the hub logs every request and every refusal,
// and no line holds a token, a session cookie or the body of a request.
func TestLogsHoldNoCredential(t *testing.T) {
	s := newStand(t)
	s.idp.set(func(p *idp) { p.subject = bootstrap })
	admin := s.signIn()

	call := func(method, path, body string, header ...string) (int, string) {
		t.Helper()
		req, _ := http.NewRequest(method, s.hub.URL+path, strings.NewReader(body))
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		for i := 0; i+1 < len(header); i += 2 {
			req.Header.Add(header[i], header[i+1])
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var b bytes.Buffer
		_, _ = b.ReadFrom(resp.Body)
		return resp.StatusCode, b.String()
	}
	cookie := auth.SessionCookie + "=" + admin.session.Value
	marker := "marker-in-a-request-body-83c1"
	code, body := call(http.MethodPost, "/api/v1alpha1/tokens", `{"description":"`+marker+`","role":"admin","scope":"fleet","clusterIds":[],"expiresAt":"`+
		time.Now().Add(time.Hour).UTC().Format(time.RFC3339)+`"}`, "Cookie", cookie)
	var issued struct{ Id, Secret string }
	if code != http.StatusCreated || json.Unmarshal([]byte(body), &issued) != nil || issued.Secret == "" {
		t.Fatalf("create token: %d %s", code, body)
	}
	neverIssued, _ := auth.NewSecret(auth.TokenPrefix)
	typed := "typed-in-the-place-of-an-id-" + neverIssued
	for name, c := range map[string]struct {
		method, path string
		header       []string
		want         int
	}{
		"a call with the token":                {http.MethodGet, "/api/v1alpha1/clusters", []string{"Authorization", "Bearer " + issued.Secret}, 200},
		"a call the token is denied":           {http.MethodPost, "/api/v1alpha1/tokens", []string{"Authorization", "Bearer " + issued.Secret}, 400},
		"a token that was never issued":        {http.MethodGet, "/api/v1alpha1/clusters", []string{"Authorization", "Bearer " + neverIssued}, 401},
		"a token and a cookie":                 {http.MethodGet, "/api/v1alpha1/clusters", []string{"Authorization", "Bearer " + issued.Secret, "Cookie", cookie}, 401},
		"a token in the query":                 {http.MethodGet, "/api/v1alpha1/clusters?access_token=" + issued.Secret, nil, 401},
		"a secret typed in the place of an id": {http.MethodDelete, "/api/v1alpha1/tokens/" + typed, []string{"Cookie", cookie}, 404},
		"a path the hub does not have":         {http.MethodGet, "/" + typed, []string{"Cookie", cookie}, 404},
		"a cross-site request":                 {http.MethodPost, "/api/v1alpha1/clusters", []string{"Cookie", cookie, "Sec-Fetch-Site", "cross-site"}, 403},
	} {
		got, body := call(c.method, c.path, "", c.header...)
		if got != c.want {
			t.Errorf("%s: %d, want %d: %s", name, got, c.want, body)
		}
		if strings.Contains(body, issued.Secret) || strings.Contains(body, neverIssued) {
			t.Errorf("%s: the answer repeats a token", name)
		}
	}

	logs := s.logs.String()
	for _, want := range []string{`"msg":"credential refused"`, `"operation":"createToken"`, `"operation":"deleteToken"`, `"status":401`, `"status":404`} {
		if !strings.Contains(logs, want) {
			t.Fatalf("the log lacks %s, so searching it proves nothing:\n%s", want, logs)
		}
	}
	for name, secret := range map[string]string{"the token": issued.Secret, "a refused token": neverIssued, "the session cookie": admin.session.Value,
		"a value typed in a path": typed, "the body of a request": marker} {
		if strings.Contains(logs, secret) {
			t.Errorf("%s is in the hub's log", name)
		}
	}
	// The audit log names the token by its id, and holds nothing typed.
	for _, e := range s.auditOf("deleteToken") {
		if e.ResourceID.Valid {
			t.Errorf("the audit entry of a delete that found nothing names what was typed: %+v", e.ResourceID)
		}
	}
	var all bytes.Buffer
	for _, action := range []string{"createToken", "deleteToken", "signIn"} {
		fmt.Fprintf(&all, "%+v", s.auditOf(action))
	}
	for name, secret := range map[string]string{"the token": issued.Secret, "the session cookie": admin.session.Value, "a value typed in a path": typed, "the body of a request": marker} {
		if strings.Contains(all.String(), secret) {
			t.Errorf("%s is in the audit log", name)
		}
	}
}
