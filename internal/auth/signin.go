package auth

import (
	"bytes"
	"context"
	"crypto/subtle"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"

	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/audit"
	"github.com/minosfleet/minosd/internal/hub/events"
	"github.com/minosfleet/minosd/internal/store"
)

// The paths of sign-in. They are what a browser is sent to, not operations
// of the API.
const (
	LoginPath    = "/auth/login"
	CallbackPath = "/auth/callback"
	LogoutPath   = "/auth/logout"
)

// signInCookie holds a sign-in in progress in the browser that started it:
// the state sent to the identity provider, the nonce expected in the ID
// token, the PKCE verifier and where to go afterwards. The __Host- prefix
// keeps another site from planting one. It lives for signInTime and is
// removed by the callback.
const signInCookie = "__Host-minosd-signin"

const (
	signInTime = 10 * time.Minute
	// idpTimeout bounds every request to the identity provider.
	idpTimeout = 15 * time.Second
	// discoverEvery is the pause between two attempts at discovery.
	discoverEvery = 5 * time.Second
	// maxGroups and maxGroupName bound what is kept of the groups claim.
	maxGroups    = 200
	maxGroupName = 255
	maxSubject   = 255
	maxClaim     = 255
)

// OIDCConfig is the hub's registration at the identity provider.
type OIDCConfig struct {
	// Issuer is the issuer URL, as the provider's discovery document
	// states it. It must be https.
	Issuer string

	ClientID string

	// ClientSecretFile is the path of a file that holds the client secret.
	// It is read at each sign-in, so a rotated secret needs no restart.
	// Empty for a public client, which PKCE alone protects.
	ClientSecretFile string

	// PublicURL is the address people reach the hub at, https and without
	// a path: the callback is PublicURL + CallbackPath and must be
	// registered at the provider.
	PublicURL string

	// Scopes are requested besides "openid".
	Scopes []string

	// GroupsClaim is the claim of the ID token that lists the person's
	// groups.
	GroupsClaim string

	// OfflineAccess asks for offline_access when the provider lists it. A
	// refresh token got so stands for the person's access; one got without
	// it may stand only for the provider's own session (Keycloak), so a
	// refusal to renew it ends nothing but the refresh.
	OfflineAccess bool

	// CAFile is the path of a PEM file with the certificate authorities to
	// trust for the provider, besides nothing: when set, the system's
	// authorities are not used.
	CAFile string

	// HTTPClient, when set, is used for every request to the provider.
	// Tests set it.
	HTTPClient *http.Client
}

// SignIn serves sign-in, the callback and sign-out.
type SignIn struct {
	svc    *Service
	cfg    OIDCConfig
	audit  *audit.Recorder
	events events.Publisher
	client *http.Client

	mu       sync.Mutex
	provider *oidc.Provider
	keys     oidc.KeySet // the provider's, with its cache; set with provider
	// lastFailed is when the last attempt to read the discovery document
	// ended, when it failed.
	lastFailed time.Time

	// mem holds the ID tokens of sessions this process started, for the
	// sign-out at the provider, and one refresh token per person, for
	// reading their groups again.
	mem *providerTokens

	// codes holds the one-time codes of minosctl sign-ins waiting for
	// their exchange.
	codes cliCodes

	// revoking bounds the revocations in flight.
	revoking chan struct{}

	// post is client without following redirects, for every request that
	// carries a credential in its body (the code exchange, a refresh, a
	// revocation): a 307 or 308 would send the body, refresh token and
	// client secret included, to wherever the answer points.
	post *http.Client
}

