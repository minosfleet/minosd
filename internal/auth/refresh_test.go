package auth_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/auth"
	"github.com/minosfleet/minosd/internal/hub"
	"github.com/minosfleet/minosd/internal/store"
)

// The refresh of a person's groups through the provider's refresh token. The
// stands read groups again at 10 minutes and believe them for an hour; the
// hub's clock is moved, the provider's is real.
const (
	refreshAge = 10 * time.Minute
	clusters   = "/api/v1alpha1/clusters"
)

// clock is a hub clock a test moves forward.
type clock struct {
	mu sync.Mutex
	at time.Time
}

func (c *clock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.at
}

func (c *clock) add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.at = c.at.Add(d)
}

// refreshStand is a stand whose hub reads groups again at refreshAge, whose
// provider lists offline_access, with a binding of the group ops to viewer of
// the fleet, and alice signed in as a member of dev only.
func refreshStand(t *testing.T) (*stand, *clock, *http.Cookie) {
	t.Helper()
	s := newStand(t)
	s.opts.Auth.GroupsRefresh = refreshAge
	s.restart()
	c := &clock{at: time.Now().UTC()}
	auth.SetNow(s.api.SignIn, c.now)
	s.idp.set(func(p *idp) {
		p.offline = true
		p.extra = map[string]any{"groups": []string{"dev"}}
	})
	ctx := context.Background()
	if err := s.store.Write(ctx, func(q store.Queries) error {
		return q.InsertRoleBinding(ctx, store.RoleBinding{ID: "rb-ops", SubjectKind: "group", SubjectID: "ops", Role: "viewer", Scope: "fleet", ClusterIds: "[]", Etag: "1"})
	}); err != nil {
		t.Fatal(err)
	}
	f := s.signIn()
	if got := s.api_(http.MethodGet, clusters, f.session); got != http.StatusForbidden {
		t.Fatalf("a member of dev only: %d, want 403", got)
	}
	return s, c, f.session
}

func (s *stand) refreshed() int {
	s.idp.mu.Lock()
	defer s.idp.mu.Unlock()
	return s.idp.refreshed
}

// noProviderTokenInLog fails when the log holds any token the provider gave
// out, refresh tokens included.
func (s *stand) noProviderTokenInLog() {
	s.t.Helper()
	logs := s.logs.String()
	s.idp.mu.Lock()
	defer s.idp.mu.Unlock()
	for i, tok := range s.idp.issued {
		if strings.Contains(logs, tok) {
			s.t.Errorf("the hub's log holds token %d the provider gave out", i)
		}
	}
	if strings.Contains(logs, "never logged") {
		s.t.Error("the hub's log holds the provider's error description")
	}
}

// TestGroupsAreReadAgainAfterTheirAge: offline_access is asked for when the
// provider lists it; a request after the refresh age reads the groups again,
// and a group the person joined meanwhile grants at once; requests before
// the age do not ask the provider.
func TestGroupsAreReadAgainAfterTheirAge(t *testing.T) {
	s, c, session := refreshStand(t)
	s.idp.mu.Lock()
	scope := s.idp.scopes[len(s.idp.scopes)-1]
	s.idp.mu.Unlock()
	if !strings.Contains(" "+scope+" ", " offline_access ") {
		t.Errorf("the sign-in did not ask for offline_access: scope %q", scope)
	}

	s.idp.set(func(p *idp) { p.extra = map[string]any{"groups": []string{"dev", "ops"}} })
	c.add(refreshAge - time.Minute)
	if got := s.api_(http.MethodGet, clusters, session); got != http.StatusForbidden || s.refreshed() != 0 {
		t.Fatalf("before the refresh age: %d, %d refreshes", got, s.refreshed())
	}
	c.add(2 * time.Minute)
	if got := s.api_(http.MethodGet, clusters, session); got != http.StatusOK {
		t.Fatalf("after the refresh age, a new member of ops: %d, want 200; log:\n%s", got, s.logs)
	}
	if got := s.me(session).Person; !slices.Equal(got.Groups, []string{"dev", "ops"}) {
		t.Errorf("groups after the refresh: %q", got.Groups)
	}
	if u := s.userOf("alice"); !u.GroupsReadAt.Valid || u.GroupsReadAt.Int64 <= u.LastSignInAt.Int64 {
		t.Errorf("the time the groups were read is not after the sign-in")
	}
	if n := s.refreshed(); n != 1 {
		t.Errorf("%d refreshes, want 1", n)
	}

	// The rotated refresh token is used next, and a group taken away
	// stops granting at the next refresh.
	s.idp.set(func(p *idp) { p.extra = map[string]any{"groups": []string{"dev"}} })
	c.add(refreshAge + time.Minute)
	if got := s.api_(http.MethodGet, clusters, session); got != http.StatusForbidden {
		t.Errorf("after a second refresh without ops: %d, want 403", got)
	}
	if n := s.refreshed(); n != 2 {
		t.Errorf("%d refreshes, want 2", n)
	}
	s.noProviderTokenInLog()
}

