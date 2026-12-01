package conformance_test

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/api/client"
	"github.com/minosfleet/minosd/internal/hub"
	"github.com/minosfleet/minosd/internal/store"
)

// accessLines writes a user's access as sorted lines "role scope clusters
// source binding group", so that two answers compare as text.
func accessLines(a []client.UserAccess) string {
	var lines []string
	for _, x := range a {
		rb, g := "-", "-"
		if x.RoleBindingId != nil {
			rb = *x.RoleBindingId
		}
		if x.Group != nil {
			g = *x.Group
		}
		lines = append(lines, fmt.Sprintf("%s %s %v %s %s %s", x.Role, x.Scope, x.ClusterIds, x.Source, rb, g))
	}
	slices.Sort(lines)
	return strings.Join(lines, "\n")
}

// grantLines writes grants (of /me, or a user's access without its sources)
// as sorted lines "role scope clusters".
func grantLines[T any](items []T, of func(T) (client.Role, client.Scope, []string)) string {
	var lines []string
	for _, x := range items {
		r, s, ids := of(x)
		lines = append(lines, fmt.Sprintf("%s %s %v", r, s, ids))
	}
	slices.Sort(lines)
	return strings.Join(lines, "\n")
}

// TestAUserReadSaysWhatTheyHoldAndFromWhere: the read of a user carries
// what they are allowed now, each part with its source: their own bindings,
// their groups' bindings, and the bootstrap admin. It is what the hub
// decides their requests on (the same as their /me), a list and a read say
// the same, a group the hub no longer believes and a disabled user give
// nothing, and "no access" is only said when nothing grants.
func TestAUserReadSaysWhatTheyHoldAndFromWhere(t *testing.T) {
	ctx := context.Background()
	h := newHarnessOf(t, stored)
	cl := createCluster(t, h, "ef-one")

	read := func(id string) client.User {
		t.Helper()
		r, err := h.c.GetUserWithResponse(ctx, id)
		if err != nil || r.JSON200 == nil {
			t.Fatalf("read user %s: %v %s", id, err, r.Body)
		}
		l, err := h.c.ListUsersWithResponse(ctx, &client.ListUsersParams{Subject: &[]string{r.JSON200.Subject}, Issuer: &[]string{r.JSON200.Issuer}})
		if err != nil || l.JSON200 == nil || len(l.JSON200.Items) != 1 {
			t.Fatalf("list user %s: %v %s", id, err, l.Body)
		}
		if got, want := accessLines(l.JSON200.Items[0].Access), accessLines(r.JSON200.Access); got != want || l.JSON200.Items[0].BootstrapAdmin != r.JSON200.BootstrapAdmin {
			t.Errorf("user %s: the list says\n%s\nthe read says\n%s", id, got, want)
		}
		return *r.JSON200
	}
	sameAsMe := func(id string, u client.User) {
		t.Helper()
		me, err := as(t, h, h.hub.session(t, id)).GetMeWithResponse(ctx)
		if err != nil || me.JSON200 == nil {
			t.Fatalf("who am I for %s: %v %s", id, err, me.Body)
		}
		// /me gives the grants the hub decides on, with those that another
		// covers left out: each is in the access, and each part of the
		// access is covered by one of them.
		rank := map[client.Role]int{client.Viewer: 1, client.Operator: 2, client.Admin: 3}
		lines := grantLines(u.Access, func(a client.UserAccess) (client.Role, client.Scope, []string) { return a.Role, a.Scope, a.ClusterIds })
		for _, g := range me.JSON200.Grants {
			if !strings.Contains(lines+"\n", fmt.Sprintf("%s %s %v\n", g.Role, g.Scope, g.ClusterIds)) {
				t.Errorf("user %s: the hub decides on %s %s %v, which the read does not say:\n%s", id, g.Role, g.Scope, g.ClusterIds, lines)
			}
		}
		for _, a := range u.Access {
			covered := slices.ContainsFunc(me.JSON200.Grants, func(g client.Grant) bool {
				return rank[g.Role] >= rank[a.Role] && (g.Scope == client.ScopeFleet || !slices.ContainsFunc(a.ClusterIds, func(c string) bool { return !slices.Contains(g.ClusterIds, c) }))
			})
			if !covered {
				t.Errorf("user %s: the read says %s %s %v, which the hub does not decide on", id, a.Role, a.Scope, a.ClusterIds)
			}
		}
	}

	t.Run("the bootstrap admin", func(t *testing.T) {
		u := read(h.userID)
		if !u.BootstrapAdmin {
			t.Errorf("the bootstrap admin's user does not say so: %+v", u)
		}
		if got, want := accessLines(u.Access), "admin fleet [] bootstrap - -"; got != want {
			t.Errorf("the bootstrap admin's access:\n got %s\nwant %s", got, want)
		}
		sameAsMe(h.userID, u)
	})

	person := h.hub.user(t, "ef-person")
	if err := h.hub.SignIn(person, []string{"ef-ops", "ef-idle"}, time.Now()); err != nil {
		t.Fatal(err)
	}
	own := bind(t, h, client.SubjectKindUser, person, client.Viewer, cl.Id)
	ops := bind(t, h, client.SubjectKindGroup, "ef-ops", client.Operator)
	bind(t, h, client.SubjectKindGroup, "ef-others", client.Admin)

	t.Run("own bindings and those of their groups", func(t *testing.T) {
		u := read(person)
		if u.BootstrapAdmin {
			t.Error("a person who is not the bootstrap admin is said to be")
		}
		want := strings.Join([]string{
			fmt.Sprintf("operator fleet [] group %s ef-ops", ops.Id),
			fmt.Sprintf("viewer clusters [%s] user %s -", cl.Id, own.Id),
		}, "\n")
		if got := accessLines(u.Access); got != want {
			t.Errorf("access:\n got %s\nwant %s", got, want)
		}
		sameAsMe(person, u)
	})

	t.Run("a group the hub no longer believes gives nothing", func(t *testing.T) {
		stale := h.hub.user(t, "ef-stale")
		if err := h.hub.SignIn(stale, []string{"ef-ops"}, time.Now().Add(-groupsMaxAge-time.Minute)); err != nil {
			t.Fatal(err)
		}
		if u := read(stale); len(u.Access) != 0 {
			t.Errorf("a person whose groups are too old: %s", accessLines(u.Access))
		}
	})

	t.Run("a disabled user holds nothing", func(t *testing.T) {
		u := read(person)
		r, err := h.c.ReplaceUserWithResponse(ctx, person, &client.ReplaceUserParams{IfMatch: quoted(u.Etag)}, client.UserReplace{Disabled: true})
		if err != nil || r.JSON200 == nil {
			t.Fatalf("disable: %v %s", err, r.Body)
		}
		if len(r.JSON200.Access) != 0 || len(read(person).Access) != 0 {
			t.Errorf("a disabled user is said to hold %s", accessLines(r.JSON200.Access))
		}
	})
}

