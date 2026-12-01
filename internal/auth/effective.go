package auth

import (
	"context"
	"encoding/json"
	"errors"
	"slices"

	"github.com/minosfleet/minosd/internal/store"
)

// BindingFault says why a stored role binding grants nothing. The zero
// value is a binding that grants.
type BindingFault int

const (
	// BindingGrants is a binding the hub decides requests on.
	BindingGrants BindingFault = iota
	// BindingUnreadable is a binding whose role, scope or clusters this
	// code cannot read: it grants nothing, as anything undecidable.
	BindingUnreadable
	// BindingAdminOnClusters is role admin with a scope other than fleet
	// (clusters or labels). Admin manages access, which is a right on the
	// whole fleet only: such a binding would read as more than it gives, so
	// it is refused when made and grants nothing when found in the store.
	BindingAdminOnClusters
)

// ParseBinding reads a role binding, by the one rule that decides what a
// binding grants. labels is the binding's labels for scope labels, and must
// be empty for any other scope. A fault other than BindingGrants means it
// grants nothing.
func ParseBinding(role, scope string, clusterIDs []string, labels map[string]string) (Grant, BindingFault) {
	g, ok := parseGrant(role, scope, clusterIDs, labels)
	if !ok {
		return Grant{}, BindingUnreadable
	}
	if g.Role == Admin && !g.Fleet {
		return Grant{}, BindingAdminOnClusters
	}
	return g, BindingGrants
}

// Source is where a part of a person's access comes from.
type Source int

const (
	// FromUser is a role binding that names the user.
	FromUser Source = iota + 1
	// FromGroup is a role binding that names one of the user's groups.
	FromGroup
	// FromBootstrap is the hub's configured bootstrap admin.
	FromBootstrap
)

// SourcedGrant is one part of what a user is allowed, with where it comes
// from.
type SourcedGrant struct {
	Grant
	Source Source
	// BindingID is the role binding it comes from, for FromUser and
	// FromGroup.
	BindingID string
	// Group is the group whose binding it is, for FromGroup.
	Group string
}

// BindingsOf returns the role bindings that name one subject (kind "user"
// with a user id, or "group" with a group name). It is how EffectiveGrants
// reads bindings, so that one request reads only the bindings it needs and
// a list of users reads all of them once.
type BindingsOf func(ctx context.Context, kind, id string) ([]store.RoleBinding, error)

// SubjectBindings reads each subject's bindings from the store when asked:
// for one user, one query and one per group.
func SubjectBindings(q store.Queries) BindingsOf {
	return func(ctx context.Context, kind, id string) ([]store.RoleBinding, error) {
		return q.ListRoleBindingsOfSubject(ctx, kind, id)
	}
}

// AllBindings reads every role binding of the store in one query and
// answers each subject from that read: for a list of users, one query
// whatever their number and their groups. The bindings of a subject come in
// the store's order, as ListRoleBindingsOfSubject gives them.
func AllBindings(ctx context.Context, q store.Queries) (BindingsOf, error) {
	all, err := q.ListRoleBindings(ctx)
	if err != nil {
		return nil, err
	}
	by := map[[2]string][]store.RoleBinding{}
	for _, b := range all {
		k := [2]string{b.SubjectKind, b.SubjectID}
		by[k] = append(by[k], b)
	}
	return func(_ context.Context, kind, id string) ([]store.RoleBinding, error) {
		return by[[2]string{kind, id}], nil
	}, nil
}

// ClustersOf returns every cluster of the store, for matching the grants of
// scope labels. It is called at most once per EffectiveGrants, and only when
// a grant has labels.
type ClustersOf func(ctx context.Context) ([]store.Cluster, error)

// StoreClusters reads the clusters from the store once and answers every
// later call from that read: for a list of users, one query.
func StoreClusters(q store.Queries) ClustersOf {
	var read []store.Cluster
	var done bool
	return func(ctx context.Context) ([]store.Cluster, error) {
		if done {
			return read, nil
		}
		all, err := q.ListClusters(ctx)
		if err != nil {
			return nil, err
		}
		read, done = all, true
		return read, nil
	}
}

