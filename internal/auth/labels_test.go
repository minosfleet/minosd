package auth

import (
	"context"
	"database/sql"
	"errors"
	"reflect"
	"slices"
	"testing"

	"github.com/minosfleet/minosd/internal/store"
)

func cluster(id, labels string) store.Cluster {
	return store.Cluster{ID: id, Labels: sql.NullString{String: labels, Valid: labels != ""}}
}

// TestALabelGrantCoversWhatMatchesNow: a grant of scope labels covers the
// clusters that hold every label it names with exactly its value, as they
// were read for this request; one that was never matched covers nothing.
func TestALabelGrantCoversWhatMatchesNow(t *testing.T) {
	g, fault := ParseBinding("operator", "labels", nil, map[string]string{"env": "prod", "team": "pay"})
	if fault != BindingGrants {
		t.Fatalf("operator by labels: fault %d", fault)
	}
	if g.on("cl-a") != NoRole {
		t.Error("a grant of labels that was never matched covers a cluster")
	}
	clusters := []store.Cluster{
		cluster("cl-a", `{"env":"prod","team":"pay"}`),
		cluster("cl-b", `{"env":"prod"}`),                          // a key missing
		cluster("cl-c", `{"env":"prod","team":"payments"}`),        // another value
		cluster("cl-d", `{"env":"prod","team":"pay","zone":"eu"}`), // more labels
		cluster("cl-e", ``),                                        // none
		cluster("cl-f", `not json`),                                // unreadable
		// Valid JSON of the wrong shape: Go's decoder fills env and team
		// before it fails on zone, so only the check of the error keeps
		// this cluster out of the grant.
		cluster("cl-g", `{"env":"prod","team":"pay","zone":1}`),
	}
	grants := []Grant{g}
	MatchLabels(grants, clusters)
	if want := []string{"cl-a", "cl-d"}; !slices.Equal(grants[0].Matched, want) {
		t.Errorf("matched %v, want %v", grants[0].Matched, want)
	}
	p := &Principal{Grants: grants}
	for id, want := range map[string]Role{"cl-a": Operator, "cl-b": NoRole, "cl-c": NoRole, "cl-d": Operator, "cl-e": NoRole, "cl-f": NoRole, "cl-g": NoRole} {
		if got := p.RoleOn(id); got != want {
			t.Errorf("role on %s: %s, want %s", id, got, want)
		}
	}
	if p.FleetRole() != NoRole {
		t.Error("a grant of labels counts for the fleet")
	}

	// The labels change, the next read follows them.
	clusters[1] = cluster("cl-b", `{"env":"prod","team":"pay"}`)
	clusters[0] = cluster("cl-a", `{"env":"dev","team":"pay"}`)
	grants = []Grant{g}
	MatchLabels(grants, clusters)
	if want := []string{"cl-b", "cl-d"}; !slices.Equal(grants[0].Matched, want) {
		t.Errorf("after the change matched %v, want %v", grants[0].Matched, want)
	}

	if LabelsMatch(nil, map[string]string{"env": "prod"}) {
		t.Error("an empty selector matches")
	}
	if !LabelsMatch(map[string]string{"env": ""}, map[string]string{"env": ""}) || LabelsMatch(map[string]string{"env": ""}, nil) {
		t.Error("an empty value is a value that must be there")
	}
}