// TestAdminIsGrantedOnTheFleetOnly: admin manages access, a right on the
// whole fleet, so a binding of admin on chosen clusters is refused on create
// and on replace, on every implementation.
func TestAdminIsGrantedOnTheFleetOnly(t *testing.T) {
	eachBackend(t, func(t *testing.T, kind string) {
		ctx := context.Background()
		h := newHarnessOf(t, kind)
		cl := createCluster(t, h, "ad-one")
		group := client.Subject{Kind: client.SubjectKindGroup, Id: "ad-group"}
		refused := func(what string, code int, body []byte) {
			t.Helper()
			if code != http.StatusUnprocessableEntity || !strings.Contains(string(body), "admin is granted only with scope fleet") {
				t.Errorf("%s: %d %s, want 422 saying admin is granted only on the fleet", what, code, body)
			}
		}
		c, err := h.c.CreateRoleBindingWithResponse(ctx, nil, client.RoleBindingCreate{Subject: group, Role: client.Admin, Scope: client.ScopeClusters, ClusterIds: []string{cl.Id}})
		if err != nil {
			t.Fatal(err)
		}
		refused("create admin on a cluster", c.StatusCode(), c.Body)

		b := bind(t, h, client.SubjectKindGroup, group.Id, client.Operator, cl.Id)
		if b.NotInEffect != nil {
			t.Errorf("operator on a cluster is said not to be in effect: %v", *b.NotInEffect)
		}
		r, err := h.c.ReplaceRoleBindingWithResponse(ctx, b.Id, &client.ReplaceRoleBindingParams{IfMatch: quoted(b.Etag)},
			client.RoleBindingReplace{Role: client.Admin, Scope: client.ScopeClusters, ClusterIds: []string{cl.Id}})
		if err != nil {
			t.Fatal(err)
		}
		refused("replace operator on a cluster with admin there", r.StatusCode(), r.Body)

		r, err = h.c.ReplaceRoleBindingWithResponse(ctx, b.Id, &client.ReplaceRoleBindingParams{IfMatch: quoted(b.Etag)},
			client.RoleBindingReplace{Role: client.Admin, Scope: client.ScopeFleet, ClusterIds: []string{}})
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "replace with admin on the fleet", r.StatusCode(), http.StatusOK, r.Body)
	})
}

