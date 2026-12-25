package auth_test

import (
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/auth"
)

// TestSignOutAtTheProvider: when the provider's discovery advertises an
// end_session_endpoint, sign-out ends the hub's session first and then sends
// the browser there with the session's ID token as id_token_hint, the client
// id and the hub's fixed post-logout address, keeping the endpoint's own
// query. The ID token is nowhere else: not in the log, not in the answer of
// the sign-in.
func TestSignOutAtTheProvider(t *testing.T) {
	s := newStand(t)
	// Before the first sign-in, which is when the hub reads discovery.
	s.idp.set(func(p *idp) { p.endSession = p.srv.URL + "/logout?tenant=t1" })
	f := s.signIn()
	var idToken string
	s.idp.set(func(p *idp) { idToken = p.issued[len(p.issued)-3] })
	if !strings.HasPrefix(idToken, "ey") {
		t.Fatalf("the test lost track of the ID token: %.12q", idToken)
	}
	for name, h := range f.callback.Header {
		if strings.Contains(strings.Join(h, " "), idToken) {
			t.Errorf("the ID token is in the header %s of the sign-in's answer", name)
		}
	}

	resp := s.do(http.MethodPost, s.hub.URL+auth.LogoutPath, f.session)
	if gone := cookieNamed(resp, auth.SessionCookie); resp.StatusCode != http.StatusSeeOther || gone == nil || gone.MaxAge >= 0 {
		t.Fatalf("sign-out: %d, cookie %+v", resp.StatusCode, gone)
	}
	to, err := url.Parse(resp.Header.Get("Location"))
	if err != nil {
		t.Fatal(err)
	}
	q := to.Query()
	if to.Scheme+"://"+to.Host+to.Path != s.idp.srv.URL+"/logout" || q.Get("tenant") != "t1" {
		t.Errorf("sign-out sends the browser to %s, tenant %q", redacted(resp.Header.Get("Location")), q.Get("tenant"))
	}
	if q.Get("id_token_hint") != idToken {
		t.Errorf("the id_token_hint is not the ID token of the session: %s", hint(resp.Header.Get("Location"), idToken))
	}
	if q.Get("client_id") != clientID || q.Get("post_logout_redirect_uri") != publicURL+auth.PostLogoutPath {
		t.Errorf("client_id %q, post_logout_redirect_uri %q", q.Get("client_id"), q.Get("post_logout_redirect_uri"))
	}
	if got := s.api_(http.MethodGet, "/api/v1alpha1/clusters", f.session); got != http.StatusUnauthorized {
		t.Errorf("the session after sign-out: %d, want 401", got)
	}
	if strings.Contains(s.logs.String(), idToken) {
		t.Error("the ID token is in the hub's log")
	}

	// The hint is given once: a second sign-out with the same cookie, or
	// one without a session, goes to the provider without it, and without
	// the way back, which some providers refuse without the hint.
	for name, resp := range map[string]*http.Response{
		"again":             s.do(http.MethodPost, s.hub.URL+auth.LogoutPath, f.session),
		"without a session": s.do(http.MethodPost, s.hub.URL+auth.LogoutPath),
	} {
		to, _ := url.Parse(resp.Header.Get("Location"))
		if resp.StatusCode != http.StatusSeeOther || to == nil || to.Query().Has("id_token_hint") || to.Query().Has("post_logout_redirect_uri") || to.Query().Get("client_id") != clientID {
			t.Errorf("sign-out %s: %d to %s, %s, client_id %q", name, resp.StatusCode, redacted(resp.Header.Get("Location")), hint(resp.Header.Get("Location"), idToken), to.Query().Get("client_id"))
		}
	}

}

// TestSignOutAfterARestartGoesToTheProviderWithoutTheHint: a hub that has
// not served a sign-in since it started still sends the browser to the
// provider's sign-out, without id_token_hint, which it no longer holds, and
// so without post_logout_redirect_uri: Dex answers that one with an error
// page when the hint is missing.
func TestSignOutAfterARestartGoesToTheProviderWithoutTheHint(t *testing.T) {
	s := newStand(t)
	s.idp.set(func(p *idp) { p.endSession = p.srv.URL + "/logout" })
	f := s.signIn()
	s.restart()
	resp := s.do(http.MethodPost, s.hub.URL+auth.LogoutPath, f.session)
	to, err := url.Parse(resp.Header.Get("Location"))
	if err != nil || resp.StatusCode != http.StatusSeeOther || to.Scheme+"://"+to.Host+to.Path != s.idp.srv.URL+"/logout" ||
		to.Query().Has("id_token_hint") || to.Query().Has("post_logout_redirect_uri") || to.Query().Get("client_id") != clientID {
		t.Errorf("sign-out after a restart: %d to %s, %s", resp.StatusCode, redacted(resp.Header.Get("Location")), hint(resp.Header.Get("Location"), ""))
	}
	if got := s.api_(http.MethodGet, "/api/v1alpha1/clusters", f.session); got != http.StatusUnauthorized {
		t.Errorf("the session after sign-out: %d, want 401", got)
	}
}

