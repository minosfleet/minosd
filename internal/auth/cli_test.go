package auth_test

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/oauth2"

	"github.com/minosfleet/minosd/internal/auth"
	"github.com/minosfleet/minosd/internal/store"
)

// cliStart is what minosctl login sends the browser to.
type cliStart struct {
	port      int
	verifier  string
	challenge string
	state     string
}

func newCLIStart(port int) cliStart {
	v := oauth2.GenerateVerifier()
	sum := sha256.Sum256([]byte(v))
	return cliStart{port: port, verifier: v, challenge: base64.RawURLEncoding.EncodeToString(sum[:]), state: base64.RawURLEncoding.EncodeToString([]byte(strings.Repeat("s", 24)))}
}

func (c cliStart) query() url.Values {
	return url.Values{"port": {strconv.Itoa(c.port)}, "code_challenge": {c.challenge}, "code_challenge_method": {"S256"}, "state": {c.state}}
}

// loopbackLink finds the one link of the hub's page for minosctl.
var loopbackLink = regexp.MustCompile(`<a href="([^"]*)">Continue to minosctl</a>`)

// cliSignIn runs the browser leg for c with the query q and returns the
// hub's answer to the callback and the address of the page's link.
func (s *stand) cliSignIn(q url.Values) (*http.Response, *url.URL) {
	s.t.Helper()
	start := s.do(http.MethodGet, s.hub.URL+auth.CLILoginPath+"?"+q.Encode())
	if start.StatusCode != http.StatusSeeOther {
		s.t.Fatalf("%s answered %d", auth.CLILoginPath, start.StatusCode)
	}
	pending := cookieNamed(start, "__Host-minosd-signin")
	atIDP := s.do(http.MethodGet, start.Header.Get("Location"))
	back, err := url.Parse(atIDP.Header.Get("Location"))
	if err != nil || pending == nil {
		s.t.Fatalf("the provider sends the browser to %s; sign-in cookie set: %v", redacted(atIDP.Header.Get("Location")), pending != nil)
	}
	cb := s.do(http.MethodGet, s.hub.URL+auth.CallbackPath+"?"+back.RawQuery, pending)
	body, _ := io.ReadAll(cb.Body)
	m := loopbackLink.FindSubmatch(body)
	if cb.StatusCode != http.StatusOK || m == nil {
		s.t.Fatalf("the callback answered %d without the link to minosctl; log:\n%s", cb.StatusCode, s.logs)
	}
	link, err := url.Parse(strings.ReplaceAll(string(m[1]), "&amp;", "&"))
	if err != nil {
		s.t.Fatalf("the link does not parse: %v", err)
	}
	return cb, link
}

// exchange calls exchangeLoginCode without a credential.
func (s *stand) exchange(code, verifier string, port int) (int, map[string]any, http.Header) {
	s.t.Helper()
	b, _ := json.Marshal(map[string]any{"code": code, "codeVerifier": verifier, "port": port})
	resp, err := http.Post(s.hub.URL+"/api/v1alpha1/login-tokens", "application/json", strings.NewReader(string(b)))
	if err != nil {
		s.t.Fatal(err)
	}
	defer resp.Body.Close()
	var out map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&out)
	return resp.StatusCode, out, resp.Header
}

// bearer calls the API with a token and returns the status.
func (s *stand) bearer(method, path, token, body string) int {
	s.t.Helper()
	req, _ := http.NewRequest(method, s.hub.URL+path, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+token)
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		s.t.Fatal(err)
	}
	_ = resp.Body.Close()
	return resp.StatusCode
}

