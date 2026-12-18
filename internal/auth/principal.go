// Package auth is sign-in and permissions of the hub: who a request comes
// from, and what they may do.
//
// A person signs in with OpenID Connect at the owner's identity provider; the
// hub does the whole exchange and gives the browser one opaque session
// cookie, never a token. minosctl and other programs present a token the hub
// issued. Both are random values of 256 bits that the hub keeps only as
// hashes.
//
// Nobody has access by default. A role (viewer, operator, admin) is granted
// by a role binding to a user or to a group of the identity provider, for
// every cluster or for some. A token carries a grant of its own and never
// allows more than its creator is allowed at the moment it is used.
//
// Whatever cannot be decided is refused: an unknown operation, a role or a
// scope this code does not know, a credential it cannot check.
package auth

import (
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/minosfleet/minosd/internal/store"
)

// Role is what a grant allows. Each role includes the ones before it.
type Role int

const (
	// NoRole allows nothing.
	NoRole Role = iota
	// Viewer reads.
	Viewer
	// Operator also changes clusters: attaches, detaches and refreshes
	// them, writes their intent and asks for applies, agent updates and
	// upgrades.
	Operator
	// Admin also manages access.
	Admin
)

// ParseRole reads a role as the API names it. An unknown name is no role.
func ParseRole(s string) Role {
	switch s {
	case "viewer":
		return Viewer
	case "operator":
		return Operator
	case "admin":
		return Admin
	}
	return NoRole
}

func (r Role) String() string {
	switch r {
	case Viewer:
		return "viewer"
	case Operator:
		return "operator"
	case Admin:
		return "admin"
	}
	return "none"
}

// Grant is a role on every cluster (Fleet), on the listed ones (Clusters),
// or on those whose labels match (Labels).
type Grant struct {
	Role     Role
	Fleet    bool
	Clusters []string

	// Labels, when not nil, is a grant of scope labels: it covers the
	// clusters whose labels hold every key with exactly its value. Which
	// clusters those are is decided when the grant is read for one request
	// (MatchLabels sets Matched), never kept longer: a cluster that gains
	// the labels is covered at the next request, one that loses them is
	// not.
	Labels map[string]string

	// Matched is the clusters Labels matched when the grant was read, in
	// the order of the store. A grant of scope labels whose clusters were
	// not matched covers nothing.
	Matched []string
}

// MaxGrantLabels is the most labels a grant of scope labels may name.
const MaxGrantLabels = 16

// ParseGrant reads the grant of a token as the store keeps it. ok is false
// for a role or a scope this code does not know, and for a scope that does
// not fit its list of clusters: such a grant allows nothing. A token never
// has scope labels: what it allows is fixed when it is made. That is the
// rule of parseGrant itself (scope labels needs at least one label, and a
// token has none to give), the first place that refuses it, both when a
// token is made and at each use.
func ParseGrant(role, scope string, clusterIDs []string) (g Grant, ok bool) {
	return parseGrant(role, scope, clusterIDs, nil)
}

// parseGrant reads a grant of any scope; labels is read only for scope
// labels and must be empty for any other.
func parseGrant(role, scope string, clusterIDs []string, labels map[string]string) (g Grant, ok bool) {
	g.Role = ParseRole(role)
	if g.Role == NoRole {
		return Grant{}, false
	}
	if scope != "labels" && len(labels) != 0 {
		return Grant{}, false
	}
	switch scope {
	case "fleet":
		if len(clusterIDs) != 0 {
			return Grant{}, false
		}
		g.Fleet = true
	case "clusters":
		if len(clusterIDs) == 0 {
			return Grant{}, false
		}
		g.Clusters = slices.Clone(clusterIDs)
	case "labels":
		if len(clusterIDs) != 0 || len(labels) == 0 || len(labels) > MaxGrantLabels {
			return Grant{}, false
		}
		g.Labels = maps.Clone(labels)
	default:
		return Grant{}, false
	}
	return g, true
}

// LabelsMatch reports whether a cluster's labels hold every label of a
// grant of scope labels, each with exactly its value. An empty selector
// matches nothing.
func LabelsMatch(selector, labels map[string]string) bool {
	if len(selector) == 0 {
		return false
	}
	for k, v := range selector {
		got, ok := labels[k]
		if !ok || got != v {
			return false
		}
	}
	return true
}