// TestARefusedOnlineRefreshKeepsTheWayBack: without offline_access a refused
// refresh ends the reading of the groups and nothing else: the session's ID
// token is still there for the sign-out, which comes back to the hub.
func TestARefusedOnlineRefreshKeepsTheWayBack(t *testing.T) {
	s := newStand(t)
	s.opts.Auth.GroupsRefresh = refreshAge
	s.opts.OIDC.OfflineAccess = false
	s.restart()
	c := &clock{at: time.Now().UTC()}
	auth.SetNow(s.api.SignIn, c.now)
	s.idp.set(func(p *idp) {
		p.endSession = p.srv.URL + "/logout"
		p.refreshWrong = "invalid_grant"
	})
	session := s.signIn().session
	c.add(refreshAge + time.Minute)
	for range 2 {
		if got := s.api_(http.MethodGet, "/api/v1alpha1/me", session); got != http.StatusOK || s.refreshed() != 1 {
			t.Fatalf("the session after a refused online token: %d after %d refreshes, want 200 after 1", got, s.refreshed())
		}
	}
	resp := s.do(http.MethodPost, s.hub.URL+auth.LogoutPath, session)
	to, err := url.Parse(resp.Header.Get("Location"))
	if err != nil {
		t.Fatal(err)
	}
	if !to.Query().Has("id_token_hint") || !to.Query().Has("post_logout_redirect_uri") {
		t.Errorf("the sign-out goes to %s, without the way back", redacted(to.String()))
	}
}

// TestARefusedOnlineRefreshAfterASignIn: the person signs in again while the
// provider refuses the refresh of the earlier sign-in. The hub holds the
// newer token and goes on reading the groups by it, and does not log that it
// stops.
func TestARefusedOnlineRefreshAfterASignIn(t *testing.T) {
	s := newStand(t)
	s.opts.Auth.GroupsRefresh = refreshAge
	s.opts.OIDC.OfflineAccess = false
	s.restart()
	c := &clock{at: time.Now().UTC()}
	auth.SetNow(s.api.SignIn, c.now)
	first := s.signIn().session
	var second *http.Cookie
	s.idp.set(func(p *idp) {
		p.refreshWrong = "invalid_grant"
		p.onRefresh = func() {
			if second == nil {
				second = s.signIn().session
			}
		}
	})
	c.add(refreshAge + time.Minute)
	if got := s.api_(http.MethodGet, "/api/v1alpha1/me", first); got != http.StatusOK || second == nil {
		t.Fatalf("the first session: %d, signed in again %v", got, second != nil)
	}
	if strings.Contains(s.logs.String(), "stops reading the groups again") {
		t.Error("the log says that the hub stops reading the groups, by a token a newer one has replaced")
	}
	s.idp.set(func(p *idp) { p.refreshWrong = "" })
	c.add(refreshAge + time.Minute)
	if got := s.api_(http.MethodGet, "/api/v1alpha1/me", second); got != http.StatusOK || s.refreshed() != 2 {
		t.Errorf("the second session: %d after %d refreshes, want 200 after 2", got, s.refreshed())
	}
}

// TestSignOutWhileTheProviderHangs: after a restart the hub has no discovery
// document, and the provider takes longer to fail than the pause between two
// attempts. Several people open the sign-in and one signs out: they share one
// attempt, and nobody waits for the attempts of the others in turn.
func TestSignOutWhileTheProviderHangs(t *testing.T) {
	const attempt = 6 * time.Second // the pause is 5 s
	s := newStand(t)
	session := s.signIn().session
	s.idp.set(func(p *idp) { p.slow, p.down, p.discovered = attempt, true, 0 })
	s.restart()

	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			resp, err := http.Get(s.hub.URL + auth.LoginPath)
			if err != nil {
				t.Error(err)
				return
			}
			_ = resp.Body.Close()
			if resp.StatusCode != http.StatusServiceUnavailable {
				t.Errorf("a sign-in while the provider hangs: %d, want 503", resp.StatusCode)
			}
		})
	}
	time.Sleep(300 * time.Millisecond) // behind the others
	start := time.Now()
	s.signOut(session)
	if took := time.Since(start); took > attempt+3*time.Second {
		t.Errorf("the sign-out took %s; one attempt takes %s", took.Round(time.Second), attempt)
	}
	wg.Wait()
	var asked int
	s.idp.set(func(p *idp) { asked = p.discovered })
	if asked != 1 {
		t.Errorf("five requests at once asked the provider %d times, want 1", asked)
	}
}

