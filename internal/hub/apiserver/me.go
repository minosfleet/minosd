package apiserver

import (
	"cmp"
	"context"
	"errors"
	"math"
	"slices"
	"strings"

	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/auth"
)

// GetMe tells the caller who they are and what they may do, from the
// principal the authenticator established for this request. It reads
// nothing from the store: what it shows is what the credential check read,
// so that a fault of the store is the credential check's 503 and the answer
// is exactly what decides this request.
//
// It never carries a credential: not the session's id or value, not the
// token's value, nothing the identity provider sent at sign-in.
func (s *Server) GetMe(ctx context.Context, _ server.GetMeRequestObject) (server.GetMeResponseObject, error) {
	p := auth.From(ctx)
	if p == nil {
		// The permission table lets no call through without a principal;
		// this is the handler's own refusal, should that ever change.
		return nil, errors.New("apiserver: who am I without a principal")
	}
	out := server.Caller{UserId: p.UserID, Grants: grantsView(p.Grants), ExpiresAt: p.Expires.UTC()}
	switch p.Kind {
	case auth.KindUser:
		if p.Person == nil {
			return nil, errors.New("apiserver: a session principal without its person")
		}
		groups := slices.Clone(p.Person.Groups)
		slices.Sort(groups)
		out.Kind = server.CallerKindUser
		out.Person = &server.CallerPerson{Issuer: p.Person.Issuer, Subject: p.Person.Subject,
			DisplayName: nonEmpty(p.Person.DisplayName), Email: nonEmpty(p.Person.Email), Groups: nonNil(slices.Compact(groups))}
		if p.Person.GroupsClaim != "" {
			state, left := server.GroupsClaimState(p.Person.GroupsClaim), int32(min(p.Person.GroupsDropped, math.MaxInt32))
			out.Person.GroupsClaim, out.Person.GroupsLeftOut = &state, &left
		}
	case auth.KindToken:
		out.Kind = server.CallerKindToken
		out.Issued = &server.CallerIssued{Id: p.TokenID, Description: p.TokenDescription}
	default:
		return nil, errors.New("apiserver: a principal of a kind this hub does not know")
	}
	return server.GetMe200JSONResponse(out), nil
}

// grantsView lists grants for the caller: highest role first, the whole
// fleet before lists of clusters. A grant that another one already covers
// (a role at least as high, on every cluster it names) is left out, and so
// is a second copy of one; grants of one role on clusters are one grant on
// all of them. The list says what the caller may do, not where each part
// of it comes from (the role bindings say that).
func grantsView(all []auth.Grant) []server.Grant {
	// A grant of scope labels is what it covers now: the clusters its
	// labels matched for this request, and nothing when they matched none.
	var grants []auth.Grant
	for _, g := range all {
		if g.Labels != nil {
			if g = (auth.Grant{Role: g.Role, Clusters: g.Covered()}); len(g.Clusters) == 0 {
				continue
			}
		}
		grants = append(grants, g)
	}
	// Several bindings of one role to clusters are one grant of that role
	// on all of them: the caller reads what they may do, once.
	var merged []auth.Grant
	at := map[auth.Role]int{}
	for _, g := range grants {
		i, seen := at[g.Role]
		switch {
		case g.Fleet:
			merged = append(merged, g)
		case !seen:
			at[g.Role] = len(merged)
			merged = append(merged, auth.Grant{Role: g.Role, Clusters: slices.Clone(g.Clusters)})
		default:
			merged[i].Clusters = append(merged[i].Clusters, g.Clusters...)
		}
	}
	grants = merged
	var kept []auth.Grant
	for i, g := range grants {
		covered := false
		for j, o := range grants {
			if i == j || !covers(o, g) {
				continue
			}
			// Of two grants that cover each other, the first is kept.
			if !covers(g, o) || j < i {
				covered = true
				break
			}
		}
		if !covered {
			kept = append(kept, g)
		}
	}
	out := make([]server.Grant, 0, len(kept))
	for _, g := range kept {
		v := server.Grant{Role: server.Role(g.Role.String()), Scope: server.ScopeFleet, ClusterIds: []string{}}
		if !g.Fleet {
			ids := slices.Clone(g.Clusters)
			slices.Sort(ids)
			v.Scope, v.ClusterIds = server.ScopeClusters, slices.Compact(ids)
		}
		out = append(out, v)
	}
	rank := map[server.Role]int{server.Admin: 0, server.Operator: 1, server.Viewer: 2}
	key := func(g server.Grant) string {
		if g.Scope == server.ScopeFleet {
			return "0"
		}
		return "1" + strings.Join(g.ClusterIds, "\x00")
	}
	slices.SortFunc(out, func(a, b server.Grant) int {
		return cmp.Or(cmp.Compare(rank[a.Role], rank[b.Role]), cmp.Compare(key(a), key(b)))
	})
	return out
}

// covers reports whether grant a allows everything grant b allows.
func covers(a, b auth.Grant) bool {
	if a.Role < b.Role {
		return false
	}
	if a.Fleet {
		return true
	}
	if b.Fleet {
		return false
	}
	for _, id := range b.Clusters {
		if !slices.Contains(a.Clusters, id) {
			return false
		}
	}
	return true
}

func nonEmpty(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}
