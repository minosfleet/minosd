package auth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/coreos/go-oidc/v3/oidc"
	"golang.org/x/oauth2"

	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/store"
)

const (
	// refreshWait is how long a request waits for a refresh of its
	// person's groups. Past it the request goes on with the groups the hub
	// has, which the groups' maximum age still bounds, and the refresh
	// finishes in the background for the next request.
	refreshWait = 3 * time.Second
	// The pause after the provider could not be asked, doubling up to the
	// maximum: requests in between do not ask it again.
	refreshBackoffMin = time.Minute
	refreshBackoffMax = 15 * time.Minute
	// sweepEvery is how often the memory of provider tokens is swept.
	sweepEvery = time.Minute
	// scopeOfflineAccess asks for a refresh token (OpenID Connect Core 11).
	scopeOfflineAccess = "offline_access"
)

// groupsFlight is one refresh of a person's groups. done is closed when it
// has ended; changed then says whether it wrote to the store.
type groupsFlight struct {
	done    chan struct{}
	changed bool
	// waitUntil is when requests stop waiting for it: refreshWait after it
	// began, so that a provider that hangs holds each person's requests
	// for that long once, not each of them in turn.
	waitUntil time.Time
	// drop: it records a refusal and asks the provider nothing.
	drop bool
}

// What a refresh came to.
type refreshResult int

const (
	refreshChanged     refreshResult = iota // new groups are recorded
	refreshRefused                          // the provider will not renew the sign-in
	refreshUnavailable                      // the provider could not be asked, or its answer used
	refreshDropped                          // nothing to do any more (no ID token, superseded)
	refreshForgotten                        // an online refresh token was refused: only it is forgotten
	refreshDropPending                      // refused, and the drop is not stored yet
	refreshOlder                            // refused after a sign-in through another replica: only the token is forgotten
)

// dropTimeout bounds the store write that records a refusal: its own time,
// not what is left of the provider's.
const dropTimeout = 10 * time.Second

// refreshGroups reads a person's groups again through their refresh token,
// when this process holds one and is not pausing after a failure of the
// provider. At most one refresh per person runs at a time; callers wait for
// it until refreshWait after it began. It reports whether the store changed, so that
// the caller reads the person's grants again.
func (s *SignIn) refreshGroups(ctx context.Context, userID, subject string) bool {
	now := s.svc.now()
	s.mem.mu.Lock()
	p := s.mem.people[userID]
	switch {
	case p == nil:
		s.mem.mu.Unlock()
		return false
	case p.pendingDrop != "":
		// A refusal not yet recorded is recorded now, without asking the
		// provider again and without a pause (subject "" is the sweep's).
	case p.subject != subject || p.refresh == "" || now.Before(p.notBefore):
		s.mem.mu.Unlock()
		return false
	}
	f := p.inflight
	if f == nil {
		f = &groupsFlight{done: make(chan struct{}), waitUntil: time.Now().Add(refreshWait), drop: p.pendingDrop != ""}
		p.inflight = f
		go s.runRefresh(p, p.gen, p.refresh, f)
	}
	s.mem.mu.Unlock()
	if !time.Now().Before(f.waitUntil) {
		return false // the requests that came first waited for it, and said so
	}

	t := time.NewTimer(time.Until(f.waitUntil))
	defer t.Stop()
	select {
	case <-f.done:
		return f.changed
	case <-t.C:
		slow := "the identity provider is slow to renew a sign-in"
		if f.drop {
			slow = "the store is slow to record a refused sign-in"
		}
		s.svc.log.WarnContext(ctx, "groups: "+slow+"; the request goes on with the groups the hub has", "user", userID)
		return false
	case <-ctx.Done():
		return false
	}
}

