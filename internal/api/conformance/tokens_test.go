package conformance_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/api/client"
	"github.com/minosfleet/minosd/internal/api/memory"
	"github.com/minosfleet/minosd/internal/auth"
	"github.com/minosfleet/minosd/internal/store"
)

// TestATokenManagesOnlyItself: a token that leaks must not be able to read
// the list of its creator's other tokens or to revoke them. A token reads
// and revokes itself; the others are for the person in a session, and for
// whoever is admin of the fleet.
func TestATokenManagesOnlyItself(t *testing.T) {
	ctx := context.Background()
	h := newHarnessOf(t, stored)
	cl := attach(t, h, "tok-self")
	alice := h.hub.user(t, "tok-alice")
	bind(t, h, client.SubjectKindUser, alice, client.Admin)
	person := h.hub.session(t, alice)
	admin := issue(t, h, person, client.Admin)
	operator := issue(t, h, person, client.Operator)
	low := issue(t, h, person, client.Viewer, cl.Id)
	lowCred := &credential{bearer: low.Secret}

	ids := func(cred *credential) []string {
		t.Helper()
		list, err := as(t, h, cred).ListTokensWithResponse(ctx, nil)
		if err != nil || list.JSON200 == nil {
			t.Fatalf("list tokens: %v", err)
		}
		var out []string
		for _, tk := range list.JSON200.Items {
			out = append(out, tk.Id)
		}
		return out
	}
	call := func(cred *credential, method, id string) int {
		got, _ := status(t, h, cred, method, "/api/v1alpha1/tokens/"+id, "")
		return got
	}

	for name, cred := range map[string]*credential{"a viewer token of one cluster": lowCred, "an operator token of the fleet": {bearer: operator.Secret}} {
		own := low.Id
		if cred != lowCred {
			own = operator.Id
		}
		if got := ids(cred); len(got) != 1 || got[0] != own {
			t.Errorf("%s lists %v, want only itself (%s)", name, got, own)
		}
		if got := call(cred, http.MethodGet, admin.Id); got != http.StatusNotFound {
			t.Errorf("%s reads another token of its creator: %d", name, got)
		}
		if got := call(cred, http.MethodDelete, admin.Id); got != http.StatusNotFound {
			t.Errorf("%s revokes another token of its creator: %d", name, got)
		}
		if got := call(cred, http.MethodGet, own); got != http.StatusOK {
			t.Errorf("%s reads itself: %d", name, got)
		}
	}
	if got, _ := status(t, h, &credential{bearer: admin.Secret}, http.MethodGet, "/api/v1alpha1/users", ""); got != http.StatusOK {
		t.Errorf("the admin token after the attempts to revoke it: %d", got)
	}

	// The person, in a session, sees all three; so does a token that is
	// admin of the fleet, because an admin of the fleet manages access.
	if got := ids(person); len(got) != 3 {
		t.Errorf("the person lists %v, want three tokens", got)
	}
	if got := ids(&credential{bearer: admin.Secret}); len(got) != 3 {
		t.Errorf("the admin token lists %v, want three tokens", got)
	}

	// A token revokes itself, and only that.
	if got := call(lowCred, http.MethodDelete, low.Id); got != http.StatusNoContent {
		t.Errorf("a token revokes itself: %d", got)
	}
	if got := call(lowCred, http.MethodGet, low.Id); got != http.StatusUnauthorized {
		t.Errorf("a token that revoked itself: %d", got)
	}
	if got := ids(person); len(got) != 2 {
		t.Errorf("after one token revoked itself the person lists %v", got)
	}
}

