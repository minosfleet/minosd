package auth

import (
	"time"

	"sync"
)

// The tokens of the identity provider that the hub keeps, in memory only, and
// their bounds. Each bound is a reason, not a tuning knob:
//
//   - maxHintLen and maxRefreshLen: an ID token or a refresh token larger than
//     this is not kept. ID tokens of the providers the hub is tried with are
//     one or two kilobytes; a refresh token is smaller still.
//   - maxSessionsPerPerson: one person keeps the ID tokens of their newest
//     sessions only. A person who signs in again and again replaces their own
//     older hints, never another person's.
//   - maxProviderBytes and maxHeldSessions: the whole memory. One person holds
//     at most maxSessionsPerPerson*maxHintLen+maxRefreshLen (88 KiB), so
//     filling it takes hundreds of people at the largest sizes. When it is
//     full, what comes next is not kept: the newcomer signs out without a hint
//     and their groups are bounded by the groups' maximum age, as without a
//     refresh token. Nobody already held loses anything.
const (
	maxHintLen           = 16 << 10
	maxRefreshLen        = 8 << 10
	maxSessionsPerPerson = 5
	maxProviderBytes     = 32 << 20
	maxHeldSessions      = 20000
)

// providerTokens holds, for the people who signed in through this process:
//
//   - the ID token of each of their newest sessions, for its one use, the
//     id_token_hint of the sign-out at the provider;
//   - one refresh token per person, from their newest sign-in, with which the
//     hub reads their groups again.
//
// Nothing of it is ever written to the store, a log, an error, an event or an
// answer of the API. After a restart it is empty: sign-out goes without the
// hint, and groups are bounded by their maximum age until the next sign-in.
type providerTokens struct {
	// letGo, when set, is called (under mu: it must not block) with each
	// offline refresh token the hub lets go, to revoke it at the provider.
	letGo func(refresh string)

	mu       sync.Mutex
	sessions map[string]*heldSession
	people   map[string]*heldPerson // by user id
	subjects map[string]*heldPerson // by subject at the hub's one issuer
	bytes    int
}

type heldSession struct {
	userID   string
	hint     string
	until    time.Time // the session's fixed end
	lastSeen time.Time // its last request seen by this process
}

type heldPerson struct {
	userID, subject string
	sessions        []string // ids, oldest first
	refresh         string
	// offline: refresh was got with offline_access. Only such a token is
	// revoked when let go, and only its refusal ends the person's sessions.
	offline bool
	// goodAt is when the provider last stood behind what is held here: the
	// person's newest sign-in through this process, or the last refresh it
	// granted. A sign-in the store has as later (store.User.LastSignInAt)
	// came through another replica, and refresh was not tried since.
	goodAt int64

	// gen changes at every sign-in of the person and every change of the
	// refresh token: a refresh that started before acts on its result only
	// when gen is still the one it started with.
	gen uint64

	// pendingDrop says why the provider refused the person's refresh
	// token, while dropping their groups and sessions has not been
	// stored: the next request of theirs, or the sweep, tries again.
	pendingDrop string

	inflight  *groupsFlight
	notBefore time.Time // no refresh before this, after the provider failed
	backoff   time.Duration
}

func newProviderTokens() *providerTokens {
	return &providerTokens{sessions: map[string]*heldSession{}, people: map[string]*heldPerson{}, subjects: map[string]*heldPerson{}}
}

// person returns the entry of a user, making it when make is set. An entry of
// another user with the same subject (a user deleted and made again) is
// replaced. Callers hold t.mu.
func (t *providerTokens) person(userID, subject string, make bool) *heldPerson {
	if p := t.people[userID]; p != nil {
		return p
	}
	if !make {
		return nil
	}
	if old := t.subjects[subject]; old != nil {
		t.forgetLocked(old)
	}
	if len(t.people) >= maxHeldSessions {
		return nil
	}
	p := &heldPerson{userID: userID, subject: subject}
	t.people[userID], t.subjects[subject] = p, p
	return p
}

// signingIn marks that a person is signing in now, before the sign-in is
// stored: a refresh of their groups that is in flight then changes nothing
// when it ends, whatever the provider answered it. This keeps a refresh with
// a refresh token the provider has just replaced (some providers keep one per
// person and client) from ending the session that is being made.
func (t *providerTokens) signingIn(subject string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if p := t.subjects[subject]; p != nil {
		p.gen++
	}
}

