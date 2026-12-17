package conformance_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/api/client"
	"github.com/minosfleet/minosd/internal/api/memory"
	"github.com/minosfleet/minosd/internal/auth"
	"github.com/minosfleet/minosd/internal/store"
)

// testMe: who am I, through the generated client, on every implementation.
// The in-memory one has no sign-in and says so: every caller is its one
// developer, admin of the fleet. The hub's harness is the bootstrap admin in
// a browser session.
func testMe(t *testing.T, h *harness) {
	resp, err := h.c.GetMeWithResponse(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	wantStatus(t, "who am I", resp.StatusCode(), http.StatusOK, resp.Body)
	me := resp.JSON200
	fleetAdmin := []client.Grant{{Role: client.Admin, Scope: client.ScopeFleet, ClusterIds: []string{}}}
	if me.Kind != client.CallerKindUser || me.Issued != nil || me.Person == nil || !reflect.DeepEqual(me.Grants, fleetAdmin) {
		t.Fatalf("who am I: %s", resp.Body)
	}
	switch h.kind {
	case inMemory:
		if me.Person.Subject != memory.Developer {
			t.Errorf("the in-memory caller: %s", resp.Body)
		}
	case stored:
		if me.UserId != h.userID || me.Person.Subject != bootstrapSubject || me.Person.Issuer != testIssuer {
			t.Errorf("the bootstrap admin: %s", resp.Body)
		}
	}
	if !me.ExpiresAt.After(time.Now()) {
		t.Errorf("the credential of the request has already ended: %s", resp.Body)
	}
}

// me asks who the caller of cred is, through a client that validates the
// answer against the contract, and checks that the answer carries no
// credential: not the cookie or the token that was presented, not a session
// id, nothing with the form of a secret the hub issues, nothing with the
// form of a JSON Web Token (an ID token of the identity provider).
func me(t *testing.T, h *harness, cred *credential) *client.Caller {
	t.Helper()
	resp, err := as(t, h, cred).GetMeWithResponse(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	wantStatus(t, "who am I", resp.StatusCode(), http.StatusOK, resp.Body)
	body := string(resp.Body)
	for what, s := range map[string]string{"the session cookie": cred.cookie, "the token": cred.bearer} {
		if s != "" && strings.Contains(body, s) {
			t.Errorf("who am I returns %s", what)
		}
	}
	for _, form := range []string{auth.TokenPrefix, auth.JoinTokenPrefix, `"se-`, "eyJ"} {
		if strings.Contains(body, form) {
			t.Errorf("who am I returns something of the form %q: %s", form, body)
		}
	}
	if cred.cookie != "" {
		var se store.Session
		if err := h.hub.store.Read(context.Background(), func(q store.Queries) (err error) {
			se, err = q.GetSessionByHash(context.Background(), auth.HashSecret(cred.cookie))
			return err
		}); err != nil {
			t.Fatal(err)
		}
		for what, s := range map[string]string{"the session's id": se.ID, "the hash of the session": se.SecretHash} {
			if strings.Contains(body, s) {
				t.Errorf("who am I returns %s", what)
			}
		}
	}
	return resp.JSON200
}

func grant(role client.Role, clusterIDs ...string) client.Grant {
	if len(clusterIDs) == 0 {
		return client.Grant{Role: role, Scope: client.ScopeFleet, ClusterIds: []string{}}
	}
	slices.Sort(clusterIDs)
	return client.Grant{Role: role, Scope: client.ScopeClusters, ClusterIds: clusterIDs}
}

func wantGrants(t *testing.T, what string, got, want []client.Grant) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		g, _ := json.Marshal(got)
		w, _ := json.Marshal(want)
		t.Errorf("%s: grants %s, want %s", what, g, w)
	}
}