// NewSignIn checks the configuration and returns the handlers. It does not
// contact the provider: that happens at the first sign-in, so that the hub
// starts while the provider is down.
func NewSignIn(svc *Service, cfg OIDCConfig, rec *audit.Recorder, p events.Publisher) (*SignIn, error) {
	if cfg.Issuer == "" || cfg.ClientID == "" || cfg.PublicURL == "" {
		return nil, errors.New("auth: sign-in needs the issuer, the client id and the public URL of the hub")
	}
	if cfg.Issuer != svc.cfg.Issuer {
		return nil, errors.New("auth: sign-in and the service must name the same issuer")
	}
	for what, raw := range map[string]string{"issuer": cfg.Issuer, "public URL": cfg.PublicURL} {
		u, err := url.Parse(raw)
		if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
			return nil, fmt.Errorf("auth: the %s must be an https URL without credentials, query or fragment", what)
		}
		if what == "public URL" && strings.Trim(u.Path, "/") != "" {
			return nil, errors.New("auth: the public URL must have no path: the session cookie is for the whole host")
		}
	}
	if cfg.GroupsClaim == "" {
		cfg.GroupsClaim = "groups"
	}
	cfg.PublicURL = strings.TrimRight(cfg.PublicURL, "/")
	s := &SignIn{svc: svc, cfg: cfg, audit: rec, events: p, client: cfg.HTTPClient, mem: newProviderTokens(), codes: cliCodes{m: map[string]cliCode{}, byUser: map[string]string{}}}
	if s.client == nil {
		transport := http.DefaultTransport.(*http.Transport).Clone()
		if cfg.CAFile != "" {
			pem, err := os.ReadFile(cfg.CAFile)
			if err != nil {
				return nil, fmt.Errorf("auth: read the provider's certificate authorities: %w", err)
			}
			pool := x509.NewCertPool()
			if !pool.AppendCertsFromPEM(pem) {
				return nil, errors.New("auth: the file of the provider's certificate authorities holds no certificate")
			}
			transport.TLSClientConfig = &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}
		}
		s.client = &http.Client{Transport: transport, Timeout: idpTimeout}
	}
	post := *s.client
	post.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	s.post = &post
	svc.refresher = s
	s.revoking = make(chan struct{}, maxRevoking)
	s.mem.letGo = s.revoke
	return s, nil
}

// FormOrigin returns the origin of an issuer URL ("https://host[:port]"):
// the one place besides the hub itself that the console's sign-out form may
// lead to, by the redirect to the provider's sign-out.
func FormOrigin(issuer string) (string, error) {
	u, err := url.Parse(issuer)
	if err != nil || u.Scheme != "https" || u.Host == "" {
		return "", errors.New("auth: the issuer must be an https URL")
	}
	return u.Scheme + "://" + u.Host, nil
}

// Register adds the four paths to a mux.
func (s *SignIn) Register(mux *http.ServeMux) {
	mux.HandleFunc("GET "+LoginPath, s.login)
	mux.HandleFunc("GET "+CLILoginPath, s.cliLogin)
	mux.HandleFunc("GET "+CallbackPath, s.callback)
	mux.HandleFunc("POST "+LogoutPath, s.logout)
}

// discover returns the provider, asking it for its discovery document the
// first time and again discoverEvery after an attempt that failed. Callers
// wait for an attempt under way and share its result.
func (s *SignIn) discover(ctx context.Context) (*oidc.Provider, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.provider != nil {
		return s.provider, nil
	}
	if time.Since(s.lastFailed) < discoverEvery {
		return nil, errors.New("discovery failed a moment ago")
	}
	ctx, cancel := context.WithTimeout(oidc.ClientContext(context.WithoutCancel(ctx), s.client), idpTimeout)
	defer cancel()
	p, err := oidc.NewProvider(ctx, s.cfg.Issuer)
	var d struct {
		Keys string `json:"jwks_uri"`
	}
	if err == nil {
		err = p.Claims(&d)
	}
	if err != nil {
		// The pause counts from the end of the attempt: those who waited
		// for it are told at once, however long it took.
		s.lastFailed = time.Now()
		return nil, err
	}
	s.keys = oidc.NewRemoteKeySet(oidc.ClientContext(context.Background(), s.client), d.Keys)
	s.provider = p
	return p, nil
}

func (s *SignIn) oauth(p *oidc.Provider) (*oauth2.Config, error) {
	c := &oauth2.Config{
		ClientID:    s.cfg.ClientID,
		Endpoint:    p.Endpoint(),
		RedirectURL: s.cfg.PublicURL + CallbackPath,
		Scopes:      append([]string{oidc.ScopeOpenID}, withOfflineAccess(s.cfg.Scopes, p, s.cfg.OfflineAccess)...),
	}
	if s.cfg.ClientSecretFile != "" {
		b, err := os.ReadFile(s.cfg.ClientSecretFile)
		if err != nil {
			// The error names the path, never the content.
			return nil, fmt.Errorf("read the client secret file: %w", err)
		}
		c.ClientSecret = strings.TrimSpace(string(b))
		if c.ClientSecret == "" {
			return nil, errors.New("the client secret file is empty")
		}
		c.Endpoint.AuthStyle = authStyle(p)
	}
	return c, nil
}