// MatchLabels sets the clusters each grant of scope labels covers now, from
// the clusters' labels. A cluster whose labels cannot be read is covered by
// no such grant.
func MatchLabels(grants []Grant, clusters []store.Cluster) {
	labels := make([]map[string]string, len(clusters))
	readable := make([]bool, len(clusters))
	for i, c := range clusters {
		labels[i], readable[i] = ClusterLabels(c)
	}
	for i := range grants {
		if grants[i].Labels == nil {
			continue
		}
		grants[i].Matched = []string{}
		for j, c := range clusters {
			// Defence in depth: ClusterLabels gives no labels when it
			// cannot read them, so this check cannot go red alone.
			if readable[j] && LabelsMatch(grants[i].Labels, labels[j]) {
				grants[i].Matched = append(grants[i].Matched, c.ID)
			}
		}
	}
}

// EffectiveGrants is what a user is allowed now, part by part: the role
// bindings that name them, those that name one of groups, and the bootstrap
// grant. A grant of scope labels covers the clusters whose labels match now,
// read through clusters. groups must be the groups the hub believes (GroupsBelieved): the
// caller reads them, so that what is shown of a user and what grants cannot
// differ. A disabled user is allowed nothing. ignored, when not nil, is
// told of every binding that grants nothing.
//
// It is the one rule both for deciding requests and for telling an admin
// what a user holds.
func EffectiveGrants(ctx context.Context, of BindingsOf, clusters ClustersOf, u store.User, groups []string, bootstrap BootstrapAdmin,
	ignored func(b store.RoleBinding, fault BindingFault)) ([]SourcedGrant, error) {
	if u.Disabled {
		return nil, nil
	}
	var out []SourcedGrant
	add := func(bindings []store.RoleBinding, src Source, group string) {
		for _, b := range bindings {
			g, fault := ParseStoredBinding(b)
			if fault != BindingGrants {
				if ignored != nil {
					ignored(b, fault)
				}
				continue
			}
			out = append(out, SourcedGrant{Grant: g, Source: src, BindingID: b.ID, Group: group})
		}
	}
	if bootstrap.Is(u.Issuer, u.Subject) {
		out = append(out, SourcedGrant{Grant: Grant{Role: Admin, Fleet: true}, Source: FromBootstrap})
	}
	own, err := of(ctx, "user", u.ID)
	if err != nil {
		return nil, err
	}
	add(own, FromUser, "")
	for _, group := range groups {
		more, err := of(ctx, "group", group)
		if err != nil {
			return nil, err
		}
		add(more, FromGroup, group)
	}
	if err := matchSourced(ctx, clusters, out); err != nil {
		return nil, err
	}
	return out, nil
}

// matchSourced matches the grants of scope labels among sourced, reading the
// clusters only when one has labels.
func matchSourced(ctx context.Context, clusters ClustersOf, sourced []SourcedGrant) error {
	grants := make([]Grant, len(sourced))
	for i, g := range sourced {
		grants[i] = g.Grant
	}
	if !slices.ContainsFunc(grants, func(g Grant) bool { return g.Labels != nil }) {
		return nil
	}
	if clusters == nil {
		return errors.New("auth: a grant of scope labels and no way to read the clusters")
	}
	all, err := clusters(ctx)
	if err != nil {
		return err
	}
	MatchLabels(grants, all)
	for i := range sourced {
		sourced[i].Grant = grants[i]
	}
	return nil
}

// ParseStoredBinding is ParseBinding on a binding as the store keeps it,
// its clusters and labels as JSON.
func ParseStoredBinding(b store.RoleBinding) (Grant, BindingFault) {
	r := ReadStoredBinding(b)
	return r.Grant, r.Fault
}

// BindingPart names the part of a stored role binding that makes it
// unreadable, by the name of the API field that holds it.
type BindingPart string