// runRefresh is one refresh, on its own context: a request that stops
// waiting does not cancel it.
func (s *SignIn) runRefresh(p *heldPerson, gen uint64, refresh string, f *groupsFlight) {
	defer func() {
		s.mem.mu.Lock()
		if p.inflight == f {
			p.inflight = nil
		}
		if s.mem.people[p.userID] == p {
			s.mem.dropIfEmptyLocked(p)
		}
		s.mem.mu.Unlock()
		close(f.done)
	}()
	ctx, cancel := context.WithTimeout(context.Background(), idpTimeout)
	defer cancel()
	var result refreshResult
	var why string
	var args []any
	s.mem.mu.Lock()
	pending := p.pendingDrop
	s.mem.mu.Unlock()
	if pending != "" {
		result, why, args = s.dropGroups(p, gen, pending, nil)
	} else {
		result, why, args = s.refreshOnce(ctx, p, gen, refresh)
	}
	args = append([]any{"user", p.userID}, args...)
	switch result {
	case refreshChanged:
		f.changed = true
		s.svc.log.DebugContext(ctx, "groups: read again from the identity provider", args...)
	case refreshRefused:
		f.changed = true
		s.svc.log.InfoContext(ctx, "groups: the identity provider refused to renew the sign-in ("+why+"); the person's groups are dropped and their sessions ended", args...)
	case refreshUnavailable:
		s.mem.mu.Lock()
		// gen+1: the provider answered and its new refresh token is
		// held, and the store then failed.
		if s.mem.people[p.userID] == p && (p.gen == gen || p.gen == gen+1) {
			p.backoff = min(max(2*p.backoff, refreshBackoffMin), refreshBackoffMax)
			p.notBefore = s.svc.now().Add(p.backoff)
			args = append(args, "nextTryIn", p.backoff.String())
		}
		s.mem.mu.Unlock()
		s.svc.log.WarnContext(ctx, "groups: the identity provider could not renew the sign-in ("+why+"); the groups the hub has stay, bounded by their maximum age", args...)
	case refreshDropPending:
		s.svc.log.WarnContext(ctx, "groups: the identity provider refused to renew the sign-in ("+why+"), and dropping the person's groups and sessions could not be stored; it is tried again at their next request", args...)
	case refreshForgotten:
		s.svc.log.InfoContext(ctx, "groups: the identity provider refused to renew the sign-in ("+why+"); the hub stops reading the groups again, and they count until their maximum age", args...)
	case refreshOlder:
		s.svc.log.InfoContext(ctx, "groups: the identity provider refused to renew the sign-in held here ("+why+"); the person has signed in since through another replica, so their sessions and groups stay and only the refresh token is forgotten", args...)
	case refreshDropped:
		if why != "" {
			s.svc.log.WarnContext(ctx, "groups: "+why+"; the groups the hub has stay, bounded by their maximum age", args...)
		}
	}
}

