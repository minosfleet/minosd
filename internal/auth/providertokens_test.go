package auth

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

// TestProviderTokensAreBounded: an ID token is given out once; a token past
// its size bound is not kept; one person keeps the hints of their newest
// sessions only, and filling the whole memory takes more than one person.
func TestProviderTokensAreBounded(t *testing.T) {
	m := newProviderTokens()
	now := time.Now()
	m.putSession("us-a", "a", "se-1", "token-1", now.Add(time.Hour), now)
	if got := m.take("se-1"); got != "token-1" {
		t.Errorf("take: %q", got)
	}
	if got := m.take("se-1"); got != "" {
		t.Errorf("a second take: %q", got)
	}
	m.putSession("us-a", "a", "se-big", strings.Repeat("x", maxHintLen+1), now.Add(time.Hour), now)
	if got := m.take("se-big"); got != "" {
		t.Error("an ID token over the size bound is kept")
	}
	revoked := 0
	m.letGo = func(string) { revoked++ }
	m.putRefresh("us-a", "a", strings.Repeat("r", maxRefreshLen+1), true, 1)
	if p := m.people["us-a"]; p != nil && p.refresh != "" || revoked != 1 {
		t.Errorf("a refresh token over the size bound is kept, or not let go: %d let go", revoked)
	}
	m.putRefresh("us-a", "a", strings.Repeat("r", maxRefreshLen+1), false, 1)
	if revoked != 1 {
		t.Error("an online refresh token over the size bound is let go to be revoked")
	}
	m.putRefresh("us-a", "a", "refresh-a", true, 1)
	m.letGoUnheld("refresh-a", true)
	if revoked != 1 {
		t.Error("the refresh token a person holds is let go, because a failed sign-in was given the same one")
	}
	if m.letGoUnheld("refresh-b", true); revoked != 2 {
		t.Error("the refresh token of a failed sign-in is not let go")
	}
	m.letGo = nil
	m.putRefresh("us-a", "a", "", true, 1)

	// One person signs in many times: the memory holds their newest few.
	for i := range 1000 {
		m.putSession("us-a", "a", fmt.Sprintf("se-a%d", i), strings.Repeat("h", maxHintLen), now.Add(time.Hour), now)
	}
	sessions, _, bytes := m.held()
	if sessions != maxSessionsPerPerson || bytes > maxSessionsPerPerson*maxHintLen {
		t.Errorf("one person holds %d sessions and %d bytes; the bound is %d sessions", sessions, bytes, maxSessionsPerPerson)
	}
	if got := m.take(fmt.Sprintf("se-a%d", 999)); got == "" {
		t.Error("the newest session of the person lost its hint")
	}
	if maxSessionsPerPerson*maxHintLen+maxRefreshLen > maxProviderBytes/100 {
		t.Errorf("one person can hold more than a hundredth of the memory")
	}
}

// TestOnePersonCannotEvictAnother: however often one person signs in, the
// hint of another person's session and their refresh token stay, and a
// person who signs in afterwards still gets room.
func TestOnePersonCannotEvictAnother(t *testing.T) {
	m := newProviderTokens()
	now := time.Now()
	m.putSession("us-b", "b", "se-b", "hint-of-b", now.Add(time.Hour), now)
	m.putRefresh("us-b", "b", "refresh-of-b", true, 1)
	for i := range maxHeldSessions + 10 {
		m.putSession("us-a", "a", fmt.Sprintf("se-a%d", i), strings.Repeat("h", maxHintLen), now.Add(time.Hour), now)
		m.putRefresh("us-a", "a", fmt.Sprintf("refresh-of-a-%d", i), true, 1)
	}
	if p := m.people["us-b"]; p == nil || p.refresh != "refresh-of-b" {
		t.Error("another person's refresh token is gone")
	}
	if got := m.take("se-b"); got != "hint-of-b" {
		t.Errorf("another person's hint is %q", got)
	}
	// A person who signs in after the flood keeps their hint and their
	// refresh token: the flood held only the newest few of its own.
	m.putSession("us-c", "c", "se-c", strings.Repeat("c", maxHintLen), now.Add(time.Hour), now)
	m.putRefresh("us-c", "c", "refresh-of-c", true, 1)
	if got := m.take("se-c"); got == "" {
		t.Error("a person who signed in after another's flood of sign-ins has no hint")
	}
	if p := m.people["us-c"]; p == nil || p.refresh != "refresh-of-c" {
		t.Error("a person who signed in after another's flood of sign-ins has no refresh token")
	}
}

// TestEndedSessionsFreeTheirEntries: the sweep forgets a session past its
// lifetime and one idle too long, without a new sign-in; a user who is gone
// or disabled loses everything, and a user with no session and no live
// token loses their refresh token.
func TestEndedSessionsFreeTheirEntries(t *testing.T) {
	m := newProviderTokens()
	now := time.Now()
	m.putSession("us-a", "a", "se-life", "h", now.Add(10*time.Minute), now)
	m.putSession("us-a", "a", "se-idle", "h", now.Add(time.Hour), now)
	m.putSession("us-a", "a", "se-used", "h", now.Add(time.Hour), now)
	m.seen("se-used", now.Add(40*time.Minute))
	m.sweepTimes(now.Add(50*time.Minute), 30*time.Minute)
	for id, want := range map[string]bool{"se-life": false, "se-idle": false, "se-used": true} {
		if _, ok := m.sessions[id]; ok != want {
			t.Errorf("after the sweep, %s held: %v, want %v", id, ok, want)
		}
	}

	m.putRefresh("us-a", "a", "refresh-a", true, 1)
	m.putSession("us-c", "c", "se-c", "h", now.Add(time.Hour), now)
	m.putRefresh("us-c", "c", "refresh-c", true, 1)
	m.putRefresh("us-d", "d", "refresh-d", true, 1)
	m.putRefresh("us-e", "e", "refresh-e", true, 1)
	gens := m.sweepTimes(now, time.Hour)
	m.sweepApply(map[string]heldState{
		"us-a": {gen: gens["us-a"], gone: true},  // disabled or deleted
		"us-c": {gen: gens["us-c"], inUse: true}, // a live session in the store
		"us-d": {gen: gens["us-d"]},              // no live session, no live token in the store
		"us-e": {gen: gens["us-e"], inUse: true}, // minosctl's token is live
	})
	for user, want := range map[string]bool{"us-a": false, "us-c": true, "us-d": false, "us-e": true} {
		if _, ok := m.people[user]; ok != want {
			t.Errorf("after the sweep, %s held: %v, want %v", user, ok, want)
		}
	}
	if _, ok := m.sessions["se-used"]; ok {
		t.Error("a session of a disabled user is held")
	}
	m.take("se-c")
	m.forgetIfCurrent(m.people["us-e"], m.people["us-e"].gen)
	if s, p, b := m.held(); s != 0 || p != 1 || b != len("refresh-c") {
		t.Errorf("held after everything ended: %d sessions, %d people, %d bytes", s, p, b)
	}
}