// TestLabelGrantsAreReadStrictly: admin is never granted by labels; labels
// need at least one label, at most MaxGrantLabels, no clusters; any other
// scope takes no labels; a token never has scope labels.
func TestLabelGrantsAreReadStrictly(t *testing.T) {
	one := map[string]string{"env": "prod"}
	many := map[string]string{}
	for _, k := range []string{"a", "b", "c", "d", "e", "f", "g", "h", "i", "j", "k", "l", "m", "n", "o", "p", "q"} {
		many[k] = "v"
	}
	for name, c := range map[string]struct {
		role, scope string
		ids         []string
		labels      map[string]string
		want        BindingFault
	}{
		"viewer by labels":        {"viewer", "labels", nil, one, BindingGrants},
		"admin by labels":         {"admin", "labels", nil, one, BindingAdminOnClusters},
		"labels without labels":   {"viewer", "labels", nil, nil, BindingUnreadable},
		"labels with clusters":    {"viewer", "labels", []string{"cl-a"}, one, BindingUnreadable},
		"too many labels":         {"viewer", "labels", nil, many, BindingUnreadable},
		"fleet with labels":       {"viewer", "fleet", nil, one, BindingUnreadable},
		"clusters with labels":    {"viewer", "clusters", []string{"cl-a"}, one, BindingUnreadable},
		"fleet, as before":        {"viewer", "fleet", nil, nil, BindingGrants},
		"clusters, as before":     {"operator", "clusters", []string{"cl-a"}, nil, BindingGrants},
		"admin on the fleet":      {"admin", "fleet", nil, nil, BindingGrants},
		"admin on clusters still": {"admin", "clusters", []string{"cl-a"}, nil, BindingAdminOnClusters},
	} {
		if _, got := ParseBinding(c.role, c.scope, c.ids, c.labels); got != c.want {
			t.Errorf("%s: fault %d, want %d", name, got, c.want)
		}
	}
	if _, ok := ParseGrant("viewer", "labels", nil); ok {
		t.Error("a token's grant of scope labels is read")
	}
	if _, fault := ParseStoredBinding(store.RoleBinding{Role: "viewer", Scope: "labels", ClusterIds: "[]", ClusterLabels: "{"}); fault != BindingUnreadable {
		t.Errorf("unreadable stored labels: fault %d", fault)
	}
	if _, fault := ParseStoredBinding(store.RoleBinding{Role: "viewer", Scope: "fleet", ClusterIds: "[]", ClusterLabels: `{"env":"prod"}`}); fault != BindingUnreadable {
		t.Errorf("a stored fleet binding with labels: fault %d", fault)
	}
}

// TestATokenNarrowsALabelGrant: a token allows what both it and its creator
// allow now; a creator's grant of labels gives the token what it matched for
// this request, and a token never covers a grant of labels when it is made.
func TestATokenNarrowsALabelGrant(t *testing.T) {
	byLabels := Grant{Role: Operator, Labels: map[string]string{"env": "prod"}, Matched: []string{"cl-a", "cl-b"}}
	fleetToken := Grant{Role: Viewer, Fleet: true}
	got := narrowed(fleetToken, []Grant{byLabels})
	p := &Principal{Grants: got}
	if p.RoleOn("cl-a") != Viewer || p.RoleOn("cl-c") != NoRole || p.FleetRole() != NoRole {
		t.Errorf("a fleet token over a grant of labels: %+v", got)
	}
	listToken := Grant{Role: Operator, Clusters: []string{"cl-b", "cl-c"}}
	got = narrowed(listToken, []Grant{byLabels})
	p = &Principal{Grants: got}
	if p.RoleOn("cl-b") != Operator || p.RoleOn("cl-a") != NoRole || p.RoleOn("cl-c") != NoRole {
		t.Errorf("a token of clusters over a grant of labels: %+v", got)
	}
	// None of the token's clusters match now: the token allows nothing.
	if got := narrowed(Grant{Role: Viewer, Clusters: []string{"cl-z"}}, []Grant{byLabels}); len(got) != 0 {
		t.Errorf("a token of a cluster the labels do not match: %+v", got)
	}
	creator := &Principal{Grants: []Grant{byLabels}}
	if creator.Covers(Grant{Role: Viewer, Labels: map[string]string{"env": "prod"}}) {
		t.Error("a grant of labels is covered")
	}
	if !creator.Covers(Grant{Role: Operator, Clusters: []string{"cl-a"}}) || creator.Covers(Grant{Role: Operator, Clusters: []string{"cl-c"}}) {
		t.Error("what a creator by labels covers for a token of clusters")
	}
}

