package auth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/getkin/kin-openapi/openapi3filter"

	"github.com/minosfleet/minosd/internal/api/httpapi"
	"github.com/minosfleet/minosd/internal/store"
)

// SessionCookie is the name of the session cookie. The __Host- prefix makes
// the browser accept it only over TLS, for this host alone and for every
// path, so that no other site under the same domain can set or replace it.
const SessionCookie = "__Host-minosd-session"

// The security schemes of the contract.
const (
	schemeBearer  = "BearerAuth"
	schemeSession = "SessionCookie"
)

// touchEvery is how often the time of last use of a credential is written:
// not on every request, which would make every read a write. A session with a
// short idle limit is written more often (touchSession).
const touchEvery = time.Minute

// touchSession is how often the last use of a session is written. The idle
// limit counts from what is written, so a session can end up to this long
// before the limit: at most a tenth of it.
func (s *Service) touchSession() time.Duration { return min(touchEvery, s.cfg.SessionIdle/10) }

// Config is what the service needs to know.
type Config struct {
	// Issuer is the identity provider the hub trusts for sign-in.
	Issuer string

	// BootstrapAdminSubject is the subject, at Issuer, of the one person
	// who is admin of everything without a role binding: the way into a
	// hub that has no role bindings yet. Empty means nobody.
	BootstrapAdminSubject string

	// SessionLifetime is how long a session lasts at most; SessionIdle how
	// long it lasts without a request.
	SessionLifetime time.Duration
	SessionIdle     time.Duration

	// GroupsMaxAge is for how long after they were read from the identity
	// provider a person's groups are believed. After this time the role
	// bindings of those groups grant them nothing, by session or by token,
	// until the groups are read again: at a sign-in, or through the
	// provider's refresh token.
	GroupsMaxAge time.Duration

	// GroupsRefresh is the age of a person's groups at which a request of
	// theirs has the hub read them again through the provider's refresh
	// token, when this process holds one. Below GroupsMaxAge; zero never
	// refreshes.
	GroupsRefresh time.Duration
}

// groupsRefresher reads a person's groups again at the identity provider. The
// sign-in is one.
type groupsRefresher interface {
	// refreshGroups reports whether the store changed: new groups, or
	// groups dropped and sessions ended.
	refreshGroups(ctx context.Context, userID, subject string) bool
	// sessionSeen records a request of a session.
	sessionSeen(sessionID string, now time.Time)
}

// Service authenticates requests and decides what they may do.
type Service struct {
	cfg   Config
	store store.Store
	log   *slog.Logger
	now   func() time.Time

	// OnRefused, when set, is called for every refused credential with the
	// kind of credential ("token", "session", "none", "both").
	OnRefused func(kind string)

	// OnDenied, when set, is called for every call a valid credential did
	// not allow, with the operation.
	OnDenied func(operationID string)

	refresher groupsRefresher

	// warned holds the ids of the role bindings this process has said it
	// ignores, so that each is logged once, not at every request.
	warned sync.Map
}

// warnIgnored says once per process that a stored role binding grants
// nothing, and why. It names the binding and its subject (kind and id).
// For admin on chosen clusters it also names the role, scope and clusters,
// which the hub wrote and which hold no secret. For a binding that cannot
// be read it names the part that cannot be read, by its API field, and not
// what that part holds: the role or scope is logged only when it is one
// this hub knows, and the clusters and labels never.
func (s *Service) warnIgnored(ctx context.Context, b store.RoleBinding, fault BindingFault) {
	if _, seen := s.warned.LoadOrStore(b.ID, struct{}{}); seen {
		return
	}
	if fault == BindingAdminOnClusters {
		s.log.WarnContext(ctx, "role binding ignored: role admin is granted only on the whole fleet, so this binding of admin on chosen clusters grants nothing; replace it with operator on its clusters, or remove it",
			"roleBinding", b.ID, "subjectKind", b.SubjectKind, "subjectId", b.SubjectID, "role", b.Role, "scope", b.Scope, "clusterIds", b.ClusterIds)
		return
	}
	// An unreadable binding: which part is said, not what the part holds
	// (a column that cannot be read is not repeated into the log).
	r := ReadStoredBinding(b)
	part := r.Part
	attrs := []any{"roleBinding", b.ID, "subjectKind", b.SubjectKind, "subjectId", b.SubjectID, "unreadable", string(part)}
	if ParseRole(b.Role) != NoRole {
		attrs = append(attrs, "role", b.Role)
	}
	if slices.Contains(knownScopes, b.Scope) {
		attrs = append(attrs, "scope", b.Scope)
	}
	s.log.WarnContext(ctx, "role binding ignored: it cannot be read, "+part.Why()+"; it grants nothing; "+UnreadableRemedy(r.Newer), attrs...)
}

