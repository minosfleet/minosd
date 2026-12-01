package auth_test

import (
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/auth"
)

// The sign-in against Keycloak, in a container that make
// auth-keycloak-test starts and names in these variables. The container
// waits for its files, which this test writes: a TLS certificate for the
// address the hub reaches it at, the address itself (Keycloak's hostname,
// hence the issuer), and a realm to import at start. The realm has three
// clients that differ only in their groups mapper, and three people with
// passwords made for this run, given to Keycloak as PBKDF2 hashes. The
// client secret is made by make, given to Keycloak in its environment (the
// realm file names the variable, which Keycloak resolves at import) and to
// the hub as a file. A test without the container is skipped, unless
// MINOSD_REQUIRE_KEYCLOAK is set.
//
// Besides what it checks, the test logs what it finds out about Keycloak
// on lines that start with "keycloak:": the documentation of the sign-in
// is written from them.
const (
	envKCAddr       = "MINOSD_TEST_KC_ADDR"        // host:port the hub and the browser reach Keycloak at
	envKCContainer  = "MINOSD_TEST_KC_CONTAINER"   // the container's name, for docker cp
	envKCSecretFile = "MINOSD_TEST_KC_SECRET_FILE" // the client secret, one line, mode 0600
	envRequireKC    = "MINOSD_REQUIRE_KEYCLOAK"

	kcRealm = "minosd"
	// The three clients: a Group Membership mapper with "Full group path"
	// on, the same mapper with it off, and no mapper.
	kcClientPath = "minosd-kc-path"
	kcClientName = "minosd-kc-name"
	kcClientNone = "minosd-kc-none"
)

func newKeycloakStand(t *testing.T) *idpStand {
	t.Helper()
	addr, name, secretFile := os.Getenv(envKCAddr), os.Getenv(envKCContainer), os.Getenv(envKCSecretFile)
	if addr == "" || name == "" || secretFile == "" {
		if os.Getenv(envRequireKC) != "" {
			t.Fatalf("%s is set but %s, %s or %s is not: there is no Keycloak to sign in at", envRequireKC, envKCAddr, envKCContainer, envKCSecretFile)
		}
		t.Skipf("no Keycloak: make auth-keycloak-test runs this test")
	}
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		t.Fatalf("%s is not host:port", envKCAddr)
	}
	secret, err := os.ReadFile(secretFile)
	if err != nil || len(strings.TrimSpace(string(secret))) < 32 {
		t.Fatalf("the client secret file cannot be read, or is too short")
	}
	d := &idpStand{t: t, name: "Keycloak", issuer: "https://" + addr + "/realms/" + kcRealm, secret: strings.TrimSpace(string(secret)),
		secretF: secretFile, dir: t.TempDir(), people: map[string]idpPerson{}}
	// Groups as Keycloak holds them, by path: ops at the top, dev inside
	// eng, so that "Full group path" shows on both.
	for _, p := range []idpPerson{
		{username: "admin"},
		{username: "ops", groups: []string{"/ops"}},
		{username: "dev", groups: []string{"/eng/dev"}},
	} {
		p.email = p.username + "@minosd.test"
		p.userID = uuid(t)
		p.sub = p.userID // Keycloak's subject is the user's id, which the import keeps
		p.password = randomText()
		d.people[p.username] = p
	}

	conf := d.confDir()
	caPEM, certPEM, keyPEM := testTLS(t, host)
	d.caFile = filepath.Join(d.dir, "kc-ca.pem")
	writeFile(t, d.caFile, caPEM, 0o600)
	writeFile(t, filepath.Join(conf, "tls.crt"), certPEM, 0o644)
	writeFile(t, filepath.Join(conf, "tls.key"), keyPEM, 0o644)
	writeFile(t, filepath.Join(conf, "hostname"), []byte("https://"+addr+"\n"), 0o644)
	writeFile(t, filepath.Join(conf, "realm.json"), d.keycloakRealm(), 0o644)
	d.copyIn(name, conf)
	// Keycloak builds itself at the first start of the container and
	// imports the realm: slower than Dex.
	d.waitForDiscovery(240 * time.Second)
	return d
}