// authStyle is how the client secret is sent to the token endpoint, from the
// provider's token_endpoint_auth_methods_supported: client_secret_basic, the
// default when the list is absent (OpenID Connect Discovery 1.0, section 3),
// or client_secret_post when only that is listed. Without it the library
// would try one way and then the other on every request that fails, a
// refused refresh included, because the configuration is made anew for each
// request (the secret file is read each time).
func authStyle(p *oidc.Provider) oauth2.AuthStyle {
	var d struct {
		Methods []string `json:"token_endpoint_auth_methods_supported"`
	}
	if p.Claims(&d) != nil || len(d.Methods) == 0 || slices.Contains(d.Methods, "client_secret_basic") {
		return oauth2.AuthStyleInHeader
	}
	if slices.Contains(d.Methods, "client_secret_post") {
		return oauth2.AuthStyleInParams
	}
	return oauth2.AuthStyleAutoDetect
}

// pending is the content of the sign-in cookie.
type pending struct {
	State    string `json:"s"`
	Nonce    string `json:"n"`
	Verifier string `json:"v"`
	ReturnTo string `json:"r"`

	// CLI is set for the browser leg of `minosctl login`: the callback
	// then starts no session and makes a code for minosctl instead.
	CLI *cliRequest `json:"cli,omitempty"`
}

// localPath returns p when it is a path on this hub and "/" otherwise, so
// that sign-in cannot be used to send a person to another site.
//
// The whole value must be printable ASCII without spaces or backslashes (a
// browser reads a backslash as a slash, and drops tabs and line breaks). Its
// path, the part before the first "?" or "#", must start with one slash and,
// with its percent-encoding undone up to three times, at every step still
// start with one slash, hold no "//", no "." or ".." segment, no backslash
// and no control character. "/%2F%2Fevil.example" is refused, though a
// browser would keep it on this hub, because a page that decodes its own
// path could take it for another host; dot segments are refused because the
// redirect cleans them away and could leave such a path behind. The query
// and the fragment are not decoded: what they hold is the page's own.
func localPath(p string) string {
	if len(p) > 1024 || strings.IndexFunc(p, notInPath) >= 0 {
		return "/"
	}
	path := p
	if i := strings.IndexAny(p, "?#"); i >= 0 {
		path = p[:i]
	}
	for cur, undone := path, 0; ; undone++ {
		if !strings.HasPrefix(cur, "/") || strings.Contains(cur, "//") || strings.IndexFunc(cur, notInDecodedPath) >= 0 {
			return "/"
		}
		for _, seg := range strings.Split(cur, "/") {
			if seg == "." || seg == ".." {
				return "/"
			}
		}
		next, err := url.PathUnescape(cur)
		if err != nil || undone == 3 && next != cur {
			return "/"
		}
		if next == cur {
			break
		}
		cur = next
	}
	u, err := url.Parse(p)
	if err != nil || u.Scheme != "" || u.Host != "" || u.Opaque != "" || u.User != nil {
		return "/"
	}
	return p
}

// notInPath is what a return path may not hold: anything but printable
// ASCII, the space, and the backslash.
func notInPath(r rune) bool { return r <= ' ' || r > '~' || r == '\\' }

// notInDecodedPath is what a return path may not hold once its
// percent-encoding is undone: a control character or the backslash.
func notInDecodedPath(r rune) bool { return r < ' ' || r == 0x7f || r == '\\' }

func (s *SignIn) setCookie(w http.ResponseWriter, name, value string, maxAge int) {
	http.SetCookie(w, &http.Cookie{
		Name:     name,
		Value:    value,
		Path:     "/",
		MaxAge:   maxAge,
		HttpOnly: true,
		Secure:   true,
		SameSite: http.SameSiteLaxMode,
	})
}

// noStore keeps answers that set or depend on a credential out of caches.
func noStore(w http.ResponseWriter) { w.Header().Set("Cache-Control", "no-store") }

// login starts a sign-in: it sends the browser to the identity provider with
// a fresh state, nonce and PKCE challenge, and leaves their counterparts in a
// cookie of this browser.
func (s *SignIn) login(w http.ResponseWriter, r *http.Request) {
	noStore(w)
	s.begin(w, r, pending{ReturnTo: localPath(r.URL.Query().Get("return_to"))})
}