// TestPartlyReadableLabelsAreUnreadable: labels that are JSON of another
// shape than an object of strings are not read at all, never in part: a
// part read would put the cluster under a grant its labels do not give.
func TestPartlyReadableLabelsAreUnreadable(t *testing.T) {
	for _, text := range []string{`{"env":"prod","zone":1}`, `["env","prod"]`, `"env=prod"`, `{"env":{"v":"prod"}}`,
		`{"env":null}`, `{"env":"prod","env":"dev"}`, `{"env":"prod"} {}`, `null`} {
		if l, ok := ClusterLabels(cluster("cl-a", text)); ok || l != nil {
			t.Errorf("cluster labels %s: read as %v, %v", text, l, ok)
		}
	}
	// A null value would read as an empty one, which a grant may ask for.
	g := []Grant{{Role: Viewer, Labels: map[string]string{"env": ""}}}
	MatchLabels(g, []store.Cluster{cluster("cl-null", `{"env":null}`), cluster("cl-empty", `{"env":""}`)})
	if !slices.Equal(g[0].Matched, []string{"cl-empty"}) {
		t.Errorf("a grant of env=\"\" matched %v, want [cl-empty]", g[0].Matched)
	}
	if l, ok := ClusterLabels(cluster("cl-a", `{"env":"prod","team":""}`)); !ok || len(l) != 2 || l["team"] != "" {
		t.Errorf("good labels read as %v, %v", l, ok)
	}
}

// TestStoredBindingLabelsOnlyOnScopeLabels: the hub writes a binding's labels
// only for scope labels. Anything in the column on another scope, "{}"
// included, makes the binding unreadable: it grants nothing, never the
// fleet or its clusters. On scope labels the column must be an object of
// 1 to 16 strings.
func TestStoredBindingLabelsOnlyOnScopeLabels(t *testing.T) {
	for _, c := range []struct {
		scope, ids, labels string
		want               BindingFault
	}{
		{"fleet", "[]", ``, BindingGrants},
		{"fleet", "[]", `{}`, BindingUnreadable},
		{"fleet", "[]", `null`, BindingUnreadable},
		{"fleet", "[]", `[]`, BindingUnreadable},
		{"fleet", "[]", `{"env":"prod"}`, BindingUnreadable},
		{"clusters", `["cl-a"]`, ``, BindingGrants},
		{"clusters", `["cl-a"]`, `{}`, BindingUnreadable},
		{"labels", "[]", `{"env":"prod"}`, BindingGrants},
		{"labels", "[]", `{}`, BindingUnreadable},
		{"labels", "[]", `null`, BindingUnreadable},
		{"labels", "[]", `["env"]`, BindingUnreadable},
		{"labels", "[]", `{"env":"prod","zone":1}`, BindingUnreadable},
		{"labels", "[]", ``, BindingUnreadable},
		{"labels", "[]", `{"env":null}`, BindingUnreadable},
		{"labels", "[]", `{"env":"prod","env":"dev"}`, BindingUnreadable},
		{"labels", "[]", `{"env":""}`, BindingGrants},
	} {
		g, fault := ParseStoredBinding(store.RoleBinding{Role: "viewer", Scope: c.scope, ClusterIds: c.ids, ClusterLabels: c.labels})
		if fault != c.want {
			t.Errorf("scope %s, labels %q: fault %d (grant %+v), want %d", c.scope, c.labels, fault, g, c.want)
		}
	}

	// Through the rule that decides requests: a fleet binding with "{}"
	// gives nothing, and says so.
	of := func(_ context.Context, kind, id string) ([]store.RoleBinding, error) {
		if kind != "user" {
			return nil, nil
		}
		return []store.RoleBinding{{ID: "rb-1", SubjectKind: "user", SubjectID: id, Role: "operator", Scope: "fleet", ClusterIds: "[]", ClusterLabels: `{}`}}, nil
	}
	var ignored []string
	got, err := EffectiveGrants(context.Background(), of, nil, store.User{ID: "us-1"}, nil, BootstrapAdmin{}, func(b store.RoleBinding, f BindingFault) {
		ignored = append(ignored, b.ID)
	})
	if err != nil || len(got) != 0 || !slices.Equal(ignored, []string{"rb-1"}) {
		t.Errorf("a fleet binding with {}: grants %+v, ignored %v, err %v", got, ignored, err)
	}
}