func TestCLILogin(t *testing.T) {
	s := newStand(t)
	s.idp.set(func(p *idp) {
		p.subject = bootstrap
		p.extra = map[string]any{"email": "first@example.test", "name": "First Admin"}
	})
	c := newCLIStart(49152)
	// Parameters minosctl does not send are no way to move the link.
	q := c.query()
	q.Set("redirect_uri", "https://evil.example/callback")
	q.Set("host", "evil.example")
	cb, link := s.cliSignIn(q)

	if link.Scheme != "http" || link.Host != "127.0.0.1:49152" || link.Path != auth.CLICallbackPath || link.User != nil || link.Fragment != "" {
		t.Errorf("the link leads to %s, not to minosctl's loopback address", redacted(link.String()))
	}
	if link.Query().Get("state") != c.state {
		t.Error("the link does not carry minosctl's state back")
	}
	code := link.Query().Get("code")
	if !strings.HasPrefix(code, "minosd_logincode_") {
		t.Error("the link carries no login code")
	}
	if cookieNamed(cb, auth.SessionCookie) != nil {
		t.Error("a sign-in for minosctl set a browser session")
	}
	for name, want := range map[string]string{"Cache-Control": "no-store", "Referrer-Policy": "no-referrer"} {
		if got := cb.Header.Get(name); got != want {
			t.Errorf("the page's %s is %q, want %q", name, got, want)
		}
	}
	if csp := cb.Header.Get("Content-Security-Policy"); !strings.Contains(csp, "default-src 'none'") || !strings.Contains(csp, "frame-ancestors 'none'") {
		t.Errorf("the page has no strict policy: %q", cb.Header.Get("Content-Security-Policy"))
	}

	status, body, h := s.exchange(code, c.verifier, c.port)
	if status != http.StatusOK || h.Get("Cache-Control") != "no-store" {
		t.Fatalf("the exchange answered %d, Cache-Control %q; log:\n%s", status, h.Get("Cache-Control"), s.logs)
	}
	token, _ := body["secret"].(string)
	if body["kind"] != "login" || body["description"] != auth.LoginTokenDescription || !strings.HasPrefix(token, auth.TokenPrefix) {
		t.Errorf("the token issued: kind %v, description %v, a token value %v", body["kind"], body["description"], strings.HasPrefix(token, auth.TokenPrefix))
	}
	expires, _ := time.Parse(time.RFC3339, fmt.Sprint(body["expiresAt"]))
	if d := time.Until(expires); d > 2*time.Hour || d < 2*time.Hour-time.Minute {
		t.Errorf("the token ends in %v, not after the session lifetime of 2 h", d)
	}

	// The token acts as the person, who may create tokens; a token it
	// creates is of the kind api, and that one may not.
	if got := s.bearer(http.MethodGet, "/api/v1alpha1/me", token, ""); got != http.StatusOK {
		t.Errorf("who am I with the login token: %d", got)
	}
	create := fmt.Sprintf(`{"description":"ci","role":"viewer","scope":"fleet","clusterIds":[],"expiresAt":%q}`, time.Now().Add(time.Hour).UTC().Format(time.RFC3339))
	if got := s.bearer(http.MethodPost, "/api/v1alpha1/tokens", token, create); got != http.StatusCreated {
		t.Errorf("a login token creates a token: %d", got)
	}

	// Used once.
	if status, _, _ := s.exchange(code, c.verifier, c.port); status != http.StatusBadRequest {
		t.Errorf("the second exchange of a code answered %d", status)
	}
	if n := auth.CodesWaiting(s.api.SignIn); n != 0 {
		t.Errorf("%d codes still wait", n)
	}
	if got := s.auditOf("exchangeLoginCode"); len(got) != 1 || got[0].ResourceID.String != body["id"] {
		t.Errorf("audit entries of the exchange: %+v", got)
	}
	logs := s.logs.String()
	for what, v := range map[string]string{"code": code, "verifier": c.verifier, "token": token} {
		if strings.Contains(logs, v) {
			t.Errorf("the hub's log holds the %s", what)
		}
	}
}