// keycloakRealm is the realm to import.
func (d *idpStand) keycloakRealm() []byte {
	t := d.t
	var users []map[string]any
	for _, p := range d.people {
		salt := make([]byte, 16)
		_, _ = rand.Read(salt)
		const iterations = 210000 // Keycloak's default for pbkdf2-sha512
		hash, err := pbkdf2.Key(sha512.New, p.password, salt, iterations, 64)
		if err != nil {
			t.Fatal(err)
		}
		secretData, _ := json.Marshal(map[string]any{"value": base64.StdEncoding.EncodeToString(hash), "salt": base64.StdEncoding.EncodeToString(salt), "additionalParameters": map[string]any{}})
		credentialData, _ := json.Marshal(map[string]any{"hashIterations": iterations, "algorithm": "pbkdf2-sha512", "additionalParameters": map[string]any{}})
		u := map[string]any{
			"id": p.userID, "username": p.username, "email": p.email, "emailVerified": true,
			// Without a first and a last name Keycloak's user profile asks
			// for them at the first sign-in.
			"firstName": p.username, "lastName": "Test", "enabled": true,
			// A user made in the admin console has the realm's default
			// roles, offline_access among them; an imported one has only
			// the roles it lists, and Keycloak then refuses an offline
			// token ("Offline tokens not allowed for the user or client").
			"realmRoles":  []string{"default-roles-" + kcRealm},
			"credentials": []map[string]any{{"type": "password", "secretData": string(secretData), "credentialData": string(credentialData)}},
		}
		if p.groups != nil {
			u["groups"] = p.groups
		}
		users = append(users, u)
	}
	mapper := func(fullPath bool) []map[string]any {
		return []map[string]any{{
			"name": "groups", "protocol": "openid-connect", "protocolMapper": "oidc-group-membership-mapper",
			"config": map[string]any{"claim.name": "groups", "full.path": fmt.Sprint(fullPath),
				"id.token.claim": "true", "access.token.claim": "true", "userinfo.token.claim": "true"},
		}}
	}
	client := func(id string, mappers []map[string]any) map[string]any {
		c := map[string]any{
			"clientId": id, "enabled": true, "protocol": "openid-connect",
			"publicClient": false, "clientAuthenticatorType": "client-secret",
			// Resolved by Keycloak from its environment at import: the
			// realm file, which any user of the container may read, holds
			// the variable's name, not the value. The value is in make's
			// two files (0600 in a 0700 directory) and in the container's
			// environment.
			"secret":              "${MINOSD_KC_CLIENT_SECRET}",
			"standardFlowEnabled": true, "directAccessGrantsEnabled": false, "implicitFlowEnabled": false,
			"redirectUris": []string{idpPublicURL + auth.CallbackPath},
			"webOrigins":   []string{},
			"attributes": map[string]any{
				"post.logout.redirect.uris":  idpPublicURL + auth.PostLogoutPath,
				"pkce.code.challenge.method": "S256",
				"use.refresh.tokens":         "true",
			},
		}
		if mappers != nil {
			c["protocolMappers"] = mappers
		}
		return c
	}
	realm, err := json.MarshalIndent(map[string]any{
		"realm": kcRealm, "enabled": true, "sslRequired": "all",
		"groups": []map[string]any{{"name": "ops"}, {"name": "eng", "subGroups": []map[string]any{{"name": "dev"}}}},
		"users":  users,
		"clients": []map[string]any{
			client(kcClientPath, mapper(true)),
			client(kcClientName, mapper(false)),
			client(kcClientNone, nil),
		},
	}, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	return realm
}

func uuid(t *testing.T) string {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:])
}

// fact logs what the test found out about Keycloak.
func fact(t *testing.T, format string, args ...any) {
	t.Helper()
	t.Logf("keycloak: "+format, args...)
}

