package auth_test

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"errors"
	"html"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/auth"
	"github.com/minosfleet/minosd/internal/hub"
)

// What the sign-in tests against a real identity provider share: Dex
// (make auth-dex-test) and Keycloak (make auth-keycloak-test), each in a
// container that make starts. The test is the browser: it follows every
// redirect itself, fills in the provider's login form, and keeps the hub's
// cookies by hand.

// idpPublicURL is the hub's public address, registered at the provider for
// the callback and the return after sign-out. The browser turns it into the
// loopback address the test reaches the hub at.
const idpPublicURL = "https://minosd.example.test"

// idpPerson is one person at the provider.
type idpPerson struct {
	email, username, userID, password string
	sub                               string // the "sub" the provider puts in this person's ID tokens
	groups                            []string
}

// idpStand is a provider in a container, ready to sign people in.
type idpStand struct {
	t       *testing.T
	name    string // for messages: "Dex", "Keycloak"
	issuer  string
	caFile  string
	secret  string // only to look for it where it must not be
	secretF string
	dir     string
	people  map[string]idpPerson
}

// origin is scheme://host[:port] of the issuer: where the provider's pages
// are.
func (d *idpStand) origin() string {
	o, err := auth.FormOrigin(d.issuer)
	if err != nil {
		d.t.Fatal(err)
	}
	return o
}

// waitForDiscovery waits until the provider answers its discovery document
// over TLS.
func (d *idpStand) waitForDiscovery(within time.Duration) {
	d.t.Helper()
	c := d.client(nil)
	deadline := time.Now().Add(within)
	for {
		resp, err := c.Get(d.issuer + "/.well-known/openid-configuration")
		if err == nil {
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return
			}
		}
		if time.Now().After(deadline) {
			d.t.Fatalf("%s did not answer its discovery document within %s (last: %v)", d.name, within, err)
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// copyIn gives the container the files of dir at /tmp/minosd, then the
// mark it waits for before it starts.
func (d *idpStand) copyIn(container, dir string) {
	d.t.Helper()
	writeFile(d.t, filepath.Join(d.dir, "ready"), nil, 0o644)
	for _, args := range [][]string{{"cp", dir + "/.", container + ":/tmp/minosd"}, {"cp", filepath.Join(d.dir, "ready"), container + ":/tmp/minosd-ready"}} {
		if out, err := exec.Command("docker", args...).CombinedOutput(); err != nil {
			d.t.Fatalf("docker %s: %v: %s", args[0], err, out)
		}
	}
}

// confDir makes the directory of the files the container reads: any user of
// the container may read it, since docker cp gives the files to root and
// keeps their modes, and the provider runs as another user. The directory
// around it is the test's own (0700).
func (d *idpStand) confDir() string {
	d.t.Helper()
	conf := filepath.Join(d.dir, "conf")
	if err := os.Mkdir(conf, 0o755); err != nil {
		d.t.Fatal(err)
	}
	if err := os.Chmod(conf, 0o755); err != nil { // make runs the test with umask 077
		d.t.Fatal(err)
	}
	return conf
}

func writeFile(t *testing.T, path string, b []byte, mode os.FileMode) {
	t.Helper()
	if err := os.WriteFile(path, b, mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, mode); err != nil { // the umask may have taken bits away
		t.Fatal(err)
	}
}

// testTLS makes a CA and a certificate for host (an IP address or a name),
// for this run only.
func testTLS(t *testing.T, host string) (caPEM, certPEM, keyPEM []byte) {
	t.Helper()
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	caTmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "minosd identity provider test CA"},
		NotBefore: now.Add(-time.Hour), NotAfter: now.Add(2 * time.Hour), IsCA: true, BasicConstraintsValid: true,
		KeyUsage: x509.KeyUsageCertSign}
	caDER, err := x509.CreateCertificate(rand.Reader, caTmpl, caTmpl, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	ca, _ := x509.ParseCertificate(caDER)
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	leaf := &x509.Certificate{SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: host},
		NotBefore: now.Add(-time.Hour), NotAfter: now.Add(2 * time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	if ip := net.ParseIP(host); ip != nil {
		leaf.IPAddresses = []net.IP{ip}
	} else {
		leaf.DNSNames = []string{host}
	}
	der, err := x509.CreateCertificate(rand.Reader, leaf, ca, &key.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER}),
		pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
		pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER})
}