// TestARefreshAlsoServesTokens: a token of the person reads the groups again
// as a session does.
func TestARefreshAlsoServesTokens(t *testing.T) {
	s, c, _ := refreshStand(t)
	ctx := context.Background()
	u := s.userOf("alice")
	value, hash := auth.NewSecret(auth.TokenPrefix)
	if err := s.store.Write(ctx, func(q store.Queries) error {
		return q.InsertToken(ctx, store.Token{ID: "tk-alice", SecretHash: hash, Role: "viewer", Scope: "fleet", ClusterIds: "[]",
			ExpiresAt: store.Micros(c.now().Add(48 * time.Hour)), CreatedAt: store.Micros(c.now()), CreatedBy: u.ID, Kind: store.TokenKindAPI})
	}); err != nil {
		t.Fatal(err)
	}
	call := func() int {
		req, _ := http.NewRequest(http.MethodGet, s.hub.URL+clusters, nil)
		req.Header.Set("Authorization", "Bearer "+value)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		return resp.StatusCode
	}
	if got := call(); got != http.StatusForbidden {
		t.Fatalf("the token of a member of dev only: %d", got)
	}
	s.idp.set(func(p *idp) { p.extra = map[string]any{"groups": []string{"ops"}} })
	c.add(refreshAge + time.Minute)
	if got := call(); got != http.StatusOK || s.refreshed() != 1 {
		t.Errorf("the token after the refresh age: %d, %d refreshes", got, s.refreshed())
	}
}

// TestARefusedRefreshEndsTheSessions: invalid_grant, an ID token for another
// subject, or one that does not verify: the person's groups are dropped and
// every session of theirs ends; the log says so at info, with no token.
func TestARefusedRefreshEndsTheSessions(t *testing.T) {
	for _, wrong := range []string{"invalid_grant", "subject", "signature"} {
		t.Run(wrong, func(t *testing.T) {
			s, c, session := refreshStand(t)
			s.idp.set(func(p *idp) { p.extra = map[string]any{"groups": []string{"ops"}} })
			second := s.signIn().session // signs in as a member of ops
			if got := s.api_(http.MethodGet, clusters, second); got != http.StatusOK {
				t.Fatalf("a member of ops: %d", got)
			}
			s.idp.set(func(p *idp) { p.refreshWrong = wrong })
			c.add(refreshAge + time.Minute)
			if got := s.api_(http.MethodGet, clusters, second); got != http.StatusUnauthorized {
				t.Errorf("after a refused refresh: %d, want 401", got)
			}
			if got := s.api_(http.MethodGet, clusters, session); got != http.StatusUnauthorized {
				t.Errorf("the person's other session after a refused refresh: %d, want 401", got)
			}
			u := s.userOf("alice")
			var groups []string
			_ = s.store.Read(context.Background(), func(q store.Queries) (err error) {
				groups, err = q.ListUserGroups(context.Background(), u.ID)
				return err
			})
			if u.GroupsReadAt.Valid || len(groups) != 0 {
				t.Errorf("after a refused refresh: groups read at %v, groups %q", u.GroupsReadAt, groups)
			}
			if !strings.Contains(s.logs.String(), "refused to renew the sign-in") {
				t.Errorf("the log does not say that the provider refused")
			}
			s.noProviderTokenInLog()
		})
	}
}

// TestAnUnreachableProviderKeepsTheGroups: a provider that answers 503 or
// does not answer at all: the groups stay, bounded by their maximum age; the
// request is not held past a few seconds; requests in the pause after the
// failure do not ask the provider again.
func TestAnUnreachableProviderKeepsTheGroups(t *testing.T) {
	for _, wrong := range []string{"unavailable", "hang"} {
		t.Run(wrong, func(t *testing.T) {
			s, c, _ := refreshStand(t)
			s.idp.set(func(p *idp) { p.extra = map[string]any{"groups": []string{"ops"}} })
			session := s.signIn().session
			s.idp.set(func(p *idp) { p.refreshWrong = wrong })
			c.add(refreshAge + time.Minute)
			start := time.Now()
			if got := s.api_(http.MethodGet, clusters, session); got != http.StatusOK {
				t.Errorf("while the provider cannot renew: %d, want 200", got)
			}
			if took := time.Since(start); took > 6*time.Second {
				t.Errorf("the request waited %s for the provider", took)
			}
			for range 5 {
				if got := s.api_(http.MethodGet, clusters, session); got != http.StatusOK {
					t.Errorf("while the provider cannot renew: %d, want 200", got)
				}
			}
			if n := s.refreshed(); n != 1 {
				t.Errorf("%d refreshes, want 1: the hub asks again on every request", n)
			}
			if wrong == "unavailable" && !strings.Contains(s.logs.String(), "could not renew the sign-in") {
				t.Error("the log does not say that the provider could not renew")
			}
			// The maximum age still holds (and the session is not idle).
			c.add(50 * time.Minute)
			if got := s.api_(http.MethodGet, clusters, session); got != http.StatusForbidden {
				t.Errorf("past the maximum age with the provider still down: %d, want 403", got)
			}
			s.noProviderTokenInLog()
		})
	}
}