// putSession keeps the ID token of a new session of a user. The user's
// oldest held session gives its place up when they already have
// maxSessionsPerPerson.
func (t *providerTokens) putSession(userID, subject, sessionID, hint string, until, now time.Time) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if len(hint) > maxHintLen {
		hint = ""
	}
	p := t.person(userID, subject, true)
	if p == nil {
		return
	}
	for len(p.sessions) >= maxSessionsPerPerson {
		t.dropSessionLocked(p.sessions[0])
	}
	if len(t.sessions) >= maxHeldSessions || t.bytes+len(hint) > maxProviderBytes {
		t.dropIfEmptyLocked(p)
		return
	}
	t.sessions[sessionID] = &heldSession{userID: userID, hint: hint, until: until, lastSeen: now}
	p.sessions = append(p.sessions, sessionID)
	t.bytes += len(hint)
}

// putRefresh keeps the refresh token of a user's newest sign-in, in place of
// the one before. An empty token (the provider gave none) or one past the
// bounds forgets the one before: it belongs to an older sign-in. One past the
// bounds is let go itself.
func (t *providerTokens) putRefresh(userID, subject, refresh string, offline bool, goodAt int64) {
	t.mu.Lock()
	defer t.mu.Unlock()
	p := t.person(userID, subject, refresh != "")
	if p == nil {
		t.letGoTokenLocked(refresh, offline)
		return
	}
	if p.refresh != refresh {
		t.letGoLocked(p)
	}
	t.bytes -= len(p.refresh)
	p.refresh, p.offline, p.notBefore, p.backoff, p.pendingDrop = "", false, time.Time{}, 0, ""
	p.gen++
	p.goodAt = goodAt
	if refresh != "" && len(refresh) <= maxRefreshLen && t.bytes+len(refresh) <= maxProviderBytes {
		p.refresh, p.offline = refresh, offline
		t.bytes += len(refresh)
	} else {
		t.letGoTokenLocked(refresh, offline)
	}
	t.dropIfEmptyLocked(p)
}

// take returns the ID token of a session and forgets the session.
func (t *providerTokens) take(sessionID string) string {
	t.mu.Lock()
	defer t.mu.Unlock()
	s := t.sessions[sessionID]
	if s == nil {
		return ""
	}
	hint := s.hint
	t.dropSessionLocked(sessionID)
	return hint
}

// seen records a request of a session, for the sweep's idle limit.
func (t *providerTokens) seen(sessionID string, now time.Time) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if s := t.sessions[sessionID]; s != nil && now.After(s.lastSeen) {
		s.lastSeen = now
	}
}

// forgetIfCurrent drops everything held of p unless a sign-in has come since gen: what is held
// then belongs to that one.
func (t *providerTokens) forgetIfCurrent(p *heldPerson, gen uint64) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.people[p.userID] == p && p.gen == gen {
		t.forgetLocked(p)
	}
}

// goodSince is when the provider last stood behind what is held of p.
func (t *providerTokens) goodSince(p *heldPerson) int64 {
	t.mu.Lock()
	defer t.mu.Unlock()
	return p.goodAt
}

// granted says that the provider granted the refresh asked for at at: the
// token was not refused for any sign-in before it.
func (t *providerTokens) granted(p *heldPerson, gen uint64, at int64) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.people[p.userID] == p && p.gen == gen {
		p.goodAt = max(p.goodAt, at)
	}
}

// signInStored says that this process stored a sign-in of the person, also
// one that fails afterwards and leaves the refresh token before it held: it
// is no sign-in through another replica.
func (t *providerTokens) signInStored(userID string, at int64) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if p := t.people[userID]; p != nil {
		p.goodAt = at
	}
}

// forgetRefreshIfCurrent drops p's refresh token, and a refusal of it that
// waits to be recorded, unless a sign-in has come here since gen. The
// sessions keep their ID tokens, for the sign-out.
func (t *providerTokens) forgetRefreshIfCurrent(p *heldPerson, gen uint64) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.people[p.userID] != p || p.gen != gen {
		return
	}
	t.letGoLocked(p)
	t.bytes -= len(p.refresh)
	p.refresh, p.pendingDrop = "", ""
	p.gen++
	t.dropIfEmptyLocked(p)
}

// forgetLocked drops everything held of a user. Callers hold t.mu.
func (t *providerTokens) forgetLocked(p *heldPerson) {
	for _, id := range append([]string(nil), p.sessions...) {
		t.dropSessionLocked(id)
	}
	t.letGoLocked(p)
	t.bytes -= len(p.refresh)
	p.refresh = ""
	p.gen++
	delete(t.people, p.userID)
	if t.subjects[p.subject] == p {
		delete(t.subjects, p.subject)
	}
}