// WarnIgnoredBindings logs, at warning, every stored role binding that
// grants nothing: at the hub's start, so that an upgrade that stops a
// binding from granting is said at once and not only when its holder next
// calls. Each is logged once per process.
func (s *Service) WarnIgnoredBindings(ctx context.Context) error {
	return s.store.Read(ctx, func(q store.Queries) error {
		all, err := q.ListRoleBindings(ctx)
		if err != nil {
			return err
		}
		for _, b := range all {
			if _, fault := ParseStoredBinding(b); fault != BindingGrants {
				s.warnIgnored(ctx, b, fault)
			}
		}
		return nil
	})
}

// NewService returns a service over s.
func NewService(cfg Config, s store.Store, log *slog.Logger) (*Service, error) {
	if cfg.SessionLifetime <= 0 || cfg.SessionIdle <= 0 {
		return nil, errors.New("auth: the lifetime of a session and its idle time must be set")
	}
	if cfg.GroupsMaxAge <= 0 {
		return nil, errors.New("auth: for how long the groups of a sign-in are believed must be set")
	}
	if cfg.GroupsRefresh < 0 || cfg.GroupsRefresh > 0 && cfg.GroupsRefresh >= cfg.GroupsMaxAge {
		return nil, errors.New("auth: groups are read again before they are too old to be believed: the refresh age must be below the maximum age")
	}
	if cfg.BootstrapAdminSubject != "" && cfg.Issuer == "" {
		return nil, errors.New("auth: a bootstrap admin needs the issuer their subject belongs to")
	}
	return &Service{cfg: cfg, store: s, log: log, now: func() time.Time { return time.Now().UTC() }}, nil
}

// errRefused is the one error for every credential that is not accepted. Why
// is logged, never returned: the caller has shown no valid credential.
var errRefused = errors.New("credential refused")

func (s *Service) refuse(ctx context.Context, kind, why string) error {
	s.log.InfoContext(ctx, "credential refused", "kind", kind, "reason", why)
	if s.OnRefused != nil {
		s.OnRefused(kind)
	}
	return errRefused
}

// errUnavailable is the one error for a credential that could not be
// checked: the store failed while it was looked up or while its use was
// recorded. It is neither accepted nor refused; the API answers 503, so that
// a client does not take a good credential for a bad one. Why is logged,
// never returned.
var errUnavailable = fmt.Errorf("auth: %w", httpapi.ErrUnavailable)

// unavailable logs why a credential could not be checked and returns
// errUnavailable. It is not counted as a refused credential: a failing store
// is not a caller with a bad credential.
//
// When the request itself has ended (its client went away), the store did not
// fail: that is not worth a warning, and the API does not count it as a 503.
// The credential is still not accepted.
func (s *Service) unavailable(ctx context.Context, kind, why string) error {
	if ctx.Err() != nil {
		s.log.DebugContext(ctx, "the request ended while its credential was checked", "kind", kind, "reason", why)
		return errUnavailable
	}
	s.log.WarnContext(ctx, "credential could not be checked", "kind", kind, "reason", why)
	return errUnavailable
}