// begin sends the browser to the identity provider with a fresh state, nonce
// and PKCE challenge, and keeps them with pend in this browser's sign-in
// cookie.
func (s *SignIn) begin(w http.ResponseWriter, r *http.Request, pend pending) {
	p, err := s.discover(r.Context())
	if err != nil {
		s.svc.log.ErrorContext(r.Context(), "sign-in: the identity provider cannot be reached", "error", err.Error())
		writeProblem(w, r, http.StatusServiceUnavailable, "can't connect to the identity provider; try again shortly")
		return
	}
	conf, err := s.oauth(p)
	if err != nil {
		s.svc.log.ErrorContext(r.Context(), "sign-in: configuration", "error", err.Error())
		writeProblem(w, r, http.StatusInternalServerError, "internal error")
		return
	}
	pend.State, pend.Nonce, pend.Verifier = randomString(32), randomString(32), oauth2.GenerateVerifier()
	b, _ := json.Marshal(pend)
	s.setCookie(w, signInCookie, base64.RawURLEncoding.EncodeToString(b), int(signInTime.Seconds()))
	http.Redirect(w, r, conf.AuthCodeURL(pend.State, oidc.Nonce(pend.Nonce), oauth2.S256ChallengeOption(pend.Verifier)), http.StatusSeeOther)
}

// claims is what the hub reads from an ID token besides what the library
// verifies.
type claims struct {
	Email string `json:"email"`
	Name  string `json:"name"`
}

