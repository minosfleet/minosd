package apiserver

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/audit"
	"github.com/minosfleet/minosd/internal/auth"
	"github.com/minosfleet/minosd/internal/store"
)

// A cluster's labels decide which clusters a role binding of scope labels
// covers, so writing them is managing access: only an admin of the fleet
// may change them, or create a cluster with any. Without this rule an
// operator of one cluster could label it into a wider grant held by
// others, or by a group they are in.

// refuseLabelChange is the answer to a change of labels by a caller who is
// not an admin of the fleet.
const refuseLabelChange = "changing a cluster's labels needs admin on the fleet: labels decide which clusters a role binding of scope labels covers; send the labels the cluster has to change the other fields"

// auditLabelChange is the action of the audit entry that says which role
// bindings a change of a cluster's labels brought the cluster into or out of.
const auditLabelChange = "changeClusterLabels"

// labelsOf is a cluster's labels as a plain map; absent and empty are the
// same: no labels.
func labelsOf(l *server.Labels) map[string]string {
	if l == nil || len(*l) == 0 {
		return nil
	}
	return *l
}

// sameLabels reports whether two sets of labels are the same, absent and
// empty being the same.
func sameLabels(a, b *server.Labels) bool {
	return maps.Equal(labelsOf(a), labelsOf(b))
}

// reachChange returns the role bindings of scope labels that cover a
// cluster with labels after and not with before (gained), and the other
// way round (lost). A binding that grants nothing is not counted.
func reachChange(ctx context.Context, q store.Queries, before, after map[string]string) (gained, lost []string, err error) {
	rows, err := q.ListRoleBindings(ctx)
	if err != nil {
		return nil, nil, err
	}
	for _, b := range rows {
		g, fault := auth.ParseStoredBinding(b)
		if fault != auth.BindingGrants || g.Labels == nil {
			continue
		}
		was, is := auth.LabelsMatch(g.Labels, before), auth.LabelsMatch(g.Labels, after)
		switch {
		case is && !was:
			gained = append(gained, b.ID)
		case was && !is:
			lost = append(lost, b.ID)
		}
	}
	return gained, lost, nil
}

// reachReason says which bindings a change of labels moved, within the
// audit log's bound for a reason: the ids that fit, then how many more.
func reachReason(gained, lost []string) string {
	if len(gained) == 0 && len(lost) == 0 {
		return "labels changed; no role binding of scope labels gained or lost the cluster"
	}
	const room = 240
	var b strings.Builder
	part := func(head string, ids []string) {
		if len(ids) == 0 {
			return
		}
		if b.Len() > 0 {
			b.WriteString("; ")
		}
		b.WriteString(head)
		for i, id := range ids {
			sep := " "
			if i > 0 {
				sep = ", "
			}
			if b.Len()+len(sep)+len(id) > room {
				fmt.Fprintf(&b, " and %d more", len(ids)-i)
				return
			}
			b.WriteString(sep + id)
		}
	}
	part("now covered by", gained)
	part("no longer covered by", lost)
	return b.String()
}

// auditReach adds, in the transaction of q, the entry that names the role
// bindings a change of a cluster's labels moved. It returns the function
// that announces the entry, to be called once the transaction committed.
func (s *Server) auditReach(ctx context.Context, q store.Queries, clusterID string, before, after map[string]string) (func(), error) {
	if s.audit == nil {
		return func() {}, nil
	}
	p := auth.From(ctx)
	if p == nil {
		return nil, errors.New("apiserver: a change of labels without a principal")
	}
	gained, lost, err := reachChange(ctx, q, before, after)
	if err != nil {
		return nil, err
	}
	return s.audit.Within(ctx, q, audit.Entry{ActorKind: p.Kind, ActorID: p.ActorID(), Action: auditLabelChange, ResourceType: "clusters",
		ResourceID: clusterID, Outcome: audit.OutcomeSuccess, Status: 200, RequestID: auth.RequestID(ctx), Reason: reachReason(gained, lost)})
}

// accessRank orders the roles of the access read: the highest first.
var accessRank = map[server.Role]int{server.Admin: 0, server.Operator: 1, server.Viewer: 2}

var clusterAccessSorts = map[server.ClusterAccessSort]sortSpec[server.ClusterAccessEntry]{
	server.HighestRole:      {key: func(e server.ClusterAccessEntry) string { return fmt.Sprint(accessRank[e.Role]) }},
	server.MinusHighestRole: {key: func(e server.ClusterAccessEntry) string { return fmt.Sprint(accessRank[e.Role]) }, desc: true},
}

