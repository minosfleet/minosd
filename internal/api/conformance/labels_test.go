package conformance_test

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/api/client"
)

// These tests run against the hub only: role bindings of scope labels, the
// rule that only an admin of the fleet changes a cluster's labels, and the
// read of who reaches a cluster.

// labelled creates a cluster with labels, as the admin.
func labelled(t *testing.T, h *harness, name string, labels map[string]string) client.Cluster {
	t.Helper()
	l := client.Labels(labels)
	resp, err := h.c.CreateClusterWithResponse(context.Background(), nil, client.ClusterCreate{Name: name, Labels: &l})
	if err != nil {
		t.Fatal(err)
	}
	wantStatus(t, "create cluster "+name, resp.StatusCode(), http.StatusCreated, resp.Body)
	return *resp.JSON201
}

// bindLabels grants a role on the clusters with labels, as the admin.
func bindLabels(t *testing.T, h *harness, kind client.SubjectKind, subject string, role client.Role, labels map[string]string) client.RoleBinding {
	t.Helper()
	m := client.ClusterLabelMatch(labels)
	resp, err := h.c.CreateRoleBindingWithResponse(context.Background(), nil, client.RoleBindingCreate{
		Subject: client.Subject{Kind: kind, Id: subject}, Role: role, Scope: client.ScopeLabels, ClusterIds: []string{}, ClusterLabels: &m})
	if err != nil {
		t.Fatal(err)
	}
	wantStatus(t, "role binding by labels", resp.StatusCode(), http.StatusCreated, resp.Body)
	return *resp.JSON201
}

// relabel replaces a cluster's labels as the caller of c and returns the
// status and the body.
func relabel(t *testing.T, c *client.ClientWithResponses, h *harness, id string, labels map[string]string) (int, string) {
	t.Helper()
	ctx := context.Background()
	cur, err := h.c.GetClusterWithResponse(ctx, id)
	if err != nil || cur.JSON200 == nil {
		t.Fatalf("read cluster %s: %v", id, err)
	}
	l := client.Labels(labels)
	resp, err := c.ReplaceClusterWithResponse(ctx, id, &client.ReplaceClusterParams{IfMatch: quoted(cur.JSON200.Etag)},
		client.ClusterReplace{Name: cur.JSON200.Name, Description: cur.JSON200.Description, Labels: &l, Apply: cur.JSON200.Apply})
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode(), string(resp.Body)
}

// seen lists the names of the clusters a caller sees.
func seen(t *testing.T, c *client.ClientWithResponses) []string {
	t.Helper()
	resp, err := c.ListClustersWithResponse(context.Background(), &client.ListClustersParams{PageSize: ptr(int32(200))})
	if err != nil || resp.JSON200 == nil {
		t.Fatalf("list clusters: %v", err)
	}
	var out []string
	for _, cl := range resp.JSON200.Items {
		out = append(out, cl.Name)
	}
	slices.Sort(out)
	return out
}

