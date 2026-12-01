package auth

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	"golang.org/x/oauth2"

	"github.com/minosfleet/minosd/internal/store"
)

// maxRevoking bounds the revocations in flight. Past it a token is not
// revoked, and the hub says so: it ends at the provider by its own lifetime.
const maxRevoking = 8

// revoke asks the provider to revoke an offline refresh token the hub lets go
// (RFC 7009), so that the provider's offline session does not outlive its use
// by the hub. It returns at once: the request runs on its own, bounded by
// idpTimeout, and a failure is a warning. It is called under the memory's
// lock and must not block.
func (s *SignIn) revoke(refresh string) {
	select {
	case s.revoking <- struct{}{}:
	default:
		s.svc.log.Warn("sign-in memory: a refresh token the hub let go is not revoked: too many revocations at once")
		return
	}
	go func() {
		defer func() { <-s.revoking }()
		ctx, cancel := context.WithTimeout(context.Background(), idpTimeout)
		defer cancel()
		if err := s.revokeAt(ctx, refresh); err != nil {
			s.svc.log.WarnContext(ctx, "sign-in memory: a refresh token the hub let go could not be revoked at the identity provider; it ends by its own lifetime there", "error", err.Error())
		}
	}()
}

// revokeAt sends the revocation request. Its errors never quote the token or
// the provider's answer.
func (s *SignIn) revokeAt(ctx context.Context, refresh string) error {
	prov, err := s.discover(ctx)
	if err != nil {
		return fmt.Errorf("discovery: %w", err)
	}
	var d struct {
		Revocation string `json:"revocation_endpoint"`
	}
	if prov.Claims(&d) != nil || d.Revocation == "" {
		return nil // the provider has no revocation endpoint: nothing to do
	}
	u, err := url.Parse(d.Revocation)
	iss, ierr := url.Parse(s.cfg.Issuer)
	if err != nil || ierr != nil || u.Scheme != "https" || u.User != nil || !strings.EqualFold(u.Host, iss.Host) {
		return errors.New("the revocation_endpoint is not an https URL on the issuer's origin")
	}
	conf, err := s.oauth(prov)
	if err != nil {
		return err
	}
	form := url.Values{"token": {refresh}, "token_type_hint": {"refresh_token"}}
	basic := conf.ClientSecret != "" && conf.Endpoint.AuthStyle != oauth2.AuthStyleInParams
	if !basic {
		form.Set("client_id", conf.ClientID)
		if conf.ClientSecret != "" {
			form.Set("client_secret", conf.ClientSecret)
		}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u.String(), strings.NewReader(form.Encode()))
	if err != nil {
		return errors.New("the revocation request cannot be made")
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if basic {
		// RFC 6749 2.3.1: the id and the secret are form-encoded first.
		req.SetBasicAuth(url.QueryEscape(conf.ClientID), url.QueryEscape(conf.ClientSecret))
	}
	resp, err := s.post.Do(req)
	if err != nil {
		return fmt.Errorf("no answer (%T)", errors.Unwrap(err))
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	_ = resp.Body.Close()
	if resp.StatusCode/100 == 3 {
		return fmt.Errorf("the revocation endpoint answered %d, a redirect the hub does not follow", resp.StatusCode)
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("the revocation endpoint answered %d", resp.StatusCode)
	}
	return nil
}

// letGoIfUnused forgets, and so revokes, the refresh token of a person whom
// the store shows with no live session and no live token any more: the
// memory holds only a person's newest sessions, so it cannot tell. It reads
// the store outside any write, and acts only when no sign-in came in
// between.
func (s *SignIn) letGoIfUnused(ctx context.Context, userID string) {
	gen, ok := s.mem.unused(userID)
	if !ok {
		return
	}
	var live bool
	if err := s.svc.store.Read(ctx, func(q store.Queries) (err error) {
		live, err = s.inUse(ctx, q, userID)
		return err
	}); err != nil {
		return // the sweep tries again
	}
	if !live {
		s.mem.forgetIfUnused(userID, gen)
	}
}

// inUse reports whether the store holds a session of the user that has not
// ended by its lifetime or idleness, or a token of theirs that has not
// expired, or a minosctl login of theirs waits for its exchange (no session
// or token exists yet, and the token it will make needs the refresh token):
// something that can still make a request.
func (s *SignIn) inUse(ctx context.Context, q store.Queries, userID string) (bool, error) {
	now := s.svc.now()
	if s.codes.waiting(userID, now) {
		return true, nil
	}
	sessions, err := q.ListSessionsOfUser(ctx, userID)
	if err != nil {
		return false, err
	}
	for _, se := range sessions {
		if now.Before(s.svc.sessionEnd(se)) {
			return true, nil
		}
	}
	tokens, err := q.ListTokensOfUser(ctx, userID)
	if err != nil {
		return false, err
	}
	for _, t := range tokens {
		if now.Before(store.Time(t.ExpiresAt)) {
			return true, nil
		}
	}
	return false, nil
}