// ListClusterAccess lists who reaches a cluster now and from where: every
// user and group with a role binding that covers it, and the bootstrap
// admin. It reads by the rule that decides requests (auth.ParseStoredBinding
// and the cluster's labels now), so that what it says and what the hub
// allows cannot differ; a disabled user, who is allowed nothing, is left out.
func (s *Server) ListClusterAccess(ctx context.Context, req server.ListClusterAccessRequestObject) (server.ListClusterAccessResponseObject, error) {
	var items []server.ClusterAccessEntry
	var missing bool
	err := s.store.Read(ctx, func(q store.Queries) error {
		c, err := q.GetCluster(ctx, req.ClusterId)
		if errors.Is(err, store.ErrNotFound) {
			missing = true
			return nil
		}
		if err != nil {
			return err
		}
		labels, readable := auth.ClusterLabels(c)
		users, err := q.ListUsers(ctx)
		if err != nil {
			return err
		}
		byID := map[string]store.User{}
		for _, u := range users {
			byID[u.ID] = u
		}
		rows, err := q.ListRoleBindings(ctx)
		if err != nil {
			return err
		}
		entries := map[[2]string]*server.ClusterAccessEntry{}
		var order [][2]string
		add := func(kind server.SubjectKind, id, name string, from server.ClusterAccessSource) {
			k := [2]string{string(kind), id}
			e, ok := entries[k]
			if !ok {
				e = &server.ClusterAccessEntry{Subject: server.Subject{Kind: kind, Id: id}, Name: nonEmpty(name), Role: from.Role}
				entries[k] = e
				order = append(order, k)
			}
			e.From = append(e.From, from)
			if accessRank[from.Role] < accessRank[e.Role] {
				e.Role = from.Role
			}
		}
		if admin := s.bootstrap; admin.Subject != "" {
			for _, u := range users {
				if admin.Is(u.Issuer, u.Subject) && !u.Disabled {
					add(server.SubjectKindUser, u.ID, personName(u), server.ClusterAccessSource{Source: server.AccessSourceBootstrap, Role: server.Admin, Scope: server.ScopeFleet})
				}
			}
		}
		for _, b := range rows {
			g, fault := auth.ParseStoredBinding(b)
			if fault != auth.BindingGrants {
				continue
			}
			// readable is defence in depth: ClusterLabels gives no labels
			// when it cannot read them, so it cannot go red alone.
			covers := g.Fleet || slices.Contains(g.Clusters, c.ID) || g.Labels != nil && readable && auth.LabelsMatch(g.Labels, labels)
			if !covers {
				continue
			}
			from := server.ClusterAccessSource{Role: server.Role(g.Role.String()), Scope: server.Scope(b.Scope), RoleBindingId: ptr(b.ID)}
			if g.Labels != nil {
				from.ClusterLabels = ptr(server.ClusterLabelMatch(g.Labels))
			}
			switch b.SubjectKind {
			case string(server.SubjectKindUser):
				u, ok := byID[b.SubjectID]
				if !ok || u.Disabled {
					continue
				}
				from.Source = server.AccessSourceUser
				add(server.SubjectKindUser, u.ID, personName(u), from)
			case string(server.SubjectKindGroup):
				from.Source = server.AccessSourceGroup
				add(server.SubjectKindGroup, b.SubjectID, "", from)
			}
		}
		for _, k := range order {
			e := entries[k]
			slices.SortStableFunc(e.From, func(a, b server.ClusterAccessSource) int { return cmp.Compare(accessRank[a.Role], accessRank[b.Role]) })
			items = append(items, *e)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if missing {
		return server.ListClusterAccess404ApplicationProblemPlusJSONResponse(problem(404, "no such cluster")), nil
	}
	p := req.Params
	if p.Sort == nil {
		p.Sort = ptr(server.HighestRole)
	}
	id := func(e server.ClusterAccessEntry) string { return string(e.Subject.Kind) + ":" + e.Subject.Id }
	page, next, err := paginate(items, id, clusterAccessSorts[*p.Sort], signature(p, req.ClusterId), p.Cursor, p.PageSize)
	if err != nil {
		return server.ListClusterAccess400ApplicationProblemPlusJSONResponse(problem(400, err.Error())), nil
	}
	return server.ListClusterAccess200JSONResponse{Items: nonNil(page), NextCursor: next}, nil
}

// personName is what a person is shown by: their display name, or else their
// e-mail address; empty when the hub has neither.
func personName(u store.User) string {
	if u.DisplayName.Valid && u.DisplayName.String != "" {
		return u.DisplayName.String
	}
	return u.Email.String
}