// refreshOnce asks the provider and acts on its answer. why and args say
// what happened, for the log: never a token, never the provider's free text.
func (s *SignIn) refreshOnce(ctx context.Context, p *heldPerson, gen uint64, refresh string) (refreshResult, string, []any) {
	prov, err := s.discover(ctx)
	if err != nil {
		return refreshUnavailable, "its discovery document cannot be read", []any{"error", err.Error()}
	}
	conf, err := s.oauth(prov)
	if err != nil {
		return refreshUnavailable, "configuration", []any{"error", err.Error()}
	}
	// A token without an access token is invalid, so the source refreshes
	// it at once. It keeps the old refresh token when the provider sends no
	// new one.
	asked := store.Micros(s.svc.now())
	tok, err := conf.TokenSource(oidc.ClientContext(ctx, s.post), &oauth2.Token{RefreshToken: refresh}).Token()
	if err != nil {
		// The library's error can quote the provider's response body, so
		// only its kind, the OAuth error code and the status are logged.
		var re *oauth2.RetrieveError
		if !errors.As(err, &re) {
			return refreshUnavailable, "no answer", []any{"error", fmt.Sprintf("%T", err)}
		}
		status := 0
		if re.Response != nil {
			status = re.Response.StatusCode
		}
		args := []any{"code", cutCode(re.ErrorCode), "status", status}
		if status/100 == 3 {
			return refreshUnavailable, "the token endpoint answered with a redirect, which the hub does not follow", args
		}
		if re.ErrorCode == "invalid_grant" {
			// RFC 6749 5.2: the refresh token is invalid, expired or
			// revoked. An offline one stood for the person's access: the
			// provider no longer stands behind the sign-in. An online one
			// may have ended with the provider's own session (Keycloak's
			// SSO idle time), which says nothing of the person: only the
			// token is forgotten, and the groups age out by their maximum
			// age.
			s.mem.mu.Lock()
			offline := p.offline
			s.mem.mu.Unlock()
			if !offline {
				// The sessions keep their ID tokens, for the sign-out.
				if !s.rotate(p, gen, "") {
					return refreshDropped, "", nil // a sign-in came meanwhile: its token is held
				}
				return refreshForgotten, "invalid_grant on a refresh token got without offline_access", args
			}
			return s.dropGroups(p, gen, "invalid_grant", args)
		}
		return refreshUnavailable, "the token endpoint answered with an error", args
	}
	if !s.rotate(p, gen, tok.RefreshToken) {
		return refreshDropped, "", nil // a sign-in came meanwhile and read the groups itself
	}
	s.mem.granted(p, gen+1, asked)
	raw, _ := tok.Extra("id_token").(string)
	if raw == "" {
		// OpenID Connect Core 12.2: a refresh may come without an ID
		// token. The hub reads groups from ID tokens only, so this refresh
		// token is of no use to it.
		s.mem.mu.Lock()
		if s.mem.people[p.userID] == p && p.gen == gen+1 {
			s.mem.letGoLocked(p)
			s.mem.bytes -= len(p.refresh)
			p.refresh = ""
		}
		s.mem.mu.Unlock()
		return refreshDropped, "the identity provider renewed the sign-in without an ID token, so the hub cannot read the groups through it", nil
	}
	idToken, err := s.verifyIDToken(ctx, prov, raw)
	if errors.Is(err, errKeysNotRead) {
		// The provider renewed the sign-in and refused nothing: the token
		// was not judged. The new refresh token is held for the next try.
		return refreshUnavailable, "the new ID token could not be checked", []any{"error", err.Error()}
	}
	if err != nil {
		// An answer of the token endpoint that does not verify is not
		// taken as a failure to reach the provider: the hub cannot tell
		// who it is about, and believes nothing more of the sign-in.
		return s.dropGroups(p, gen+1, "the new ID token is not valid", []any{"error", fmt.Sprintf("%T", err)})
	}
	// OpenID Connect Core 12.2: iss and sub are those of the sign-in.
	if idToken.Issuer != s.cfg.Issuer || idToken.Subject != p.subject {
		return s.dropGroups(p, gen+1, "the new ID token names another subject or issuer", nil)
	}
	var all map[string]json.RawMessage
	_ = idToken.Claims(&all)
	gc := readGroups(all, s.cfg.GroupsClaim)
	now := s.svc.now().Truncate(time.Microsecond)
	changed := false
	err = s.svc.store.Write(ctx, func(q store.Queries) error {
		changed = false
		if !s.mem.current(p, gen+1) {
			return nil // a sign-in came meanwhile and read the groups itself
		}
		u, err := q.GetUser(ctx, p.userID)
		if errors.Is(err, store.ErrNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		if u.Disabled || u.Subject != p.subject || u.Issuer != s.cfg.Issuer {
			return nil
		}
		u.GroupsReadAt.Int64, u.GroupsReadAt.Valid = store.Micros(now), true
		u.GroupsClaim.String, u.GroupsClaim.Valid = gc.state, true
		u.GroupsDropped = int64(gc.dropped)
		if _, err := q.UpdateUserGroupsRead(ctx, u); err != nil {
			return err
		}
		if err := q.ReplaceUserGroups(ctx, u.ID, gc.groups); err != nil {
			return err
		}
		changed = true
		return nil
	})
	if err != nil {
		return refreshUnavailable, "the groups could not be stored", []any{"error", err.Error()}
	}
	if !changed {
		return refreshDropped, "", nil
	}
	s.mem.mu.Lock()
	p.backoff, p.notBefore = 0, time.Time{}
	s.mem.mu.Unlock()
	s.events.Publish(server.ResourceKindUser, p.userID, server.Updated, "")
	return refreshChanged, "", []any{"state", gc.state, "kept", len(gc.groups), "leftOut", gc.dropped}
}

// rotate keeps the refresh token the provider sent back, which replaces the
// one used (RFC 6749 6), or none when it is empty, when no sign-in has
// replaced it meanwhile.
func (s *SignIn) rotate(p *heldPerson, gen uint64, refresh string) bool {
	s.mem.mu.Lock()
	defer s.mem.mu.Unlock()
	if s.mem.people[p.userID] != p || p.gen != gen {
		return false
	}
	s.mem.bytes -= len(p.refresh)
	p.refresh = ""
	p.gen++
	if refresh != "" && len(refresh) <= maxRefreshLen && s.mem.bytes+len(refresh) <= maxProviderBytes {
		p.refresh = refresh
		s.mem.bytes += len(refresh)
	}
	return true
}

// current reports whether p is still held and no sign-in or rotation has
// changed it since gen. A write to the store that acts on a refresh asks it
// inside the write: writes run one at a time and a sign-in changes gen before
// its own (signingIn), so a sign-in stored earlier is always seen, and one
// stored later finds the write done.
func (t *providerTokens) current(p *heldPerson, gen uint64) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.people[p.userID] == p && p.gen == gen
}