// TestKeycloakSignIn signs people in at a real Keycloak through the hub as
// the binary starts it: groups from a Group Membership mapper with and
// without the full path, no mapper, a groups scope Keycloak does not know,
// sign-out with and without the ID token as a hint, what Keycloak issues
// besides the ID token, and what asking for offline_access costs.
func TestKeycloakSignIn(t *testing.T) {
	d := newKeycloakStand(t)
	store := t.TempDir()

	// a. "Full group path" on: the claim carries the path, and the hub
	// takes it as sent. A binding to "ops" grants nothing; one to "/ops"
	// grants.
	// The hubs of parts a to c leave offline_access out, so that the
	// person's Keycloak session stays for the checks of sign-out; part f
	// shows what asking for it costs.
	h := d.startHub(store, kcClientPath, "--oidc-scopes", "profile,email", "--oidc-offline-access", "false")
	admin, ops, dev := d.browser(h), d.browser(h), d.browser(h)
	admin.signedIn("admin", h)
	ops.signedIn("ops", h)
	dev.signedIn("dev", h)
	for _, c := range []struct {
		b      *idpBrowser
		person string
		want   []string
	}{{ops, "ops", []string{"/ops"}}, {dev, "dev", []string{"/eng/dev"}}} {
		subject, groups, claim := c.b.me()
		if subject != d.people[c.person].sub {
			t.Errorf("%s: /me names the subject %q, want the user's id %q", c.person, subject, d.people[c.person].sub)
		}
		if !slices.Equal(groups, c.want) || claim != "present" {
			t.Errorf("%s, full path on: /me shows the groups %q, the claim %q; want %q, present", c.person, groups, claim, c.want)
		}
		fact(t, "full path on: %s is in %q; the groups claim is %s", c.person, groups, claim)
	}
	// Keycloak leaves the claim out for a person in no group: /me then
	// says absent, as it does for a client without the mapper.
	if _, groups, claim := admin.me(); len(groups) != 0 || claim != "absent" {
		t.Errorf("full path on, a person in no group: the groups %q, the claim %q; want none, absent", groups, claim)
	} else {
		fact(t, "a person in no group: no groups claim at all (/me says %s)", claim)
	}

	if got := admin.clusters(); got != http.StatusOK {
		t.Fatalf("the bootstrap admin reads the clusters: %d", got)
	}
	id, etag := admin.bind(`{"kind":"group","id":"ops"}`)
	if got := ops.clusters(); got != http.StatusForbidden {
		t.Errorf("full path on, a binding to the group ops: ops gets %d, want 403 (the claim says /ops)", got)
	}
	admin.unbind(id, etag)
	id, etag = admin.bind(`{"kind":"group","id":"/ops"}`)
	if got := ops.clusters(); got != http.StatusOK {
		t.Errorf("full path on, a binding to the group /ops: ops gets %d, want 200", got)
	}
	if got := dev.clusters(); got != http.StatusForbidden {
		t.Errorf("full path on, a binding to the group /ops: dev gets %d, want 403", got)
	}
	admin.unbind(id, etag)

	// d. What Keycloak issues to a client besides the ID token: the test
	// is the client here, with the hub's scopes and with offline_access.
	probe := d.browser(h)
	for _, scope := range []string{"openid profile email", "openid profile email offline_access"} {
		tok := probe.tokens("ops", kcClientPath, scope)
		fact(t, "scope %q: refresh token %v, its typ %q, refresh_expires_in %v, scope granted %q",
			scope, tok.refresh, tok.refreshTyp, tok.refreshExpiresIn, tok.scope)
		if !tok.refresh {
			t.Errorf("scope %q: Keycloak issued no refresh token", scope)
		}
		if offline := strings.Contains(scope, "offline_access"); offline != (tok.refreshTyp == "Offline") {
			t.Errorf("scope %q: the refresh token's typ is %q", scope, tok.refreshTyp)
		}
	}

	// c. Sign-out with the ID token as the hint: Keycloak ends its session
	// without asking and sends the browser back to the hub.
	if dev.asksForPassword() {
		t.Fatal("Keycloak asked dev for the password again while its session was there: the check after sign-out would prove nothing")
	}
	to := dev.logout()
	u, err := url.Parse(to)
	if err != nil || !strings.HasPrefix(to, d.issuer+"/protocol/openid-connect/logout?") {
		t.Fatalf("sign-out sends the browser to %s, want Keycloak's end_session_endpoint", redacted(to))
	}
	idToken := u.Query().Get("id_token_hint")
	if idToken == "" || u.Query().Get("client_id") != kcClientPath || u.Query().Get("post_logout_redirect_uri") != idpPublicURL+auth.PostLogoutPath {
		t.Errorf("sign-out at Keycloak: %s", hint(to, idToken))
	}
	if got := dev.clusters(); got != http.StatusUnauthorized {
		t.Errorf("dev's session after sign-out: %d, want 401", got)
	}
	resp := dev.send(http.MethodGet, to, nil)
	body := page(resp)
	fact(t, "sign-out with id_token_hint: %d to %s", resp.StatusCode, redacted(resp.Header.Get("Location")))
	if resp.StatusCode != http.StatusFound && resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != idpPublicURL+auth.PostLogoutPath {
		t.Errorf("Keycloak answered the sign-out with the hint with %d to %s: %s", resp.StatusCode, redacted(resp.Header.Get("Location")), words(body))
	}
	if !dev.asksForPassword() {
		t.Error("after the sign-out at Keycloak, a new sign-in did not ask for the password: Keycloak's session is still there")
	}
	h.stop()
	d.noSecretIn(h, idToken)

	// c. A hub that restarted no longer holds the ID token: its sign-out
	// goes to Keycloak with client_id and post_logout_redirect_uri only.
	h2 := d.startHub(store, kcClientPath, "--oidc-scopes", "profile,email", "--oidc-offline-access", "false")
	ops.hubURL = h2.url
	ops.hub = map[string]string{auth.SessionCookie: ops.hub[auth.SessionCookie]}
	if ops.asksForPassword() {
		t.Fatal("Keycloak asked ops for the password again while its session was there: the check after sign-out would prove nothing")
	}
	to = ops.logout()
	if u, err := url.Parse(to); err != nil || u.Query().Has("id_token_hint") || u.Query().Get("client_id") != kcClientPath {
		t.Fatalf("sign-out after a restart: %s", hint(to, ""))
	}
	resp = ops.send(http.MethodGet, to, nil)
	confirm := page(resp)
	if action, values, ok := form(resp.Request.URL, confirm); resp.StatusCode == http.StatusOK && ok {
		fact(t, "sign-out without id_token_hint: a page asks to confirm (%d, a form to %s)", resp.StatusCode, redacted(action))
		resp = ops.send(http.MethodPost, action, values)
		_ = resp.Body.Close()
		fact(t, "the confirmed sign-out without id_token_hint: %d to %s", resp.StatusCode, redacted(resp.Header.Get("Location")))
		if resp.StatusCode != http.StatusFound && resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != idpPublicURL+auth.PostLogoutPath {
			t.Errorf("Keycloak answered the confirmed sign-out with %d to %s", resp.StatusCode, redacted(resp.Header.Get("Location")))
		}
	} else {
		t.Errorf("Keycloak answered a sign-out without the hint with %d, not a page to confirm", resp.StatusCode)
	}
	if !ops.asksForPassword() {
		t.Error("after the sign-out without the hint, a new sign-in did not ask for the password: Keycloak's session is still there")
	}
	h2.stop()
	d.noSecretIn(h2, idToken)

	// a. "Full group path" off: the group's own name, without its parents.
	h3 := d.startHub(store, kcClientName, "--oidc-scopes", "profile,email")
	admin3, ops3, dev3 := d.browser(h3), d.browser(h3), d.browser(h3)
	admin3.signedIn("admin", h3)
	ops3.signedIn("ops", h3)
	dev3.signedIn("dev", h3)
	for _, c := range []struct {
		b      *idpBrowser
		person string
		want   []string
	}{{ops3, "ops", []string{"ops"}}, {dev3, "dev", []string{"dev"}}} {
		_, groups, claim := c.b.me()
		if !slices.Equal(groups, c.want) || claim != "present" {
			t.Errorf("%s, full path off: /me shows the groups %q, the claim %q; want %q, present", c.person, groups, claim, c.want)
		}
		fact(t, "full path off: %s is in %q; the groups claim is %s", c.person, groups, claim)
	}
	id, etag = admin3.bind(`{"kind":"group","id":"ops"}`)
	if got := ops3.clusters(); got != http.StatusOK {
		t.Errorf("full path off, a binding to the group ops: ops gets %d, want 200", got)
	}
	if got := dev3.clusters(); got != http.StatusForbidden {
		t.Errorf("full path off, a binding to the group ops: dev gets %d, want 403", got)
	}
	admin3.unbind(id, etag)
	id, etag = admin3.bind(`{"kind":"group","id":"/ops"}`)
	if got := ops3.clusters(); got != http.StatusForbidden {
		t.Errorf("full path off, a binding to the group /ops: ops gets %d, want 403 (the claim says ops)", got)
	}
	admin3.unbind(id, etag)

	// A groups scope Keycloak does not know, as an owner might copy from
	// the setup for Dex.
	d.noSecretIn(h3)
	h3.stop()
	h4 := d.startHub(store, kcClientName, "--oidc-scopes", "profile,email,groups")
	probe4 := d.browser(h4)
	resp = probe4.send(http.MethodGet, h4.url+auth.LoginPath, nil)
	_ = resp.Body.Close()
	// Keycloak refuses the whole request, before any password, with
	// invalid_scope; the hub refuses the callback and logs the code.
	callback, stuck := probe4.toCallback(resp.Header.Get("Location"), "ops")
	cu, _ := url.Parse(callback)
	if callback == "" || cu.Query().Get("error") != "invalid_scope" || cu.Query().Has("code") {
		t.Errorf("an unknown scope groups: Keycloak came back to %s (stopped at: %q), want the error invalid_scope", redacted(callback), stuck)
	} else {
		resp = probe4.send(http.MethodGet, callback, nil)
		_ = resp.Body.Close()
		fact(t, "an unknown scope \"groups\": back at the callback with error %q and no code; the hub answers %d", cu.Query().Get("error"), resp.StatusCode)
		if resp.StatusCode != http.StatusBadRequest || probe4.hub[auth.SessionCookie] != "" || !strings.Contains(h4.logs.String(), "invalid_scope") {
			t.Errorf("an unknown scope groups: the hub answered %d, a session %v, the code in its log %v; want 400, none, yes",
				resp.StatusCode, probe4.hub[auth.SessionCookie] != "", strings.Contains(h4.logs.String(), "invalid_scope"))
		}
	}
	h4.stop()
	d.noSecretIn(h4)

	// b. No mapper: no groups claim, and a binding to a group grants
	// nothing.
	h5 := d.startHub(store, kcClientNone, "--oidc-scopes", "profile,email")
	admin5, ops5 := d.browser(h5), d.browser(h5)
	admin5.signedIn("admin", h5)
	ops5.signedIn("ops", h5)
	if _, groups, claim := ops5.me(); len(groups) != 0 || claim != "absent" {
		t.Errorf("no mapper: the groups %q, the claim %q; want none, absent", groups, claim)
	} else {
		fact(t, "no mapper: no groups, the groups claim is %s", claim)
	}
	id, etag = admin5.bind(`{"kind":"group","id":"/ops"}`)
	if got := ops5.clusters(); got != http.StatusForbidden {
		t.Errorf("no mapper, a binding to the group /ops: ops gets %d, want 403", got)
	}
	admin5.unbind(id, etag)
	h5.stop()

	// f. offline_access asked (the default): Keycloak since 26.1 ends the
	// SSO session a sign-in made once it issues the offline token, so the
	// next sign-in asks for the password. This is the documented price of
	// the default; with --oidc-offline-access false (parts a to c) it does
	// not ask.
	h6 := d.startHub(t.TempDir(), kcClientPath, "--oidc-scopes", "profile,email")
	dev6 := d.browser(h6)
	dev6.signedIn("dev", h6)
	if !dev6.asksForPassword() {
		t.Error("offline_access asked: the next sign-in at Keycloak did not ask for the password; the docs say it does")
	} else {
		fact(t, "offline_access asked: the next sign-in asks for the password (no SSO session left)")
	}
	h6.stop()
	d.noSecretIn(h6)
	d.noSecretIn(h5)
}