// TestGroupAccessEndsWithoutASignIn: the hub learns of a person's groups
// only when they sign in. A person removed from a group, or from the
// identity provider, never signs in again; the role of the group must still
// leave them, and their tokens, once the sign-in is older than the hub
// believes it. A role bound to the person directly is not touched.
func TestGroupAccessEndsWithoutASignIn(t *testing.T) {
	ctx := context.Background()
	h := newHarnessOf(t, stored)
	bind(t, h, client.SubjectKindGroup, "ops", client.Operator)
	bob := h.hub.user(t, "group-bob", "ops")
	carol := h.hub.user(t, "direct-carol")
	bind(t, h, client.SubjectKindUser, carol, client.Operator)
	bobSession, carolSession := h.hub.session(t, bob), h.hub.session(t, carol)
	bobToken := &credential{bearer: issue(t, h, bobSession, client.Operator).Secret}
	carolToken := &credential{bearer: issue(t, h, carolSession, client.Operator).Secret}

	n := 0
	create := func(cred *credential) int {
		n++
		got, _ := status(t, h, cred, http.MethodPost, "/api/v1alpha1/clusters", fmt.Sprintf(`{"name":"group-age-%d"}`, n))
		return got
	}
	signedIn := func(user string, ago time.Duration) {
		t.Helper()
		if err := h.hub.store.Write(ctx, func(q store.Queries) error {
			at := sql.NullInt64{Int64: store.Micros(time.Now().Add(-ago)), Valid: true}
			_, err := q.UpdateUserSignIn(ctx, store.User{ID: user, LastSignInAt: at, GroupsReadAt: at})
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	all := map[string]*credential{"the session of the group member": bobSession, "the token of the group member": bobToken,
		"the session of the person bound directly": carolSession, "the token of the person bound directly": carolToken}

	signedIn(bob, groupsMaxAge-time.Minute)
	signedIn(carol, groupsMaxAge-time.Minute)
	for name, cred := range all {
		if got := create(cred); got != http.StatusCreated {
			t.Errorf("%s, signed in within the limit: %d", name, got)
		}
	}

	// Nobody signs in again; the last sign-in grows older than the limit.
	signedIn(bob, groupsMaxAge+time.Minute)
	signedIn(carol, groupsMaxAge+time.Minute)
	for name, cred := range all {
		want := http.StatusCreated
		if cred == bobSession || cred == bobToken {
			want = http.StatusForbidden
		}
		if got := create(cred); got != want {
			t.Errorf("%s, last signed in longer ago than the limit: %d, want %d", name, got, want)
		}
	}
	// A new sign-in, with the group still listed, brings the access back.
	signedIn(bob, 0)
	for _, cred := range []*credential{bobSession, bobToken} {
		if got := create(cred); got != http.StatusCreated {
			t.Errorf("after a new sign-in: %d", got)
		}
	}
}

// TestTokenIsNarrowedToItsCreatorsRole: a token allows what both it and its
// creator are granted at the moment of use. When the creator keeps the scope
// and is lowered in role, the token is lowered with them.
func TestTokenIsNarrowedToItsCreatorsRole(t *testing.T) {
	ctx := context.Background()
	h := newHarnessOf(t, stored)
	user := h.hub.user(t, "lowered-admin")
	binding := bind(t, h, client.SubjectKindUser, user, client.Admin)
	token := &credential{bearer: issue(t, h, h.hub.session(t, user), client.Admin).Secret}
	get := func(path string) int {
		got, _ := status(t, h, token, http.MethodGet, "/api/v1alpha1"+path, "")
		return got
	}
	if got := get("/users"); got != http.StatusOK {
		t.Fatalf("an admin token of an admin reads the users: %d", got)
	}
	lowered, err := h.c.ReplaceRoleBindingWithResponse(ctx, binding.Id, &client.ReplaceRoleBindingParams{IfMatch: quoted(binding.Etag)},
		client.RoleBindingReplace{Role: client.Viewer, Scope: client.ScopeFleet, ClusterIds: []string{}})
	if err != nil || lowered.JSON200 == nil {
		t.Fatalf("lower the creator: %v", err)
	}
	if got := get("/users"); got != http.StatusForbidden {
		t.Errorf("an admin token whose creator is now viewer reads the users: %d", got)
	}
	if got, _ := status(t, h, token, http.MethodPost, "/api/v1alpha1/clusters", `{"name":"by-a-lowered-token"}`); got != http.StatusForbidden {
		t.Errorf("an admin token whose creator is now viewer creates a cluster: %d", got)
	}
	if got := get("/clusters"); got != http.StatusOK {
		t.Errorf("an admin token whose creator is now viewer reads the clusters: %d", got)
	}
	raised, err := h.c.ReplaceRoleBindingWithResponse(ctx, binding.Id, &client.ReplaceRoleBindingParams{IfMatch: quoted(lowered.JSON200.Etag)},
		client.RoleBindingReplace{Role: client.Admin, Scope: client.ScopeFleet, ClusterIds: []string{}})
	if err != nil || raised.JSON200 == nil || get("/users") != http.StatusOK {
		t.Errorf("the token after its creator is admin again")
	}
}

// TestJoinTokenIsRefusedByTheHub: the hub, not only its queries, refuses a
// join token that has expired or does not have the form of one.
func TestJoinTokenIsRefusedByTheHub(t *testing.T) {
	ctx := context.Background()
	h := newHarnessOf(t, stored)
	cl := createCluster(t, h, "join-refused")
	plant := func(id, secret string, expires time.Time) {
		t.Helper()
		if err := h.hub.store.Write(ctx, func(q store.Queries) error {
			return q.InsertJoinToken(ctx, store.JoinToken{ID: id, ClusterID: cl.Id, SecretHash: auth.HashSecret(secret), State: "active",
				ExpiresAt: store.Micros(expires), CreatedAt: store.Micros(time.Now().Add(-time.Hour))})
		}); err != nil {
			t.Fatal(err)
		}
	}
	expired, _ := auth.NewSecret(auth.JoinTokenPrefix)
	plant("jt-expired", expired, time.Now().Add(-time.Second))
	if _, err := h.hub.UseJoinToken(expired); !errors.Is(err, memory.ErrJoinTokenRefused) {
		t.Errorf("an expired join token: %v", err)
	}
	// One that is active in the store and does not have the form the hub
	// issues: the value of another kind of credential, or a short one.
	other, _ := auth.NewSecret(auth.TokenPrefix)
	for i, secret := range []string{other, "minosd_join_short", ""} {
		plant(fmt.Sprintf("jt-malformed-%d", i), secret, time.Now().Add(time.Hour))
		if _, err := h.hub.UseJoinToken(secret); !errors.Is(err, memory.ErrJoinTokenRefused) {
			t.Errorf("a join token of another form (%d): %v", i, err)
		}
	}
	if got, err := h.c.GetClusterWithResponse(ctx, cl.Id); err != nil || got.JSON200 == nil || got.JSON200.Attachment.State != client.AttachmentStatePending {
		t.Errorf("a refused join token attached the cluster")
	}
	// The same row with a time still to come is taken: the test would
	// notice a hub that refuses everything.
	valid, _ := auth.NewSecret(auth.JoinTokenPrefix)
	plant("jt-valid", valid, time.Now().Add(time.Hour))
	if id, err := h.hub.UseJoinToken(valid); err != nil || id != cl.Id {
		t.Errorf("a join token that has not expired: %s, %v", id, err)
	}
}

// TestBootstrapAdminIsOfTheConfiguredIssuer: the bootstrap admin is one
// subject of one issuer. A user with the same subject at another issuer,
// which an admin can record, is nobody special.
func TestBootstrapAdminIsOfTheConfiguredIssuer(t *testing.T) {
	ctx := context.Background()
	h := newHarnessOf(t, stored)
	created, err := h.c.CreateUserWithResponse(ctx, nil, client.UserCreate{Issuer: "https://another-idp.example.test", Subject: bootstrapSubject})
	if err != nil || created.JSON201 == nil {
		t.Fatalf("create the user: %v", err)
	}
	session := h.hub.session(t, created.JSON201.Id)
	for _, path := range []string{"/users", "/clusters", "/audit-events"} {
		if got, _ := status(t, h, session, http.MethodGet, "/api/v1alpha1"+path, ""); got != http.StatusForbidden {
			t.Errorf("GET %s as the bootstrap subject of another issuer: %d", path, got)
		}
	}
	if got, _ := status(t, h, h.hub.session(t, h.userID), http.MethodGet, "/api/v1alpha1/users", ""); got != http.StatusOK {
		t.Errorf("the bootstrap admin of the configured issuer: %d", got)
	}
}

// TestActivityKeepsASessionAlive: the idle limit counts from the last
// request. A session that is used has its time of last use written, so that
// it does not end while its person works.
func TestActivityKeepsASessionAlive(t *testing.T) {
	ctx := context.Background()
	h := newHarnessOf(t, stored)
	user := h.hub.user(t, "busy")
	bind(t, h, client.SubjectKindUser, user, client.Viewer)
	session := h.hub.session(t, user)
	seen := func() (id string, at time.Time) {
		t.Helper()
		if err := h.hub.store.Read(ctx, func(q store.Queries) error {
			se, err := q.GetSessionByHash(ctx, auth.HashSecret(session.cookie))
			id, at = se.ID, store.Time(se.LastSeenAt)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return id, at
	}
	// The session was last used most of the idle time ago (an hour here).
	id, _ := seen()
	long := time.Now().Add(-50 * time.Minute)
	if err := h.hub.store.Write(ctx, func(q store.Queries) error {
		_, err := q.TouchSession(ctx, id, store.Micros(long))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if got, _ := status(t, h, session, http.MethodGet, "/api/v1alpha1/clusters", ""); got != http.StatusOK {
		t.Fatalf("a session inside its idle time: %d", got)
	}
	if _, at := seen(); time.Since(at) > time.Minute {
		t.Errorf("a request did not move the time of last use: it is %s ago", time.Since(at).Round(time.Second))
	}
	// And one that was idle for longer than the limit has ended.
	if err := h.hub.store.Write(ctx, func(q store.Queries) error {
		_, err := q.TouchSession(ctx, id, store.Micros(time.Now().Add(-61*time.Minute)))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if got, _ := status(t, h, session, http.MethodGet, "/api/v1alpha1/clusters", ""); got != http.StatusUnauthorized {
		t.Errorf("a session idle for longer than the limit: %d", got)
	}
}