// TestABindingByLabelsFollowsTheLabels: a role binding of scope labels covers
// the clusters that have every label it names with its value, decided at each
// request: a cluster that gains them is reached at once, one that loses them
// is not, one that has only some of them never is.
func TestABindingByLabelsFollowsTheLabels(t *testing.T) {
	ctx := context.Background()
	h := newHarnessOf(t, stored)
	prod1 := labelled(t, h, "lab-prod1", map[string]string{"env": "prod"})
	prod2 := labelled(t, h, "lab-prod2", map[string]string{"env": "prod", "team": "pay"})
	dev1 := labelled(t, h, "lab-dev1", map[string]string{"env": "dev", "team": "pay"})
	bare := createCluster(t, h, "lab-bare")

	viewer := h.hub.user(t, "lab-viewer")
	bindLabels(t, h, client.SubjectKindUser, viewer, client.Viewer, map[string]string{"env": "prod"})
	payer := h.hub.user(t, "lab-payer")
	bindLabels(t, h, client.SubjectKindUser, payer, client.Viewer, map[string]string{"env": "prod", "team": "pay"})
	oncall := h.hub.user(t, "lab-oncall", "lab-oncall-group")
	bindLabels(t, h, client.SubjectKindGroup, "lab-oncall-group", client.Operator, map[string]string{"team": "pay"})

	v, p, o := as(t, h, h.hub.session(t, viewer)), as(t, h, h.hub.session(t, payer)), as(t, h, h.hub.session(t, oncall))

	if got, want := seen(t, v), []string{"lab-prod1", "lab-prod2"}; !slices.Equal(got, want) {
		t.Errorf("env=prod sees %v, want %v", got, want)
	}
	// Every label must be there with its value: prod1 has no team.
	if got, want := seen(t, p), []string{"lab-prod2"}; !slices.Equal(got, want) {
		t.Errorf("env=prod,team=pay sees %v, want %v", got, want)
	}
	// Through a group, with its role: operator on team=pay, nothing else.
	if got, want := seen(t, o), []string{"lab-dev1", "lab-prod2"}; !slices.Equal(got, want) {
		t.Errorf("the group's team=pay sees %v, want %v", got, want)
	}
	for _, c := range []struct {
		cred *client.ClientWithResponses
		who  string
		id   string
		want int
	}{{v, "viewer", prod1.Id, 200}, {v, "viewer", dev1.Id, 403}, {v, "viewer", bare.Id, 403}, {p, "payer", prod1.Id, 403}, {p, "payer", prod2.Id, 200}} {
		r, err := c.cred.GetClusterWithResponse(ctx, c.id)
		if err != nil {
			t.Fatal(err)
		}
		if r.StatusCode() != c.want {
			t.Errorf("%s reads %s: %d, want %d", c.who, c.id, r.StatusCode(), c.want)
		}
	}
	refresh := func(id string) int {
		r, err := o.RefreshClusterWithResponse(ctx, id, nil)
		if err != nil {
			t.Fatal(err)
		}
		return r.StatusCode()
	}
	if got := refresh(dev1.Id); got != http.StatusAccepted {
		t.Errorf("the group's operator refreshes dev1 (team=pay): %d", got)
	}
	if got := refresh(prod1.Id); got != http.StatusForbidden {
		t.Errorf("the group's operator refreshes prod1 (no team): %d", got)
	}

	// The labels change: prod1 leaves env=prod, bare joins it. The open
	// sessions see it at their next request.
	if got, body := relabel(t, h.c, h, prod1.Id, map[string]string{"env": "staging"}); got != http.StatusOK {
		t.Fatalf("relabel prod1: %d %s", got, body)
	}
	if got, body := relabel(t, h.c, h, bare.Id, map[string]string{"env": "prod"}); got != http.StatusOK {
		t.Fatalf("label bare: %d %s", got, body)
	}
	if got, want := seen(t, v), []string{"lab-bare", "lab-prod2"}; !slices.Equal(got, want) {
		t.Errorf("after the change env=prod sees %v, want %v", got, want)
	}
	if r, _ := v.GetClusterWithResponse(ctx, prod1.Id); r.StatusCode() != http.StatusForbidden {
		t.Errorf("after prod1 lost env=prod the viewer reads it: %d", r.StatusCode())
	}

	// The lists of role bindings by cluster follow the labels too.
	rb, err := h.c.ListRoleBindingsWithResponse(ctx, &client.ListRoleBindingsParams{ClusterId: &[]string{bare.Id}})
	if err != nil || rb.JSON200 == nil {
		t.Fatalf("role bindings of bare: %v", err)
	}
	var subjects []string
	for _, b := range rb.JSON200.Items {
		subjects = append(subjects, b.Subject.Id)
	}
	if !slices.Contains(subjects, viewer) || slices.Contains(subjects, payer) {
		t.Errorf("role bindings covering bare (env=prod): %v", subjects)
	}

	// What a user holds says the labels and the clusters they match now.
	u, err := h.c.GetUserWithResponse(ctx, viewer)
	if err != nil || u.JSON200 == nil {
		t.Fatalf("read the viewer: %v", err)
	}
	if len(u.JSON200.Access) != 1 || u.JSON200.Access[0].Scope != client.ScopeLabels || u.JSON200.Access[0].ClusterLabels == nil ||
		!slices.Equal(sortedOf(u.JSON200.Access[0].ClusterIds), sortedOf([]string{bare.Id, prod2.Id})) {
		t.Errorf("the viewer's access: %+v", u.JSON200.Access)
	}
}