// Authenticate checks the credential of a request for one security scheme of
// the contract, and records who the request comes from. It is the
// authenticator of the API handler.
//
// A request must present exactly one credential. One that carries both a
// bearer token and the session cookie is refused: a browser never sends a
// token, and a program never holds the cookie, so both together is not a
// request this hub's clients make.
func (s *Service) Authenticate(ctx context.Context, in *openapi3filter.AuthenticationInput) error {
	r := in.RequestValidationInput.Request
	bearer, hasBearer := bearerOf(r)
	cookie, hasCookie := sessionCookieOf(r)
	if hasBearer && hasCookie {
		return s.refuse(ctx, "both", "a token and a session cookie in one request")
	}

	var of func() (*Principal, *refreshDue, error)
	switch in.SecuritySchemeName {
	case schemeBearer:
		if !hasBearer {
			if !hasCookie {
				return s.refuse(ctx, "none", "no credential")
			}
			return errRefused // the other scheme decides
		}
		of = func() (*Principal, *refreshDue, error) { return s.principalOfToken(ctx, bearer) }
	case schemeSession:
		if !hasCookie {
			return errRefused // refused and counted under the bearer scheme
		}
		of = func() (*Principal, *refreshDue, error) { return s.principalOfSession(ctx, cookie) }
	default:
		return s.refuse(ctx, "unknown", "a security scheme this hub does not know")
	}
	p, due, err := of()
	if err == nil && due != nil && s.refresher.refreshGroups(ctx, p.UserID, due.subject) {
		// The groups were read again, or dropped with the sessions: what
		// the credential allows is established again from the store.
		p, _, err = of()
	}
	if err != nil {
		return err
	}
	if !setPrincipal(r.Context(), p) {
		// Without a place to record who the caller is, nothing after
		// this could decide what they may do.
		s.log.ErrorContext(ctx, "the request cannot carry a principal; the handler is not wrapped with auth.WithSlot")
		return errUnavailable
	}
	return nil
}

func bearerOf(r *http.Request) (string, bool) {
	values := r.Header.Values("Authorization")
	if len(values) == 0 {
		return "", false
	}
	if len(values) > 1 {
		return "", true // present, and never valid
	}
	scheme, value, ok := strings.Cut(values[0], " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") {
		return "", true
	}
	return value, true
}

func sessionCookieOf(r *http.Request) (string, bool) {
	cookies := r.CookiesNamed(SessionCookie)
	if len(cookies) == 0 {
		return "", false
	}
	if len(cookies) > 1 {
		return "", true
	}
	return cookies[0].Value, true
}