// TestMeOfAPerson: a signed-in person is told who the identity provider said
// they are, the groups that count, and what their own bindings and their
// groups' grant, highest role first, without a grant another one covers.
func TestMeOfAPerson(t *testing.T) {
	ctx := context.Background()
	h := newHarnessOf(t, stored)
	a, b := createCluster(t, h, "me-a").Id, createCluster(t, h, "me-b").Id
	id := "us-test-me-person"
	if err := h.hub.store.Write(ctx, func(q store.Queries) error {
		now := store.Micros(time.Now())
		if err := q.InsertUser(ctx, store.User{ID: id, Issuer: testIssuer, Subject: "me-person", Etag: "1", CreatedAt: now,
			DisplayName: sql.NullString{String: "Me Person", Valid: true}, Email: sql.NullString{String: "me@example.test", Valid: true},
			LastSignInAt: sql.NullInt64{Int64: now, Valid: true}, GroupsReadAt: sql.NullInt64{Int64: now, Valid: true}, GroupsClaim: sql.NullString{String: "present", Valid: true}, GroupsDropped: 2}); err != nil {
			return err
		}
		return q.ReplaceUserGroups(ctx, id, []string{"me-unbound", "me-ops"})
	}); err != nil {
		t.Fatal(err)
	}
	bind(t, h, client.SubjectKindUser, id, client.Viewer)
	bind(t, h, client.SubjectKindGroup, "me-ops", client.Operator, b, a)
	// Covered by the group's grant on a and b: not shown.
	bind(t, h, client.SubjectKindUser, id, client.Operator, a)
	bind(t, h, client.SubjectKindUser, id, client.Viewer, b)
	before := time.Now()
	cred := h.hub.session(t, id)
	got := me(t, h, cred)

	if got.Kind != client.CallerKindUser || got.UserId != id || got.Issued != nil {
		t.Errorf("kind, user and token: %+v", got)
	}
	wantPerson := client.CallerPerson{Issuer: testIssuer, Subject: "me-person", DisplayName: ptr("Me Person"), Email: ptr("me@example.test"),
		Groups: []string{"me-ops", "me-unbound"}, GroupsClaim: ptr(client.Present), GroupsLeftOut: ptr(int32(2))}
	if got.Person == nil || !reflect.DeepEqual(*got.Person, wantPerson) {
		t.Errorf("person: %+v, want %+v", got.Person, wantPerson)
	}
	wantGrants(t, "a person", got.Grants, []client.Grant{grant(client.Operator, a, b), grant(client.Viewer)})
	// The harness's sessions last an hour and may be idle an hour.
	if got.ExpiresAt.Before(before.Add(time.Hour-time.Minute)) || got.ExpiresAt.After(time.Now().Add(time.Hour)) {
		t.Errorf("a session of an hour ends at %s", got.ExpiresAt)
	}
}

// TestMeOfAPersonBoundTwice: two bindings of one role, each to a cluster of
// its own, read as one grant of that role on both.
func TestMeOfAPersonBoundTwice(t *testing.T) {
	ctx := context.Background()
	h := newHarnessOf(t, stored)
	a, b, c := createCluster(t, h, "twice-a").Id, createCluster(t, h, "twice-b").Id, createCluster(t, h, "twice-c").Id
	id := "us-test-me-twice"
	if err := h.hub.store.Write(ctx, func(q store.Queries) error {
		now := store.Micros(time.Now())
		return q.InsertUser(ctx, store.User{ID: id, Issuer: testIssuer, Subject: "me-twice", Etag: "1", CreatedAt: now,
			LastSignInAt: sql.NullInt64{Int64: now, Valid: true}})
	}); err != nil {
		t.Fatal(err)
	}
	bind(t, h, client.SubjectKindUser, id, client.Viewer, a)
	bind(t, h, client.SubjectKindUser, id, client.Viewer, b, c)
	bind(t, h, client.SubjectKindUser, id, client.Operator, c)
	wantGrants(t, "a person bound twice", me(t, h, h.hub.session(t, id)).Grants,
		[]client.Grant{grant(client.Operator, c), grant(client.Viewer, a, b, c)})
}

// TestMeOfAPersonWithNoRole: a person granted nothing is still told who they
// are, and that they hold nothing.
func TestMeOfAPersonWithNoRole(t *testing.T) {
	h := newHarnessOf(t, stored)
	id := h.hub.user(t, "me-nobody")
	got := me(t, h, h.hub.session(t, id))
	if got.Kind != client.CallerKindUser || got.UserId != id || got.Person == nil || got.Person.Subject != "me-nobody" ||
		got.Person.DisplayName != nil || got.Person.Email != nil || len(got.Person.Groups) != 0 ||
		got.Person.GroupsClaim != nil || got.Person.GroupsLeftOut != nil {
		t.Errorf("a person with no role: %+v", got)
	}
	wantGrants(t, "a person with no role", got.Grants, []client.Grant{})
}