// ClusterLabels reads the labels of a cluster as the store keeps them. ok is
// false when they cannot be read: such a cluster is matched by no grant of
// scope labels.
func ClusterLabels(c store.Cluster) (labels map[string]string, ok bool) {
	if !c.Labels.Valid || c.Labels.String == "" {
		return nil, true
	}
	return decodeLabels(c.Labels.String)
}

// decodeLabels reads a JSON object whose every value is a string, as the
// hub writes labels. Anything else is not read at all, never in part: a
// value of another type, null included (encoding/json would read it as an
// empty string, which a grant may ask for), a key given twice (it would
// read the last), or text after the object.
func decodeLabels(text string) (map[string]string, bool) {
	dec := json.NewDecoder(strings.NewReader(text))
	if t, err := dec.Token(); err != nil || t != json.Delim('{') {
		return nil, false
	}
	labels := map[string]string{}
	for dec.More() {
		k, err := dec.Token()
		if err != nil {
			return nil, false
		}
		v, err := dec.Token()
		if err != nil {
			return nil, false
		}
		key, kok := k.(string)
		value, vok := v.(string)
		if _, twice := labels[key]; !kok || !vok || twice {
			return nil, false
		}
		labels[key] = value
	}
	if t, err := dec.Token(); err != nil || t != json.Delim('}') {
		return nil, false
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, false
	}
	return labels, true
}

// members returns the clusters a grant that is not of the fleet covers.
func (g Grant) members() []string {
	if g.Labels != nil {
		return g.Matched
	}
	return g.Clusters
}

// on returns the role the grant gives on one cluster.
func (g Grant) on(clusterID string) Role {
	if g.Fleet || slices.Contains(g.members(), clusterID) {
		return g.Role
	}
	return NoRole
}

// Covered returns the clusters a grant covers, when it is not of the fleet:
// those it lists, or those its labels matched for this request.
func (g Grant) Covered() []string { return slices.Clone(g.members()) }

// intersect returns what both grants allow; ok is false when that is nothing.
func intersect(a, b Grant) (Grant, bool) {
	out := Grant{Role: min(a.Role, b.Role)}
	if out.Role == NoRole {
		return Grant{}, false
	}
	switch {
	case a.Fleet && b.Fleet:
		out.Fleet = true
	case a.Fleet:
		out.Clusters, out.Labels, out.Matched = slices.Clone(b.Clusters), maps.Clone(b.Labels), slices.Clone(b.Matched)
	case b.Fleet:
		out.Clusters, out.Labels, out.Matched = slices.Clone(a.Clusters), maps.Clone(a.Labels), slices.Clone(a.Matched)
	default:
		// Neither covers the fleet: the clusters both cover now, as a
		// list, whatever either was made of.
		for _, id := range a.members() {
			if slices.Contains(b.members(), id) && !slices.Contains(out.Clusters, id) {
				out.Clusters = append(out.Clusters, id)
			}
		}
		if len(out.Clusters) == 0 {
			return Grant{}, false
		}
	}
	return out, true
}

// The kinds of principal.
const (
	KindUser  = "user"
	KindToken = "token"
)

// Principal is who a request comes from, as the hub established it for this
// one request.
type Principal struct {
	// Kind is KindUser for a browser session and KindToken for a hub-issued
	// token.
	Kind string

	// UserID is the user, or the user who created the token.
	UserID string

	// TokenID is the token, when Kind is KindToken.
	TokenID string

	// SessionID is the session, when Kind is KindUser.
	SessionID string

	// sessionHash is the hash under which the session is kept, by which
	// it is found again. It is not the cookie and cannot be used as one.
	sessionHash string

	// Grants is what the principal is allowed. For a token it is what both
	// the token and its creator are allowed.
	Grants []Grant

	// Expires is when the credential stops working by itself.
	Expires time.Time

	// Person is who the user of a session is, as the store had it when
	// the credential was checked; nil for a token. Nothing decides on it:
	// it is what the caller is told when they ask who they are.
	Person *Person

	// TokenDescription is the description of the token, when Kind is
	// KindToken.
	TokenDescription string

	// Login is true for a token of the kind login, which the hub issued at
	// the end of `minosctl login`: it stands for the person, as a session
	// does.
	Login bool

	// Limit is what a token may do beyond its role and scope: "" all its
	// role allows, store.TokenLimitDescription only the operations of
	// descriptionOps.
	Limit string
}