// callback finishes a sign-in. Every failure gets the same short answer;
// the reason is in the hub's log.
func (s *SignIn) callback(w http.ResponseWriter, r *http.Request) {
	noStore(w)
	ctx := r.Context()
	fail := func(status int, why string, args ...any) {
		s.svc.log.WarnContext(ctx, "sign-in failed: "+why, args...)
		if s.svc.OnRefused != nil {
			s.svc.OnRefused("sign-in")
		}
		writeProblem(w, r, status, "sign-in failed; go back to minosd and sign in again")
	}

	// The cookie is used once: it is removed whatever happens next.
	cookies := r.CookiesNamed(signInCookie)
	s.setCookie(w, signInCookie, "", -1)
	if len(cookies) != 1 {
		fail(http.StatusBadRequest, "no sign-in was started in this browser, or it has expired")
		return
	}
	var pend pending
	if b, err := base64.RawURLEncoding.DecodeString(cookies[0].Value); err != nil || json.Unmarshal(b, &pend) != nil ||
		pend.State == "" || pend.Nonce == "" || pend.Verifier == "" {
		fail(http.StatusBadRequest, "the sign-in cookie cannot be read")
		return
	}
	q := r.URL.Query()
	if subtle.ConstantTimeCompare([]byte(q.Get("state")), []byte(pend.State)) != 1 {
		fail(http.StatusBadRequest, "the state is not the one this browser was given")
		return
	}
	if q.Get("error") != "" {
		// The provider's own words are not logged: they are free text
		// from outside. Its error code is one of a short list.
		fail(http.StatusBadRequest, "the identity provider answered with an error", "code", audit.Cut(q.Get("error"), 64))
		return
	}
	code := q.Get("code")
	if code == "" {
		fail(http.StatusBadRequest, "no authorization code")
		return
	}

	p, err := s.discover(ctx)
	if err != nil {
		fail(http.StatusServiceUnavailable, "the identity provider cannot be reached", "error", err.Error())
		return
	}
	conf, err := s.oauth(p)
	if err != nil {
		fail(http.StatusInternalServerError, "configuration", "error", err.Error())
		return
	}
	idpCtx, cancel := context.WithTimeout(oidc.ClientContext(ctx, s.post), idpTimeout)
	defer cancel()
	tok, err := conf.Exchange(idpCtx, code, oauth2.VerifierOption(pend.Verifier))
	if err != nil {
		// The library's error can quote the provider's response body, so
		// only its kind is logged.
		var re *oauth2.RetrieveError
		if errors.As(err, &re) && re.Response != nil && re.Response.StatusCode/100 == 3 {
			fail(http.StatusBadGateway, "the token endpoint answered with a redirect, which the hub does not follow", "status", re.Response.StatusCode)
		} else if errors.As(err, &re) {
			fail(http.StatusBadRequest, "the identity provider refused the code", "code", audit.Cut(re.ErrorCode, 64))
		} else {
			fail(http.StatusBadGateway, "the code could not be exchanged", "error", fmt.Sprintf("%T", err))
		}
		return
	}
	// A refresh token of a sign-in that fails from here on is let go, and so
	// revoked: held is set where the memory takes it over.
	offline, held := slices.Contains(conf.Scopes, scopeOfflineAccess), false
	defer func() {
		if !held {
			s.mem.letGoUnheld(tok.RefreshToken, offline)
		}
	}()
	raw, _ := tok.Extra("id_token").(string)
	if raw == "" {
		fail(http.StatusBadGateway, "the identity provider sent no ID token")
		return
	}
	// The access token is dropped here: the hub needs to know who signed in
	// and nothing else of the provider. A refresh token is kept in memory
	// once the sign-in is stored, for reading the groups again.
	idToken, err := s.verifyIDToken(idpCtx, p, raw)
	if errors.Is(err, errKeysNotRead) {
		fail(http.StatusServiceUnavailable, "the ID token could not be checked", "error", err.Error())
		return
	}
	if err != nil {
		fail(http.StatusBadRequest, "the ID token is not valid", "error", fmt.Sprintf("%T", err))
		return
	}
	if subtle.ConstantTimeCompare([]byte(idToken.Nonce), []byte(pend.Nonce)) != 1 {
		fail(http.StatusBadRequest, "the nonce of the ID token is not the one this browser was given")
		return
	}
	if idToken.Issuer != s.cfg.Issuer || idToken.Subject == "" || len(idToken.Subject) > maxSubject {
		fail(http.StatusBadRequest, "the ID token names no subject the hub can keep, or another issuer")
		return
	}
	var c claims
	var all map[string]json.RawMessage
	if err := idToken.Claims(&c); err != nil {
		c = claims{} // optional claims of an unexpected type are left out
	}
	_ = idToken.Claims(&all)
	gc := readGroups(all, s.cfg.GroupsClaim)
	// A refresh of this person's groups that is in flight acts on nothing
	// once this sign-in has begun to be stored.
	s.mem.signingIn(idToken.Subject)

	// A session this browser already has is ended: the person who signs in
	// now may be another, and one browser holds one session. A sign-in for
	// minosctl starts no session and leaves the browser's as it is.
	replaced, _ := sessionCookieOf(r)
	forCLI := pend.CLI != nil
	if forCLI {
		replaced = ""
	}
	user, session, denied, err := s.signIn(ctx, idToken.Issuer, idToken.Subject, c, gc, replaced, !forCLI)
	entry := audit.Entry{Action: "signIn", ResourceType: "users", SourceAddress: sourceAddress(r), UserAgent: r.UserAgent(), RequestID: requestID(ctx)}
	switch {
	case err != nil:
		fail(http.StatusInternalServerError, "the sign-in could not be stored", "error", err.Error())
		return
	case denied:
		entry.ActorKind, entry.ActorID, entry.ResourceID = audit.ActorUser, user.ID, user.ID
		entry.Outcome, entry.Status, entry.Reason = audit.OutcomeDenied, http.StatusForbidden, "the user is disabled"
		_ = s.audit.Record(ctx, entry)
		fail(http.StatusForbidden, "the user is disabled", "user", user.ID)
		return
	}
	s.mem.signInStored(user.ID, user.LastSignInAt.Int64)
	entry.ActorKind, entry.ActorID, entry.ResourceID = audit.ActorUser, user.ID, user.ID
	entry.Outcome, entry.Status = audit.OutcomeSuccess, http.StatusSeeOther
	if forCLI {
		entry.Status = http.StatusOK // the page with the link to minosctl
	}
	if err := s.audit.Record(ctx, entry); err != nil {
		// A sign-in that leaves no trail is not completed: the session
		// just made is taken back, and no code is made.
		if session.id != "" {
			_ = s.svc.store.Write(ctx, func(q store.Queries) error { _, err := q.DeleteSession(ctx, session.id); return err })
		}
		fail(http.StatusInternalServerError, "the sign-in could not be recorded")
		return
	}
	if gc.state != GroupsPresent || gc.dropped > 0 {
		// Why a person has fewer groups than they expect: the claim's
		// name, its state and counts; never a group's name or the token.
		s.svc.log.InfoContext(ctx, "sign-in: the groups claim gave "+groupsSaid(gc), "user", user.ID,
			"claim", s.cfg.GroupsClaim, "state", gc.state, "kept", len(gc.groups), "leftOut", gc.dropped)
	}
	now := s.svc.now()
	if forCLI {
		// The code first: while it waits, it is what keeps the refresh
		// token from being let go.
		code := s.codes.put(user.ID, *pend.CLI, now)
		if code != "" {
			held = true
			s.mem.putRefresh(user.ID, user.Subject, tok.RefreshToken, offline, user.LastSignInAt.Int64)
		}
		if code == "" {
			s.svc.log.WarnContext(ctx, "sign-in: too many minosctl sign-ins wait for their exchange", "user", user.ID)
			writeProblem(w, r, http.StatusServiceUnavailable, "too many pending minosctl sign-ins; try again in two minutes")
			return
		}
		who := c.Name
		if c.Email != "" {
			who = c.Email
		}
		if who == "" {
			who = user.ID
		}
		s.showCLIPage(w, audit.Cut(who, maxClaim), *pend.CLI, code)
		return
	}
	if session.replaced != "" {
		s.mem.take(session.replaced)
	}
	s.mem.putSession(user.ID, user.Subject, session.id, raw, now.Add(s.svc.cfg.SessionLifetime), now)
	held = true
	s.mem.putRefresh(user.ID, user.Subject, tok.RefreshToken, offline, user.LastSignInAt.Int64)
	s.setCookie(w, SessionCookie, session.value, int(s.svc.cfg.SessionLifetime.Seconds()))
	http.Redirect(w, r, localPath(pend.ReturnTo), http.StatusSeeOther)
}

