package apiserver

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/minosfleet/minosd/internal/api/httpapi"
	"github.com/minosfleet/minosd/internal/api/search"
	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/audit"
	"github.com/minosfleet/minosd/internal/auth"
	"github.com/minosfleet/minosd/internal/hub/events"
	"github.com/minosfleet/minosd/internal/store"
)

// ---------------------------------------------------------------------------
// Users

// userView shows a user. groups are what the store has of the user's last
// sign-in; the view shows them only while the hub still believes them, by
// the same rule that decides what they grant, so that an admin is never
// told that a group gives a user what it no longer gives. A user who is
// disabled keeps the list: disabled already says that nothing grants.
//
// of gives the role bindings: one read per call (auth.AllBindings), not
// one per user and group. access is what the user is allowed now, read by the rule that decides
// requests (auth.EffectiveGrants) from the same believed groups: the user's
// page, the count of the fleet's admins and the hub's decisions cannot
// tell one person's rights differently.
func (s *Server) userView(ctx context.Context, of auth.BindingsOf, clusters auth.ClustersOf, u store.User, groups []string) (server.User, error) {
	v := server.User{
		Id:             u.ID,
		Issuer:         u.Issuer,
		Subject:        u.Subject,
		DisplayName:    store.StringPtr(u.DisplayName),
		Email:          store.StringPtr(u.Email),
		Disabled:       u.Disabled,
		Etag:           u.Etag,
		CreatedAt:      store.Time(u.CreatedAt),
		LastSignInAt:   store.NullTime(u.LastSignInAt),
		Groups:         &[]string{},
		BootstrapAdmin: s.bootstrap.Is(u.Issuer, u.Subject),
		Access:         []server.UserAccess{},
	}
	var believed []string
	if auth.GroupsBelieved(u, s.now(), s.groupsMaxAge) {
		believed = slices.Compact(slices.Sorted(slices.Values(groups)))
		v.Groups = ptr(nonNil(slices.Clone(believed)))
	}
	if u.GroupsClaim.Valid {
		state, left := server.GroupsClaimState(u.GroupsClaim.String), int32(min(u.GroupsDropped, math.MaxInt32))
		v.GroupsClaim, v.GroupsLeftOut = &state, &left
	}
	grants, err := auth.EffectiveGrants(ctx, of, clusters, u, believed, s.bootstrap, nil)
	if err != nil {
		return v, err
	}
	for _, g := range grants {
		v.Access = append(v.Access, accessView(g))
	}
	return v, nil
}

// accessView shows one part of a user's access with where it comes from.
func accessView(g auth.SourcedGrant) server.UserAccess {
	a := server.UserAccess{Role: server.Role(g.Role.String()), Scope: server.ScopeFleet, ClusterIds: []string{}}
	switch {
	case g.Labels != nil:
		a.Scope, a.ClusterIds, a.ClusterLabels = server.ScopeLabels, nonNil(g.Covered()), ptr(server.ClusterLabelMatch(g.Labels))
	case !g.Fleet:
		a.Scope, a.ClusterIds = server.ScopeClusters, slices.Clone(g.Clusters)
	}
	switch g.Source {
	case auth.FromUser:
		a.Source, a.RoleBindingId = server.AccessSourceUser, ptr(g.BindingID)
	case auth.FromGroup:
		a.Source, a.RoleBindingId, a.Group = server.AccessSourceGroup, ptr(g.BindingID), ptr(g.Group)
	case auth.FromBootstrap:
		a.Source = server.AccessSourceBootstrap
	}
	return a
}

// believedGroups reads the groups of a user's last sign-in when the hub
// still believes them, and nothing otherwise.
func (s *Server) believedGroups(ctx context.Context, q store.Queries, u store.User) ([]string, error) {
	if !auth.GroupsBelieved(u, s.now(), s.groupsMaxAge) {
		return nil, nil
	}
	return q.ListUserGroups(ctx, u.ID)
}

// CreateUser records a user before their first sign-in.
func (s *Server) CreateUser(ctx context.Context, req server.CreateUserRequestObject) (resp server.CreateUserResponseObject, err error) {
	body := *req.Body
	scope := idemScope(ctx, "createUser")
	created := func(u server.User) server.CreateUser201JSONResponse {
		return server.CreateUser201JSONResponse{Body: u, Headers: server.CreateUser201ResponseHeaders{ETag: quoteETag(u.Etag), Location: apiPrefix + "/users/" + u.Id}}
	}
	err = s.write(ctx, func(q store.Queries, ev *events.Batch) error {
		prev, reqHash, mismatch, err := s.replay(ctx, q, scope, req.Params.IdempotencyKey, body)
		if err != nil {
			return err
		}
		if mismatch {
			resp = server.CreateUser422ApplicationProblemPlusJSONResponse(problem(422, idempotencyMismatch))
			return nil
		}
		if prev != nil {
			var first server.User
			if err := json.Unmarshal([]byte(prev.Response), &first); err != nil {
				return err
			}
			resp = created(first)
			return nil
		}
		// The bootstrap admin's user is never made disabled through the
		// API, also not by deleting it and creating it again disabled.
		if body.Disabled && s.bootstrap.Is(body.Issuer, body.Subject) {
			resp = server.CreateUser409ApplicationProblemPlusJSONResponse(problem(409, refuseBootstrapDisable))
			return nil
		}
		if other, err := q.GetUserByIdentity(ctx, body.Issuer, body.Subject); err == nil {
			resp = server.CreateUser409ApplicationProblemPlusJSONResponse(problem(409, "user "+other.ID+" has this issuer and subject"))
			return nil
		} else if !errors.Is(err, store.ErrNotFound) {
			return err
		}
		row := store.User{ID: newID("us"), Issuer: body.Issuer, Subject: body.Subject, DisplayName: store.NullString(body.DisplayName),
			Disabled: body.Disabled, Etag: newETag(), CreatedAt: store.Micros(s.now())}
		if err := q.InsertUser(ctx, row); err != nil {
			return err
		}
		ev.Publish(server.ResourceKindUser, row.ID, server.Created, "")
		of, err := auth.AllBindings(ctx, q)
		if err != nil {
			return err
		}
		u, err := s.userView(ctx, of, auth.StoreClusters(q), row, nil)
		if err != nil {
			return err
		}
		resp = created(u)
		return s.remember(ctx, q, scope, req.Params.IdempotencyKey, reqHash, u, row.ID)
	})
	return resp, err
}

func displayName(u server.User) string {
	if u.DisplayName == nil {
		return ""
	}
	return *u.DisplayName
}

var userSorts = map[server.UserSort]sortSpec[server.User]{
	server.UserSortDisplayName:      {key: displayName},
	server.UserSortMinusDisplayName: {key: displayName, desc: true},
	server.UserSortCreatedAt:        {key: func(u server.User) string { return timeKey(u.CreatedAt) }},
	server.UserSortMinusCreatedAt:   {key: func(u server.User) string { return timeKey(u.CreatedAt) }, desc: true},
}

