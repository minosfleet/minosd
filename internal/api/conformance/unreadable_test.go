package conformance_test

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/api/client"
	"github.com/minosfleet/minosd/internal/store"
)

// These tests run against the hub only: a role binding in the store that the
// hub cannot read (a damaged row, or one written by another program).

// plantBinding writes a role binding row as it is, past the API.
func plantBinding(t *testing.T, h *harness, b store.RoleBinding) {
	t.Helper()
	ctx := context.Background()
	b.Etag, b.CreatedAt = "e-"+b.ID, store.Micros(time.Now())
	if err := h.hub.store.Write(ctx, func(q store.Queries) error { return q.InsertRoleBinding(ctx, b) }); err != nil {
		t.Fatal(err)
	}
}

// problemDetail reads the detail of a problem document.
func problemDetail(t *testing.T, body []byte) string {
	t.Helper()
	var p struct {
		Status int    `json:"status"`
		Detail string `json:"detail"`
	}
	if err := json.Unmarshal(body, &p); err != nil {
		t.Fatalf("not a problem document: %v: %s", err, body)
	}
	return p.Detail
}

// TestAnUnreadableBindingFailsTheListAndIsNamed: role bindings the hub cannot
// read make the list of role bindings fail, also when the list is filtered
// to other bindings, rather than leave them out; the answer names each by its
// id and by the field that cannot be read, never what the field holds, and
// says how to remove it. Reading or replacing one fails the same way and
// changes nothing. Each is removed by DELETE, and the list then succeeds with
// the bindings that are left.
func TestAnUnreadableBindingFailsTheListAndIsNamed(t *testing.T) {
	ctx := context.Background()
	h := newHarnessOf(t, stored)
	cl := createCluster(t, h, "ub-one")
	person := h.hub.user(t, "ub-person")
	other := h.hub.user(t, "ub-other")
	good, err := h.c.CreateRoleBindingWithResponse(ctx, nil, client.RoleBindingCreate{
		Subject: client.Subject{Kind: client.SubjectKindUser, Id: other}, Role: client.Viewer, Scope: client.ScopeClusters, ClusterIds: []string{cl.Id}})
	if err != nil {
		t.Fatal(err)
	}
	wantStatus(t, "a readable binding", good.StatusCode(), http.StatusCreated, good.Body)

	plantBinding(t, h, store.RoleBinding{ID: "rb-bad-ids", SubjectKind: "user", SubjectID: person, Role: "viewer", Scope: "clusters",
		ClusterIds: `secret-looking-ids`})
	plantBinding(t, h, store.RoleBinding{ID: "rb-bad-labels", SubjectKind: "user", SubjectID: person, Role: "operator", Scope: "labels",
		ClusterIds: "[]", ClusterLabels: `{"env":"never-echoed","env":"twice"}`})

	failsNaming := func(what string, code int, body []byte, list bool, ids ...string) {
		t.Helper()
		if code != http.StatusInternalServerError {
			t.Errorf("%s: %d, want 500: %s", what, code, body)
			return
		}
		d := problemDetail(t, body)
		for _, id := range ids {
			if !strings.Contains(d, id+" (") {
				t.Errorf("%s: the answer does not name %s: %s", what, id, d)
			}
		}
		if !strings.Contains(d, "DELETE /api/v1alpha1/role-bindings/{id}") {
			t.Errorf("%s: the answer does not say how to remove it: %s", what, d)
		}
		if list != strings.Contains(d, "the list fails rather than leave any out") {
			t.Errorf("%s: the answer says the list fails: %v, want %v: %s", what, !list, list, d)
		}
		for _, held := range []string{"secret-looking-ids", "never-echoed", "twice", "env"} {
			if strings.Contains(string(body), held) {
				t.Errorf("%s: the answer repeats what the row holds (%s): %s", what, held, body)
			}
		}
	}

	l, err := h.c.ListRoleBindingsWithResponse(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	failsNaming("the list", l.StatusCode(), l.Body, true, "rb-bad-ids", "rb-bad-labels")
	// One line in the hub's log for the request, naming every binding.
	var said []string
	for _, line := range strings.Split(h.hub.logs.String(), "\n") {
		if strings.Contains(line, "role bindings cannot be read") && strings.Contains(line, `"operation":"listRoleBindings"`) {
			said = append(said, line)
		}
	}
	if len(said) != 1 || !strings.Contains(said[0], `"count":2`) || !strings.Contains(said[0], "rb-bad-ids (clusterIds)") || !strings.Contains(said[0], "rb-bad-labels (clusterLabels)") {
		t.Errorf("the hub's log about the list, want one line naming both: %q", said)
	}
	if d := problemDetail(t, l.Body); !strings.Contains(d, "rb-bad-ids (clusterIds)") || !strings.Contains(d, "rb-bad-labels (clusterLabels)") || !strings.HasPrefix(d, "2 role assignments") {
		t.Errorf("the list does not name each binding with its part and the count: %s", d)
	}
	// Filtered to the readable binding's subject: still fails, not shrinks.
	l, err = h.c.ListRoleBindingsWithResponse(ctx, &client.ListRoleBindingsParams{SubjectId: &[]string{other}})
	if err != nil {
		t.Fatal(err)
	}
	failsNaming("the filtered list", l.StatusCode(), l.Body, true, "rb-bad-ids", "rb-bad-labels")

	g, err := h.c.GetRoleBindingWithResponse(ctx, "rb-bad-ids")
	if err != nil {
		t.Fatal(err)
	}
	failsNaming("read", g.StatusCode(), g.Body, false, "rb-bad-ids")

	r, err := h.c.ReplaceRoleBindingWithResponse(ctx, "rb-bad-labels", &client.ReplaceRoleBindingParams{IfMatch: `"e-rb-bad-labels"`},
		client.RoleBindingReplace{Role: client.Viewer, Scope: client.ScopeClusters, ClusterIds: []string{cl.Id}})
	if err != nil {
		t.Fatal(err)
	}
	failsNaming("replace", r.StatusCode(), r.Body, false, "rb-bad-labels")
	if err := h.hub.store.Read(ctx, func(q store.Queries) error {
		row, err := q.GetRoleBinding(ctx, "rb-bad-labels")
		if err != nil {
			return err
		}
		if row.Role != "operator" || row.Scope != "labels" || row.Etag != "e-rb-bad-labels" {
			t.Errorf("a refused replace changed the row: %+v", row)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	for _, id := range []string{"rb-bad-ids", "rb-bad-labels"} {
		del, err := h.c.DeleteRoleBindingWithResponse(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "remove "+id, del.StatusCode(), http.StatusNoContent, del.Body)
	}
	l, err = h.c.ListRoleBindingsWithResponse(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	wantStatus(t, "the list after the removals", l.StatusCode(), http.StatusOK, l.Body)
	var ids []string
	for _, b := range l.JSON200.Items {
		ids = append(ids, b.Id)
	}
	if !slices.Contains(ids, good.JSON201.Id) || slices.Contains(ids, "rb-bad-ids") || slices.Contains(ids, "rb-bad-labels") {
		t.Errorf("the list after the removals: %v", ids)
	}
}

// TestAnUnreadableBindingGrantsNothing: bindings the hub cannot read, each
// shaped to grant its holder the cluster if it were read loosely (labels the
// cluster has, written with a key twice; a fleet binding whose list of
// clusters is not JSON; labels on scope fleet cannot be written any more, see
// the store's rule), give the holder nothing: listing clusters and reading
// the cluster are refused, and the user's read shows no access. The hub's log says which part cannot be read.
func TestAnUnreadableBindingGrantsNothing(t *testing.T) {
	ctx := context.Background()
	h := newHarnessOf(t, stored)
	cl := labelled(t, h, "ug-prod", map[string]string{"env": "prod"})
	byLabels := h.hub.user(t, "ug-by-labels")
	plantBinding(t, h, store.RoleBinding{ID: "rb-twice", SubjectKind: "user", SubjectID: byLabels, Role: "operator", Scope: "labels",
		ClusterIds: "[]", ClusterLabels: `{"env":"prod","env":"prod"}`})
	byFleet := h.hub.user(t, "ug-by-fleet")
	plantBinding(t, h, store.RoleBinding{ID: "rb-fleet-bad-ids", SubjectKind: "user", SubjectID: byFleet, Role: "viewer", Scope: "fleet",
		ClusterIds: `[`})

	for who, id := range map[string]string{"by labels": byLabels, "by fleet": byFleet} {
		c := as(t, h, h.hub.session(t, id))
		// No grant anywhere: the list of clusters is refused as a whole.
		lc, err := c.ListClustersWithResponse(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		if lc.StatusCode() != http.StatusForbidden {
			t.Errorf("the holder of an unreadable binding %s lists clusters: %d %s", who, lc.StatusCode(), lc.Body)
		}
		r, err := c.GetClusterWithResponse(ctx, cl.Id)
		if err != nil {
			t.Fatal(err)
		}
		if r.StatusCode() != http.StatusForbidden {
			t.Errorf("the holder of an unreadable binding %s reads the cluster: %d", who, r.StatusCode())
		}
		u, err := h.c.GetUserWithResponse(ctx, id)
		if err != nil || u.JSON200 == nil {
			t.Fatalf("read the user: %v", err)
		}
		if len(u.JSON200.Access) != 0 {
			t.Errorf("the holder of an unreadable binding %s is said to hold %s", who, accessLines(u.JSON200.Access))
		}
	}
	logs := h.hub.logs.String()
	for _, want := range []string{
		`role binding ignored: it cannot be read, its clusterLabels column`,
		`"roleBinding":"rb-twice"`,
		`"unreadable":"clusterLabels"`,
		`role binding ignored: it cannot be read, its clusterIds column`,
		`"roleBinding":"rb-fleet-bad-ids"`,
	} {
		if !strings.Contains(logs, want) {
			t.Errorf("the hub's log does not say %s; log:\n%s", want, logs)
		}
	}
	if strings.Contains(logs, `"env":"prod","env":"prod"`) || strings.Contains(logs, `{\"env\":\"prod\",\"env\":\"prod\"}`) {
		t.Errorf("the hub's log repeats the unreadable labels; log:\n%s", logs)
	}
}

// TestABindingANewerHubMayHaveWrittenIsNamedWithCare: role bindings whose role
// or scope this hub does not know, as a newer hub version on the same
// database may write, fail the list, the read and the replace with 500 like
// a damaged row; the answer names each with the part named first and says to
// delete it only if no newer hub uses the database, never plainly, also when
// that part is a column it cannot read. A known scope that does not fit its
// clusters is damaged and gets the plain advice. The row is left as it was.
func TestABindingANewerHubMayHaveWrittenIsNamedWithCare(t *testing.T) {
	ctx := context.Background()
	h := newHarnessOf(t, stored)
	cl := createCluster(t, h, "un-one")
	person := h.hub.user(t, "un-person")
	plantBinding(t, h, store.RoleBinding{ID: "rb-owner", SubjectKind: "user", SubjectID: person, Role: "owner", Scope: "fleet", ClusterIds: "[]"})
	plantBinding(t, h, store.RoleBinding{ID: "rb-galaxy", SubjectKind: "user", SubjectID: person, Role: "viewer", Scope: "galaxy", ClusterIds: "[]"})
	plantBinding(t, h, store.RoleBinding{ID: "rb-fleet-ids", SubjectKind: "user", SubjectID: person, Role: "viewer", Scope: "fleet", ClusterIds: `["` + cl.Id + `"]`})
	// A role or scope this hub does not know on a row whose columns are
	// refused too: the columns are named first, the care stays. The first
	// is the shape of a scope that selects by labels, which a newer hub may
	// write.
	plantBinding(t, h, store.RoleBinding{ID: "rb-selector-labels", SubjectKind: "user", SubjectID: person, Role: "viewer", Scope: "selector", ClusterIds: "[]", ClusterLabels: `{"env":"prod"}`})
	plantBinding(t, h, store.RoleBinding{ID: "rb-owner-ids", SubjectKind: "user", SubjectID: person, Role: "owner", Scope: "clusters", ClusterIds: `[`})
	plantBinding(t, h, store.RoleBinding{ID: "rb-owner-labels", SubjectKind: "user", SubjectID: person, Role: "owner", Scope: "labels", ClusterIds: "[]", ClusterLabels: `{"env":1}`})
	plantBinding(t, h, store.RoleBinding{ID: "rb-selector-ids", SubjectKind: "user", SubjectID: person, Role: "viewer", Scope: "selector", ClusterIds: `[`})
	const careful = "only if no newer hub uses this database, otherwise upgrade this hub"

	l, err := h.c.ListRoleBindingsWithResponse(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if l.StatusCode() != http.StatusInternalServerError {
		t.Fatalf("the list: %d, want 500: %s", l.StatusCode(), l.Body)
	}
	d := problemDetail(t, l.Body)
	for _, want := range []string{"7 role assignments can't be read", careful, "; remove each whose role and scope this hub knows with DELETE"} {
		if !strings.Contains(d, want) {
			t.Errorf("the list does not say %q: %s", want, d)
		}
	}
	// A fleet scope with clusters is damaged, not newer: plain removal.
	for _, c := range []struct {
		id, part string
		careful  bool
	}{{"rb-owner", "role", true}, {"rb-galaxy", "scope", true}, {"rb-fleet-ids", "scope", false},
		{"rb-owner-ids", "clusterIds", true}, {"rb-owner-labels", "clusterLabels", true}, {"rb-selector-ids", "clusterIds", true}, {"rb-selector-labels", "clusterLabels", true}} {
		g, err := h.c.GetRoleBindingWithResponse(ctx, c.id)
		if err != nil {
			t.Fatal(err)
		}
		r, err := h.c.ReplaceRoleBindingWithResponse(ctx, c.id, &client.ReplaceRoleBindingParams{IfMatch: `"e-` + c.id + `"`},
			client.RoleBindingReplace{Role: client.Viewer, Scope: client.ScopeClusters, ClusterIds: []string{cl.Id}})
		if err != nil {
			t.Fatal(err)
		}
		for what, got := range map[string]struct {
			code int
			body []byte
		}{"read": {g.StatusCode(), g.Body}, "replace": {r.StatusCode(), r.Body}} {
			if got.code != http.StatusInternalServerError {
				t.Errorf("%s of %s: %d, want 500: %s", what, c.id, got.code, got.body)
				continue
			}
			d := problemDetail(t, got.body)
			if want := "role assignment " + c.id + " (" + c.part + ") can't be read"; !strings.HasPrefix(d, want) || strings.Contains(d, careful) != c.careful {
				t.Errorf("%s of %s does not name it with its part, or the care to take is %v: %s", what, c.id, !c.careful, d)
			}
			if !c.careful && !strings.HasSuffix(d, "; remove it with DELETE /api/v1alpha1/role-bindings/{id}") {
				t.Errorf("%s of %s does not say plainly to remove it: %s", what, c.id, d)
			}
			if rest := strings.ReplaceAll(d, c.id, ""); strings.Contains(rest, "galaxy") || strings.Contains(rest, "selector") || strings.Contains(rest, "owner") {
				t.Errorf("%s of %s repeats what a row holds: %s", what, c.id, d)
			}
		}
	}
	// The holder's request makes the hub say it ignores the bindings: with
	// the care to take, and without the role or scope it does not know.
	status(t, h, h.hub.session(t, person), http.MethodGet, "/api/v1alpha1/me", "")
	logs := h.hub.logs.String()
	for _, want := range []string{`"roleBinding":"rb-owner"`, `"unreadable":"role"`, `"roleBinding":"rb-galaxy"`, `"unreadable":"scope"`, "it may have been written by a newer hub version"} {
		if !strings.Contains(logs, want) {
			t.Errorf("the hub's log does not say %s; log:\n%s", want, logs)
		}
	}
	for _, not := range []string{`"role":"owner"`, `"scope":"galaxy"`, `"scope":"selector"`} {
		if strings.Contains(logs, not) {
			t.Errorf("the hub's log repeats the part it cannot read, %s; log:\n%s", not, logs)
		}
	}
	if err := h.hub.store.Read(ctx, func(q store.Queries) error {
		for _, id := range []string{"rb-owner", "rb-galaxy", "rb-fleet-ids", "rb-owner-ids", "rb-owner-labels", "rb-selector-ids", "rb-selector-labels"} {
			row, err := q.GetRoleBinding(ctx, id)
			if err != nil {
				return err
			}
			if row.Etag != "e-"+id {
				t.Errorf("a refused replace changed %s: %+v", id, row)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