// principalOfToken establishes who presents a hub-issued token.
func (s *Service) principalOfToken(ctx context.Context, value string) (*Principal, *refreshDue, error) {
	if !wellFormed(value, TokenPrefix) {
		return nil, nil, s.refuse(ctx, "token", "not the form of a token")
	}
	now := s.now()
	var p *Principal
	var due *refreshDue
	var touch bool
	why := ""
	err := s.store.Read(ctx, func(q store.Queries) error {
		t, err := q.GetTokenByHash(ctx, HashSecret(value))
		if errors.Is(err, store.ErrNotFound) {
			why = "unknown or revoked token"
			return nil
		}
		if err != nil {
			return err
		}
		if !now.Before(store.Time(t.ExpiresAt)) {
			why = "expired token " + t.ID
			return nil
		}
		grants, who, reason, err := s.userGrants(ctx, q, t.CreatedBy)
		if err != nil {
			return err
		}
		if reason != "" {
			why = "token " + t.ID + ": " + reason
			return nil
		}
		due = s.dueOf(who, now)
		var clusterIDs []string
		if err := json.Unmarshal([]byte(t.ClusterIds), &clusterIDs); err != nil {
			why = "token " + t.ID + " has a list of clusters that cannot be read"
			return nil
		}
		own, ok := ParseGrant(t.Role, t.Scope, clusterIDs)
		if !ok {
			why = "token " + t.ID + " has a grant this hub does not understand"
			return nil
		}
		p = &Principal{Kind: KindToken, UserID: t.CreatedBy, TokenID: t.ID, Expires: store.Time(t.ExpiresAt), Grants: narrowed(own, grants),
			TokenDescription: t.Description, Login: t.Kind == store.TokenKindLogin, Limit: t.LimitedTo}
		touch = !t.LastUsedAt.Valid || now.Sub(store.Time(t.LastUsedAt.Int64)) >= touchEvery
		return nil
	})
	if err != nil {
		return nil, nil, s.unavailable(ctx, "token", "the store could not be read: "+err.Error())
	}
	if p == nil {
		return nil, nil, s.refuse(ctx, "token", why)
	}
	if touch {
		gone := false
		if err := s.store.Write(ctx, func(q store.Queries) error {
			found, err := q.TouchToken(ctx, p.TokenID, store.Micros(now))
			gone = err == nil && !found
			return err
		}); err != nil {
			// The time of last use is what an owner looks at to find a
			// token nobody uses; a token whose use cannot be recorded
			// is not accepted.
			return nil, nil, s.unavailable(ctx, "token", "the use of the token could not be recorded: "+err.Error())
		}
		if gone {
			return nil, nil, s.refuse(ctx, "token", "token "+p.TokenID+" was revoked meanwhile")
		}
	}
	return p, due, nil
}

// principalOfSession establishes who presents a session cookie.
func (s *Service) principalOfSession(ctx context.Context, value string) (*Principal, *refreshDue, error) {
	if !wellFormed(value, sessionPrefix) {
		return nil, nil, s.refuse(ctx, "session", "not the form of a session")
	}
	now := s.now()
	var p *Principal
	var due *refreshDue
	var touch bool
	var fixedEnd time.Time
	why := ""
	err := s.store.Read(ctx, func(q store.Queries) error {
		se, err := q.GetSessionByHash(ctx, HashSecret(value))
		if errors.Is(err, store.ErrNotFound) {
			why = "unknown or ended session"
			return nil
		}
		if err != nil {
			return err
		}
		ends := s.sessionEnd(se)
		fixedEnd = store.Time(se.ExpiresAt)
		if !now.Before(ends) {
			why = "expired session " + se.ID
			return nil
		}
		grants, who, reason, err := s.userGrants(ctx, q, se.UserID)
		if err != nil {
			return err
		}
		if reason != "" {
			why = "session " + se.ID + ": " + reason
			return nil
		}
		p = &Principal{Kind: KindUser, UserID: se.UserID, SessionID: se.ID, sessionHash: se.SecretHash, Grants: grants, Expires: ends, Person: who}
		due = s.dueOf(who, now)
		touch = now.Sub(store.Time(se.LastSeenAt)) >= s.touchSession()
		return nil
	})
	if err != nil {
		return nil, nil, s.unavailable(ctx, "session", "the store could not be read: "+err.Error())
	}
	if p == nil {
		return nil, nil, s.refuse(ctx, "session", why)
	}
	if s.refresher != nil {
		s.refresher.sessionSeen(p.SessionID, now)
	}
	if touch {
		gone := false
		if err := s.store.Write(ctx, func(q store.Queries) error {
			found, err := q.TouchSession(ctx, p.SessionID, store.Micros(now))
			gone = err == nil && !found
			return err
		}); err != nil {
			// Without the time of last use the idle limit cannot hold.
			return nil, nil, s.unavailable(ctx, "session", "the use of the session could not be recorded: "+err.Error())
		}
		if gone {
			return nil, nil, s.refuse(ctx, "session", "session "+p.SessionID+" was ended meanwhile")
		}
		// The use is recorded: the idle time now runs from this request.
		p.Expires = minTime(fixedEnd, now.Add(s.cfg.SessionIdle))
	}
	return p, due, nil
}