// TestMeOfAToken: a token is told its id and description, never who its
// creator is beyond the user id, and what it actually grants: what both its
// own grant and its creator allow now.
func TestMeOfAToken(t *testing.T) {
	ctx := context.Background()
	h := newHarnessOf(t, stored)
	a, b := createCluster(t, h, "me-ta").Id, createCluster(t, h, "me-tb").Id
	creator := h.hub.user(t, "me-creator", "me-creators")
	bind(t, h, client.SubjectKindUser, creator, client.Viewer)
	opBinding := bind(t, h, client.SubjectKindGroup, "me-creators", client.Operator, a, b)
	session := h.hub.session(t, creator)

	narrow := issue(t, h, session, client.Viewer, a)
	got := me(t, h, &credential{bearer: narrow.Secret})
	if got.Kind != client.CallerKindToken || got.UserId != creator || got.Person != nil || got.Issued == nil ||
		got.Issued.Id != narrow.Id || got.Issued.Description != "test" || !got.ExpiresAt.Equal(narrow.ExpiresAt) {
		t.Errorf("a token: %+v", got)
	}
	// The creator holds viewer of the fleet and operator on a and b; the
	// token asks for viewer on a, and that is all it holds. (Its grant meets
	// both of the creator's: viewer on a, twice, shown once.)
	wantGrants(t, "a viewer token on one cluster", got.Grants, []client.Grant{grant(client.Viewer, a)})

	// Operator on a, and viewer on a from the creator's fleet grant, which
	// the first covers.
	operator := issue(t, h, session, client.Operator, a)
	wantGrants(t, "an operator token", me(t, h, &credential{bearer: operator.Secret}).Grants, []client.Grant{grant(client.Operator, a)})
	// The creator is lowered to viewer: the operator token is a viewer one.
	lowered, err := h.c.ReplaceRoleBindingWithResponse(ctx, opBinding.Id, &client.ReplaceRoleBindingParams{IfMatch: quoted(opBinding.Etag)},
		client.RoleBindingReplace{Role: client.Viewer, Scope: client.ScopeClusters, ClusterIds: []string{a, b}})
	if err != nil || lowered.JSON200 == nil {
		t.Fatalf("lower the creator: %v", err)
	}
	wantGrants(t, "an operator token of a lowered creator", me(t, h, &credential{bearer: operator.Secret}).Grants, []client.Grant{grant(client.Viewer, a)})
}

// TestMeWithoutACredential: no anonymous answer.
func TestMeWithoutACredential(t *testing.T) {
	h := newHarnessOf(t, stored)
	for what, cred := range map[string]*credential{
		"no credential":     nil,
		"an unknown token":  {bearer: auth.TokenPrefix + strings.Repeat("A", 43)},
		"an unknown cookie": {cookie: "not-a-session"},
	} {
		if got, body := status(t, h, cred, http.MethodGet, "/api/v1alpha1/me", ""); got != http.StatusUnauthorized {
			t.Errorf("%s: %d %s", what, got, body)
		}
	}
}

// TestMeCountsASessionsIdleTimeFromTheRecordedUse: a session last used
// most of its idle time ago is told the end that the request it asks with
// gives it, not the end it had before.
func TestMeCountsASessionsIdleTimeFromTheRecordedUse(t *testing.T) {
	ctx := context.Background()
	h := newHarnessOf(t, stored)
	id := h.hub.user(t, "me-idle")
	cred := h.hub.session(t, id)
	if err := h.hub.store.Write(ctx, func(q store.Queries) error {
		se, err := q.GetSessionByHash(ctx, auth.HashSecret(cred.cookie))
		if err != nil {
			return err
		}
		// Longer ago than the hub records uses, so this request records one.
		_, err = q.TouchSession(ctx, se.ID, store.Micros(time.Now().Add(-50*time.Minute)))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	before := time.Now()
	got := me(t, h, cred)
	// The harness's sessions last an hour from now and may be idle an hour.
	if got.ExpiresAt.Before(before.Add(55 * time.Minute)) {
		t.Errorf("a session used now ends at %s, in %s", got.ExpiresAt, time.Until(got.ExpiresAt).Round(time.Second))
	}
}
