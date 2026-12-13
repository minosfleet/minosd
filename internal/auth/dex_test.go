package auth_test

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"

	"github.com/minosfleet/minosd/internal/auth"
)

// The sign-in against a real identity provider: Dex, in a container that
// make auth-dex-test starts and names in these variables. The container
// waits for its configuration, which this test writes: a TLS certificate
// for the address the hub reaches it at, the hub's client, and three people
// with passwords made for this run. The client secret is made by make, given
// to Dex in its environment and to the hub as a file; the test reads it only
// to look for it where it must not be. A test without the container is
// skipped, unless MINOSD_REQUIRE_DEX is set.
const (
	envDexAddr       = "MINOSD_TEST_DEX_ADDR"        // host:port the hub and the browser reach Dex at
	envDexContainer  = "MINOSD_TEST_DEX_CONTAINER"   // the container's name, for docker cp
	envDexSecretFile = "MINOSD_TEST_DEX_SECRET_FILE" // the client secret, one line, mode 0600
	envRequireDex    = "MINOSD_REQUIRE_DEX"

	dexClientID = "minosd-dex-test"
	// dexConnector is the id Dex gives its password database as a
	// connector; it is part of every subject Dex issues for it.
	dexConnector = "local"

	// dexRefreshLife is how long Dex honours a refresh token after the
	// sign-in that gave it.
	dexRefreshLife = 20 * time.Second
)

// dexSubject is the "sub" Dex puts in the ID tokens of a person of its
// password database: its internal message (user id, connector id) in
// protobuf, base64url without padding.
func dexSubject(userID string) string {
	b := []byte{0x0a, byte(len(userID))}
	b = append(b, userID...)
	b = append(b, 0x12, byte(len(dexConnector)))
	b = append(b, dexConnector...)
	return base64.RawURLEncoding.EncodeToString(b)
}

func newDexStand(t *testing.T) *idpStand {
	t.Helper()
	addr, name, secretFile := os.Getenv(envDexAddr), os.Getenv(envDexContainer), os.Getenv(envDexSecretFile)
	if addr == "" || name == "" || secretFile == "" {
		if os.Getenv(envRequireDex) != "" {
			t.Fatalf("%s is set but %s, %s or %s is not: there is no Dex to sign in at", envRequireDex, envDexAddr, envDexContainer, envDexSecretFile)
		}
		t.Skipf("no Dex: make auth-dex-test runs this test")
	}
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		t.Fatalf("%s is not host:port", envDexAddr)
	}
	secret, err := os.ReadFile(secretFile)
	if err != nil || len(strings.TrimSpace(string(secret))) < 32 {
		t.Fatalf("the client secret file cannot be read, or is too short")
	}
	d := &idpStand{t: t, name: "Dex", issuer: "https://" + addr + "/dex", secret: strings.TrimSpace(string(secret)), secretF: secretFile, dir: t.TempDir(), people: map[string]idpPerson{}}
	for _, p := range []idpPerson{
		{email: "admin@minosd.test", userID: "admin-0001"},
		{email: "ops@minosd.test", userID: "ops-0002", groups: []string{"ops"}},
		{email: "dev@minosd.test", userID: "dev-0003", groups: []string{"dev"}},
	} {
		p.username = strings.Split(p.email, "@")[0]
		p.password = randomText()
		p.sub = dexSubject(p.userID)
		d.people[p.username] = p
	}

	conf := d.confDir()
	caPEM, certPEM, keyPEM := testTLS(t, host)
	d.caFile = filepath.Join(d.dir, "dex-ca.pem")
	writeFile(t, d.caFile, caPEM, 0o600)
	writeFile(t, filepath.Join(conf, "tls.crt"), certPEM, 0o644)
	writeFile(t, filepath.Join(conf, "tls.key"), keyPEM, 0o644)

	var passwords []map[string]any
	for _, p := range d.people {
		hash, err := bcrypt.GenerateFromPassword([]byte(p.password), bcrypt.DefaultCost) // Dex refuses a cost below 10
		if err != nil {
			t.Fatal(err)
		}
		entry := map[string]any{"email": p.email, "username": p.username, "userID": p.userID, "hash": string(hash)}
		if p.groups != nil {
			entry["groups"] = p.groups
		}
		passwords = append(passwords, entry)
	}
	config, _ := json.MarshalIndent(map[string]any{
		"issuer":  d.issuer,
		"storage": map[string]any{"type": "memory"},
		"web":     map[string]any{"https": "0.0.0.0:5556", "tlsCert": "/tmp/minosd/tls.crt", "tlsKey": "/tmp/minosd/tls.key"},
		"logger":  map[string]any{"level": "info", "format": "json"},
		"oauth2":  map[string]any{"skipApprovalScreen": true},
		// A refresh token lasts dexRefreshLife from the sign-in, so that
		// part f sees Dex refuse a refresh; nothing else refreshes.
		"expiry": map[string]any{"refreshTokens": map[string]any{"absoluteLifetime": dexRefreshLife.String()}},
		"staticClients": []map[string]any{{
			"id": dexClientID, "name": "minosd", "secretEnv": "MINOSD_DEX_CLIENT_SECRET",
			"redirectURIs":           []string{idpPublicURL + auth.CallbackPath},
			"postLogoutRedirectURIs": []string{idpPublicURL + auth.PostLogoutPath},
		}},
		"enablePasswordDB": true,
		"staticPasswords":  passwords,
	}, "", "  ")
	writeFile(t, filepath.Join(conf, "config.yaml"), config, 0o644)
	d.copyIn(name, conf)
	d.waitForDiscovery(60 * time.Second)
	return d
}