// dropGroups acts on a refused refresh: the person's groups are no longer
// believed and their sessions end, so that whoever is behind them signs in
// again and the provider decides afresh. Tokens of the person stay, with the
// grants of the role bindings that name the person. Nothing is done when a
// sign-in has come here since the refresh started.
//
// Nor when the provider refuses a refresh token it has not granted a refresh
// with since the person signed in through another replica of the hub: a
// provider that keeps one token per person and client refuses it for that
// sign-in alone, and the hub cannot tell. The token is forgotten, and what the
// provider says of the person next is that replica's to hear.
func (s *SignIn) dropGroups(p *heldPerson, gen uint64, why string, args []any) (refreshResult, string, []any) {
	ctx, cancel := context.WithTimeout(context.Background(), dropTimeout)
	defer cancel()
	var ended int64
	superseded, elsewhere := false, false
	goodAt := s.mem.goodSince(p)
	err := s.svc.store.Write(ctx, func(q store.Queries) error {
		ended, elsewhere = 0, false
		if superseded = !s.mem.current(p, gen); superseded {
			return nil
		}
		u, err := q.GetUser(ctx, p.userID)
		if errors.Is(err, store.ErrNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		if u.Subject != p.subject {
			return nil
		}
		if elsewhere = u.LastSignInAt.Int64 > goodAt; elsewhere {
			return nil
		}
		u.GroupsReadAt.Valid, u.GroupsReadAt.Int64 = false, 0
		if _, err := q.UpdateUserGroupsRead(ctx, u); err != nil {
			return err
		}
		if err := q.ReplaceUserGroups(ctx, u.ID, nil); err != nil {
			return err
		}
		ended, err = q.DeleteSessionsOfUser(ctx, u.ID)
		return err
	})
	if err != nil {
		// The refusal is kept, and the token with it (it is not revoked
		// before the drop is stored): the person's next request, or the
		// sweep, records it.
		s.mem.mu.Lock()
		if s.mem.people[p.userID] == p && p.gen == gen {
			p.pendingDrop = why
		}
		s.mem.mu.Unlock()
		return refreshDropPending, why, append(args, "error", err.Error())
	}
	if superseded {
		return refreshDropped, "", nil
	}
	if elsewhere {
		s.mem.forgetRefreshIfCurrent(p, gen)
		return refreshOlder, why, args
	}
	s.mem.forgetIfCurrent(p, gen)
	s.events.Publish(server.ResourceKindUser, p.userID, server.Updated, "")
	return refreshRefused, why, append(args, "sessionsEnded", ended)
}

// sessionSeen records a request of a session, for the sweep's idle limit.
func (s *SignIn) sessionSeen(sessionID string, now time.Time) { s.mem.seen(sessionID, now) }

func cutCode(code string) string {
	if len(code) > 64 {
		return code[:64]
	}
	return code
}

// offlineAccess reports whether the provider's discovery document lists the
// offline_access scope.
func offlineAccess(p *oidc.Provider) bool {
	var d struct {
		Scopes []string `json:"scopes_supported"`
	}
	return p.Claims(&d) == nil && slices.Contains(d.Scopes, scopeOfflineAccess)
}

// Run sweeps the memory of provider tokens every minute until ctx ends: it
// forgets sessions that ended by their lifetime or idleness, users deleted
// or disabled, and the refresh token of a user nothing of whom can still
// make a request.
func (s *SignIn) Run(ctx context.Context) {
	t := time.NewTicker(sweepEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			s.Sweep(ctx)
		}
	}
}

// Sweep is one sweep of Run.
func (s *SignIn) Sweep(ctx context.Context) {
	now := s.svc.now()
	users := s.mem.sweepTimes(now, s.svc.cfg.SessionIdle)
	if len(users) == 0 {
		return
	}
	for _, id := range s.mem.pendingDrops() {
		s.refreshGroups(ctx, id, "")
	}
	states := make(map[string]heldState, len(users))
	err := s.svc.store.Read(ctx, func(q store.Queries) error {
		for id, gen := range users {
			u, err := q.GetUser(ctx, id)
			if errors.Is(err, store.ErrNotFound) {
				states[id] = heldState{gen: gen, gone: true}
				continue
			}
			if err != nil {
				return err
			}
			if u.Disabled {
				states[id] = heldState{gen: gen, gone: true}
				continue
			}
			inUse, err := s.inUse(ctx, q, id)
			if err != nil {
				return err
			}
			states[id] = heldState{gen: gen, inUse: inUse}
		}
		return nil
	})
	if err != nil {
		// What ended by time is already forgotten; the rest waits for the
		// next sweep.
		s.svc.log.WarnContext(ctx, "sign-in memory: the store could not be read for the sweep", "error", err.Error())
		return
	}
	s.mem.sweepApply(states)
}

// withOfflineAccess returns the scopes of a sign-in: the configured ones,
// and offline_access when it is enabled, the provider lists it and it is not
// there yet.
func withOfflineAccess(scopes []string, p *oidc.Provider, enabled bool) []string {
	if !enabled || slices.Contains(scopes, scopeOfflineAccess) || !offlineAccess(p) {
		return scopes
	}
	return append(slices.Clip(scopes), scopeOfflineAccess)
}