// TestAStoredAdminOnClustersGrantsNothing: a binding of admin on chosen
// clusters made before the hub refused it stays in the store until removed;
// its read says it is not in effect, the user's read does not count it, the
// hub decides no request on it, and it can be removed.
func TestAStoredAdminOnClustersGrantsNothing(t *testing.T) {
	ctx := context.Background()
	h := newHarnessOf(t, stored)
	cl := createCluster(t, h, "ac-one")
	person := h.hub.user(t, "ac-person")
	if err := h.hub.store.Write(ctx, func(q store.Queries) error {
		return q.InsertRoleBinding(ctx, store.RoleBinding{ID: "rb-old-admin", SubjectKind: "user", SubjectID: person, Role: "admin", Scope: "clusters",
			ClusterIds: `["` + cl.Id + `"]`, Etag: "e1", CreatedAt: store.Micros(time.Now())})
	}); err != nil {
		t.Fatal(err)
	}

	b, err := h.c.GetRoleBindingWithResponse(ctx, "rb-old-admin")
	if err != nil || b.JSON200 == nil {
		t.Fatalf("read the binding: %v %s", err, b.Body)
	}
	if b.JSON200.NotInEffect == nil || *b.JSON200.NotInEffect != client.AdminOnClusters {
		t.Errorf("a stored admin on a cluster is not said to be out of effect: %s", b.Body)
	}
	l, err := h.c.ListRoleBindingsWithResponse(ctx, &client.ListRoleBindingsParams{SubjectId: &[]string{person}})
	if err != nil || l.JSON200 == nil || len(l.JSON200.Items) != 1 || l.JSON200.Items[0].NotInEffect == nil {
		t.Errorf("the list does not say the binding is out of effect: %v %s", err, l.Body)
	}
	u, err := h.c.GetUserWithResponse(ctx, person)
	if err != nil || u.JSON200 == nil {
		t.Fatalf("read the user: %v %s", err, u.Body)
	}
	if len(u.JSON200.Access) != 0 {
		t.Errorf("the user is said to hold %s", accessLines(u.JSON200.Access))
	}
	if code, body := status(t, h, h.hub.session(t, person), http.MethodGet, "/api/v1alpha1/clusters/"+cl.Id, ""); code != http.StatusForbidden {
		t.Errorf("the holder of a stored admin on the cluster reads it: %d %s", code, body)
	}
	// More requests of the holder: the binding is still said only once.
	for range 3 {
		status(t, h, h.hub.session(t, person), http.MethodGet, "/api/v1alpha1/me", "")
	}
	if n := strings.Count(h.hub.logs.String(), "role binding ignored: role admin is granted only on the whole fleet"); n != 1 {
		t.Errorf("the hub said %d times that it ignored the binding, want once; log:\n%s", n, h.hub.logs)
	}
	del, err := h.c.DeleteRoleBindingWithResponse(ctx, "rb-old-admin")
	if err != nil {
		t.Fatal(err)
	}
	wantStatus(t, "remove the binding", del.StatusCode(), http.StatusNoContent, del.Body)
}

// countingStore counts the reads of role bindings made through it.
type countingStore struct {
	store.Store
	reads *atomic.Int64
}