// TestAStoreFailureWhileMatchingGrantsNothing: when the clusters cannot be
// read for a grant of scope labels, EffectiveGrants fails as a whole; it
// never returns the other grants without the labelled one, nor a labelled
// one matched against nothing as if that were the answer.
func TestAStoreFailureWhileMatchingGrantsNothing(t *testing.T) {
	broken := errors.New("store: the clusters cannot be read")
	of := func(_ context.Context, kind, id string) ([]store.RoleBinding, error) {
		if kind != "user" {
			return nil, nil
		}
		return []store.RoleBinding{
			{ID: "rb-fleet", Role: "viewer", Scope: "fleet", ClusterIds: "[]"},
			{ID: "rb-labels", Role: "operator", Scope: "labels", ClusterIds: "[]", ClusterLabels: `{"env":"prod"}`},
		}, nil
	}
	reads := 0
	clusters := func(context.Context) ([]store.Cluster, error) { reads++; return nil, broken }
	got, err := EffectiveGrants(context.Background(), of, clusters, store.User{ID: "us-1"}, nil, BootstrapAdmin{}, nil)
	if !errors.Is(err, broken) || got != nil || reads != 1 {
		t.Errorf("a failed read of the clusters: grants %+v, err %v, %d reads", got, err, reads)
	}
	// No way to read the clusters at all is a failure too.
	if got, err := EffectiveGrants(context.Background(), of, nil, store.User{ID: "us-1"}, nil, BootstrapAdmin{}, nil); err == nil || got != nil {
		t.Errorf("no reader of the clusters: grants %+v, err %v", got, err)
	}
}

// TestReadStoredBindingNamesThePart: a binding that cannot be read is said to
// be so by the part that cannot be read, the API field that holds it, and the
// part is the same fault ParseStoredBinding gives. Whether a newer hub may
// have written it is decided from its role and scope, whatever part is named
// first.
func TestReadStoredBindingNamesThePart(t *testing.T) {
	for _, c := range []struct {
		role, scope, ids, labels string
		part                     BindingPart
		newer                    bool
	}{
		{"viewer", "clusters", `not json`, ``, PartClusterIDs, false},
		{"viewer", "labels", `[]`, `{"env":"prod","env":"prod"}`, PartClusterLabels, false},
		{"viewer", "fleet", `[]`, `{"env":"prod"}`, PartClusterLabels, false},
		{"viewer", "clusters", `["cl-a"]`, `{}`, PartClusterLabels, false},
		{"owner", "fleet", `[]`, ``, PartRole, true},
		{"viewer", "galaxy", `[]`, ``, PartScope, true},
		{"viewer", "fleet", `["cl-a"]`, ``, PartScope, false},
		{"viewer", "labels", `[]`, ``, PartScope, false},
		// A scope this hub does not know that selects by labels, as a
		// newer hub may write: the labels are named first, the care stays.
		{"viewer", "selector", `[]`, `{"env":"prod"}`, PartClusterLabels, true},
		// A role this hub does not know with a damaged list of clusters.
		{"owner", "clusters", `[`, ``, PartClusterIDs, true},
		{"viewer", "fleet", `[]`, ``, "", false},
		{"admin", "clusters", `["cl-a"]`, ``, "", false},
	} {
		b := store.RoleBinding{Role: c.role, Scope: c.scope, ClusterIds: c.ids, ClusterLabels: c.labels}
		r := ReadStoredBinding(b)
		g, fault, part := r.Grant, r.Fault, r.Part
		if part != c.part || r.Newer != c.newer {
			t.Errorf("%+v: part %q, newer %v", c, part, r.Newer)
		}
		pg, pfault := ParseStoredBinding(b)
		if fault != pfault || (part != "") != (fault == BindingUnreadable) || !reflect.DeepEqual(g, pg) {
			t.Errorf("%+v: read %v %v %q, parse %v %v", c, g, fault, part, pg, pfault)
		}
	}
}