func sortedOf(s []string) []string { return slices.Sorted(slices.Values(s)) }

// TestLabelBindingsAreBounded: admin is granted on the fleet only, also by
// labels; a binding of labels names at least one label and no clusters; a
// token never has scope labels.
func TestLabelBindingsAreBounded(t *testing.T) {
	ctx := context.Background()
	h := newHarnessOf(t, stored)
	user := h.hub.user(t, "bounded")
	post := func(body string) (int, string) {
		return status(t, h, h.hub.session(t, h.userID), http.MethodPost, "/api/v1alpha1/role-bindings",
			`{"subject":{"kind":"user","id":"`+user+`"},`+body+`}`)
	}
	for name, c := range map[string]struct {
		body string
		want int
	}{
		"admin by labels":           {`"role":"admin","scope":"labels","clusterIds":[],"clusterLabels":{"env":"prod"}}`, 422},
		"labels without labels":     {`"role":"viewer","scope":"labels","clusterIds":[]`, 422},
		"labels with clusters":      {`"role":"viewer","scope":"labels","clusterIds":["cl-x"],"clusterLabels":{"env":"prod"}`, 422},
		"labels on scope fleet":     {`"role":"viewer","scope":"fleet","clusterIds":[],"clusterLabels":{"env":"prod"}`, 422},
		"a label key out of rule":   {`"role":"viewer","scope":"labels","clusterIds":[],"clusterLabels":{"-env":"prod"}`, 422},
		"operator by labels, fine":  {`"role":"operator","scope":"labels","clusterIds":[],"clusterLabels":{"env":"prod"}`, 201},
		"an empty value is a value": {`"role":"viewer","scope":"labels","clusterIds":[],"clusterLabels":{"env":""}`, 201},
	} {
		if got, body := post(c.body); got != c.want {
			t.Errorf("%s: %d, want %d: %s", name, got, c.want, body)
		}
	}
	var many []string
	for i := range 17 {
		many = append(many, fmt.Sprintf(`"k%d":"v"`, i))
	}
	if got, _ := post(`"role":"viewer","scope":"labels","clusterIds":[],"clusterLabels":{` + strings.Join(many, ",") + `}`); got < 400 || got > 422 {
		t.Errorf("17 labels: %d", got)
	}

	// A binding of viewer by labels cannot become admin by labels.
	b := bindLabels(t, h, client.SubjectKindUser, user, client.Viewer, map[string]string{"team": "a"})
	m := client.ClusterLabelMatch{"team": "a"}
	r, err := h.c.ReplaceRoleBindingWithResponse(ctx, b.Id, &client.ReplaceRoleBindingParams{IfMatch: quoted(b.Etag)},
		client.RoleBindingReplace{Role: client.Admin, Scope: client.ScopeLabels, ClusterIds: []string{}, ClusterLabels: &m})
	if err != nil {
		t.Fatal(err)
	}
	if r.StatusCode() != http.StatusUnprocessableEntity {
		t.Errorf("replace viewer by labels with admin by labels: %d %s", r.StatusCode(), r.Body)
	}

	// A token of scope labels is refused, whoever asks.
	got, body := status(t, h, h.hub.session(t, h.userID), http.MethodPost, "/api/v1alpha1/tokens",
		`{"description":"t","role":"viewer","scope":"labels","clusterIds":[],"expiresAt":"`+later(3600e9).Format("2006-01-02T15:04:05Z")+`"}`)
	if got != http.StatusUnprocessableEntity {
		t.Errorf("a token of scope labels: %d %s", got, body)
	}
}