// TestDexSignIn signs people in at a real Dex through the hub as the binary
// starts it, and checks what the hub makes of them: their groups, a role
// binding to a group, sign-out at the hub and at Dex, and a hub that does
// not ask for groups, and groups read again through Dex's refresh token.
func TestDexSignIn(t *testing.T) {
	d := newDexStand(t)
	store := t.TempDir()
	h := d.startHub(store, dexClientID, "--oidc-scopes", "profile,email,groups")

	admin, ops, dev := d.browser(h), d.browser(h), d.browser(h)
	admin.signedIn("admin", h)
	ops.signedIn("ops", h)
	dev.signedIn("dev", h)

	// a2. minosctl login through Dex: the hub's page, its link to the
	// loopback, and the exchange of the code for a token that acts as the
	// person, which may create a token of its own.
	if token := d.cliLogin(h, "admin"); token != "" {
		// A token's answer names no person (ADR-0045), only the user: the
		// admin who signed in in the browser above.
		_, adminMe, _ := admin.api(http.MethodGet, "/api/v1alpha1/me", "")
		var person struct {
			UserID string `json:"userId"`
		}
		_ = json.Unmarshal(adminMe, &person)
		var me struct {
			Kind   string `json:"kind"`
			UserID string `json:"userId"`
		}
		status, body := bearerCall(t, h.url, http.MethodGet, "/api/v1alpha1/me", token, "")
		if status != http.StatusOK || json.Unmarshal([]byte(body), &me) != nil || me.Kind != "token" || person.UserID == "" || me.UserID != person.UserID {
			t.Errorf("who am I with the login token: %d, kind %q, the admin's user %v", status, me.Kind, me.UserID == person.UserID)
		}
		create := fmt.Sprintf(`{"description":"ci","role":"viewer","scope":"fleet","clusterIds":[],"expiresAt":%q}`, time.Now().Add(time.Hour).UTC().Format(time.RFC3339))
		if status, _ := bearerCall(t, h.url, http.MethodPost, "/api/v1alpha1/tokens", token, create); status != http.StatusCreated {
			t.Errorf("the login token creates a token: %d", status)
		}
	}

	// b. /me shows the subject and the groups as Dex sent them.
	for _, c := range []struct {
		b      *idpBrowser
		person string
	}{{admin, "admin"}, {ops, "ops"}, {dev, "dev"}} {
		subject, groups, claim := c.b.me()
		want := d.people[c.person]
		if subject != want.sub {
			t.Errorf("%s: /me names the subject %q, want %q", c.person, subject, want.sub)
		}
		if !slices.Equal(groups, want.groups) && !(len(groups) == 0 && len(want.groups) == 0) {
			t.Errorf("%s: /me shows the groups %q, Dex holds %q", c.person, groups, want.groups)
		}
		if len(want.groups) > 0 && claim != "present" {
			t.Errorf("%s: /me says the groups claim was %q, want present", c.person, claim)
		}
	}

	// The groups the hub has seen at these sign-ins: ops and dev, one person
	// each, read by the fleet's admin and by nobody else.
	status, body, _ := admin.api(http.MethodGet, "/api/v1alpha1/groups", "")
	var seen struct {
		Items []struct {
			Name  string
			Users int
		}
	}
	if status != http.StatusOK || json.Unmarshal(body, &seen) != nil {
		t.Fatalf("GET /groups as the admin: %d", status)
	}
	counts := map[string]int{}
	for _, g := range seen.Items {
		counts[g.Name] = g.Users
	}
	if counts["ops"] != 1 || counts["dev"] != 1 {
		t.Errorf("GET /groups after the sign-ins of ops and dev: %v, want ops and dev with one person each", counts)
	}
	if status, _, _ := ops.api(http.MethodGet, "/api/v1alpha1/groups", ""); status != http.StatusForbidden {
		t.Errorf("GET /groups as ops, who holds no role: %d, want 403", status)
	}

	// c. A role binding to the group ops gives its people a read of the
	// clusters and nobody else; removing it takes the read away at once.
	if got := admin.clusters(); got != http.StatusOK {
		t.Fatalf("the bootstrap admin reads the clusters: %d", got)
	}
	for _, b := range []*idpBrowser{ops, dev} {
		if got := b.clusters(); got != http.StatusForbidden {
			t.Fatalf("before any role binding: %d, want 403", got)
		}
	}
	id, etag := admin.bind(`{"kind":"group","id":"ops"}`)
	if got := ops.clusters(); got != http.StatusOK {
		t.Errorf("ops, with a role binding to the group ops: %d, want 200", got)
	}
	if got := dev.clusters(); got != http.StatusForbidden {
		t.Errorf("dev, not in the group ops: %d, want 403", got)
	}
	admin.unbind(id, etag)
	if got := ops.clusters(); got != http.StatusForbidden {
		t.Errorf("ops, after the role binding was removed: %d, want 403", got)
	}

	// d. Sign-out. Dex 2.46 advertises end_session_endpoint only with
	// DEX_SESSIONS_ENABLED, which make auth-dex-test sets: the hub then
	// sends the browser there with the session's ID token as the hint, and
	// Dex ends its own session and sends the browser back to the hub.
	if dev.asksForPassword() {
		t.Fatal("Dex asked dev for the password again while its session was there: the check after sign-out would prove nothing")
	}
	to := dev.logout()
	u, err := url.Parse(to)
	if err != nil || u.Scheme+"://"+u.Host+u.Path != d.issuer+"/logout" {
		t.Fatalf("sign-out sends the browser to %s, want Dex's %s/logout", redacted(to), d.issuer)
	}
	idToken := u.Query().Get("id_token_hint")
	if idToken == "" || u.Query().Get("client_id") != dexClientID || u.Query().Get("post_logout_redirect_uri") != idpPublicURL+auth.PostLogoutPath {
		t.Errorf("sign-out at Dex: %s, client_id %q, post_logout_redirect_uri %q", hint(to, ""), u.Query().Get("client_id"), u.Query().Get("post_logout_redirect_uri"))
	}
	if got := dev.clusters(); got != http.StatusUnauthorized {
		t.Errorf("dev's session after sign-out: %d, want 401", got)
	}
	resp := dev.send(http.MethodGet, to, nil)
	if body := page(resp); resp.StatusCode != http.StatusSeeOther && resp.StatusCode != http.StatusFound || resp.Header.Get("Location") != idpPublicURL+auth.PostLogoutPath {
		t.Errorf("Dex answered the sign-out with %d to %s: %s", resp.StatusCode, redacted(resp.Header.Get("Location")), words(body))
	}
	// Dex's own session has ended: a new sign-in asks for the password
	// again (signIn fails unless it fills the form in).
	if !dev.asksForPassword() {
		t.Error("after the sign-out at Dex, a new sign-in did not ask for the password: Dex's session is still there")
	}

	// A hub that restarted no longer holds the ID token: its sign-out goes
	// to Dex without the hint. What Dex 2.46 then does is pinned here.
	ops.hub = map[string]string{auth.SessionCookie: ops.hub[auth.SessionCookie]}
	h.stop()
	d.noSecretIn(h, idToken)

	// e. A hub that does not ask for the groups scope gets no groups from
	// Dex, so a role binding to a group grants its people nothing; /me says
	// the claim was absent.
	h2 := d.startHub(store, dexClientID, "--oidc-scopes", "profile,email")
	ops.hubURL = h2.url
	to = ops.logout()
	if u, err := url.Parse(to); err != nil {
		t.Fatalf("sign-out after a restart sends the browser to %s", redacted(to))
	} else if u.Query().Has("id_token_hint") || u.Query().Has("post_logout_redirect_uri") {
		t.Errorf("sign-out after a restart: %s, post_logout_redirect_uri %q", hint(to, ""), u.Query().Get("post_logout_redirect_uri"))
	}
	resp = ops.send(http.MethodGet, to, nil)
	confirm := page(resp)
	if action, _, ok := form(resp.Request.URL, confirm); resp.StatusCode != http.StatusOK || !ok {
		t.Errorf("Dex answered a sign-out without the hint with %d to %s: %s", resp.StatusCode, redacted(resp.Header.Get("Location")), words(confirm))
	} else {
		// Dex ends its session and shows its own page; without the hint
		// the hub sends no way back, so the browser stays there.
		resp = ops.send(http.MethodPost, action, url.Values{})
		if body := page(resp); resp.StatusCode != http.StatusOK || !strings.Contains(body, "successfully logged out") {
			t.Errorf("Dex answered the confirmed sign-out with %d to %s: %s", resp.StatusCode, redacted(resp.Header.Get("Location")), words(body))
		}
		if !ops.asksForPassword() {
			t.Error("after the confirmed sign-out at Dex, a new sign-in did not ask for the password: Dex's session is still there")
		}
		// Dex now holds no session for this browser: the state in which
		// it refuses a return address without the hint with 400. The
		// hub's address has none, so Dex shows its own page.
		resp = ops.send(http.MethodGet, to, nil)
		if body := page(resp); resp.StatusCode != http.StatusOK {
			t.Errorf("Dex answered the hub's sign-out, with no Dex session left, with %d: %s", resp.StatusCode, words(body))
		}
		u, _ := url.Parse(to)
		q := u.Query()
		q.Set("post_logout_redirect_uri", h2.url+auth.PostLogoutPath)
		u.RawQuery = q.Encode()
		resp = ops.send(http.MethodGet, u.String(), nil)
		_ = page(resp)
		if resp.StatusCode != http.StatusBadRequest {
			t.Errorf("Dex answered a return address without the hint and with no session with %d, not 400: what this test guards against is gone", resp.StatusCode)
		}
	}

	admin2, ops2 := d.browser(h2), d.browser(h2)
	admin2.signedIn("admin", h2)
	ops2.signedIn("ops", h2)
	if _, groups, claim := ops2.me(); len(groups) != 0 || claim != "absent" {
		t.Errorf("without the groups scope: the groups %q, the claim %q; want none, absent", groups, claim)
	}
	id, etag = admin2.bind(`{"kind":"group","id":"ops"}`)
	if got := ops2.clusters(); got != http.StatusForbidden {
		t.Errorf("ops without groups, with a role binding to the group ops: %d, want 403", got)
	}
	admin2.unbind(id, etag)
	h2.stop()
	d.noSecretIn(h2, idToken)

	// f. Groups read again through Dex's refresh token: the hub asks for
	// offline_access (Dex lists it), refreshes once the groups are older
	// than --groups-refresh, and reads them from the new ID token; once
	// Dex refuses the refresh token (past its lifetime), the person's
	// session ends.
	h3 := d.startHub(t.TempDir(), dexClientID, "--oidc-scopes", "profile,email,groups", "--groups-refresh", "2s", "--log-level", "debug")
	ops3 := d.browser(h3)
	signedInAt := time.Now()
	ops3.signedIn("ops", h3)
	time.Sleep(3 * time.Second)
	if _, groups, _ := ops3.me(); !slices.Equal(groups, []string{"ops"}) {
		t.Errorf("after a refresh at Dex: the groups %q, want ops", groups)
	}
	if !strings.Contains(h3.logs.String(), "groups: read again from the identity provider") {
		t.Errorf("the hub did not read the groups again at Dex; log:\n%s", h3.logs)
	}
	time.Sleep(time.Until(signedInAt.Add(dexRefreshLife + 3*time.Second)))
	if status, _, _ := ops3.api(http.MethodGet, "/api/v1alpha1/me", ""); status != http.StatusUnauthorized {
		t.Errorf("after Dex refused the refresh token: /me answered %d, want 401", status)
	}
	if !strings.Contains(h3.logs.String(), "refused to renew the sign-in (invalid_grant)") {
		t.Errorf("the hub did not log Dex's refusal; log:\n%s", h3.logs)
	}
	h3.stop()
	d.noSecretIn(h3, idToken)
}