// refreshDue names the person whose groups are old enough to be read again.
type refreshDue struct{ subject string }

// dueOf returns whether a person's groups are due to be read again: they
// were never read, or GroupsRefresh or longer ago. Whether this process can
// read them (it holds a refresh token) is the refresher's to say.
func (s *Service) dueOf(who *Person, now time.Time) *refreshDue {
	if s.refresher == nil || s.cfg.GroupsRefresh <= 0 || who == nil {
		return nil
	}
	if who.groupsReadAt.Valid && now.Sub(store.Time(who.groupsReadAt.Int64)) < s.cfg.GroupsRefresh {
		return nil
	}
	return &refreshDue{subject: who.Subject}
}

// narrowed returns what a token allows: what both its own grant and one of
// the grants of its creator allow, and nothing when they share nothing. It
// is the one place where a token meets its creator's rights, at every use
// and at every check of an open stream.
func narrowed(own Grant, creator []Grant) []Grant {
	var out []Grant
	for _, g := range creator {
		if both, ok := intersect(own, g); ok {
			out = append(out, both)
		}
	}
	return out
}

// sessionEnd is when a session stops working: at its fixed end, or when it
// has been idle too long, whichever is first.
func (s *Service) sessionEnd(se store.Session) time.Time {
	return minTime(store.Time(se.ExpiresAt), store.Time(se.LastSeenAt).Add(s.cfg.SessionIdle))
}

func minTime(a, b time.Time) time.Time {
	if b.Before(a) {
		return b
	}
	return a
}

// userGrants returns what a user is allowed now: the role bindings that name
// them, those that name a group they were in when their groups were last read
// from the identity provider, when that is not GroupsMaxAge or longer ago, and
// the bootstrap grant. reason is
// set when the user may not act at all.
//
// The age limit is what ends the access of a person who was removed from a
// group, or from the identity provider altogether, and so never signs in
// again: without it their tokens would keep the group's role for as long as
// they live.
//
// who is the user as the store has them, for the answer to "who am I".
func (s *Service) userGrants(ctx context.Context, q store.Queries, userID string) (grants []Grant, who *Person, reason string, err error) {
	u, err := q.GetUser(ctx, userID)
	if errors.Is(err, store.ErrNotFound) {
		return nil, nil, "its user is gone", nil
	}
	if err != nil {
		return nil, nil, "", err
	}
	if u.Disabled {
		return nil, nil, "user " + u.ID + " is disabled", nil
	}
	var groups []string
	if GroupsBelieved(u, s.now(), s.cfg.GroupsMaxAge) {
		if groups, err = q.ListUserGroups(ctx, u.ID); err != nil {
			return nil, nil, "", err
		}
	}
	sourced, err := EffectiveGrants(ctx, SubjectBindings(q), StoreClusters(q), u, groups, s.cfg.BootstrapAdmin(), func(b store.RoleBinding, fault BindingFault) {
		s.warnIgnored(ctx, b, fault)
	})
	if err != nil {
		return nil, nil, "", err
	}
	for _, g := range sourced {
		grants = append(grants, g.Grant)
	}
	who = &Person{Issuer: u.Issuer, Subject: u.Subject, DisplayName: u.DisplayName.String, Email: u.Email.String, Groups: slices.Clone(groups),
		GroupsClaim: u.GroupsClaim.String, GroupsDropped: int(u.GroupsDropped), groupsReadAt: u.GroupsReadAt}
	return grants, who, "", nil
}

// GroupsBelieved reports whether the groups recorded for a user still count
// at now: they were read from the identity provider (at a sign-in or through
// its refresh token), and not maxAge or longer ago. A refused refresh leaves
// them unread. It does not look at whether the user is disabled. It is the
// one rule for what grants access and for what the API shows of a user's
// groups, so that the two cannot differ. A maxAge that is not positive
// believes nothing.
func GroupsBelieved(u store.User, now time.Time, maxAge time.Duration) bool {
	return maxAge > 0 && u.GroupsReadAt.Valid && now.Sub(store.Time(u.GroupsReadAt.Int64)) < maxAge
}