// client trusts the run's CA only and follows no redirect: the test is the
// browser and looks at every step.
func (d *idpStand) client(jar http.CookieJar) *http.Client {
	pemBytes, err := os.ReadFile(d.caFile)
	if err != nil {
		d.t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM(pemBytes)
	return &http.Client{
		Jar:           jar,
		Timeout:       15 * time.Second,
		Transport:     &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

// idpHub is a hub started as the binary starts, from its flags.
type idpHub struct {
	url      string // where the test reaches it (plain HTTP on loopback)
	clientID string
	logs     *syncBuffer
	stop     func()
}

// startHub runs hub.Run with the flags an owner gives for the provider and
// the client clientID, over the store in dir, and waits until it answers.
func (d *idpStand) startHub(dir, clientID string, extra ...string) *idpHub {
	d.t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		d.t.Fatal(err)
	}
	// The hub serves on this listener: no other process can take the port
	// before the hub binds it, and nothing else answers on it.
	d.t.Cleanup(func() { _ = ln.Close() })
	listen := ln.Addr().String()
	args := append([]string{
		"--role", "api",
		"--listen", listen, "--ops-listen", "127.0.0.1:0",
		"--store-path", filepath.Join(dir, "minosd.db"),
		"--public-url", idpPublicURL,
		"--oidc-issuer", d.issuer,
		"--oidc-client-id", clientID,
		"--oidc-client-secret-file", d.secretF,
		"--oidc-ca-file", d.caFile,
		"--oidc-groups-claim", "groups",
		"--bootstrap-admin-subject", d.people["admin"].sub,
		"--drain-delay", "0s", "--shutdown-grace", "2s",
	}, extra...)
	cfg, err := hub.LoadConfig(args, func(string) string { return "" }, io.Discard)
	if err != nil {
		d.t.Fatalf("hub configuration: %v", err)
	}
	cfg.Listeners = hub.Listeners{Public: ln}
	logs := &syncBuffer{}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- hub.Run(ctx, cfg, "test", logs) }()
	h := &idpHub{url: "http://" + listen, clientID: clientID, logs: logs}
	stopped := false
	h.stop = func() {
		if stopped {
			return
		}
		stopped = true
		cancel()
		select {
		case err := <-done:
			if err != nil {
				d.t.Errorf("the hub stopped with: %v", err)
			}
		case <-time.After(10 * time.Second):
			d.t.Error("the hub did not stop within 10 s")
		}
	}
	d.t.Cleanup(h.stop)
	deadline := time.Now().Add(20 * time.Second)
	for {
		resp, err := http.Get(h.url + "/api/v1alpha1/me")
		if err == nil {
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusUnauthorized {
				return h
			}
		}
		select {
		case err := <-done:
			d.t.Fatalf("the hub stopped at start: %v; log:\n%s", err, logs)
		default:
		}
		if time.Now().After(deadline) {
			d.t.Fatalf("the hub did not answer within 20 s; log:\n%s", logs)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// idpBrowser is one person's browser: cookies of the provider in a jar (it
// is https), the hub's kept by hand (the test reaches the hub over plain
// HTTP while its cookies are Secure, for its public https address).
type idpBrowser struct {
	d      *idpStand
	c      *http.Client // to the provider, with its cookies in a jar
	toHub  *http.Client // to the hub, without a jar: Go's jar takes a loopback address for a secure origin
	hubURL string
	hub    map[string]string
}

func (d *idpStand) browser(h *idpHub) *idpBrowser {
	jar, _ := cookiejar.New(nil)
	return &idpBrowser{d: d, c: d.client(jar), toHub: d.client(nil), hubURL: h.url, hub: map[string]string{}}
}

// send sends a request where a browser would, with the public address of
// the hub turned into the address the test reaches it at.
func (b *idpBrowser) send(method, raw string, form url.Values) *http.Response {
	b.d.t.Helper()
	toHub := false
	if strings.HasPrefix(raw, idpPublicURL+"/") {
		raw, toHub = b.hubURL+strings.TrimPrefix(raw, idpPublicURL), true
	} else if strings.HasPrefix(raw, b.hubURL+"/") {
		toHub = true
	}
	var body io.Reader
	if form != nil {
		body = strings.NewReader(form.Encode())
	}
	req, err := http.NewRequest(method, raw, body)
	if err != nil {
		b.d.t.Fatal(err)
	}
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	if toHub {
		for n, v := range b.hub {
			req.AddCookie(&http.Cookie{Name: n, Value: v})
		}
	}
	c := b.c
	if toHub {
		c = b.toHub
	}
	resp, err := c.Do(req)
	if err != nil {
		// A *url.Error repeats the whole URL, query and all (codes, state,
		// id_token_hint): print only its cause.
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		b.d.t.Fatalf("%s %s: %v", method, redacted(raw), err)
	}
	if toHub {
		for _, c := range resp.Cookies() {
			if c.MaxAge < 0 {
				delete(b.hub, c.Name)
			} else {
				b.hub[c.Name] = c.Value
			}
		}
	}
	return resp
}

// page reads a page of the provider and closes it.
func page(resp *http.Response) string {
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	_ = resp.Body.Close()
	return string(b)
}

var (
	formAction = regexp.MustCompile(`<form[^>]*\baction="([^"]*)"`)
	formInput  = regexp.MustCompile(`<input[^>]*>`)
	inputName  = regexp.MustCompile(`\bname="([^"]*)"`)
	inputValue = regexp.MustCompile(`\bvalue="([^"]*)"`)
	tags       = regexp.MustCompile(`<[^>]*>|\s+`)
)

// words is what a page of the provider says, without its markup, cut
// short: for a failure message. Only pages of errors and confirmations are
// shown, which carry no token.
func words(s string) string {
	s = strings.TrimSpace(tags.ReplaceAllString(s, " "))
	if len(s) > 300 {
		s = s[:300]
	}
	return s
}

// form reads the first form of a page: where it posts, resolved against
// the page's address, and the values of its named inputs.
func form(at *url.URL, body string) (action string, values url.Values, ok bool) {
	m := formAction.FindStringSubmatch(body)
	if m == nil {
		return "", nil, false
	}
	u, err := at.Parse(html.UnescapeString(m[1]))
	if err != nil {
		return "", nil, false
	}
	values = url.Values{}
	for _, in := range formInput.FindAllString(body, -1) {
		if n := inputName.FindStringSubmatch(in); n != nil {
			v := ""
			if m := inputValue.FindStringSubmatch(in); m != nil {
				v = html.UnescapeString(m[1])
			}
			values.Set(html.UnescapeString(n[1]), v)
		}
	}
	return u.String(), values, true
}

// toCallback follows a sign-in from start (the hub's login path, or an
// authorization request the test made) through the provider as person,
// filling in its login form when it shows one, and returns the address the
// provider sends the browser back to at the hub's callback. It does not
// call the callback. When the provider stops at a page without a form, it
// returns "" and what the page says.
func (b *idpBrowser) toCallback(start, person string) (callback, stuck string) {
	t := b.d.t
	t.Helper()
	p := b.d.people[person]
	origin := b.d.origin()
	next := start
	for step := 0; step < 12; step++ {
		if strings.HasPrefix(next, idpPublicURL+auth.CallbackPath+"?") {
			return next, ""
		}
		if strings.HasPrefix(next, "/") {
			next = origin + next
		}
		if !strings.HasPrefix(next, origin+"/") && !strings.HasPrefix(next, b.hubURL+"/") {
			t.Fatalf("%s: the browser is sent to %s, neither %s nor the hub", person, redacted(next), b.d.name)
		}
		resp := b.send(http.MethodGet, next, nil)
		switch resp.StatusCode {
		case http.StatusFound, http.StatusSeeOther:
			_ = resp.Body.Close()
			next = resp.Header.Get("Location")
			continue
		case http.StatusOK:
		default:
			t.Fatalf("%s: %s answered %d at %s: %s", person, b.d.name, resp.StatusCode, redacted(next), words(page(resp)))
		}
		body := page(resp)
		action, values, ok := form(resp.Request.URL, body)
		if !ok {
			return "", words(body)
		}
		// Dex names the field "login", Keycloak "username"; each ignores
		// the other's.
		values.Set("login", p.email)
		values.Set("username", p.username)
		values.Set("password", p.password)
		resp = b.send(http.MethodPost, action, values)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusSeeOther && resp.StatusCode != http.StatusFound {
			t.Fatalf("%s: %s answered the login form with %d", person, b.d.name, resp.StatusCode)
		}
		next = resp.Header.Get("Location")
	}
	t.Fatalf("%s: the sign-in did not come back to the hub within 12 steps", person)
	return "", ""
}

// signIn goes through the hub's sign-in as person and returns the hub's
// answer to the callback.
func (b *idpBrowser) signIn(person string) *http.Response {
	t := b.d.t
	t.Helper()
	resp := b.send(http.MethodGet, b.hubURL+auth.LoginPath+"?return_to=%2Fclusters", nil)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther {
		t.Fatalf("%s: /auth/login answered %d", person, resp.StatusCode)
	}
	callback, stuck := b.toCallback(resp.Header.Get("Location"), person)
	if callback == "" {
		t.Fatalf("%s: %s showed a page without a form: %s", person, b.d.name, stuck)
	}
	return b.send(http.MethodGet, callback, nil)
}

// signedIn signs person in and fails unless the hub gave a session.
func (b *idpBrowser) signedIn(person string, h *idpHub) {
	b.d.t.Helper()
	resp := b.signIn(person)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther || b.hub[auth.SessionCookie] == "" || resp.Header.Get("Location") != "/clusters" {
		b.d.t.Fatalf("%s: the callback answered %d to %s, session cookie %v; hub log:\n%s", person, resp.StatusCode,
			redacted(resp.Header.Get("Location")), b.hub[auth.SessionCookie] != "", h.logs)
	}
}

// api calls the hub's API with this browser's session and returns the
// status and the body.
func (b *idpBrowser) api(method, path, body string, header ...string) (int, []byte, http.Header) {
	b.d.t.Helper()
	req, _ := http.NewRequest(method, b.hubURL+path, strings.NewReader(body))
	if v := b.hub[auth.SessionCookie]; v != "" {
		req.AddCookie(&http.Cookie{Name: auth.SessionCookie, Value: v})
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	for i := 0; i+1 < len(header); i += 2 {
		req.Header.Set(header[i], header[i+1])
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		b.d.t.Fatal(err)
	}
	defer resp.Body.Close()
	out, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	return resp.StatusCode, out, resp.Header
}

// me reads GET /me: the subject, the groups the hub holds and the state of
// the groups claim at the sign-in.
func (b *idpBrowser) me() (subject string, groups []string, claim string) {
	b.d.t.Helper()
	status, body, _ := b.api(http.MethodGet, "/api/v1alpha1/me", "")
	var m struct {
		Person *struct {
			Subject string   `json:"subject"`
			Issuer  string   `json:"issuer"`
			Groups  []string `json:"groups"`
			Claim   string   `json:"groupsClaim"`
		} `json:"person"`
	}
	if status != http.StatusOK || json.Unmarshal(body, &m) != nil || m.Person == nil {
		b.d.t.Fatalf("GET /me: %d, %s", status, body)
	}
	if m.Person.Issuer != b.d.issuer {
		b.d.t.Errorf("GET /me names the issuer %q, want %q", m.Person.Issuer, b.d.issuer)
	}
	return m.Person.Subject, m.Person.Groups, m.Person.Claim
}

// bind creates a role binding as this browser's person and returns its id
// and ETag.
func (b *idpBrowser) bind(subject string) (id, etag string) {
	b.d.t.Helper()
	status, body, header := b.api(http.MethodPost, "/api/v1alpha1/role-bindings", `{"subject":`+subject+`,"role":"viewer","scope":"fleet","clusterIds":[]}`)
	var rb struct{ Id string }
	if status != http.StatusCreated || json.Unmarshal(body, &rb) != nil || rb.Id == "" {
		b.d.t.Fatalf("create a role binding for %s: %d %s", subject, status, body)
	}
	return rb.Id, header.Get("ETag")
}

func (b *idpBrowser) unbind(id, etag string) {
	b.d.t.Helper()
	if status, body, _ := b.api(http.MethodDelete, "/api/v1alpha1/role-bindings/"+id, "", "If-Match", etag); status != http.StatusNoContent {
		b.d.t.Fatalf("delete the role binding: %d %s", status, body)
	}
}

func (b *idpBrowser) clusters() int {
	b.d.t.Helper()
	status, _, _ := b.api(http.MethodGet, "/api/v1alpha1/clusters", "")
	return status
}

// logout posts the hub's sign-out as the console's form does and returns
// where the hub sends the browser.
func (b *idpBrowser) logout() string {
	b.d.t.Helper()
	before := b.hub[auth.SessionCookie]
	resp := b.send(http.MethodPost, b.hubURL+auth.LogoutPath, nil)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther || b.hub[auth.SessionCookie] != "" {
		b.d.t.Fatalf("sign-out: %d, the session cookie removed: %v", resp.StatusCode, b.hub[auth.SessionCookie] == "")
	}
	b.hub[auth.SessionCookie] = before // to show it no longer works
	return resp.Header.Get("Location")
}

// jwtShaped matches the start of a signed JWT: a header and a payload,
// both JSON objects in base64url. ID, access, refresh and offline tokens of
// both providers have this shape.
var jwtShaped = regexp.MustCompile(`eyJ[A-Za-z0-9_-]+\.eyJ[A-Za-z0-9_-]+\.`)

// noSecretIn fails when the log of a hub holds the client secret, an ID
// token the provider issued, anything shaped like a token (also those the
// test never sees: the access and refresh tokens the hub was given), or a
// person's password.
func (d *idpStand) noSecretIn(h *idpHub, idTokens ...string) {
	d.t.Helper()
	logs := h.logs.String()
	for _, s := range append([]string{d.secret}, idTokens...) {
		if s != "" && strings.Contains(logs, s) {
			d.t.Error("the hub's log holds the client secret or an ID token")
		}
	}
	if n := len(jwtShaped.FindAllString(logs, -1)); n > 0 {
		d.t.Errorf("the hub's log holds %d strings shaped like a token (a JWT)", n)
	}
	for _, p := range d.people {
		if strings.Contains(logs, p.password) {
			d.t.Error("the hub's log holds a password of the provider")
		}
	}
}

// asksForPassword starts a sign-in and says whether the provider shows its
// login form, rather than sending the browser straight back with a code.
func (b *idpBrowser) asksForPassword() bool {
	t := b.d.t
	t.Helper()
	resp := b.send(http.MethodGet, b.hubURL+auth.LoginPath, nil)
	_ = resp.Body.Close()
	next := resp.Header.Get("Location")
	origin := b.d.origin()
	for step := 0; step < 10; step++ {
		if strings.HasPrefix(next, idpPublicURL+auth.CallbackPath+"?") {
			return false
		}
		if strings.HasPrefix(next, "/") {
			next = origin + next
		}
		resp := b.send(http.MethodGet, next, nil)
		body := page(resp)
		switch resp.StatusCode {
		case http.StatusFound, http.StatusSeeOther:
			next = resp.Header.Get("Location")
		case http.StatusOK:
			return strings.Contains(body, `name="password"`)
		default:
			t.Fatalf("%s answered %d at %s: %s", b.d.name, resp.StatusCode, redacted(next), words(body))
		}
	}
	t.Fatal(errors.New("the sign-in went round more than 10 times"))
	return false
}

// cliLogin runs minosctl login's browser leg as person, in a browser of its
// own, against the hub h: /auth/cli, the provider, the callback, the page's
// link (taken by the test: nothing listens on the port), and the exchange as
// minosctl makes it. It returns the login token, or "" after a failure.
func (d *idpStand) cliLogin(h *idpHub, person string) string {
	t := d.t
	t.Helper()
	b := d.browser(h)
	c := newCLIStart(52000)
	resp := b.send(http.MethodGet, h.url+auth.CLILoginPath+"?"+c.query().Encode(), nil)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusSeeOther {
		t.Errorf("%s: %s answered %d", person, auth.CLILoginPath, resp.StatusCode)
		return ""
	}
	callback, stuck := b.toCallback(resp.Header.Get("Location"), person)
	if callback == "" {
		t.Errorf("%s: %s showed a page without a form: %s", person, d.name, stuck)
		return ""
	}
	resp = b.send(http.MethodGet, callback, nil)
	body := page(resp)
	m := loopbackLink.FindStringSubmatch(body)
	if resp.StatusCode != http.StatusOK || m == nil {
		t.Errorf("%s: the callback answered %d without the link to minosctl; hub log:\n%s", person, resp.StatusCode, h.logs)
		return ""
	}
	if b.hub[auth.SessionCookie] != "" {
		t.Errorf("%s: a sign-in for minosctl gave the browser a session", person)
	}
	link, err := url.Parse(strings.ReplaceAll(m[1], "&amp;", "&"))
	if err != nil || link.Scheme != "http" || link.Host != "127.0.0.1:52000" || link.Path != auth.CLICallbackPath || link.Query().Get("state") != c.state {
		t.Errorf("%s: the link leads to %s, not to minosctl with its state", person, redacted(m[1]))
		return ""
	}
	ex, _ := json.Marshal(map[string]any{"code": link.Query().Get("code"), "codeVerifier": c.verifier, "port": c.port})
	status, out := bearerCall(t, h.url, http.MethodPost, "/api/v1alpha1/login-tokens", "", string(ex))
	var issued struct {
		Secret string `json:"secret"`
		Kind   string `json:"kind"`
	}
	if status != http.StatusOK || json.Unmarshal([]byte(out), &issued) != nil || issued.Kind != "login" || issued.Secret == "" {
		t.Errorf("%s: the exchange answered %d, kind %q", person, status, issued.Kind)
		return ""
	}
	if strings.Contains(h.logs.String(), issued.Secret) || strings.Contains(h.logs.String(), link.Query().Get("code")) {
		t.Errorf("%s: the hub's log holds the login code or token", person)
	}
	return issued.Secret
}

// bearerCall calls the hub's API with a token ("" for none) and returns the
// status and the body.
func bearerCall(t *testing.T, hubURL, method, path, token, body string) (int, string) {
	t.Helper()
	req, _ := http.NewRequest(method, hubURL+path, strings.NewReader(body))
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	out, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	return resp.StatusCode, string(out)
}