func TestCLILoginRefusedStart(t *testing.T) {
	s := newStand(t)
	good := newCLIStart(50000)
	for name, edit := range map[string]func(q url.Values){
		"a privileged port":       func(q url.Values) { q.Set("port", "443") },
		"port 0":                  func(q url.Values) { q.Set("port", "0") },
		"a port past 65535":       func(q url.Values) { q.Set("port", "65536") },
		"a port with a sign":      func(q url.Values) { q.Set("port", "+50000") },
		"a port with a zero lead": func(q url.Values) { q.Set("port", "050000") },
		"a port with a host":      func(q url.Values) { q.Set("port", "50000@evil.example") },
		"two ports":               func(q url.Values) { q.Add("port", "50001") },
		"no port":                 func(q url.Values) { q.Del("port") },
		"the plain method":        func(q url.Values) { q.Set("code_challenge_method", "plain") },
		"no method":               func(q url.Values) { q.Del("code_challenge_method") },
		"a short challenge":       func(q url.Values) { q.Set("code_challenge", good.challenge[:42]) },
		"a padded challenge":      func(q url.Values) { q.Set("code_challenge", good.challenge+"=") },
		"a challenge not base64":  func(q url.Values) { q.Set("code_challenge", strings.Repeat("!", 43)) },
		"a short state":           func(q url.Values) { q.Set("state", "short") },
		"a state with a quote":    func(q url.Values) { q.Set("state", strings.Repeat("a", 30)+`"`) },
		"no state":                func(q url.Values) { q.Del("state") },
	} {
		q := good.query()
		edit(q)
		resp := s.do(http.MethodGet, s.hub.URL+auth.CLILoginPath+"?"+q.Encode())
		if resp.StatusCode != http.StatusBadRequest || cookieNamed(resp, "__Host-minosd-signin") != nil || resp.Header.Get("Location") != "" {
			t.Errorf("%s: %s answered %d, Location %q", name, auth.CLILoginPath, resp.StatusCode, redacted(resp.Header.Get("Location")))
		}
	}
}

func TestCLILoginRefusedExchange(t *testing.T) {
	s := newStand(t)
	s.idp.set(func(p *idp) { p.subject = "someone"; p.extra = map[string]any{"email": "someone@example.test"} })
	code := func(c cliStart) string {
		t.Helper()
		_, link := s.cliSignIn(c.query())
		return link.Query().Get("code")
	}
	c := newCLIStart(51000)

	t.Run("another verifier uses the code up", func(t *testing.T) {
		k := code(c)
		if st, _, _ := s.exchange(k, newCLIStart(51000).verifier, c.port); st != http.StatusBadRequest {
			t.Errorf("another verifier: %d", st)
		}
		if st, _, _ := s.exchange(k, c.verifier, c.port); st != http.StatusBadRequest {
			t.Errorf("the right verifier after a wrong one: %d", st)
		}
	})
	t.Run("another port", func(t *testing.T) {
		k := code(c)
		if st, _, _ := s.exchange(k, c.verifier, c.port+1); st != http.StatusBadRequest {
			t.Errorf("another port: %d", st)
		}
	})
	t.Run("a code not of this hub", func(t *testing.T) {
		if st, _, _ := s.exchange("minosd_logincode_"+strings.Repeat("A", 43), c.verifier, c.port); st != http.StatusBadRequest {
			t.Errorf("an unknown code: %d", st)
		}
	})
	t.Run("after two minutes", func(t *testing.T) {
		k := code(c)
		auth.SetNow(s.api.SignIn, func() time.Time { return time.Now().UTC().Add(2*time.Minute + time.Second) })
		defer auth.SetNow(s.api.SignIn, func() time.Time { return time.Now().UTC() })
		if st, _, _ := s.exchange(k, c.verifier, c.port); st != http.StatusBadRequest {
			t.Errorf("an expired code: %d", st)
		}
	})
	t.Run("a disabled person", func(t *testing.T) {
		k := code(c)
		k2 := code(c)
		st, body, _ := s.exchange(k2, c.verifier, c.port)
		if st != http.StatusOK {
			t.Fatalf("exchange: %d", st)
		}
		token, _ := body["secret"].(string)
		if got := s.bearer(http.MethodGet, "/api/v1alpha1/me", token, ""); got != http.StatusOK {
			t.Fatalf("who am I before the person is disabled: %d", got)
		}
		u := s.userOf("someone")
		u.Disabled = true
		ctx := context.Background()
		if err := s.store.Write(ctx, func(q store.Queries) error { _, err := q.UpdateUser(ctx, u); return err }); err != nil {
			t.Fatal(err)
		}
		if st, _, _ := s.exchange(k, c.verifier, c.port); st != http.StatusBadRequest {
			t.Errorf("the code of a disabled person: %d", st)
		}
		if got := s.bearer(http.MethodGet, "/api/v1alpha1/me", token, ""); got != http.StatusUnauthorized {
			t.Errorf("the login token of a disabled person: %d", got)
		}
	})
	if got := s.auditOf("exchangeLoginCode"); len(got) != 1 {
		t.Errorf("%d audit entries of an exchange; only one succeeded", len(got))
	}
}