// The states of the groups claim at a sign-in, as the hub records them and
// GET /me tells them. They say why a person has the groups they have; none
// of them gives a group the claim does not list.
const (
	// GroupsPresent: the claim is a list of strings or one string. Values
	// that are not text, empty, too long or beyond the first maxGroups are
	// left out and counted.
	GroupsPresent = "present"
	// GroupsAbsent: the ID token has no such claim, or has it as null. A
	// null is read as not returned: OpenID Connect Core 5.3.2 says so of
	// the UserInfo response, and the hub applies it to the ID token.
	GroupsAbsent = "absent"
	// GroupsDistributed: the token names the claim in _claim_names, an
	// aggregated or distributed claim (OpenID Connect Core 5.6.2). The hub
	// never fetches it, and takes no value of the claim from the token
	// itself either: it cannot tell which of the two is the provider's list.
	GroupsDistributed = "distributed"
	// GroupsMalformed: the claim is there and is neither a string nor a
	// list, or _claim_names cannot be read.
	GroupsMalformed = "malformed"
)

// groupsClaim is what the hub made of the groups claim of an ID token.
type groupsClaim struct {
	groups  []string
	state   string
	dropped int // values of a present claim that were left out
}

// readGroups reads the groups claim named name from all, the claims of a
// verified ID token. What is not text, empty, too long or beyond the first
// maxGroups is left out and counted, which can only take access away.
func readGroups(all map[string]json.RawMessage, name string) groupsClaim {
	if names, ok := all["_claim_names"]; ok {
		var m map[string]json.RawMessage
		if json.Unmarshal(names, &m) != nil {
			// go-oidc refuses such a token before this; if one comes,
			// whether the claim is distributed cannot be decided. (A null
			// is read as an empty object: it names no claim.)
			return groupsClaim{state: GroupsMalformed}
		}
		if _, ok := m[name]; ok {
			return groupsClaim{state: GroupsDistributed}
		}
	}
	raw, ok := all[name]
	if !ok || bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return groupsClaim{state: GroupsAbsent}
	}
	var list []any
	if json.Unmarshal(raw, &list) != nil {
		var one string
		if json.Unmarshal(raw, &one) != nil {
			return groupsClaim{state: GroupsMalformed}
		}
		list = []any{one}
	}
	out := groupsClaim{state: GroupsPresent}
	for _, v := range list {
		g, ok := v.(string)
		if !ok || g == "" || len(g) > maxGroupName || len(out.groups) == maxGroups {
			out.dropped++
			continue
		}
		out.groups = append(out.groups, g)
	}
	return out
}

// groupsSaid is the end of the log line of a sign-in whose groups claim was
// not plainly present.
func groupsSaid(gc groupsClaim) string {
	switch gc.state {
	case GroupsPresent:
		return "groups with some values left out (not text, empty, too long or past the limit)"
	case GroupsAbsent:
		return "no groups: the ID token does not have the claim"
	case GroupsDistributed:
		return "no groups: the claim is distributed or aggregated (_claim_names), and the hub does not fetch it"
	default:
		return "no groups: the claim is neither a string nor a list"
	}
}

// issuedSession is a session made at sign-in, and the id of the session it
// replaced, if any.
type issuedSession struct{ id, value, replaced string }