// TestOnlyAFleetAdminChangesLabels: labels decide what a binding of scope
// labels covers, so writing them is managing access. An operator of a
// cluster may change its other fields and not its labels; an operator of
// the fleet may create a cluster without labels and not with them; an admin
// of the fleet may do both, and the audit log says which bindings the
// change moved the cluster into or out of.
func TestOnlyAFleetAdminChangesLabels(t *testing.T) {
	ctx := context.Background()
	h := newHarnessOf(t, stored)
	cl := labelled(t, h, "rel-a", map[string]string{"env": "dev"})
	plain := createCluster(t, h, "rel-plain")
	prodGroup := bindLabels(t, h, client.SubjectKindGroup, "rel-prod", client.Operator, map[string]string{"env": "prod"})
	devGroup := bindLabels(t, h, client.SubjectKindGroup, "rel-dev", client.Viewer, map[string]string{"env": "dev"})

	opID := h.hub.user(t, "rel-operator")
	bind(t, h, client.SubjectKindUser, opID, client.Operator, cl.Id, plain.Id)
	op := as(t, h, h.hub.session(t, opID))

	// The operator's own way into env=prod is refused.
	got, body := relabel(t, op, h, cl.Id, map[string]string{"env": "prod"})
	if got != http.StatusForbidden || !strings.Contains(body, "admin on the fleet") {
		t.Errorf("an operator changes the labels: %d %s", got, body)
	}
	got, body = relabel(t, op, h, plain.Id, map[string]string{"env": "prod"})
	if got != http.StatusForbidden {
		t.Errorf("an operator adds labels to a cluster without any: %d %s", got, body)
	}
	got, body = relabel(t, op, h, cl.Id, map[string]string{})
	if got != http.StatusForbidden {
		t.Errorf("an operator removes the labels: %d %s", got, body)
	}
	if after, _ := h.c.GetClusterWithResponse(ctx, cl.Id); after.JSON200 == nil || after.JSON200.Labels == nil || (*after.JSON200.Labels)["env"] != "dev" {
		t.Errorf("after the refusals the labels are %+v", after.JSON200.Labels)
	}
	// The same labels, another name: operator is enough. Empty labels sent
	// for a cluster without labels are no change either.
	cur, _ := h.c.GetClusterWithResponse(ctx, cl.Id)
	renamed, err := op.ReplaceClusterWithResponse(ctx, cl.Id, &client.ReplaceClusterParams{IfMatch: quoted(cur.JSON200.Etag)},
		client.ClusterReplace{Name: "rel-a-renamed", Labels: cur.JSON200.Labels, Apply: cur.JSON200.Apply})
	if err != nil || renamed.StatusCode() != http.StatusOK {
		t.Errorf("an operator renames, keeping the labels: %v %d %s", err, renamed.StatusCode(), renamed.Body)
	}
	if got, body := relabel(t, op, h, plain.Id, map[string]string{}); got != http.StatusOK {
		t.Errorf("an operator sends no labels for a cluster without labels: %d %s", got, body)
	}
	// Labels left out of the replace are the same as empty labels: on a
	// cluster with labels that removes them, which an operator may not; on
	// one without, it is no change.
	absent := func(id string) (int, string) {
		cur, _ := h.c.GetClusterWithResponse(ctx, id)
		r, err := op.ReplaceClusterWithResponse(ctx, id, &client.ReplaceClusterParams{IfMatch: quoted(cur.JSON200.Etag)},
			client.ClusterReplace{Name: cur.JSON200.Name, Description: cur.JSON200.Description, Apply: cur.JSON200.Apply})
		if err != nil {
			t.Fatal(err)
		}
		return r.StatusCode(), string(r.Body)
	}
	if got, body := absent(cl.Id); got != http.StatusForbidden {
		t.Errorf("an operator leaves the labels out of a cluster with labels: %d %s", got, body)
	}
	if after, _ := h.c.GetClusterWithResponse(ctx, cl.Id); after.JSON200 == nil || after.JSON200.Labels == nil || (*after.JSON200.Labels)["env"] != "dev" {
		t.Errorf("after labels left out the labels are %+v", after.JSON200.Labels)
	}
	if got, body := absent(plain.Id); got != http.StatusOK {
		t.Errorf("an operator leaves the labels out of a cluster without labels: %d %s", got, body)
	}

	// Creating: an operator of the fleet without labels yes, with labels no.
	fleetOpID := h.hub.user(t, "rel-fleet-operator")
	bind(t, h, client.SubjectKindUser, fleetOpID, client.Operator)
	fleetOp := as(t, h, h.hub.session(t, fleetOpID))
	l := client.Labels{"env": "prod"}
	if r, err := fleetOp.CreateClusterWithResponse(ctx, nil, client.ClusterCreate{Name: "rel-new-labelled", Labels: &l}); err != nil || r.StatusCode() != http.StatusForbidden {
		t.Errorf("an operator of the fleet creates a cluster with labels: %v %d %s", err, r.StatusCode(), r.Body)
	}
	if r, err := fleetOp.CreateClusterWithResponse(ctx, nil, client.ClusterCreate{Name: "rel-new-plain"}); err != nil || r.StatusCode() != http.StatusCreated {
		t.Errorf("an operator of the fleet creates a cluster without labels: %v %d %s", err, r.StatusCode(), r.Body)
	}

	// The admin moves the cluster from env=dev to env=prod: the audit log
	// names the binding it joined and the one it left.
	if got, body := relabel(t, h.c, h, cl.Id, map[string]string{"env": "prod"}); got != http.StatusOK {
		t.Fatalf("the admin changes the labels: %d %s", got, body)
	}
	var entry *client.AuditEvent
	for _, e := range auditLog(t, h) {
		// The newest: the create with labels left one too.
		if e.Action == "changeClusterLabels" && e.Resource != nil && e.Resource.Id != nil && *e.Resource.Id == cl.Id && (entry == nil || e.Time.After(entry.Time)) {
			entry = &e
		}
	}
	if entry == nil || entry.Reason == nil {
		t.Fatal("no changeClusterLabels entry for the change of labels")
	}
	if want := "now covered by " + prodGroup.Id + "; no longer covered by " + devGroup.Id; *entry.Reason != want {
		t.Errorf("the entry says %q, want %q", *entry.Reason, want)
	}
	if entry.Actor.Id == nil || *entry.Actor.Id != h.userID || entry.Outcome != client.AuditOutcomeSuccess {
		t.Errorf("the entry's actor and outcome: %+v %s", entry.Actor, entry.Outcome)
	}
}