// TestCLILoginOneCodePerPerson: a new sign-in for minosctl replaces the
// person's older code, so one person holds one slot; the bound on all
// waiting codes answers 503 to another person.
func TestCLILoginOneCodePerPerson(t *testing.T) {
	s := newStand(t)
	s.idp.set(func(p *idp) { p.subject = "someone"; p.extra = map[string]any{"email": "someone@example.test"} })
	c := newCLIStart(53000)
	_, first := s.cliSignIn(c.query())
	_, second := s.cliSignIn(c.query())
	if n := auth.CodesWaiting(s.api.SignIn); n != 1 {
		t.Errorf("%d codes wait for one person", n)
	}
	if st, _, _ := s.exchange(first.Query().Get("code"), c.verifier, c.port); st != http.StatusBadRequest {
		t.Errorf("the replaced code: %d", st)
	}
	if st, _, _ := s.exchange(second.Query().Get("code"), c.verifier, c.port); st != http.StatusOK {
		t.Errorf("the newer code: %d", st)
	}

	old := auth.SetMaxCLICodes(1)
	defer auth.SetMaxCLICodes(old)
	s.cliSignIn(c.query()) // someone waits again, in the one slot
	s.idp.set(func(p *idp) { p.subject = "another"; p.extra = map[string]any{"email": "another@example.test"} })
	start := s.do(http.MethodGet, s.hub.URL+auth.CLILoginPath+"?"+c.query().Encode())
	atIDP := s.do(http.MethodGet, start.Header.Get("Location"))
	back, _ := url.Parse(atIDP.Header.Get("Location"))
	cb := s.do(http.MethodGet, s.hub.URL+auth.CallbackPath+"?"+back.RawQuery, cookieNamed(start, "__Host-minosd-signin"))
	if cb.StatusCode != http.StatusServiceUnavailable {
		t.Errorf("another person's sign-in with every slot taken: %d", cb.StatusCode)
	}
}

// TestCLILoginTokenIsThePerson: a login token grants what the person holds,
// not what it reads (admin of the fleet), and stops when the person is
// deleted.
func TestCLILoginTokenIsThePerson(t *testing.T) {
	s := newStand(t)
	s.idp.set(func(p *idp) { p.subject = "viewer"; p.extra = map[string]any{"email": "viewer@example.test"} })
	c := newCLIStart(54000)
	_, link := s.cliSignIn(c.query())
	ctx := context.Background()
	u := s.userOf("viewer")
	if err := s.store.Write(ctx, func(q store.Queries) error {
		return q.InsertRoleBinding(ctx, store.RoleBinding{ID: "rb-viewer", SubjectKind: "user", SubjectID: u.ID, Role: "viewer", Scope: "fleet",
			ClusterIds: "[]", Etag: "e1", CreatedAt: store.Micros(time.Now())})
	}); err != nil {
		t.Fatal(err)
	}
	st, body, _ := s.exchange(link.Query().Get("code"), c.verifier, c.port)
	token, _ := body["secret"].(string)
	if st != http.StatusOK || body["role"] != "admin" {
		t.Fatalf("exchange: %d, role %v", st, body["role"])
	}
	if got := s.bearer(http.MethodGet, "/api/v1alpha1/clusters", token, ""); got != http.StatusOK {
		t.Errorf("a viewer's login token lists clusters: %d", got)
	}
	if got := s.bearer(http.MethodGet, "/api/v1alpha1/users", token, ""); got != http.StatusForbidden {
		t.Errorf("a viewer's login token lists users, an admin operation: %d", got)
	}
	if err := s.store.Write(ctx, func(q store.Queries) error { _, err := q.DeleteUser(ctx, u.ID); return err }); err != nil {
		t.Fatal(err)
	}
	if got := s.bearer(http.MethodGet, "/api/v1alpha1/me", token, ""); got != http.StatusUnauthorized {
		t.Errorf("the login token of a deleted person: %d", got)
	}
}