// letGoLocked hands p's refresh token to letGo when it is an offline one.
// An online token is bound to the provider's own session, which revoking it
// could end (Keycloak removes the session's client, and the session with
// its last client); it ends with that session anyway.
func (t *providerTokens) letGoLocked(p *heldPerson) { t.letGoTokenLocked(p.refresh, p.offline) }

func (t *providerTokens) letGoTokenLocked(refresh string, offline bool) {
	if refresh != "" && offline && t.letGo != nil {
		t.letGo(refresh)
	}
}

// letGoUnheld lets go the refresh token of a sign-in that failed, unless it is
// the one a person here holds: a provider may give the same one again.
func (t *providerTokens) letGoUnheld(refresh string, offline bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, p := range t.people {
		if p.refresh == refresh {
			return
		}
	}
	t.letGoTokenLocked(refresh, offline)
}

// forgetIfUnused forgets a person when gen is still theirs: the caller found
// no live session and no live token of theirs in the store. A person whose
// refusal is still to be recorded is kept until it is.
func (t *providerTokens) forgetIfUnused(userID string, gen uint64) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if p := t.people[userID]; p != nil && p.gen == gen && p.inflight == nil && p.pendingDrop == "" {
		t.forgetLocked(p)
	}
}

// unused returns the gen of a person who holds a refresh token, for a check
// in the store of whether they still need it.
func (t *providerTokens) unused(userID string) (uint64, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	p := t.people[userID]
	if p == nil || p.refresh == "" {
		return 0, false
	}
	return p.gen, true
}

func (t *providerTokens) dropSessionLocked(sessionID string) {
	s := t.sessions[sessionID]
	if s == nil {
		return
	}
	delete(t.sessions, sessionID)
	t.bytes -= len(s.hint)
	if p := t.people[s.userID]; p != nil {
		for i, id := range p.sessions {
			if id == sessionID {
				p.sessions = append(p.sessions[:i:i], p.sessions[i+1:]...)
				break
			}
		}
		t.dropIfEmptyLocked(p)
	}
}

// dropIfEmptyLocked forgets a person who has nothing held and no refresh in
// flight.
func (t *providerTokens) dropIfEmptyLocked(p *heldPerson) {
	if len(p.sessions) == 0 && p.refresh == "" && p.inflight == nil && p.pendingDrop == "" {
		delete(t.people, p.userID)
		if t.subjects[p.subject] == p {
			delete(t.subjects, p.subject)
		}
	}
}

// sweepTimes forgets the sessions that have ended by their lifetime or by
// idleness, as far as this process saw their requests, and returns the users
// still held with their gen, for the sweep's look at the store.
func (t *providerTokens) sweepTimes(now time.Time, idle time.Duration) map[string]uint64 {
	t.mu.Lock()
	defer t.mu.Unlock()
	for id, s := range t.sessions {
		if !now.Before(s.until) || !now.Before(s.lastSeen.Add(idle)) {
			t.dropSessionLocked(id)
		}
	}
	users := make(map[string]uint64, len(t.people))
	for id, p := range t.people {
		users[id] = p.gen
	}
	return users
}

// heldState is what the sweep read from the store about a held user.
type heldState struct {
	// gen is the person's gen when the sweep began: a sign-in since then
	// changed it, and the state read is not theirs any more.
	gen  uint64
	gone bool // deleted or disabled
	// inUse: the store holds a live session or a live token of theirs.
	inUse bool
}

// sweepApply forgets the users the store no longer lets act, and the refresh
// token of a user the store shows with no live session and no live token:
// nothing of theirs can make a request that would use it. A refusal still
// to be recorded keeps its person.
func (t *providerTokens) sweepApply(states map[string]heldState) {
	t.mu.Lock()
	defer t.mu.Unlock()
	for userID, st := range states {
		p := t.people[userID]
		if p == nil {
			continue
		}
		if p.pendingDrop != "" || p.inflight != nil || p.gen != st.gen {
			continue
		}
		if st.gone || !st.inUse {
			t.forgetLocked(p)
		}
	}
}

// pendingDrops lists the users whose refusal is still to be recorded.
func (t *providerTokens) pendingDrops() []string {
	t.mu.Lock()
	defer t.mu.Unlock()
	var out []string
	for id, p := range t.people {
		if p.pendingDrop != "" {
			out = append(out, id)
		}
	}
	return out
}

// held reports how many sessions, people and bytes are held (for tests).
func (t *providerTokens) held() (sessions, people, bytes int) {
	t.mu.Lock()
	defer t.mu.Unlock()
	return len(t.sessions), len(t.people), t.bytes
}