// TestWhoReachesACluster: the access read lists every user and group whose
// grants cover the cluster now, with the role and every grant it comes from:
// by the fleet, by listing the cluster, by labels it has now, and the
// bootstrap admin. A disabled user and a binding for another cluster are not
// there. A viewer of the cluster reads it; nobody else.
func TestWhoReachesACluster(t *testing.T) {
	ctx := context.Background()
	h := newHarnessOf(t, stored)
	cl := labelled(t, h, "who-a", map[string]string{"env": "prod"})
	other := labelled(t, h, "who-b", map[string]string{"env": "dev"})

	platform := bind(t, h, client.SubjectKindGroup, "who-platform", client.Admin)
	oncall := bindLabels(t, h, client.SubjectKindGroup, "who-oncall", client.Operator, map[string]string{"env": "prod"})
	bindLabels(t, h, client.SubjectKindGroup, "who-devs", client.Operator, map[string]string{"env": "dev"})
	annaID := h.hub.user(t, "who-anna")
	annaView := bind(t, h, client.SubjectKindUser, annaID, client.Viewer, cl.Id)
	annaOp := bindLabels(t, h, client.SubjectKindUser, annaID, client.Operator, map[string]string{"env": "prod"})
	bobID := h.hub.user(t, "who-bob")
	bind(t, h, client.SubjectKindUser, bobID, client.Viewer, cl.Id)
	bob := createUserDisabled(t, h, bobID)
	_ = bob
	outsiderID := h.hub.user(t, "who-outsider")
	bind(t, h, client.SubjectKindUser, outsiderID, client.Viewer, other.Id)

	anna := as(t, h, h.hub.session(t, annaID))
	r, err := anna.ListClusterAccessWithResponse(ctx, cl.Id, nil)
	if err != nil || r.JSON200 == nil {
		t.Fatalf("anna reads who reaches her cluster: %v %d %s", err, r.StatusCode(), r.Body)
	}
	lines := map[string]string{}
	var order []string
	for _, e := range r.JSON200.Items {
		var from []string
		for _, f := range e.From {
			s := string(f.Source) + " " + string(f.Role) + " " + string(f.Scope)
			if f.RoleBindingId != nil {
				s += " " + *f.RoleBindingId
			}
			from = append(from, s)
		}
		k := string(e.Subject.Kind) + ":" + e.Subject.Id
		order = append(order, k)
		lines[k] = string(e.Role) + " <- " + strings.Join(from, ", ")
	}
	want := map[string]string{
		"user:" + h.userID:   "admin <- bootstrap admin fleet",
		"group:who-platform": "admin <- group admin fleet " + platform.Id,
		"group:who-oncall":   "operator <- group operator labels " + oncall.Id,
		"user:" + annaID:     "operator <- user operator labels " + annaOp.Id + ", user viewer clusters " + annaView.Id,
	}
	for k, w := range want {
		if lines[k] != w {
			t.Errorf("%s: %q, want %q", k, lines[k], w)
		}
	}
	for k := range lines {
		if _, ok := want[k]; !ok {
			t.Errorf("listed and should not be: %s %s", k, lines[k])
		}
	}
	wantOrder := []string{"group:who-platform", "user:" + h.userID, "group:who-oncall", "user:" + annaID}
	if !slices.Equal(order, wantOrder) {
		t.Errorf("order %v, want %v", order, wantOrder)
	}

	// The labels change and the read with them.
	if got, body := relabel(t, h.c, h, cl.Id, map[string]string{"env": "dev"}); got != http.StatusOK {
		t.Fatalf("relabel: %d %s", got, body)
	}
	r, _ = h.c.ListClusterAccessWithResponse(ctx, cl.Id, nil)
	var now []string
	for _, e := range r.JSON200.Items {
		now = append(now, e.Subject.Id)
	}
	if slices.Contains(now, "who-oncall") || !slices.Contains(now, "who-devs") {
		t.Errorf("after env=prod became env=dev the read lists %v", now)
	}

	// Who may not read the cluster may not read who reaches it.
	outsider := as(t, h, h.hub.session(t, outsiderID))
	if r, _ := outsider.ListClusterAccessWithResponse(ctx, cl.Id, nil); r.StatusCode() != http.StatusForbidden {
		t.Errorf("a viewer of another cluster reads this one's access: %d", r.StatusCode())
	}
	if r, _ := h.c.ListClusterAccessWithResponse(ctx, "cl-none", nil); r.StatusCode() != http.StatusNotFound {
		t.Errorf("the access of no cluster, as the admin: %d", r.StatusCode())
	}
}