// signIn records a completed sign-in: the user (made known now if the hub
// has not seen them; a new user has no access), their groups, and a new
// session in place of the one the browser had. denied is true for a
// disabled user, for whom nothing is written.
//
// Without withSession (a sign-in for minosctl) no session is made, and
// replaced must be empty.
func (s *SignIn) signIn(ctx context.Context, issuer, subject string, c claims, gc groupsClaim, replaced string, withSession bool) (user store.User, session issuedSession, denied bool, err error) {
	now := s.svc.now().Truncate(time.Microsecond)
	created := false
	replacedID := ""
	err = s.svc.store.Write(ctx, func(q store.Queries) error {
		replacedID = ""
		u, err := q.GetUserByIdentity(ctx, issuer, subject)
		switch {
		case errors.Is(err, store.ErrNotFound):
			u = store.User{ID: "us-" + randomHex(16), Issuer: issuer, Subject: subject, Etag: randomHex(12), CreatedAt: store.Micros(now)}
			if name := audit.Cut(c.Name, maxClaim); name != "" {
				u.DisplayName.String, u.DisplayName.Valid = name, true
			}
			if err := q.InsertUser(ctx, u); err != nil {
				return err
			}
			created = true
		case err != nil:
			return err
		case u.Disabled:
			user, denied = u, true
			return nil
		}
		if email := audit.Cut(c.Email, maxClaim); email != "" {
			u.Email.String, u.Email.Valid = email, true
		} else {
			u.Email.String, u.Email.Valid = "", false
		}
		u.LastSignInAt.Int64, u.LastSignInAt.Valid = store.Micros(now), true
		u.GroupsReadAt = u.LastSignInAt
		u.GroupsClaim.String, u.GroupsClaim.Valid = gc.state, true
		u.GroupsDropped = int64(gc.dropped)
		if _, err := q.UpdateUserSignIn(ctx, u); err != nil {
			return err
		}
		if err := q.ReplaceUserGroups(ctx, u.ID, gc.groups); err != nil {
			return err
		}
		if wellFormed(replaced, sessionPrefix) {
			if old, err := q.GetSessionByHash(ctx, HashSecret(replaced)); err == nil {
				if _, err := q.DeleteSession(ctx, old.ID); err != nil {
					return err
				}
				replacedID = old.ID
			} else if !errors.Is(err, store.ErrNotFound) {
				return err
			}
		}
		if !withSession {
			user = u
			return nil
		}
		id, value, err := s.svc.insertSession(ctx, q, u.ID, now)
		if err != nil {
			return err
		}
		user, session = u, issuedSession{id: id, value: value, replaced: replacedID}
		return nil
	})
	if err != nil {
		return store.User{}, issuedSession{}, false, err
	}
	if !denied {
		action := server.Updated
		if created {
			action = server.Created
		}
		s.events.Publish(server.ResourceKindUser, user.ID, action, "")
	}
	return user, session, denied, nil
}

// logout ends the session of the request, then removes its cookie, then
// sends the browser on with 303 See Other: to the identity provider's
// sign-out when the provider advertises one (OpenID Connect RP-Initiated
// Logout 1.0), and to SignedOutPath otherwise. Without a session it does the same, so
// that signing out twice is not an error.
//
// The session is deleted in the store before anything else. When the store
// fails, the session may still be valid: the answer is 503 and the cookie is
// kept, so that the person can try again and is not told they are signed out
// while their session still works. A browser is sent to the console's
// SignedOutPath with a fixed word that names the failure (logoutFailed).
//
// A cross-site request never reaches it: the hub refuses those for every
// method that changes something.
func (s *SignIn) logout(w http.ResponseWriter, r *http.Request) {
	noStore(w)
	ctx := r.Context()
	value, has := sessionCookieOf(r)
	var se store.Session
	found := false
	if has && wellFormed(value, sessionPrefix) {
		err := s.svc.store.Write(ctx, func(q store.Queries) error {
			found = false
			got, err := q.GetSessionByHash(ctx, HashSecret(value))
			if errors.Is(err, store.ErrNotFound) {
				return nil
			}
			if err != nil {
				return err
			}
			if _, err := q.DeleteSession(ctx, got.ID); err != nil {
				return err
			}
			se, found = got, true
			return nil
		})
		if err != nil {
			s.svc.log.WarnContext(ctx, "sign-out: the session could not be ended", "error", err.Error())
			logoutFailed(w, r, http.StatusServiceUnavailable, "the session could not be ended now; try again", SignOutNotEnded)
			return
		}
	}
	// The session is gone from the store; only now is the cookie removed.
	s.setCookie(w, SessionCookie, "", -1)
	hint := ""
	if found {
		hint = s.mem.take(se.ID)
		s.letGoIfUnused(ctx, se.UserID)
		if err := s.audit.Record(ctx, audit.Entry{ActorKind: audit.ActorUser, ActorID: se.UserID, Action: "signOut", ResourceType: "users", ResourceID: se.UserID,
			Outcome: audit.OutcomeSuccess, Status: http.StatusSeeOther, SourceAddress: sourceAddress(r), UserAgent: r.UserAgent(), RequestID: requestID(ctx)}); err != nil {
			// The session has ended and the cookie is removed; what
			// is missing is the trail, and the caller is told.
			logoutFailed(w, r, http.StatusInternalServerError, "the session has ended, but the sign-out could not be recorded", SignOutNotRecorded)
			return
		}
	}
	http.Redirect(w, r, s.afterLogout(ctx, hint), http.StatusSeeOther)
}