const (
	// PartClusterIDs: the list of clusters is not a JSON list.
	PartClusterIDs BindingPart = "clusterIds"
	// PartClusterLabels: the labels are not a JSON object of strings, or
	// they are set on a scope other than labels.
	PartClusterLabels BindingPart = "clusterLabels"
	// PartRole: the role is not one this code knows.
	PartRole BindingPart = "role"
	// PartScope: the scope is not one this code knows, or it does not fit
	// the binding's clusters or labels.
	PartScope BindingPart = "scope"
)

// Why says, in words for a log line or an answer, what is wrong with the
// part. It names the part only, never what the part holds.
func (p BindingPart) Why() string {
	switch p {
	case PartClusterIDs:
		return "its clusterIds column is not a JSON list of cluster ids"
	case PartClusterLabels:
		return "its clusterLabels column is not a JSON object of label values, or is set on a scope other than labels"
	case PartRole:
		return "its role is not one this hub knows"
	default:
		return "its scope is not one this hub knows, or does not fit its clusterIds or clusterLabels"
	}
}

// UnreadableRemedy says, in words for a log line or an answer, what the
// owner of the hub does about a binding that cannot be read. newer is
// StoredRead.Newer: such a binding may be a good grant of a newer hub
// version, and is deleted only when no newer hub uses the database.
func UnreadableRemedy(newer bool) string {
	if newer {
		return "its role or scope is not one this hub knows, so it may have been written by a newer hub version on the same database: delete it (DELETE of the role binding by its id) only if no newer hub uses this database, otherwise upgrade this hub"
	}
	return "remove it (DELETE of the role binding by its id)"
}

// StoredRead is a stored role binding as ReadStoredBinding reads it.
type StoredRead struct {
	Grant Grant
	Fault BindingFault
	// Part is, for Fault BindingUnreadable, the part that cannot be read;
	// empty for any other fault.
	Part BindingPart
	// ClusterIDs and Labels are the binding's JSON columns as read, when
	// neither is the Part; nil otherwise.
	ClusterIDs []string
	Labels     map[string]string
	// Newer says that the binding's role or scope is not one this hub
	// knows, whatever Part names first: a newer hub version on the same
	// database (or one before a rollback) may have written it, since the
	// API's enums are open. Decided from the row, not from Part.
	Newer bool
}

// knownScopes are the scopes this hub knows.
var knownScopes = []string{"fleet", "clusters", "labels"}

// ReadStoredBinding is ParseStoredBinding that also says, for a binding
// that is BindingUnreadable, which part of it could not be read, and gives
// the columns it read, so that a caller that shows the binding reads them
// once and by the same rule.
func ReadStoredBinding(b store.RoleBinding) StoredRead {
	newer := ParseRole(b.Role) == NoRole || !slices.Contains(knownScopes, b.Scope)
	var clusterIDs []string
	if json.Unmarshal([]byte(b.ClusterIds), &clusterIDs) != nil {
		return StoredRead{Fault: BindingUnreadable, Part: PartClusterIDs, Newer: newer}
	}
	labels, ok := StoredBindingLabels(b)
	if !ok {
		return StoredRead{Fault: BindingUnreadable, Part: PartClusterLabels, Newer: newer}
	}
	r := StoredRead{ClusterIDs: clusterIDs, Labels: labels, Newer: newer}
	r.Grant, r.Fault = ParseBinding(b.Role, b.Scope, clusterIDs, labels)
	switch {
	case r.Fault != BindingUnreadable:
	case ParseRole(b.Role) == NoRole:
		r.Grant, r.Part = Grant{}, PartRole
	default:
		r.Grant, r.Part = Grant{}, PartScope
	}
	return r
}

// StoredBindingLabels reads the labels of a stored binding: none when the
// column is empty. ok is false when they cannot be read, and when the column
// is written for a scope other than labels: the hub writes it only for scope
// labels, so anything there on another scope (even "{}", which holds no
// label) is a row this code does not understand, and it grants nothing.
func StoredBindingLabels(b store.RoleBinding) (labels map[string]string, ok bool) {
	if b.ClusterLabels == "" {
		return nil, true
	}
	if b.Scope != "labels" {
		return nil, false
	}
	return decodeLabels(b.ClusterLabels)
}