// TestAKeyRotationAtARefresh: the provider renews a sign-in with an ID token
// of a new signing key. While its key set cannot be read, whichever way, the
// token is not judged and the provider has refused nothing: the groups and
// the session stay, and the next refresh, with the refresh token the provider
// sent back, reads the groups. A signature that was judged against the new
// key and is wrong still drops the groups and ends the session.
func TestAKeyRotationAtARefresh(t *testing.T) {
	for _, tc := range []struct {
		keys, token string
		want        int
	}{
		{keys: "", want: http.StatusOK},
		{keys: "unavailable", want: http.StatusOK},
		{keys: "no answer", want: http.StatusOK},
		{keys: "not a key set", want: http.StatusOK},
		{keys: "a broken key", want: http.StatusOK},
		{keys: "", token: "signature", want: http.StatusUnauthorized},
	} {
		t.Run("keys "+tc.keys+", token "+tc.token, func(t *testing.T) {
			s, c, _ := refreshStand(t)
			s.idp.set(func(p *idp) { p.extra = map[string]any{"groups": []string{"ops"}} })
			session := s.signIn().session
			s.idp.rotate()
			s.idp.set(func(p *idp) { p.keysWrong, p.refreshWrong = tc.keys, tc.token })
			c.add(refreshAge + time.Minute)
			if got := s.api_(http.MethodGet, clusters, session); got != tc.want {
				t.Fatalf("the request that renews the sign-in: %d, want %d; log:\n%s", got, tc.want, s.logs)
			}
			s.noProviderTokenInLog()
			dropped := tc.want == http.StatusUnauthorized
			if u := s.userOf("alice"); u.GroupsReadAt.Valid == dropped {
				t.Errorf("the groups are dropped: %v, want %v", !u.GroupsReadAt.Valid, dropped)
			}
			if said := strings.Contains(s.logs.String(), "refused to renew the sign-in"); said != dropped {
				t.Errorf("the log says that the provider refused: %v, want %v", said, dropped)
			}
			if dropped {
				return
			}
			if said := strings.Contains(s.logs.String(), "the new ID token could not be checked"); said != (tc.keys != "") {
				t.Errorf("the log says that the token could not be checked: %v", said)
			}
			s.idp.set(func(p *idp) {
				p.keysWrong = ""
				p.extra = map[string]any{"groups": []string{"dev"}}
			})
			c.add(refreshAge + time.Minute)
			if got := s.api_(http.MethodGet, clusters, session); got != http.StatusForbidden || s.refreshed() != 2 {
				t.Errorf("with the keys readable again, no longer a member of ops: %d after %d refreshes, want 403 after 2", got, s.refreshed())
			}
		})
	}
}

// TestWithoutARefreshTokenTheMaximumAgeBounds: after a restart the hub holds
// no refresh token; the groups count until their maximum age, as before.
func TestWithoutARefreshTokenTheMaximumAgeBounds(t *testing.T) {
	s, _, _ := refreshStand(t)
	s.idp.set(func(p *idp) { p.extra = map[string]any{"groups": []string{"ops"}} })
	session := s.signIn().session
	s.restart()
	c := &clock{at: time.Now().UTC()}
	auth.SetNow(s.api.SignIn, c.now)
	c.add(refreshAge + time.Minute)
	if got := s.api_(http.MethodGet, clusters, session); got != http.StatusOK || s.refreshed() != 0 {
		t.Errorf("after a restart, past the refresh age: %d, %d refreshes", got, s.refreshed())
	}
	c.add(50 * time.Minute)
	if got := s.api_(http.MethodGet, clusters, session); got != http.StatusForbidden {
		t.Errorf("past the maximum age: %d, want 403", got)
	}
}

// TestNoOfflineAccessUnlessListed: a provider whose discovery document does
// not list offline_access is not asked for it.
func TestNoOfflineAccessUnlessListed(t *testing.T) {
	s := newStand(t)
	s.signIn()
	s.idp.mu.Lock()
	defer s.idp.mu.Unlock()
	if scope := s.idp.scopes[len(s.idp.scopes)-1]; strings.Contains(scope, "offline_access") {
		t.Errorf("offline_access asked of a provider that does not list it: %q", scope)
	}
}