// kcTokens is what the test reads of a token response: never a token's
// value, only whether a refresh token came and what kind it is.
type kcTokens struct {
	refresh          bool
	refreshTyp       string
	refreshExpiresIn any
	scope            string
}

// tokens signs person in at Keycloak as the client clientID with scope,
// the test itself being the client, and exchanges the code.
func (b *idpBrowser) tokens(person, clientID, scope string) kcTokens {
	t := b.d.t
	t.Helper()
	var disc struct {
		Authorization string `json:"authorization_endpoint"`
		Token         string `json:"token_endpoint"`
	}
	resp := b.send(http.MethodGet, b.d.issuer+"/.well-known/openid-configuration", nil)
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&disc); err != nil {
		t.Fatalf("Keycloak's discovery document: %v", err)
	}
	_ = resp.Body.Close()
	state, nonce, verifier := randomText(), randomText(), randomText()+randomText()
	sum := sha256.Sum256([]byte(verifier))
	q := url.Values{
		"response_type": {"code"}, "client_id": {clientID}, "scope": {scope},
		"redirect_uri": {idpPublicURL + auth.CallbackPath}, "state": {state}, "nonce": {nonce},
		"code_challenge": {base64.RawURLEncoding.EncodeToString(sum[:])}, "code_challenge_method": {"S256"},
	}
	callback, stuck := b.toCallback(disc.Authorization+"?"+q.Encode(), person)
	if callback == "" {
		t.Fatalf("scope %q: Keycloak stopped at a page: %s", scope, stuck)
	}
	cu, err := url.Parse(callback)
	if err != nil || cu.Query().Get("state") != state || cu.Query().Get("code") == "" {
		t.Fatalf("scope %q: Keycloak came back without a code or with another state (error %q)", scope, cu.Query().Get("error"))
	}
	req, _ := http.NewRequest(http.MethodPost, disc.Token, strings.NewReader(url.Values{
		"grant_type": {"authorization_code"}, "code": {cu.Query().Get("code")},
		"redirect_uri": {idpPublicURL + auth.CallbackPath}, "code_verifier": {verifier},
	}.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.SetBasicAuth(url.QueryEscape(clientID), url.QueryEscape(b.d.secret))
	resp, err = b.d.client(nil).Do(req)
	if err != nil {
		t.Fatalf("scope %q: the token request failed", scope)
	}
	var tr struct {
		Refresh          string `json:"refresh_token"`
		RefreshExpiresIn any    `json:"refresh_expires_in"`
		Scope            string `json:"scope"`
		Error            string `json:"error"`
	}
	err = json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&tr)
	_ = resp.Body.Close()
	if err != nil || resp.StatusCode != http.StatusOK {
		t.Fatalf("scope %q: the token endpoint answered %d, error %q", scope, resp.StatusCode, tr.Error)
	}
	out := kcTokens{refresh: tr.Refresh != "", refreshExpiresIn: tr.RefreshExpiresIn, scope: tr.Scope}
	// Keycloak's refresh tokens are JWTs; their "typ" says Refresh or
	// Offline. Only that claim is read.
	if parts := strings.Split(tr.Refresh, "."); len(parts) == 3 {
		var claims struct {
			Typ string `json:"typ"`
		}
		if raw, err := base64.RawURLEncoding.DecodeString(parts[1]); err == nil && json.Unmarshal(raw, &claims) == nil {
			out.refreshTyp = claims.Typ
		}
	}
	return out
}