// TestASessionReplacedBySignInLeavesNoIDToken: a sign-in in a browser that
// had a session forgets the ID token of that session.
func TestASessionReplacedBySignInLeavesNoIDToken(t *testing.T) {
	s := newStand(t)
	first := s.signIn()
	g := s.start("/")
	g.callback = s.do(http.MethodGet, s.hub.URL+auth.CallbackPath+"?"+g.back.RawQuery, g.pending, first.session)
	if g.callback.StatusCode != http.StatusSeeOther {
		t.Fatalf("the second sign-in: %d", g.callback.StatusCode)
	}
	if n := auth.HintsKept(s.api.SignIn); n != 1 {
		t.Errorf("%d ID tokens kept after one session replaced another, want 1", n)
	}
}

// TestSignOutStaysLocalForAProviderEndpointThatIsNotHTTPS: an
// end_session_endpoint that is not https is not followed.
func TestSignOutStaysLocalForAProviderEndpointThatIsNotHTTPS(t *testing.T) {
	s := newStand(t)
	s.idp.set(func(p *idp) { p.endSession = "http://" + strings.TrimPrefix(p.srv.URL, "https://") + "/logout" })
	f := s.signIn()
	resp := s.do(http.MethodPost, s.hub.URL+auth.LogoutPath, f.session)
	if resp.StatusCode != http.StatusSeeOther || resp.Header.Get("Location") != auth.SignedOutPath {
		t.Errorf("sign-out: %d to %s", resp.StatusCode, redacted(resp.Header.Get("Location")))
	}
	if got := s.api_(http.MethodGet, "/api/v1alpha1/clusters", f.session); got != http.StatusUnauthorized {
		t.Errorf("the session after sign-out: %d, want 401", got)
	}
}

// TestSignOutStaysLocalForAProviderEndpointOnAnotherOrigin: the console's
// policy lets its sign-out form lead to the issuer's origin only, so an
// end_session_endpoint elsewhere is not followed: the browser would refuse
// the redirect after the session had ended.
func TestSignOutStaysLocalForAProviderEndpointOnAnotherOrigin(t *testing.T) {
	s := newStand(t)
	s.idp.set(func(p *idp) { p.endSession = "https://sign-out.example.test/logout" })
	f := s.signIn()
	resp := s.do(http.MethodPost, s.hub.URL+auth.LogoutPath, f.session)
	if to, _ := url.Parse(resp.Header.Get("Location")); resp.StatusCode != http.StatusSeeOther || to == nil || to.String() != auth.SignedOutPath {
		// The address may hold the ID token as id_token_hint: only its
		// host and path are told.
		where := "an address that does not parse"
		if to != nil {
			where = to.Host + to.Path
		}
		t.Errorf("sign-out: %d to %s", resp.StatusCode, where)
	}
	if got := s.api_(http.MethodGet, "/api/v1alpha1/clusters", f.session); got != http.StatusUnauthorized {
		t.Errorf("the session after sign-out: %d, want 401", got)
	}
}

// TestABrowserGetsAPageForAFailedSignIn: a failure of the paths a browser
// navigates to is a page for a browser, with the same status, under a
// policy that loads and runs nothing, and problem details for a program.
func TestABrowserGetsAPageForAFailedSignIn(t *testing.T) {
	s := newStand(t)
	for _, c := range []struct {
		accept, wantType string
	}{
		{"text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8", "text/html; charset=utf-8"},
		{"", "application/problem+json"},
		{"application/json", "application/problem+json"},
	} {
		// A callback with no sign-in started in this browser fails.
		req, err := http.NewRequest(http.MethodGet, s.hub.URL+auth.CallbackPath+"?state=x&code=y", nil)
		if err != nil {
			t.Fatal(err)
		}
		if c.accept != "" {
			req.Header.Set("Accept", c.accept)
		}
		resp, err := s.browser.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusBadRequest || resp.Header.Get("Content-Type") != c.wantType {
			t.Errorf("Accept %q: %d %q", c.accept, resp.StatusCode, resp.Header.Get("Content-Type"))
		}
		if !strings.Contains(resp.Header.Get("Vary"), "Accept") {
			t.Errorf("Accept %q: the answer does not vary by Accept: %q", c.accept, resp.Header.Get("Vary"))
		}
		if !strings.Contains(string(body), "ign-in failed; go back to minosd and sign in again") {
			t.Errorf("Accept %q: the body does not say what failed: %.200q", c.accept, body)
		}
		if c.wantType == "text/html; charset=utf-8" {
			csp := resp.Header.Get("Content-Security-Policy")
			if !strings.Contains(csp, "default-src 'none'") || strings.Contains(csp, "script") || strings.Contains(csp, "unsafe") {
				t.Errorf("the page's policy: %q", csp)
			}
			if resp.Header.Get("X-Content-Type-Options") != "nosniff" || resp.Header.Get("Referrer-Policy") != "no-referrer" {
				t.Errorf("the page's headers: %v", resp.Header)
			}
			if strings.Contains(string(body), "<script") || !strings.Contains(string(body), `<a href="/">`) {
				t.Errorf("the page: %.400q", body)
			}
		}
	}
}