// revokedSoon waits for the revocations, which run on their own, and
// returns what the provider was sent: when n have come, or when the sign-in
// has settled (nothing it started on its own still runs, so nothing more
// will come of the calls made so far), seen twice with the same count, or
// after 5 s at most.
func (s *stand) revokedSoon(n int) []string {
	s.t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	settled := -1 // the count when the sign-in was last seen settled
	for {
		quiet := auth.Settled(s.api.SignIn)
		s.idp.mu.Lock()
		got := slices.Clone(s.idp.revoked)
		s.idp.mu.Unlock()
		if len(got) >= n || time.Now().After(deadline) || quiet && settled == len(got) {
			return got
		}
		settled = -1
		if quiet {
			settled = len(got)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// issuedRefresh returns the refresh tokens the provider has given out, in
// order (each answer adds an ID token, an access token and a refresh token).
func (s *stand) issuedRefresh() []string {
	s.idp.mu.Lock()
	defer s.idp.mu.Unlock()
	var out []string
	for i := 2; i < len(s.idp.issued); i += 3 {
		out = append(out, s.idp.issued[i])
	}
	return out
}

// TestAnOfflineTokenLetGoIsRevoked: the hub revokes the offline refresh
// token it lets go, at the provider's revocation endpoint: when a newer
// sign-in replaces it, and when the person signs out and has no session and
// no token left.
func TestAnOfflineTokenLetGoIsRevoked(t *testing.T) {
	s, _, session := refreshStand(t)
	first := s.issuedRefresh()
	if got := s.revokedSoon(0); len(got) != 0 {
		t.Fatalf("%d revoked before anything was let go", len(got))
	}
	second := s.signIn().session
	if got := s.revokedSoon(1); len(got) != 1 || got[0] != first[len(first)-1] {
		t.Errorf("a newer sign-in: %d revoked, the replaced token among them: %v", len(got), len(got) == 1 && got[0] == first[len(first)-1])
	}
	held := s.issuedRefresh()
	s.signOut(session)
	if got := s.revokedSoon(2); len(got) != 1 {
		t.Errorf("a sign-out that leaves a session: %d revoked, want 1", len(got))
	}
	s.signOut(second)
	if got := s.revokedSoon(2); len(got) != 2 || got[1] != held[len(held)-1] {
		t.Errorf("the last sign-out: %d revoked, the held token last: %v", len(got), len(got) == 2 && got[1] == held[len(held)-1])
	}
	s.noProviderTokenInLog()
}

// TestTheOfflineTokenOfAFailedSignInIsRevoked: a sign-in that fails after the
// code exchange has got an offline refresh token, which nobody will use. The
// hub revokes it, or every try would leave an offline session at the provider.
func TestTheOfflineTokenOfAFailedSignInIsRevoked(t *testing.T) {
	callback := func(s *stand) int { return s.finish(s.start("/")).callback.StatusCode }
	for name, tc := range map[string]struct {
		try  func(t *testing.T, s *stand) int
		want int
	}{
		"a disabled user": {want: http.StatusForbidden, try: func(t *testing.T, s *stand) int {
			ctx := context.Background()
			u := s.userOf("alice")
			u.Disabled = true
			if err := s.store.Write(ctx, func(q store.Queries) error { _, err := q.UpdateUser(ctx, u); return err }); err != nil {
				t.Fatal(err)
			}
			return callback(s)
		}},
		"an ID token with another nonce": {want: http.StatusBadRequest, try: func(t *testing.T, s *stand) int {
			s.idp.set(func(p *idp) { p.wrong = "nonce" })
			return callback(s)
		}},
		"an ID token that cannot be checked": {want: http.StatusServiceUnavailable, try: func(t *testing.T, s *stand) int {
			s.idp.rotate()
			s.idp.set(func(p *idp) { p.keysWrong = "unavailable" })
			return callback(s)
		}},
		"too many minosctl sign-ins": {want: http.StatusServiceUnavailable, try: func(t *testing.T, s *stand) int {
			old := auth.SetMaxCLICodes(0)
			defer auth.SetMaxCLICodes(old)
			start := s.do(http.MethodGet, s.hub.URL+auth.CLILoginPath+"?"+newCLIStart(49153).query().Encode())
			back := s.do(http.MethodGet, start.Header.Get("Location"))
			_, query, _ := strings.Cut(back.Header.Get("Location"), "?")
			return s.do(http.MethodGet, s.hub.URL+auth.CallbackPath+"?"+query, cookieNamed(start, "__Host-minosd-signin")).StatusCode
		}},
	} {
		t.Run(name, func(t *testing.T) {
			s, _, _ := refreshStand(t)
			before := s.issuedRefresh()
			if got := tc.try(t, s); got != tc.want {
				t.Fatalf("the sign-in: %d, want %d", got, tc.want)
			}
			given := s.issuedRefresh()
			if len(given) != len(before)+1 {
				t.Fatalf("the provider gave %d refresh tokens, want 1", len(given)-len(before))
			}
			if got := s.revokedSoon(1); len(got) != 1 || got[0] != given[len(given)-1] {
				t.Errorf("%d tokens revoked, want the one of the failed sign-in only", len(got))
			}
			s.noProviderTokenInLog()
		})
	}
}

// TestARefusalAfterAFailedSignInEndsTheSessions: a sign-in that the store has
// and that failed afterwards leaves the token before it held. It came through
// this process, so a refusal of that token still ends the sessions.
func TestARefusalAfterAFailedSignInEndsTheSessions(t *testing.T) {
	s, c, session := refreshStand(t)
	c.add(time.Minute)
	old := auth.SetMaxCLICodes(0)
	defer auth.SetMaxCLICodes(old)
	start := s.do(http.MethodGet, s.hub.URL+auth.CLILoginPath+"?"+newCLIStart(49153).query().Encode())
	back := s.do(http.MethodGet, start.Header.Get("Location"))
	_, query, _ := strings.Cut(back.Header.Get("Location"), "?")
	if got := s.do(http.MethodGet, s.hub.URL+auth.CallbackPath+"?"+query, cookieNamed(start, "__Host-minosd-signin")).StatusCode; got != http.StatusServiceUnavailable {
		t.Fatalf("the sign-in: %d, want 503", got)
	}
	s.idp.set(func(p *idp) { p.refreshWrong = "invalid_grant" })
	c.add(refreshAge + time.Minute)
	if got := s.api_(http.MethodGet, clusters, session); got != http.StatusUnauthorized {
		t.Errorf("after the refusal: %d, want 401", got)
	}
}

// TestWithoutOfflineAccess: with the setting off the hub does not ask for
// offline_access, refreshes with the token the code exchange gave, and a
// refusal of that token ends nothing: the session stays and the groups count
// until their maximum age. Nothing is revoked.
func TestWithoutOfflineAccess(t *testing.T) {
	s := newStand(t)
	s.opts.Auth.GroupsRefresh = refreshAge
	s.opts.OIDC.OfflineAccess = false
	s.restart()
	c := &clock{at: time.Now().UTC()}
	auth.SetNow(s.api.SignIn, c.now)
	s.idp.set(func(p *idp) {
		p.offline = true
		p.extra = map[string]any{"groups": []string{"ops"}}
	})
	ctx := context.Background()
	if err := s.store.Write(ctx, func(q store.Queries) error {
		return q.InsertRoleBinding(ctx, store.RoleBinding{ID: "rb-ops", SubjectKind: "group", SubjectID: "ops", Role: "viewer", Scope: "fleet", ClusterIds: "[]", Etag: "1"})
	}); err != nil {
		t.Fatal(err)
	}
	session := s.signIn().session
	s.idp.mu.Lock()
	scope := s.idp.scopes[len(s.idp.scopes)-1]
	s.idp.mu.Unlock()
	if strings.Contains(scope, "offline_access") {
		t.Errorf("offline_access asked with the setting off: %q", scope)
	}
	c.add(refreshAge + time.Minute)
	if got := s.api_(http.MethodGet, clusters, session); got != http.StatusOK || s.refreshed() != 1 {
		t.Fatalf("a refresh with the online token: %d, %d refreshes", got, s.refreshed())
	}
	s.idp.set(func(p *idp) { p.refreshWrong = "invalid_grant" })
	c.add(refreshAge + time.Minute)
	if got := s.api_(http.MethodGet, clusters, session); got != http.StatusOK {
		t.Errorf("after a refused online token: %d, want 200 (the groups count until their maximum age)", got)
	}
	if !strings.Contains(s.logs.String(), "got without offline_access") {
		t.Error("the log does not say that an online token was refused")
	}
	c.add(refreshAge + time.Minute)
	if got := s.api_(http.MethodGet, clusters, session); got != http.StatusOK || s.refreshed() != 2 {
		t.Errorf("after the online token was forgotten: %d, %d refreshes, want 200 and no new refresh", got, s.refreshed())
	}
	// The groups were last read by the refresh at 11 minutes: an hour
	// after that they stop counting.
	c.add(40 * time.Minute)
	if got := s.api_(http.MethodGet, clusters, session); got != http.StatusForbidden {
		t.Errorf("past the maximum age: %d, want 403", got)
	}
	s.signOut(session)
	if got := s.revokedSoon(1); len(got) != 0 {
		t.Errorf("%d online tokens revoked", len(got))
	}
}

func (s *stand) signOut(session *http.Cookie) {
	s.t.Helper()
	if resp := s.do(http.MethodPost, s.hub.URL+auth.LogoutPath, session); resp.StatusCode != http.StatusSeeOther {
		s.t.Fatalf("sign-out: %d", resp.StatusCode)
	}
}

// TestASessionBeyondTheMemoryKeepsTheRefreshToken: the memory holds only a
// person's newest sessions; whether the hub still needs their refresh token
// is read from the store. A person with six sessions who signs out of the
// five newest keeps it for the sixth, whose groups are then read again.
func TestASessionBeyondTheMemoryKeepsTheRefreshToken(t *testing.T) {
	s, c, first := refreshStand(t)
	s.idp.set(func(p *idp) { p.extra = map[string]any{"groups": []string{"ops"}} })
	var later []*http.Cookie
	for range 5 {
		later = append(later, s.signIn().session)
	}
	if got := s.api_(http.MethodGet, clusters, first); got != http.StatusOK {
		t.Fatalf("the first session, a member of ops: %d", got)
	}
	held := s.issuedRefresh()
	for _, se := range later {
		s.signOut(se)
	}
	if got := s.revokedSoon(6); slices.Contains(got, held[len(held)-1]) {
		t.Error("the refresh token was revoked while the first session lives in the store")
	}
	s.idp.set(func(p *idp) { p.extra = map[string]any{"groups": []string{"dev"}} })
	c.add(refreshAge + time.Minute)
	if got := s.api_(http.MethodGet, clusters, first); got != http.StatusForbidden || s.refreshed() != 1 {
		t.Errorf("removed from ops, past the refresh age: %d after %d refreshes, want 403 after 1", got, s.refreshed())
	}
}

// dropFails is a store whose writes that end sessions fail while fail is
// above zero, as a busy or failing store would.
type dropFails struct {
	store.Store
	fail atomic.Int32
}

type dropFailsQ struct {
	store.Queries
	s *dropFails
}

func (q dropFailsQ) DeleteSessionsOfUser(ctx context.Context, userID string) (int64, error) {
	if q.s.fail.Add(-1) >= 0 {
		return 0, errors.New("the store is busy (a fault of the test)")
	}
	return q.Queries.DeleteSessionsOfUser(ctx, userID)
}

func (d *dropFails) Write(ctx context.Context, fn func(store.Queries) error) error {
	return d.Store.Write(ctx, func(q store.Queries) error { return fn(dropFailsQ{q, d}) })
}

// TestARefusalOutlivesAFailingStore: when recording a refusal fails, the
// refusal is kept: the token is not revoked, and the person's next request
// records it without asking the provider again.
func TestARefusalOutlivesAFailingStore(t *testing.T) {
	s := newStand(t)
	fs := &dropFails{Store: s.opts.Store}
	s.opts.Store = fs
	s.opts.Auth.GroupsRefresh = refreshAge
	s.restart()
	c := &clock{at: time.Now().UTC()}
	auth.SetNow(s.api.SignIn, c.now)
	s.idp.set(func(p *idp) {
		p.offline = true
		p.extra = map[string]any{"groups": []string{"ops"}}
	})
	session := s.signIn().session
	s.idp.set(func(p *idp) { p.refreshWrong = "invalid_grant" })
	fs.fail.Store(1)
	c.add(refreshAge + time.Minute)
	if got := s.api_(http.MethodGet, clusters, session); got == http.StatusUnauthorized {
		t.Fatalf("the drop was to fail once, and the session ended at once")
	}
	if got := s.revokedSoon(1); len(got) != 0 {
		t.Errorf("%d tokens revoked before the refusal was recorded", len(got))
	}
	if got := s.api_(http.MethodGet, clusters, session); got != http.StatusUnauthorized {
		t.Errorf("the next request after a refusal that failed to be recorded: %d, want 401", got)
	}
	if n := s.refreshed(); n != 1 {
		t.Errorf("%d refreshes, want 1: the refusal is recorded without asking again", n)
	}
	if !strings.Contains(s.logs.String(), "tried again at their next request") {
		t.Error("the log does not say that the refusal is to be recorded later")
	}
	s.noProviderTokenInLog()
}

// writeHook runs hook once, ahead of the next write once it is armed: as when
// another write that waited for the store's one writer got it first.
type writeHook struct {
	store.Store
	hook atomic.Pointer[func()]
}

func (w *writeHook) Write(ctx context.Context, fn func(store.Queries) error) error {
	if h := w.hook.Swap(nil); h != nil {
		(*h)()
	}
	return w.Store.Write(ctx, fn)
}

// TestASignInBeforeARefreshIsStored: a person signs in again after the
// provider has answered a refresh and before the store has written what it
// came to. The sign-in is the newer word: a refusal does not end its session,
// and the groups of the refresh do not replace the ones it read.
func TestASignInBeforeARefreshIsStored(t *testing.T) {
	for _, wrong := range []string{"invalid_grant", ""} {
		t.Run("refresh "+wrong, func(t *testing.T) {
			wh := &writeHook{}
			s, c := cliRefreshStand(t, func(st store.Store) store.Store { wh.Store = st; return wh })
			old := s.signIn().session
			var second *http.Cookie
			hook := func() {
				s.idp.set(func(p *idp) { p.extra = map[string]any{"groups": []string{"ops"}} })
				second = s.signIn().session
			}
			s.idp.set(func(p *idp) {
				p.refreshWrong = wrong
				p.onRefresh = func() { wh.hook.Store(&hook) }
			})
			c.add(refreshAge + time.Minute)
			s.api_(http.MethodGet, clusters, old)
			if second == nil {
				t.Fatal("the sign-in did not run between the answer and the write")
			}
			if got := s.api_(http.MethodGet, clusters, second); got != http.StatusOK || s.refreshed() != 1 {
				t.Errorf("the sign-in that came meanwhile, a member of ops: %d after %d refreshes, want 200 after 1", got, s.refreshed())
			}
			held := s.issuedRefresh()
			if got := s.revokedSoon(2); slices.Contains(got, held[len(held)-1]) {
				t.Error("the refresh token of the sign-in that came meanwhile is revoked")
			}
		})
	}
}

// replica is another process of the hub on the same store and provider, with
// a memory of its own.
func (s *stand) replica(c *clock) *stand {
	s.t.Helper()
	api, err := hub.NewAPI(s.opts)
	if err != nil {
		s.t.Fatal(err)
	}
	b := *s
	b.api, b.hub = api, httptest.NewServer(api.Handler)
	s.t.Cleanup(b.hub.Close)
	auth.SetNow(b.api.SignIn, c.now)
	return &b
}

// TestARefusalOfAnOlderSignInLeavesTheNewOne: a person signed in through one
// replica and later through another. The first replica's refresh token is of
// the older sign-in; the provider refuses it, as one that keeps a token per
// person and client does. The new session stays, its groups too, and the
// first replica asks no more with the old token. A refusal of the newest
// sign-in's token still ends them all.
func TestARefusalOfAnOlderSignInLeavesTheNewOne(t *testing.T) {
	s, c := cliRefreshStand(t, nil)
	old := s.signIn().session
	b := s.replica(c)
	c.add(time.Minute)
	s.idp.set(func(p *idp) { p.extra = map[string]any{"groups": []string{"ops"}} })
	second := b.signIn().session
	s.idp.set(func(p *idp) { p.refreshWrong = "invalid_grant" })
	c.add(refreshAge + time.Minute)
	for range 2 {
		if got := s.api_(http.MethodGet, clusters, second); got != http.StatusOK {
			t.Fatalf("the newer session, after the older sign-in's token was refused: %d, want 200", got)
		}
	}
	if n := s.refreshed(); n != 1 {
		t.Errorf("%d refreshes, want 1: the refused token is forgotten", n)
	}
	if got := s.api_(http.MethodGet, clusters, old); got != http.StatusOK {
		t.Errorf("the older session, with the groups of the newer sign-in: %d, want 200", got)
	}
	if !strings.Contains(s.logs.String(), "refused to renew the sign-in held here") {
		t.Error("the log does not say that the sign-in held here was refused")
	}
	// The replica of the newest sign-in is refused too: that is the word.
	if got := b.api_(http.MethodGet, clusters, second); got != http.StatusUnauthorized {
		t.Errorf("after the newest sign-in's token was refused: %d, want 401", got)
	}
	if got := s.api_(http.MethodGet, clusters, second); got != http.StatusUnauthorized {
		t.Errorf("the same through the first replica: %d, want 401", got)
	}
	s.noProviderTokenInLog()
}

// TestARefusalAfterAGrantedRefreshEndsTheSessions: the first replica's token
// is granted a refresh after the person signed in through another one, so that
// sign-in did not replace it. A refusal of it afterwards is news of the
// person, and ends their sessions. So does an answer that names another
// subject, whoever signed in where.
func TestARefusalAfterAGrantedRefreshEndsTheSessions(t *testing.T) {
	for _, tc := range []struct {
		wrong   string
		granted bool
	}{{"invalid_grant", true}, {"subject", false}} {
		t.Run(tc.wrong, func(t *testing.T) {
			s, c := cliRefreshStand(t, nil)
			s.idp.set(func(p *idp) { p.extra = map[string]any{"groups": []string{"ops"}} })
			s.signIn()
			b := s.replica(c)
			c.add(time.Minute)
			second := b.signIn().session
			if tc.granted {
				c.add(refreshAge + time.Minute)
				if got := s.api_(http.MethodGet, clusters, second); got != http.StatusOK || s.refreshed() != 1 {
					t.Fatalf("the granted refresh: %d after %d refreshes", got, s.refreshed())
				}
			}
			s.idp.set(func(p *idp) { p.refreshWrong = tc.wrong })
			c.add(refreshAge + time.Minute)
			if got := s.api_(http.MethodGet, clusters, second); got != http.StatusUnauthorized {
				t.Errorf("after the refusal: %d, want 401", got)
			}
		})
	}
}

// TestNoCredentialFollowsARedirect: a revocation endpoint that answers 307
// to another server: the hub does not follow it, so the refresh token and
// the client secret reach nobody else.
func TestNoCredentialFollowsARedirect(t *testing.T) {
	var got atomic.Int32
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { got.Add(1) }))
	t.Cleanup(other.Close)
	s, _, _ := refreshStand(t)
	s.idp.set(func(p *idp) { p.revokeTo = other.URL + "/steal" })
	s.signIn() // replaces the first sign-in's refresh token, which is revoked
	deadline := time.Now().Add(5 * time.Second)
	for !strings.Contains(s.logs.String(), "could not be revoked") && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if n := got.Load(); n != 0 {
		t.Errorf("the server a revocation was redirected to got %d requests", n)
	}
	if !strings.Contains(s.logs.String(), "a redirect the hub does not follow") {
		t.Error("the log does not say that the revocation was redirected")
	}
}

// cliRefreshStand is a hub that reads groups again at refreshAge, with a
// provider that lists offline_access and a binding of ops to viewer, and
// nobody signed in yet.
func cliRefreshStand(t *testing.T, wrap func(store.Store) store.Store) (*stand, *clock) {
	t.Helper()
	s := newStand(t)
	if wrap != nil {
		s.opts.Store = wrap(s.opts.Store)
	}
	s.opts.Auth.GroupsRefresh = refreshAge
	s.restart()
	c := &clock{at: time.Now().UTC()}
	auth.SetNow(s.api.SignIn, c.now)
	s.idp.set(func(p *idp) {
		p.offline = true
		p.extra = map[string]any{"groups": []string{"dev"}}
	})
	ctx := context.Background()
	if err := s.store.Write(ctx, func(q store.Queries) error {
		return q.InsertRoleBinding(ctx, store.RoleBinding{ID: "rb-ops", SubjectKind: "group", SubjectID: "ops", Role: "viewer", Scope: "fleet", ClusterIds: "[]", Etag: "1"})
	}); err != nil {
		t.Fatal(err)
	}
	return s, c
}

// TestAWaitingLoginKeepsTheRefreshToken: between minosctl login's callback
// and the person's click no session and no token exist; a sweep then must
// not let the refresh token go, or the login token's groups would not be
// read again.
func TestAWaitingLoginKeepsTheRefreshToken(t *testing.T) {
	s, c := cliRefreshStand(t, nil)
	start := newCLIStart(49153)
	_, link := s.cliSignIn(start.query())
	s.api.SignIn.Sweep(context.Background())
	if got := s.revokedSoon(1); len(got) != 0 {
		t.Errorf("a sweep while the login waited revoked %d tokens", len(got))
	}
	status, body, _ := s.exchange(link.Query().Get("code"), start.verifier, start.port)
	token, _ := body["secret"].(string)
	if status != http.StatusOK || token == "" {
		t.Fatalf("the exchange: %d", status)
	}
	s.idp.set(func(p *idp) { p.extra = map[string]any{"groups": []string{"ops"}} })
	c.add(refreshAge + time.Minute)
	if got := s.bearer(http.MethodGet, clusters, token, ""); got != http.StatusOK || s.refreshed() != 1 {
		t.Errorf("the login token after the refresh age, a new member of ops: %d after %d refreshes, want 200 after 1", got, s.refreshed())
	}
}

// readHook runs hook once, after the next read of the store ends.
type readHook struct {
	store.Store
	hook atomic.Pointer[func()]
}

func (r *readHook) Read(ctx context.Context, fn func(store.Queries) error) error {
	err := r.Store.Read(ctx, fn)
	if h := r.hook.Swap(nil); h != nil {
		(*h)()
	}
	return err
}

// TestASignInDuringTheSweepKeepsItsToken: a person signs in again while the
// sweep reads the store; what the sweep read is from before the sign-in, and
// the new refresh token is not let go.
func TestASignInDuringTheSweepKeepsItsToken(t *testing.T) {
	rh := &readHook{}
	s, c := cliRefreshStand(t, func(st store.Store) store.Store { rh.Store = st; return rh })
	s.signIn()
	ctx := context.Background()
	u := s.userOf("alice")
	if err := s.store.Write(ctx, func(q store.Queries) error { _, err := q.DeleteSessionsOfUser(ctx, u.ID); return err }); err != nil {
		t.Fatal(err)
	}
	var second *http.Cookie
	hook := func() { second = s.signIn().session }
	rh.hook.Store(&hook)
	s.api.SignIn.Sweep(ctx)
	if second == nil {
		t.Fatal("the sign-in did not run during the sweep")
	}
	held := s.issuedRefresh()
	if got := s.revokedSoon(2); slices.Contains(got, held[len(held)-1]) {
		t.Error("the sweep revoked the refresh token of the sign-in that came while it read the store")
	}
	s.idp.set(func(p *idp) { p.extra = map[string]any{"groups": []string{"ops"}} })
	c.add(refreshAge + time.Minute)
	if got := s.api_(http.MethodGet, clusters, second); got != http.StatusOK || s.refreshed() != 1 {
		t.Errorf("after the refresh age, a new member of ops: %d after %d refreshes, want 200 after 1", got, s.refreshed())
	}
}

// TestNoCodeOrRefreshTokenFollowsARedirect: a token endpoint that answers
// 307 to another server: neither the code exchange nor a refresh follows it.
func TestNoCodeOrRefreshTokenFollowsARedirect(t *testing.T) {
	var got atomic.Int32
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { got.Add(1) }))
	t.Cleanup(other.Close)

	t.Run("exchange", func(t *testing.T) {
		s := newStand(t)
		s.idp.set(func(p *idp) { p.tokenTo = other.URL + "/steal" })
		f := s.finish(s.start("/"))
		if f.session != nil || got.Load() != 0 {
			t.Errorf("a redirecting token endpoint: session %v, the other server got %d requests", f.session != nil, got.Load())
		}
		if !strings.Contains(s.logs.String(), "the token endpoint answered with a redirect") {
			t.Error("the log does not say that the token endpoint redirected")
		}
	})
	t.Run("refresh", func(t *testing.T) {
		s, c, session := refreshStand(t)
		s.idp.set(func(p *idp) { p.tokenTo = other.URL + "/steal" })
		c.add(refreshAge + time.Minute)
		if code := s.api_(http.MethodGet, clusters, session); code != http.StatusForbidden || got.Load() != 0 {
			t.Errorf("a redirecting token endpoint at a refresh: %d, the other server got %d requests", code, got.Load())
		}
		if !strings.Contains(s.logs.String(), "answered with a redirect, which the hub does not follow") {
			t.Error("the log does not say that the token endpoint redirected")
		}
	})
}