// Revalidate establishes again what a principal is allowed, from the store.
// It fails when the credential the principal came from no longer works: the
// token was revoked or has expired, the session has ended, the user is gone
// or disabled. A long-lived response, such as the event stream, calls it
// from time to time.
func (s *Service) Revalidate(ctx context.Context, p *Principal) (*Principal, error) {
	if p == nil {
		return nil, errRefused
	}
	fresh, due, err := s.revalidate(ctx, p)
	if err == nil && due != nil && s.refresher.refreshGroups(ctx, p.UserID, due.subject) {
		fresh, _, err = s.revalidate(ctx, p)
	}
	return fresh, err
}

func (s *Service) revalidate(ctx context.Context, p *Principal) (*Principal, *refreshDue, error) {
	now := s.now()
	var fresh *Principal
	var due *refreshDue
	err := s.store.Read(ctx, func(q store.Queries) error {
		grants, who, reason, err := s.userGrants(ctx, q, p.UserID)
		if err != nil || reason != "" {
			return err
		}
		due = s.dueOf(who, now)
		switch p.Kind {
		case KindToken:
			t, err := q.GetToken(ctx, p.TokenID)
			if errors.Is(err, store.ErrNotFound) || (err == nil && !now.Before(store.Time(t.ExpiresAt))) {
				return nil
			}
			if err != nil {
				return err
			}
			var clusterIDs []string
			if json.Unmarshal([]byte(t.ClusterIds), &clusterIDs) != nil {
				return nil
			}
			own, ok := ParseGrant(t.Role, t.Scope, clusterIDs)
			if !ok {
				return nil
			}
			fresh = &Principal{Kind: KindToken, UserID: p.UserID, TokenID: p.TokenID, Expires: store.Time(t.ExpiresAt), Grants: narrowed(own, grants),
				TokenDescription: t.Description, Login: t.Kind == store.TokenKindLogin, Limit: t.LimitedTo}
		case KindUser:
			se, err := q.GetSessionByHash(ctx, p.sessionHash)
			if errors.Is(err, store.ErrNotFound) || (err == nil && (se.ID != p.SessionID || !now.Before(s.sessionEnd(se)))) {
				return nil
			}
			if err != nil {
				return err
			}
			fresh = &Principal{Kind: KindUser, UserID: p.UserID, SessionID: p.SessionID, sessionHash: p.sessionHash, Grants: grants, Expires: s.sessionEnd(se),
				Person: who}
		}
		return nil
	})
	if err != nil {
		return nil, nil, fmt.Errorf("auth: %w", err)
	}
	if fresh == nil {
		return nil, nil, errRefused
	}
	return fresh, due, nil
}

// insertSession starts a session of a user: it stores the hash and returns
// the value for the cookie, which exists nowhere else.
func (s *Service) insertSession(ctx context.Context, q store.Queries, userID string, now time.Time) (id, value string, err error) {
	value, hash := NewSecret(sessionPrefix)
	id = "se-" + randomHex(16)
	err = q.InsertSession(ctx, store.Session{ID: id, SecretHash: hash, UserID: userID, CreatedAt: store.Micros(now),
		ExpiresAt: store.Micros(now.Add(s.cfg.SessionLifetime)), LastSeenAt: store.Micros(now)})
	return id, value, err
}

// StartSession starts a session of a user without a sign-in and returns the
// value of its cookie. Nothing of the hub calls it: a session of a person
// starts in the sign-in callback, after the identity provider has said who
// they are. It is for tests of what a session may do.
func (s *Service) StartSession(ctx context.Context, userID string) (value string, err error) {
	err = s.store.Write(ctx, func(q store.Queries) error {
		_, value, err = s.insertSession(ctx, q, userID, s.now().Truncate(time.Microsecond))
		return err
	})
	return value, err
}