// IsPerson reports whether the principal is a person who signed in: a
// browser session, or the token of a `minosctl login`. What only a person
// may do (create a token) asks this, never a token of the kind api.
func (p *Principal) IsPerson() bool {
	return p != nil && (p.Kind == KindUser || p.Kind == KindToken && p.Login)
}

// Person is a signed-in person as their identity provider described them at
// their last sign-in. Empty strings are values the provider did not give.
type Person struct {
	Issuer      string
	Subject     string
	DisplayName string
	Email       string

	// Groups are the groups of the last sign-in that the hub still takes
	// into account, whether or not a role binding names one: none once
	// that sign-in is older than the hub believes groups.
	Groups []string

	// GroupsClaim is the state of the groups claim at the last sign-in
	// (GroupsPresent, GroupsAbsent, GroupsDistributed, GroupsMalformed);
	// empty when the hub has no record of it. GroupsDropped counts the
	// values of a present claim that were left out.
	GroupsClaim   string
	GroupsDropped int

	// groupsReadAt is when the groups were read from the provider.
	groupsReadAt sql.NullInt64
}

// ActorID is the id an audit entry names: the token for a token, the user
// for a session.
func (p *Principal) ActorID() string {
	if p.Kind == KindToken {
		return p.TokenID
	}
	return p.UserID
}

// Caller identifies the principal for what is kept per caller, such as
// Idempotency-Key records.
func (p *Principal) Caller() string { return p.Kind + ":" + p.ActorID() }

// RoleOn returns the highest role the principal has on a cluster.
func (p *Principal) RoleOn(clusterID string) Role {
	role := NoRole
	if p == nil {
		return role
	}
	for _, g := range p.Grants {
		role = max(role, g.on(clusterID))
	}
	return role
}

// FleetRole returns the highest role the principal has on every cluster,
// also those attached later.
func (p *Principal) FleetRole() Role {
	role := NoRole
	if p == nil {
		return role
	}
	for _, g := range p.Grants {
		if g.Fleet {
			role = max(role, g.Role)
		}
	}
	return role
}

// AnyRole returns the highest role the principal has anywhere.
func (p *Principal) AnyRole() Role {
	role := NoRole
	if p == nil {
		return role
	}
	for _, g := range p.Grants {
		role = max(role, g.Role)
	}
	return role
}

// Covers reports whether the principal is allowed everything the grant g
// allows: what a token asks for must be covered by who creates it.
func (p *Principal) Covers(g Grant) bool {
	if p == nil || g.Role == NoRole {
		return false
	}
	if g.Fleet {
		return p.FleetRole() >= g.Role
	}
	// What a token asks for is fixed when it is made: a grant of labels,
	// whose clusters change with them, is never covered.
	if g.Labels != nil || len(g.Clusters) == 0 {
		return false
	}
	for _, id := range g.Clusters {
		if p.RoleOn(id) < g.Role {
			return false
		}
	}
	return true
}

// slot carries the principal of one request from the authenticator, which
// runs deep inside the request validator, to everything else that handles
// the request.
type slot struct{ p *Principal }

type slotKey struct{}

// WithSlot returns a context that can carry the principal of a request.
func WithSlot(ctx context.Context) context.Context {
	return context.WithValue(ctx, slotKey{}, &slot{})
}

// setPrincipal records the principal of the request; false when the context
// cannot carry one.
func setPrincipal(ctx context.Context, p *Principal) bool {
	s, ok := ctx.Value(slotKey{}).(*slot)
	if !ok {
		return false
	}
	s.p = p
	return true
}

// From returns the principal of the request, or nil when none was
// established. Code that decides on it must treat nil as "no access".
func From(ctx context.Context) *Principal {
	s, ok := ctx.Value(slotKey{}).(*slot)
	if !ok {
		return nil
	}
	return s.p
}

// WithPrincipal returns a context that carries p. It is for code that acts
// for a principal outside an HTTP request, and for tests.
func WithPrincipal(ctx context.Context, p *Principal) context.Context {
	return context.WithValue(ctx, slotKey{}, &slot{p: p})
}