// PostLogoutPath is where the identity provider sends the browser back
// after its own sign-out: PublicURL + PostLogoutPath must be registered at
// the provider as a post-logout redirect URI.
const PostLogoutPath = "/"

// afterLogout is where the browser goes after the hub's session has ended:
// the provider's end_session_endpoint, with the ID token of the session as
// id_token_hint and the way back when this process still holds the token, with
// client_id alone when it does not, or SignedOutPath when the
// provider advertises no such endpoint, cannot be reached for its discovery
// document (asked at most every discoverEvery, for at most idpTimeout), or
// advertises one that is not an https URL on the issuer's origin.
func (s *SignIn) afterLogout(ctx context.Context, hint string) string {
	p, err := s.discover(ctx)
	if err != nil {
		s.svc.log.WarnContext(ctx, "sign-out: the identity provider cannot be reached; the sign-out stays local", "error", err.Error())
		return SignedOutPath
	}
	var d struct {
		EndSession string `json:"end_session_endpoint"`
	}
	if p.Claims(&d) != nil || d.EndSession == "" {
		return SignedOutPath
	}
	u, err := url.Parse(d.EndSession)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.Fragment != "" {
		s.svc.log.WarnContext(ctx, "sign-out: the provider's end_session_endpoint is not an https URL; the sign-out stays local")
		return SignedOutPath
	}
	// The console's policy lets its sign-out form lead to the issuer's
	// origin only (FormOrigin): a browser refuses a redirect anywhere else.
	if iss, err := url.Parse(s.cfg.Issuer); err != nil || !strings.EqualFold(u.Host, iss.Host) {
		s.svc.log.WarnContext(ctx, "sign-out: the provider's end_session_endpoint is not on the issuer's origin; the sign-out stays local")
		return SignedOutPath
	}
	q := u.Query()
	q.Del("id_token_hint")
	q.Del("post_logout_redirect_uri")
	q.Set("client_id", s.cfg.ClientID)
	// The way back to the hub goes only with the hint. Dex answers a
	// return address without id_token_hint with 400 when it holds no
	// session for the browser; without the address it shows its own page
	// (Dex and Keycloak, as the tests pin them, ask first when a session
	// is there). The hint is held in memory only: after a restart, on
	// another replica or past the memory's bounds, that is where a
	// sign-out ends.
	if hint != "" {
		q.Set("id_token_hint", hint)
		q.Set("post_logout_redirect_uri", s.cfg.PublicURL+PostLogoutPath)
	}
	u.RawQuery = q.Encode()
	return u.String()
}

// sourceAddress is the client address the hub put into the request's
// context (WithRequestClient); without one, the address that connected.
func sourceAddress(r *http.Request) string {
	if c, ok := r.Context().Value(requestClientKey{}).(requestClient); ok {
		return c.source
	}
	return TrustedProxies(nil).ClientAddress(r)
}

// requestIDKey is under which the hub puts the id of a request into its
// context.
type requestIDKey struct{}

// WithRequestID returns a context that carries the id of the request.
func WithRequestID(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, requestIDKey{}, id)
}

// RequestID returns the id of the request, or "".
func RequestID(ctx context.Context) string { return requestID(ctx) }

func requestID(ctx context.Context) string {
	id, _ := ctx.Value(requestIDKey{}).(string)
	return id
}