func (c countingStore) Read(ctx context.Context, fn func(store.Queries) error) error {
	return c.Store.Read(ctx, func(q store.Queries) error { return fn(countingQueries{q, c.reads}) })
}

func (c countingStore) Write(ctx context.Context, fn func(store.Queries) error) error {
	return c.Store.Write(ctx, func(q store.Queries) error { return fn(countingQueries{q, c.reads}) })
}

type countingQueries struct {
	store.Queries
	reads *atomic.Int64
}

func (q countingQueries) ListRoleBindings(ctx context.Context) ([]store.RoleBinding, error) {
	q.reads.Add(1)
	return q.Queries.ListRoleBindings(ctx)
}

func (q countingQueries) ListRoleBindingsOfSubject(ctx context.Context, kind, id string) ([]store.RoleBinding, error) {
	q.reads.Add(1)
	return q.Queries.ListRoleBindingsOfSubject(ctx, kind, id)
}

// TestAListOfUsersReadsTheBindingsOnce: the access of every listed user is
// worked out from one read of the role bindings, not one per user and per
// group: a list of 20 users in 5 groups each reads them a bounded number of
// times (the call's one read, and the caller's own credential check).
func TestAListOfUsersReadsTheBindingsOnce(t *testing.T) {
	ctx := context.Background()
	var reads atomic.Int64
	h := newHarnessOfHub(t, stored, func(o *hub.APIOptions) { o.Store = countingStore{Store: o.Store, reads: &reads} })
	for i := range 20 {
		var groups []string
		for j := range 5 {
			groups = append(groups, fmt.Sprintf("rc-g%d-%d", i, j))
		}
		h.hub.user(t, fmt.Sprintf("rc-%d", i), groups...)
	}
	bind(t, h, client.SubjectKindGroup, "rc-g0-0", client.Viewer)

	reads.Store(0)
	l, err := h.c.ListUsersWithResponse(ctx, &client.ListUsersParams{PageSize: ptr(int32(200))})
	if err != nil || l.JSON200 == nil {
		t.Fatalf("list users: %v %s", err, l.Body)
	}
	if n := reads.Load(); n > 3 {
		t.Errorf("one list of %d users read the role bindings %d times, want at most 3", len(l.JSON200.Items), n)
	}

	u := l.JSON200.Items[slices.IndexFunc(l.JSON200.Items, func(u client.User) bool { return u.Subject == "rc-0" })]
	reads.Store(0)
	r, err := h.c.ReplaceUserWithResponse(ctx, u.Id, &client.ReplaceUserParams{IfMatch: quoted(u.Etag)}, client.UserReplace{DisplayName: ptr("RC Zero")})
	if err != nil || r.JSON200 == nil {
		t.Fatalf("replace: %v %s", err, r.Body)
	}
	if got := accessLines(r.JSON200.Access); !strings.Contains(got, "rc-g0-0") {
		t.Errorf("the replaced user's access: %s", got)
	}
	if n := reads.Load(); n > 3 {
		t.Errorf("one replace of a user in 5 groups read the role bindings %d times, want at most 3", n)
	}
}

// TestATokenOfAdminOnClustersManagesNoAccess: a token's own grant may still
// read admin on chosen clusters; it manages no access, which needs admin on
// the whole fleet, and reads those clusters as their operator would.
func TestATokenOfAdminOnClustersManagesNoAccess(t *testing.T) {
	h := newHarnessOf(t, stored)
	cl := createCluster(t, h, "tk-one")
	tok := &credential{bearer: issue(t, h, h.hub.session(t, h.userID), client.Admin, cl.Id).Secret}
	for _, path := range []string{"/api/v1alpha1/users", "/api/v1alpha1/role-bindings", "/api/v1alpha1/groups", "/api/v1alpha1/audit-events"} {
		if code, body := status(t, h, tok, http.MethodGet, path, ""); code != http.StatusForbidden {
			t.Errorf("a token of admin on one cluster reads %s: %d %s", path, code, body)
		}
	}
	if code, body := status(t, h, tok, http.MethodGet, "/api/v1alpha1/clusters/"+cl.Id, ""); code != http.StatusOK {
		t.Errorf("a token of admin on one cluster cannot read it: %d %s", code, body)
	}
}