// createUserDisabled disables a user through the API, as the admin.
func createUserDisabled(t *testing.T, h *harness, id string) client.User {
	t.Helper()
	ctx := context.Background()
	u, err := h.c.GetUserWithResponse(ctx, id)
	if err != nil || u.JSON200 == nil {
		t.Fatalf("read user %s: %v", id, err)
	}
	r, err := h.c.ReplaceUserWithResponse(ctx, id, &client.ReplaceUserParams{IfMatch: quoted(u.JSON200.Etag)},
		client.UserReplace{DisplayName: u.JSON200.DisplayName, Disabled: true})
	if err != nil || r.JSON200 == nil {
		t.Fatalf("disable user %s: %v %d %s", id, err, r.StatusCode(), r.Body)
	}
	return *r.JSON200
}

// TestATokenTakesNoScopeLabels: what a token allows is fixed when it is made,
// so a token of scope labels is refused, whoever asks.
func TestATokenTakesNoScopeLabels(t *testing.T) {
	h := newHarnessOf(t, stored)
	resp, err := h.c.CreateTokenWithResponse(context.Background(), nil, client.TokenCreate{Description: "by labels", Role: client.Viewer,
		Scope: client.ScopeLabels, ClusterIds: []string{}, ExpiresAt: later(24 * time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode() != http.StatusUnprocessableEntity || !strings.Contains(string(resp.Body), "a token takes no scope labels") {
		t.Errorf("a token of scope labels: %d %s", resp.StatusCode(), resp.Body)
	}
}