// ListUsers lists users.
func (s *Server) ListUsers(ctx context.Context, req server.ListUsersRequestObject) (server.ListUsersResponseObject, error) {
	p := req.Params
	if p.Sort == nil {
		p.Sort = ptr(server.UserSortCreatedAt)
	}
	var items []server.User
	words := search.Parse(p.Q)
	err := s.store.Read(ctx, func(q store.Queries) error {
		rows, err := q.ListUsers(ctx)
		if err != nil {
			return err
		}
		all, err := q.ListAllUserGroups(ctx)
		if err != nil {
			return err
		}
		groups := map[string][]string{}
		for _, g := range all {
			groups[g.UserID] = append(groups[g.UserID], g.GroupName)
		}
		of, err := auth.AllBindings(ctx, q)
		if err != nil {
			return err
		}
		clusters := auth.StoreClusters(q)
		for _, row := range rows {
			if !anyOf(p.Issuer, row.Issuer) || !anyOf(p.Subject, row.Subject) || (p.Disabled != nil && *p.Disabled != row.Disabled) {
				continue
			}
			u, err := s.userView(ctx, of, clusters, row, groups[row.ID])
			if err != nil {
				return err
			}
			if !words.Match(search.User(u)...) {
				continue
			}
			items = append(items, u)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	page, next, err := paginate(items, func(u server.User) string { return u.Id }, userSorts[*p.Sort], signature(p), p.Cursor, p.PageSize)
	if err != nil {
		return server.ListUsers400ApplicationProblemPlusJSONResponse(problem(400, err.Error())), nil
	}
	return server.ListUsers200JSONResponse{Items: nonNil(page), NextCursor: next}, nil
}

// GetUser reads one user.
func (s *Server) GetUser(ctx context.Context, req server.GetUserRequestObject) (resp server.GetUserResponseObject, err error) {
	err = s.store.Read(ctx, func(q store.Queries) error {
		row, err := q.GetUser(ctx, req.Id)
		if errors.Is(err, store.ErrNotFound) {
			resp = server.GetUser404ApplicationProblemPlusJSONResponse(problem(404, "no such user"))
			return nil
		}
		if err != nil {
			return err
		}
		groups, err := s.believedGroups(ctx, q, row)
		if err != nil {
			return err
		}
		of, err := auth.AllBindings(ctx, q)
		if err != nil {
			return err
		}
		u, err := s.userView(ctx, of, auth.StoreClusters(q), row, groups)
		if err != nil {
			return err
		}
		resp = server.GetUser200JSONResponse{Body: u, Headers: server.GetUser200ResponseHeaders{ETag: quoteETag(u.Etag)}}
		return nil
	})
	return resp, err
}

// The refusals that keep a person from shutting out themselves or the way
// back into the hub.
const (
	refuseSelfDisable      = "you cannot disable your own user: another admin of the fleet can"
	refuseSelfDelete       = "you cannot delete your own user: another admin of the fleet can"
	refuseBootstrapDisable = "this user is the hub's configured bootstrap admin and cannot be disabled; to end their access, remove the bootstrap admin (bootstrap-admin-subject) from the hub's configuration and restart it"
)

// caller is the user the request acts for: the person of a session, or the
// user who created a token. It fails when there is none, so that a check on
// oneself never passes for want of knowing who that is.
func caller(ctx context.Context) (string, error) {
	p := auth.From(ctx)
	if p == nil || p.UserID == "" {
		return "", errors.New("apiserver: a change of a user without a principal that names its user")
	}
	return p.UserID, nil
}

// ReplaceUser replaces the fields a client writes, under the same If-Match
// rule as clusters. Disabling a user ends their sessions at once; their
// tokens stop working because every use of one looks at the user.
//
// Nobody disables their own user, by session or by token, and nobody
// disables the user of the configured bootstrap admin: either would shut
// out the way back into the hub (409). Changing one's display name stays.
func (s *Server) ReplaceUser(ctx context.Context, req server.ReplaceUserRequestObject) (resp server.ReplaceUserResponseObject, err error) {
	want := *req.Body
	self, err := caller(ctx)
	if err != nil {
		return nil, err
	}
	err = s.write(ctx, func(q store.Queries, ev *events.Batch) error {
		row, err := q.GetUser(ctx, req.Id)
		if errors.Is(err, store.ErrNotFound) {
			resp = server.ReplaceUser404ApplicationProblemPlusJSONResponse(problem(404, "no such user"))
			return nil
		}
		if err != nil {
			return err
		}
		groups, err := s.believedGroups(ctx, q, row)
		if err != nil {
			return err
		}
		of, err := auth.AllBindings(ctx, q)
		if err != nil {
			return err
		}
		u, err := s.userView(ctx, of, auth.StoreClusters(q), row, groups)
		if err != nil {
			return err
		}
		if !sameJSON(want, server.UserReplace{DisplayName: u.DisplayName, Disabled: u.Disabled}) {
			// The bootstrap case first: the bootstrap admin disabling
			// themselves is not helped by another admin, who is refused too.
			switch {
			case want.Disabled && s.bootstrap.Is(row.Issuer, row.Subject):
				resp = server.ReplaceUser409ApplicationProblemPlusJSONResponse(problem(409, refuseBootstrapDisable))
				return nil
			case want.Disabled && row.ID == self:
				resp = server.ReplaceUser409ApplicationProblemPlusJSONResponse(problem(409, refuseSelfDisable))
				return nil
			}
			if !matchesIfMatch(req.Params.IfMatch, u.Etag) {
				resp = server.ReplaceUser412ApplicationProblemPlusJSONResponse(problem(412, "If-Match does not match the current etag; read the user again"))
				return nil
			}
			row.DisplayName, row.Disabled, row.Etag = store.NullString(want.DisplayName), want.Disabled, newETag()
			if _, err := q.UpdateUser(ctx, row); err != nil {
				return err
			}
			if row.Disabled {
				if _, err := q.DeleteSessionsOfUser(ctx, row.ID); err != nil {
					return err
				}
			}
			if u, err = s.userView(ctx, of, auth.StoreClusters(q), row, groups); err != nil {
				return err
			}
			ev.Publish(server.ResourceKindUser, u.Id, server.Updated, "")
		}
		resp = server.ReplaceUser200JSONResponse{Body: u, Headers: server.ReplaceUser200ResponseHeaders{ETag: quoteETag(u.Etag)}}
		return nil
	})
	return resp, err
}

// DeleteUser deletes a user with their role bindings, tokens and sessions.
// Nobody deletes their own user, by session or by token (409). The user of
// the bootstrap admin may be deleted: it is created again at their next
// sign-in.
func (s *Server) DeleteUser(ctx context.Context, req server.DeleteUserRequestObject) (resp server.DeleteUserResponseObject, err error) {
	self, err := caller(ctx)
	if err != nil {
		return nil, err
	}
	if req.Id == self {
		return server.DeleteUser409ApplicationProblemPlusJSONResponse(problem(409, refuseSelfDelete)), nil
	}
	err = s.write(ctx, func(q store.Queries, ev *events.Batch) error {
		bindings, err := q.ListRoleBindingsOfSubject(ctx, string(server.SubjectKindUser), req.Id)
		if err != nil {
			return err
		}
		tokens, err := q.ListTokensOfUser(ctx, req.Id)
		if err != nil {
			return err
		}
		found, err := q.DeleteUser(ctx, req.Id)
		if err != nil {
			return err
		}
		if !found {
			resp = server.DeleteUser404ApplicationProblemPlusJSONResponse(problem(404, "no such user"))
			return nil
		}
		for _, b := range bindings {
			ev.Publish(server.ResourceKindRoleBinding, b.ID, server.Deleted, "")
		}
		for _, t := range tokens {
			ev.Publish(server.ResourceKindToken, t.ID, server.Deleted, "")
		}
		ev.Publish(server.ResourceKindUser, req.Id, server.Deleted, "")
		resp = server.DeleteUser204Response{}
		return nil
	})
	return resp, err
}

// ---------------------------------------------------------------------------
// Groups

var groupSorts = map[server.GroupSort]sortSpec[server.Group]{
	server.GroupSortName:              {key: func(g server.Group) string { return g.Name }},
	server.GroupSortMinusName:         {key: func(g server.Group) string { return g.Name }, desc: true},
	server.GroupSortUsers:             {key: func(g server.Group) string { return fmt.Sprintf("%010d", g.Users) }},
	server.GroupSortMinusUsers:        {key: func(g server.Group) string { return fmt.Sprintf("%010d", g.Users) }, desc: true},
	server.GroupSortLastSignInAt:      {key: func(g server.Group) string { return timeKey(g.LastSignInAt) }},
	server.GroupSortMinusLastSignInAt: {key: func(g server.Group) string { return timeKey(g.LastSignInAt) }, desc: true},
}

// ListGroups lists the groups of users' last sign-ins. It is built from the
// users and their groups in one read, never kept: the hub has no record of
// a group apart from the users who carry it. A group counts a user only
// when it grants that user something now, by the rule of the credential
// check: the user is not disabled and their groups are still believed. A
// group whose every carrier is disabled or signed in too long ago stays
// listed, with 0, so that a binding to it is not taken for a typing error.
func (s *Server) ListGroups(ctx context.Context, req server.ListGroupsRequestObject) (server.ListGroupsResponseObject, error) {
	p := req.Params
	if p.Sort == nil {
		p.Sort = ptr(server.GroupSortName)
	}
	now := s.now()
	words := search.Parse(p.Q)
	seen := map[string]*server.Group{}
	err := s.store.Read(ctx, func(q store.Queries) error {
		users, err := q.ListUsers(ctx)
		if err != nil {
			return err
		}
		byID := make(map[string]store.User, len(users))
		for _, u := range users {
			byID[u.ID] = u
		}
		all, err := q.ListAllUserGroups(ctx)
		if err != nil {
			return err
		}
		for _, row := range all {
			u, ok := byID[row.UserID]
			// Groups are written only at a sign-in, with its time; a row
			// without one was not seen at a sign-in and is not shown.
			if !ok || !u.LastSignInAt.Valid || (p.NamePrefix != nil && !strings.HasPrefix(row.GroupName, *p.NamePrefix)) ||
				!words.Match(search.Group(server.Group{Name: row.GroupName})...) {
				continue
			}
			g := seen[row.GroupName]
			if g == nil {
				g = &server.Group{Name: row.GroupName}
				seen[row.GroupName] = g
			}
			if at := store.Time(u.LastSignInAt.Int64); at.After(g.LastSignInAt) {
				g.LastSignInAt = at
			}
			if !u.Disabled && auth.GroupsBelieved(u, now, s.groupsMaxAge) && g.Users < math.MaxInt32 {
				g.Users++
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	items := make([]server.Group, 0, len(seen))
	for _, g := range seen {
		items = append(items, *g)
	}
	page, next, err := paginate(items, func(g server.Group) string { return g.Name }, groupSorts[*p.Sort], signature(p), p.Cursor, p.PageSize)
	if err != nil {
		return server.ListGroups400ApplicationProblemPlusJSONResponse(problem(400, err.Error())), nil
	}
	return server.ListGroups200JSONResponse{Items: nonNil(page), NextCursor: next}, nil
}

// ---------------------------------------------------------------------------
// Role bindings and the scope of grants

// checkScope enforces the rule shared by role bindings and tokens: fleet
// takes no clusters, clusters takes at least one, and each must exist;
// labels takes no clusters and from 1 to 16 labels whose keys follow the
// rule of labels. clusterLabels must be absent for any other scope. A token
// of scope labels never reaches it: auth.ParseGrant refuses it first.
func checkScope(ctx context.Context, q store.Queries, scope server.Scope, clusterIDs []string, clusterLabels *server.ClusterLabelMatch) (string, error) {
	if scope != server.ScopeLabels && clusterLabels != nil {
		return "clusterLabels must be absent unless scope is labels", nil
	}
	switch scope {
	case server.ScopeFleet:
		if len(clusterIDs) != 0 {
			return "clusterIds must be empty when scope is fleet", nil
		}
	case server.ScopeLabels:
		if len(clusterIDs) != 0 {
			return "clusterIds must be empty when scope is labels", nil
		}
		if clusterLabels == nil || len(*clusterLabels) == 0 || len(*clusterLabels) > auth.MaxGrantLabels {
			return fmt.Sprintf("clusterLabels must name 1 to %d labels when scope is labels", auth.MaxGrantLabels), nil
		}
		// Values are bounded by the contract's schema, which the request
		// validator holds; the rule for keys only the server can check.
		for k := range *clusterLabels {
			if !labelKey.MatchString(k) {
				return labelKeyProblem, nil
			}
		}
	case server.ScopeClusters:
		if len(clusterIDs) == 0 {
			return "clusterIds must name at least one cluster when scope is clusters", nil
		}
		for _, id := range clusterIDs {
			if ok, err := clusterExists(ctx, q, id); err != nil {
				return "", err
			} else if !ok {
				return "clusterIds names a cluster that does not exist", nil
			}
		}
	default:
		return "scope must be fleet, clusters or labels", nil
	}
	return "", nil
}

// bindingLabels is the labels of a binding as the store keeps them: a JSON
// object for scope labels, empty otherwise.
func bindingLabels(scope server.Scope, labels *server.ClusterLabelMatch) string {
	if scope != server.ScopeLabels || labels == nil {
		return ""
	}
	return mustJSON(*labels)
}

// unreadableBinding is a stored role binding this hub cannot read, by the
// rule that decides what a binding grants: it grants nothing. An operation
// that would show it answers 500 and names it (see unreadableProblem), so
// that an admin can remove it by id; a list never leaves it out, because a
// grant hidden from the admin who manages access is worse than an error.
type unreadableBinding struct {
	id   string
	part auth.BindingPart
	// newer: its role or scope is not one this hub knows (StoredRead.Newer).
	newer bool
}

func (e *unreadableBinding) Error() string {
	return "role binding " + e.id + " cannot be read: " + e.part.Why()
}

// unreadableShown is how many unreadable bindings a 500 names by id; the
// rest are counted.
const unreadableShown = 3

// unreadableProblem is the answer to an operation that met bindings it
// cannot read. It names each by id (the first few, then a count) and by
// the API field that cannot be read, never what the field holds, and says
// how to remove it. list says that the operation was a list, which fails
// rather than leave the bindings out.
func unreadableProblem(found []*unreadableBinding, list bool) server.Problem {
	var named []string
	for _, u := range found[:min(len(found), unreadableShown)] {
		named = append(named, shownID(u.id)+" ("+string(u.part)+")")
	}
	detail := "role binding " + named[0] + " cannot be read and grants nothing"
	if len(found) > 1 {
		detail = fmt.Sprintf("%d role bindings cannot be read and grant nothing: %s", len(found), strings.Join(named, ", "))
		if more := len(found) - len(named); more > 0 {
			detail += fmt.Sprintf(" and %d more, named in the hub's log", more)
		}
	}
	if list {
		detail += "; the list fails rather than leave any out"
	}
	// A damaged row is removed; a row with a role or scope this hub does
	// not know may be a good grant of a newer hub on the same database, and
	// is deleted only when there is none.
	newer := slices.ContainsFunc(found, func(u *unreadableBinding) bool { return u.newer })
	damaged := slices.ContainsFunc(found, func(u *unreadableBinding) bool { return !u.newer })
	del := "DELETE " + apiPrefix + "/role-bindings/{id}"
	switch {
	case len(found) == 1 && newer:
		detail += "; its role or scope is not one this hub knows, so it may have been written by a newer hub version on the same database: remove it with " + del +
			" only if no newer hub uses this database, otherwise upgrade this hub"
	case len(found) == 1:
		detail += "; remove it with " + del
	default:
		if damaged {
			detail += "; remove each whose role and scope this hub knows with " + del
		}
		if newer {
			detail += "; one whose role or scope this hub does not know may have been written by a newer hub version on the same database: remove it with " + del +
				" only if no newer hub uses this database, otherwise upgrade this hub"
		}
	}
	return problem(500, detail)
}

// shownID is a binding's id as an answer may carry it: as it is when it
// has the shape of an id, quoted in ASCII and cut to its first 64 bytes
// otherwise, since a row that cannot be read may hold anything.
func shownID(id string) string {
	plain := id != "" && len(id) <= 64 && !strings.ContainsFunc(id, func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_' || r == '.')
	})
	if plain {
		return id
	}
	if len(id) > 64 {
		return strconv.QuoteToASCII(id[:64]) + "..."
	}
	return strconv.QuoteToASCII(id)
}

// warnUnreadable logs, in one line per request, the bindings an operation
// could not read: their count and every one of them by id and part (the
// answer names only the first few and sends its reader here).
func (s *Server) warnUnreadable(ctx context.Context, operation string, found []*unreadableBinding) {
	named := make([]string, len(found))
	for i, u := range found {
		named[i] = u.id + " (" + string(u.part) + ")"
	}
	s.log.WarnContext(ctx, "role bindings cannot be read; the operation answered 500 so as not to leave them out",
		"operation", operation, "count", len(found), "roleBindings", named)
}

// roleBindingView shows a stored binding. A binding this hub cannot read
// gives an *unreadableBinding.
func roleBindingView(b store.RoleBinding) (server.RoleBinding, error) {
	r := auth.ReadStoredBinding(b)
	if r.Fault == auth.BindingUnreadable {
		return server.RoleBinding{}, &unreadableBinding{id: b.ID, part: r.Part, newer: r.Newer}
	}
	clusterIDs, labels, fault := r.ClusterIDs, r.Labels, r.Fault
	out := server.RoleBinding{
		Id:        b.ID,
		Subject:   server.Subject{Kind: server.SubjectKind(b.SubjectKind), Id: b.SubjectID},
		Role:      server.Role(b.Role),
		Scope:     server.Scope(b.Scope),
		CreatedAt: store.Time(b.CreatedAt),
		Etag:      b.Etag,
	}
	out.ClusterIds = nonNil(clusterIDs)
	if labels != nil {
		out.ClusterLabels = ptr(server.ClusterLabelMatch(labels))
	}
	if fault == auth.BindingAdminOnClusters {
		out.NotInEffect = ptr(server.AdminOnClusters)
	}
	return out, nil
}

// refuseAdminOnClusters is the answer to a binding of admin on chosen
// clusters: admin manages access, a right on the whole fleet only, and a
// binding that read as more than it gives would mislead whoever reads it.
const refuseAdminOnClusters = "role admin is granted only with scope fleet: admin manages access, which is a right on the whole fleet; for chosen clusters, or clusters by labels, grant operator"

// adminOnClusters reports whether a role and scope are admin on chosen
// clusters or on clusters by labels, by the rule that decides what a stored
// binding grants.
func adminOnClusters(role server.Role, scope server.Scope, clusterIDs []string, labels *server.ClusterLabelMatch) bool {
	var l map[string]string
	if labels != nil {
		l = *labels
	}
	_, fault := auth.ParseBinding(string(role), string(scope), clusterIDs, l)
	return fault == auth.BindingAdminOnClusters
}

// CreateRoleBinding grants a role.
func (s *Server) CreateRoleBinding(ctx context.Context, req server.CreateRoleBindingRequestObject) (resp server.CreateRoleBindingResponseObject, err error) {
	body := *req.Body
	scope := idemScope(ctx, "createRoleBinding")
	created := func(b server.RoleBinding) server.CreateRoleBinding201JSONResponse {
		return server.CreateRoleBinding201JSONResponse{Body: b, Headers: server.CreateRoleBinding201ResponseHeaders{ETag: quoteETag(b.Etag), Location: apiPrefix + "/role-bindings/" + b.Id}}
	}
	err = s.write(ctx, func(q store.Queries, ev *events.Batch) error {
		prev, reqHash, mismatch, err := s.replay(ctx, q, scope, req.Params.IdempotencyKey, body)
		if err != nil {
			return err
		}
		if mismatch {
			resp = server.CreateRoleBinding422ApplicationProblemPlusJSONResponse(problem(422, idempotencyMismatch))
			return nil
		}
		if prev != nil {
			var first server.RoleBinding
			if err := json.Unmarshal([]byte(prev.Response), &first); err != nil {
				return err
			}
			resp = created(first)
			return nil
		}
		if msg, err := checkScope(ctx, q, body.Scope, body.ClusterIds, body.ClusterLabels); err != nil {
			return err
		} else if msg != "" {
			resp = server.CreateRoleBinding422ApplicationProblemPlusJSONResponse(problem(422, msg))
			return nil
		}
		if auth.ParseRole(string(body.Role)) == auth.NoRole {
			resp = server.CreateRoleBinding422ApplicationProblemPlusJSONResponse(problem(422, "role must be viewer, operator or admin"))
			return nil
		}
		if adminOnClusters(body.Role, body.Scope, body.ClusterIds, body.ClusterLabels) {
			resp = server.CreateRoleBinding422ApplicationProblemPlusJSONResponse(problem(422, refuseAdminOnClusters))
			return nil
		}
		switch body.Subject.Kind {
		case server.SubjectKindUser:
			if _, err := q.GetUser(ctx, body.Subject.Id); errors.Is(err, store.ErrNotFound) {
				resp = server.CreateRoleBinding422ApplicationProblemPlusJSONResponse(problem(422, "subject.id names no user"))
				return nil
			} else if err != nil {
				return err
			}
		case server.SubjectKindGroup:
		default:
			resp = server.CreateRoleBinding422ApplicationProblemPlusJSONResponse(problem(422, "subject.kind must be user or group"))
			return nil
		}
		row := store.RoleBinding{ID: newID("rb"), SubjectKind: string(body.Subject.Kind), SubjectID: body.Subject.Id, Role: string(body.Role),
			Scope: string(body.Scope), ClusterIds: mustJSON(nonNil(body.ClusterIds)), ClusterLabels: bindingLabels(body.Scope, body.ClusterLabels),
			Etag: newETag(), CreatedAt: store.Micros(s.now())}
		if err := q.InsertRoleBinding(ctx, row); err != nil {
			return err
		}
		b, err := roleBindingView(row)
		if err != nil {
			return err
		}
		ev.Publish(server.ResourceKindRoleBinding, b.Id, server.Created, "")
		resp = created(b)
		return s.remember(ctx, q, scope, req.Params.IdempotencyKey, reqHash, b, b.Id)
	})
	return resp, err
}

var roleBindingSorts = map[server.RoleBindingSort]sortSpec[server.RoleBinding]{
	server.RoleBindingSortCreatedAt:      {key: func(b server.RoleBinding) string { return timeKey(b.CreatedAt) }},
	server.RoleBindingSortMinusCreatedAt: {key: func(b server.RoleBinding) string { return timeKey(b.CreatedAt) }, desc: true},
}

// ListRoleBindings lists role bindings.
func (s *Server) ListRoleBindings(ctx context.Context, req server.ListRoleBindingsRequestObject) (server.ListRoleBindingsResponseObject, error) {
	p := req.Params
	if p.Sort == nil {
		p.Sort = ptr(server.RoleBindingSortCreatedAt)
	}
	var items []server.RoleBinding
	var unreadable []*unreadableBinding
	words := search.Parse(p.Q)
	err := s.store.Read(ctx, func(q store.Queries) error {
		rows, err := q.ListRoleBindings(ctx)
		if err != nil {
			return err
		}
		names, err := clusterNamesFor(ctx, q, p.Q)
		if err != nil {
			return err
		}
		people, err := personNamesFor(ctx, q, p.Q)
		if err != nil {
			return err
		}
		// What the clusters asked for are labelled now, for the bindings
		// of scope labels.
		asked := map[string]map[string]string{}
		if p.ClusterId != nil && len(*p.ClusterId) > 0 {
			all, err := q.ListClusters(ctx)
			if err != nil {
				return err
			}
			for _, c := range all {
				// ok is defence in depth: ClusterLabels gives no labels
				// when it cannot read them, so it cannot go red alone.
				if l, ok := auth.ClusterLabels(c); ok && slices.Contains(*p.ClusterId, c.ID) {
					asked[c.ID] = l
				}
			}
		}
		for _, row := range rows {
			b, err := roleBindingView(row)
			if u := (*unreadableBinding)(nil); errors.As(err, &u) {
				unreadable = append(unreadable, u)
				continue
			} else if err != nil {
				return err
			}
			if !words.Empty() {
				var subject, clusters []string
				if b.Subject.Kind == server.SubjectKindUser {
					subject = people[b.Subject.Id]
				}
				for _, id := range b.ClusterIds {
					clusters = append(clusters, names[id])
				}
				if b.ClusterLabels != nil {
					for k, v := range *b.ClusterLabels {
						clusters = append(clusters, k+"="+string(v))
					}
				}
				if !words.Match(search.RoleBinding(b, subject, clusters)...) {
					continue
				}
			}
			// A fleet binding covers every cluster; one of labels those
			// labelled so now; any other those it lists.
			covers := p.ClusterId == nil || len(*p.ClusterId) == 0 || b.Scope == server.ScopeFleet || anyOfList(p.ClusterId, b.ClusterIds) ||
				b.Scope == server.ScopeLabels && b.ClusterLabels != nil && slices.ContainsFunc(*p.ClusterId, func(id string) bool {
					l, ok := asked[id]
					return ok && auth.LabelsMatch(*b.ClusterLabels, l)
				})
			if !anyOf(p.SubjectKind, b.Subject.Kind) || !anyOf(p.SubjectId, b.Subject.Id) || !anyOf(p.Role, b.Role) || !covers {
				continue
			}
			items = append(items, b)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	// Any binding that cannot be read fails the whole list, whatever the
	// filters: a list that left it out would show the admin less than the
	// store holds.
	if len(unreadable) > 0 {
		s.warnUnreadable(ctx, "listRoleBindings", unreadable)
		return server.ListRoleBindings500ApplicationProblemPlusJSONResponse(unreadableProblem(unreadable, true)), nil
	}
	page, next, err := paginate(items, func(b server.RoleBinding) string { return b.Id }, roleBindingSorts[*p.Sort], signature(p), p.Cursor, p.PageSize)
	if err != nil {
		return server.ListRoleBindings400ApplicationProblemPlusJSONResponse(problem(400, err.Error())), nil
	}
	return server.ListRoleBindings200JSONResponse{Items: nonNil(page), NextCursor: next}, nil
}

// GetRoleBinding reads one role binding.
func (s *Server) GetRoleBinding(ctx context.Context, req server.GetRoleBindingRequestObject) (resp server.GetRoleBindingResponseObject, err error) {
	err = s.store.Read(ctx, func(q store.Queries) error {
		row, err := q.GetRoleBinding(ctx, req.Id)
		if errors.Is(err, store.ErrNotFound) {
			resp = server.GetRoleBinding404ApplicationProblemPlusJSONResponse(problem(404, "no such role binding"))
			return nil
		}
		if err != nil {
			return err
		}
		b, err := roleBindingView(row)
		if u := (*unreadableBinding)(nil); errors.As(err, &u) {
			s.warnUnreadable(ctx, "getRoleBinding", []*unreadableBinding{u})
			resp = server.GetRoleBinding500ApplicationProblemPlusJSONResponse(unreadableProblem([]*unreadableBinding{u}, false))
			return nil
		} else if err != nil {
			return err
		}
		resp = server.GetRoleBinding200JSONResponse{Body: b, Headers: server.GetRoleBinding200ResponseHeaders{ETag: quoteETag(b.Etag)}}
		return nil
	})
	return resp, err
}

// ReplaceRoleBinding replaces role and scope, under the same If-Match rule as
// clusters.
func (s *Server) ReplaceRoleBinding(ctx context.Context, req server.ReplaceRoleBindingRequestObject) (resp server.ReplaceRoleBindingResponseObject, err error) {
	want := *req.Body
	err = s.write(ctx, func(q store.Queries, ev *events.Batch) error {
		row, err := q.GetRoleBinding(ctx, req.Id)
		if errors.Is(err, store.ErrNotFound) {
			resp = server.ReplaceRoleBinding404ApplicationProblemPlusJSONResponse(problem(404, "no such role binding"))
			return nil
		}
		if err != nil {
			return err
		}
		// A binding that cannot be read is not replaced: what the request
		// would change cannot be told, and the answer says how to remove it.
		b, err := roleBindingView(row)
		if u := (*unreadableBinding)(nil); errors.As(err, &u) {
			s.warnUnreadable(ctx, "replaceRoleBinding", []*unreadableBinding{u})
			resp = server.ReplaceRoleBinding500ApplicationProblemPlusJSONResponse(unreadableProblem([]*unreadableBinding{u}, false))
			return nil
		} else if err != nil {
			return err
		}
		if !sameJSON(want, server.RoleBindingReplace{Role: b.Role, Scope: b.Scope, ClusterIds: b.ClusterIds, ClusterLabels: b.ClusterLabels}) {
			if !matchesIfMatch(req.Params.IfMatch, b.Etag) {
				resp = server.ReplaceRoleBinding412ApplicationProblemPlusJSONResponse(problem(412, "If-Match does not match the current etag; read the role binding again"))
				return nil
			}
			if msg, err := checkScope(ctx, q, want.Scope, want.ClusterIds, want.ClusterLabels); err != nil {
				return err
			} else if msg != "" {
				resp = server.ReplaceRoleBinding422ApplicationProblemPlusJSONResponse(problem(422, msg))
				return nil
			}
			if auth.ParseRole(string(want.Role)) == auth.NoRole {
				resp = server.ReplaceRoleBinding422ApplicationProblemPlusJSONResponse(problem(422, "role must be viewer, operator or admin"))
				return nil
			}
			if adminOnClusters(want.Role, want.Scope, want.ClusterIds, want.ClusterLabels) {
				resp = server.ReplaceRoleBinding422ApplicationProblemPlusJSONResponse(problem(422, refuseAdminOnClusters))
				return nil
			}
			row.Role, row.Scope, row.ClusterIds, row.Etag = string(want.Role), string(want.Scope), mustJSON(nonNil(want.ClusterIds)), newETag()
			row.ClusterLabels = bindingLabels(want.Scope, want.ClusterLabels)
			if _, err := q.UpdateRoleBinding(ctx, row); err != nil {
				return err
			}
			if b, err = roleBindingView(row); err != nil {
				return err
			}
			ev.Publish(server.ResourceKindRoleBinding, b.Id, server.Updated, "")
		}
		resp = server.ReplaceRoleBinding200JSONResponse{Body: b, Headers: server.ReplaceRoleBinding200ResponseHeaders{ETag: quoteETag(b.Etag)}}
		return nil
	})
	return resp, err
}

// DeleteRoleBinding removes a grant.
func (s *Server) DeleteRoleBinding(ctx context.Context, req server.DeleteRoleBindingRequestObject) (resp server.DeleteRoleBindingResponseObject, err error) {
	err = s.write(ctx, func(q store.Queries, ev *events.Batch) error {
		found, err := q.DeleteRoleBinding(ctx, req.Id)
		if err != nil {
			return err
		}
		if !found {
			resp = server.DeleteRoleBinding404ApplicationProblemPlusJSONResponse(problem(404, "no such role binding"))
			return nil
		}
		ev.Publish(server.ResourceKindRoleBinding, req.Id, server.Deleted, "")
		resp = server.DeleteRoleBinding204Response{}
		return nil
	})
	return resp, err
}

// ---------------------------------------------------------------------------
// Tokens

func tokenView(t store.Token) (server.Token, error) {
	out := server.Token{
		Id:          t.ID,
		Description: t.Description,
		Role:        server.Role(t.Role),
		Scope:       server.Scope(t.Scope),
		ExpiresAt:   store.Time(t.ExpiresAt),
		CreatedAt:   store.Time(t.CreatedAt),
		CreatedBy:   ptr(t.CreatedBy),
		LastUsedAt:  store.NullTime(t.LastUsedAt),
		Kind:        server.TokenKind(t.Kind),
	}
	if t.LimitedTo != "" {
		out.Limit = ptr(server.TokenLimit(t.LimitedTo))
	}
	if err := json.Unmarshal([]byte(t.ClusterIds), &out.ClusterIds); err != nil {
		return out, fmt.Errorf("clusters of token %s: %w", t.ID, err)
	}
	out.ClusterIds = nonNil(out.ClusterIds)
	return out, nil
}

// mayManageToken reports whether the caller may read or revoke a token. A
// person, in a session or with the token of a `minosctl login`, manages the
// tokens they created. A token of the kind api manages itself and no other: one that leaks must not show or switch off the other
// tokens of its creator. Whoever is admin of the fleet manages access, and
// so every token. Anything else is refused.
func mayManageToken(ctx context.Context, t store.Token) bool {
	p := auth.From(ctx)
	if p == nil {
		return false
	}
	if isFleetAdmin(ctx) {
		return true
	}
	switch {
	case p.IsPerson():
		return t.CreatedBy == p.UserID
	case p.Kind == auth.KindToken:
		return t.ID == p.TokenID
	}
	return false
}

// tokenLimitProblem is what is wrong with a token's limit, or "": a token
// limited to a description is of role operator and scope clusters, with
// exactly one cluster.
func tokenLimitProblem(l server.TokenLimit, role server.Role, scope server.Scope, clusterIDs []string) string {
	if l != server.TokenLimitDescription {
		return fmt.Sprintf("limit %q is not one this hub knows", l)
	}
	if role != server.Operator || scope != server.ScopeClusters || len(clusterIDs) != 1 {
		return "a token limited to a description is of role operator and scope clusters, with exactly one cluster"
	}
	return ""
}

// CreateToken issues a token for the person who asks. Its secret value is in
// this response only; the hub keeps its hash. The token is granted no more
// than its creator holds now, and at every use it allows no more than its
// creator holds then.
func (s *Server) CreateToken(ctx context.Context, req server.CreateTokenRequestObject) (resp server.CreateTokenResponseObject, err error) {
	body := *req.Body
	p := auth.From(ctx)
	if !p.IsPerson() {
		return server.CreateToken403ApplicationProblemPlusJSONResponse(problem(403, "only a signed-in person can create a token: a browser session or minosctl login")), nil
	}
	scope := idemScope(ctx, "createToken")
	err = s.write(ctx, func(q store.Queries, ev *events.Batch) error {
		prev, reqHash, mismatch, err := s.replay(ctx, q, scope, req.Params.IdempotencyKey, body)
		if err != nil {
			return err
		}
		if mismatch {
			resp = server.CreateToken422ApplicationProblemPlusJSONResponse(problem(422, idempotencyMismatch))
			return nil
		}
		if prev != nil {
			resp = server.CreateToken409ApplicationProblemPlusJSONResponse(problem(409, fmt.Sprintf(
				"token %s was created by the first request with this Idempotency-Key; its secret is shown only once, so delete it and create another", prev.CreatedID)))
			return nil
		}
		now := s.now()
		if ttl := body.ExpiresAt.Sub(now); ttl <= 0 || ttl > tokenMaxTTL {
			resp = server.CreateToken422ApplicationProblemPlusJSONResponse(problem(422, "expiresAt must be in the future and at most 366 days from now"))
			return nil
		}
		grant, ok := auth.ParseGrant(string(body.Role), string(body.Scope), body.ClusterIds)
		if !ok {
			resp = server.CreateToken422ApplicationProblemPlusJSONResponse(problem(422,
				"role, scope and clusterIds do not fit: fleet takes no clusters, clusters takes at least one; a token takes no scope labels"))
			return nil
		}
		// Whether the caller holds what the token asks for is decided
		// before the clusters are looked up, so that the answer does not
		// say whether a cluster the caller may not see exists.
		limit := ""
		if body.Limit != nil {
			if msg := tokenLimitProblem(*body.Limit, body.Role, body.Scope, body.ClusterIds); msg != "" {
				resp = server.CreateToken422ApplicationProblemPlusJSONResponse(problem(422, msg))
				return nil
			}
			limit = string(*body.Limit)
		}
		if !p.Covers(grant) {
			resp = server.CreateToken403ApplicationProblemPlusJSONResponse(problem(403, "a token cannot be granted more than its creator holds"))
			return nil
		}
		if msg, err := checkScope(ctx, q, body.Scope, body.ClusterIds, nil); err != nil {
			return err
		} else if msg != "" {
			resp = server.CreateToken422ApplicationProblemPlusJSONResponse(problem(422, msg))
			return nil
		}
		secret, hash := auth.NewSecret(auth.TokenPrefix)
		row := store.Token{Kind: store.TokenKindAPI, ID: newID("tk"), SecretHash: hash, Description: body.Description, Role: string(body.Role), Scope: string(body.Scope),
			ClusterIds: mustJSON(nonNil(body.ClusterIds)), ExpiresAt: store.Micros(body.ExpiresAt), CreatedAt: store.Micros(now), CreatedBy: p.UserID, LimitedTo: limit}
		if err := q.InsertToken(ctx, row); err != nil {
			return err
		}
		if err := s.remember(ctx, q, scope, req.Params.IdempotencyKey, reqHash, nil, row.ID); err != nil {
			return err
		}
		v, err := tokenView(row)
		if err != nil {
			return err
		}
		ev.Publish(server.ResourceKindToken, row.ID, server.Created, "")
		resp = server.CreateToken201JSONResponse{
			Body: server.TokenIssued{Id: v.Id, Description: v.Description, Role: v.Role, Scope: v.Scope, ClusterIds: v.ClusterIds,
				ExpiresAt: v.ExpiresAt, CreatedAt: v.CreatedAt, CreatedBy: v.CreatedBy, Kind: v.Kind, Limit: v.Limit, Secret: secret},
			Headers: server.CreateToken201ResponseHeaders{CacheControl: "no-store", Location: apiPrefix + "/tokens/" + v.Id},
		}
		return nil
	})
	return resp, err
}

var tokenSorts = map[server.TokenSort]sortSpec[server.Token]{
	server.TokenSortCreatedAt:      {key: func(t server.Token) string { return timeKey(t.CreatedAt) }},
	server.TokenSortMinusCreatedAt: {key: func(t server.Token) string { return timeKey(t.CreatedAt) }, desc: true},
	server.TokenSortExpiresAt:      {key: func(t server.Token) string { return timeKey(t.ExpiresAt) }},
	server.TokenSortMinusExpiresAt: {key: func(t server.Token) string { return timeKey(t.ExpiresAt) }, desc: true},
}

// ListTokens lists tokens, without their secret values: those the caller may
// manage (mayManageToken).
func (s *Server) ListTokens(ctx context.Context, req server.ListTokensRequestObject) (server.ListTokensResponseObject, error) {
	p := req.Params
	if p.Sort == nil {
		p.Sort = ptr(server.TokenSortCreatedAt)
	}
	var items []server.Token
	err := s.store.Read(ctx, func(q store.Queries) error {
		rows, err := q.ListTokens(ctx)
		if err != nil {
			return err
		}
		for _, row := range rows {
			if !mayManageToken(ctx, row) {
				continue
			}
			t, err := tokenView(row)
			if err != nil {
				return err
			}
			if !anyOf(p.Role, t.Role) || !anyOf(p.CreatedBy, row.CreatedBy) {
				continue
			}
			items = append(items, t)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	page, next, err := paginate(items, func(t server.Token) string { return t.Id }, tokenSorts[*p.Sort], signature(p), p.Cursor, p.PageSize)
	if err != nil {
		return server.ListTokens400ApplicationProblemPlusJSONResponse(problem(400, err.Error())), nil
	}
	return server.ListTokens200JSONResponse{Items: nonNil(page), NextCursor: next}, nil
}

// GetToken reads one token, without its secret value. Another person's token
// is answered like one that is not there.
func (s *Server) GetToken(ctx context.Context, req server.GetTokenRequestObject) (resp server.GetTokenResponseObject, err error) {
	err = s.store.Read(ctx, func(q store.Queries) error {
		row, err := q.GetToken(ctx, req.Id)
		if errors.Is(err, store.ErrNotFound) || (err == nil && !mayManageToken(ctx, row)) {
			resp = server.GetToken404ApplicationProblemPlusJSONResponse(problem(404, "no such token"))
			return nil
		}
		if err != nil {
			return err
		}
		t, err := tokenView(row)
		if err != nil {
			return err
		}
		resp = server.GetToken200JSONResponse(t)
		return nil
	})
	return resp, err
}

// DeleteToken revokes a token: it is deleted, so its next use finds nothing.
func (s *Server) DeleteToken(ctx context.Context, req server.DeleteTokenRequestObject) (resp server.DeleteTokenResponseObject, err error) {
	err = s.write(ctx, func(q store.Queries, ev *events.Batch) error {
		row, err := q.GetToken(ctx, req.Id)
		if errors.Is(err, store.ErrNotFound) || (err == nil && !mayManageToken(ctx, row)) {
			resp = server.DeleteToken404ApplicationProblemPlusJSONResponse(problem(404, "no such token"))
			return nil
		}
		if err != nil {
			return err
		}
		if _, err := q.DeleteToken(ctx, req.Id); err != nil {
			return err
		}
		ev.Publish(server.ResourceKindToken, req.Id, server.Deleted, "")
		resp = server.DeleteToken204Response{}
		return nil
	})
	return resp, err
}

// ---------------------------------------------------------------------------
// Audit log

// Auditor reports the calls of the API to the audit log, for the principal
// of each call.
type Auditor struct {
	Recorder *audit.Recorder
	Log      *slog.Logger
}

var _ httpapi.Auditor = Auditor{}

// Audit adds an entry for a call that changed something or tried to. The
// HTTP layer reports only calls whose credential was accepted, so there is a
// principal; without one nothing can be named as the actor, and the call is
// reported in the hub's log and answered with an error.
//
// A refused call of a principal that is granted nothing leaves no entry.
// Anyone the identity provider knows can sign in and is such a principal
// until somebody grants them a role; they can change nothing, and the log
// cannot be deleted from, so they must not be able to fill it. Their calls
// are in the hub's log ("call denied", with the actor) and are counted in
// minosd_auth_denied_total.
func (a Auditor) Audit(ctx context.Context, call httpapi.Call) error {
	p := auth.From(ctx)
	if p == nil {
		a.Log.ErrorContext(ctx, "a call to audit has no principal", "operation", call.OperationID, "status", call.Status)
		if a.Recorder.OnFailure != nil {
			a.Recorder.OnFailure()
		}
		return errors.New("apiserver: a call to audit has no principal")
	}
	if len(p.Grants) == 0 && call.Status >= 400 {
		return nil
	}
	return a.Recorder.Record(ctx, audit.Entry{
		ActorKind:     p.Kind,
		ActorID:       p.ActorID(),
		Action:        call.OperationID,
		ResourceType:  call.ResourceType,
		ResourceID:    call.ResourceID,
		Outcome:       audit.OutcomeOf(call.Status),
		Status:        call.Status,
		SourceAddress: call.SourceAddress,
		UserAgent:     call.UserAgent,
		RequestID:     auth.RequestID(ctx),
	})
}

func auditView(e store.AuditEvent) server.AuditEvent {
	out := server.AuditEvent{
		Id:            e.ID,
		Time:          store.Time(e.Time),
		Actor:         server.Actor{Kind: server.ActorKind(e.ActorKind), Id: store.StringPtr(e.ActorID)},
		SourceAddress: store.StringPtr(e.SourceAddress),
		UserAgent:     store.StringPtr(e.UserAgent),
		Action:        e.Action,
		RequestId:     store.StringPtr(e.RequestID),
		Outcome:       server.AuditOutcome(e.Outcome),
		Status:        int32(e.Status),
		Reason:        store.StringPtr(e.Reason),
	}
	if e.ResourceType.Valid {
		out.Resource = &server.AuditResource{Type: e.ResourceType.String, Id: store.StringPtr(e.ResourceID)}
	}
	return out
}

// nameAuditActors sets the names of the user actors of a page of the audit
// log, reading each user once.
func nameAuditActors(ctx context.Context, q store.Queries, items []server.AuditEvent) error {
	n := userNames{}
	for i := range items {
		if err := n.read(ctx, q, &items[i].Actor); err != nil {
			return err
		}
		n.fill(&items[i].Actor)
	}
	return nil
}

// auditBatch is how many entries of the audit log are read from the store at
// a time. The log only grows, so it is never read whole: a list walks it in
// its order, a batch at a time, until it has one page.
const auditBatch = 500

// ListAuditEvents lists the audit log.
func (s *Server) ListAuditEvents(ctx context.Context, req server.ListAuditEventsRequestObject) (server.ListAuditEventsResponseObject, error) {
	p := req.Params
	if p.Sort == nil {
		p.Sort = ptr(server.MinusTime)
	}
	bad := func(err error) (server.ListAuditEventsResponseObject, error) {
		return server.ListAuditEvents400ApplicationProblemPlusJSONResponse(problem(400, err.Error())), nil
	}
	query := store.AuditFromStart(*p.Sort == server.MinusTime, auditBatch)
	if *p.Sort != server.Time && *p.Sort != server.MinusTime {
		// A sort the contract has and this code does not: refuse, rather
		// than answer in some order.
		return bad(errors.New("this sort is not supported"))
	}
	// The window is applied by the store.
	if p.Since != nil {
		query.Since = store.Micros(*p.Since)
		if p.Since.Nanosecond()%1000 != 0 {
			query.Since++ // the entries at or after a time between two microseconds
		}
	}
	if p.Until != nil {
		query.Until = store.Micros(*p.Until)
		if p.Until.Nanosecond()%1000 != 0 {
			query.Until++
		}
	}
	sig := signature(p)
	if p.Cursor != nil {
		raw, err := base64.RawURLEncoding.DecodeString(*p.Cursor)
		var c cursor
		if err != nil || json.Unmarshal(raw, &c) != nil || c.Sig != sig {
			return bad(errBadCursor)
		}
		at, err := time.Parse(timeKeyLayout, c.Key)
		if err != nil {
			return bad(errBadCursor)
		}
		query.AfterTime, query.AfterID = store.Micros(at), c.ID
	}
	size := defaultPageSize
	if p.PageSize != nil {
		size = int(*p.PageSize)
	}

	items := make([]server.AuditEvent, 0, size)
	more := false
	words := search.Parse(p.Q)
	err := s.store.Read(ctx, func(q store.Queries) error {
		items, more = items[:0], false
		// The names of user actors, for the search.
		people, err := personNamesFor(ctx, q, p.Q)
		if err != nil {
			return err
		}
		for {
			rows, err := q.ListAuditEvents(ctx, query)
			if err != nil {
				return err
			}
			for _, row := range rows {
				query.AfterTime, query.AfterID = row.Time, row.ID
				e := auditView(row)
				actorID, resType, resID := "", "", ""
				if e.Actor.Id != nil {
					actorID = *e.Actor.Id
				}
				if e.Resource != nil {
					resType = e.Resource.Type
					if e.Resource.Id != nil {
						resID = *e.Resource.Id
					}
				}
				if !anyOf(p.Action, e.Action) || !anyOf(p.Outcome, e.Outcome) || !anyOf(p.ActorId, actorID) ||
					!anyOf(p.ResourceType, resType) || !anyOf(p.ResourceId, resID) {
					continue
				}
				if !words.Empty() {
					var actor []string
					if e.Actor.Kind == server.ActorKindUser {
						actor = people[actorID]
					}
					if !words.Match(search.AuditEvent(e, actor)...) {
						continue
					}
				}
				if len(items) == size {
					// One more entry matches: there is a next page.
					more = true
					return nil
				}
				items = append(items, e)
			}
			if len(rows) < query.Limit {
				return nil
			}
		}
	})
	if err != nil {
		return nil, err
	}
	// Who did it, as a person reads it: the user's name as the hub holds
	// it now, read after the page is chosen (the search above matched the
	// same names).
	if err := s.store.Read(ctx, func(q store.Queries) error { return nameAuditActors(ctx, q, items) }); err != nil {
		return nil, err
	}
	var next *string
	if more {
		last := items[len(items)-1]
		b, _ := json.Marshal(cursor{Sig: sig, Key: timeKey(last.Time), ID: last.Id})
		next = ptr(base64.RawURLEncoding.EncodeToString(b))
	}
	return server.ListAuditEvents200JSONResponse{Items: items, NextCursor: next}, nil
}

// GetAuditEvent reads one entry of the audit log.
func (s *Server) GetAuditEvent(ctx context.Context, req server.GetAuditEventRequestObject) (resp server.GetAuditEventResponseObject, err error) {
	err = s.store.Read(ctx, func(q store.Queries) error {
		row, err := q.GetAuditEvent(ctx, req.Id)
		if errors.Is(err, store.ErrNotFound) {
			resp = server.GetAuditEvent404ApplicationProblemPlusJSONResponse(problem(404, "no such audit event"))
			return nil
		}
		if err != nil {
			return err
		}
		e := auditView(row)
		if err := nameActors(ctx, q, &e.Actor); err != nil {
			return err
		}
		resp = server.GetAuditEvent200JSONResponse(e)
		return nil
	})
	return resp, err
}
