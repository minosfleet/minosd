package memory

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/minosfleet/minosd/internal/api/httpapi"
	"github.com/minosfleet/minosd/internal/api/search"
	"github.com/minosfleet/minosd/internal/api/server"
)

// ---------------------------------------------------------------------------
// Users

// CreateUser records a user before their first sign-in.
func (s *Server) CreateUser(_ context.Context, req server.CreateUserRequestObject) (server.CreateUserResponseObject, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	body := clone(*req.Body)
	prev, reqHash, mismatch := s.replay("createUser", req.Params.IdempotencyKey, body)
	if mismatch {
		return server.CreateUser422ApplicationProblemPlusJSONResponse(problem(422, idempotencyMismatch)), nil
	}
	if prev != nil {
		return prev.response.(server.CreateUser201JSONResponse), nil
	}
	for _, u := range s.users {
		if u.Issuer == body.Issuer && u.Subject == body.Subject {
			return server.CreateUser409ApplicationProblemPlusJSONResponse(problem(409, "user "+u.Id+" has this issuer and subject")), nil
		}
	}
	u := &server.User{
		Id:          s.nextID("us"),
		Issuer:      body.Issuer,
		Subject:     body.Subject,
		DisplayName: body.DisplayName,
		Disabled:    body.Disabled,
		CreatedAt:   s.now(),
		Etag:        s.nextETag(),
		Groups:      &[]string{},
		Access:      []server.UserAccess{},
	}
	s.users[u.Id] = u
	s.events.publish(server.ResourceKindUser, u.Id, server.Created, "")
	resp := server.CreateUser201JSONResponse{
		Body: s.userOut(u),
		Headers: server.CreateUser201ResponseHeaders{
			ETag:     quoteETag(u.Etag),
			Location: apiPrefix + "/users/" + u.Id,
		},
	}
	s.remember("createUser", req.Params.IdempotencyKey, reqHash, resp, u.Id)
	return resp, nil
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
func (s *Server) ListUsers(_ context.Context, req server.ListUsersRequestObject) (server.ListUsersResponseObject, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	p := req.Params
	if p.Sort == nil {
		p.Sort = ptr(server.UserSortCreatedAt)
	}
	var items []server.User
	words := search.Parse(p.Q)
	for _, u := range s.users {
		if !anyOf(p.Issuer, u.Issuer) || !anyOf(p.Subject, u.Subject) || (p.Disabled != nil && *p.Disabled != u.Disabled) ||
			!words.Match(search.User(*u)...) {
			continue
		}
		items = append(items, s.userOut(u))
	}
	page, next, err := paginate(items, func(u server.User) string { return u.Id }, userSorts[*p.Sort], signature(p), p.Cursor, p.PageSize)
	if err != nil {
		return server.ListUsers400ApplicationProblemPlusJSONResponse(problem(400, err.Error())), nil
	}
	return server.ListUsers200JSONResponse{Items: nonNil(page), NextCursor: next}, nil
}

// GetUser reads one user.
func (s *Server) GetUser(_ context.Context, req server.GetUserRequestObject) (server.GetUserResponseObject, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	u, ok := s.users[req.Id]
	if !ok {
		return server.GetUser404ApplicationProblemPlusJSONResponse(problem(404, "no such user")), nil
	}
	return server.GetUser200JSONResponse{Body: s.userOut(u), Headers: server.GetUser200ResponseHeaders{ETag: quoteETag(u.Etag)}}, nil
}

// ReplaceUser replaces the fields a client writes, under the same If-Match
// rule as clusters.
func (s *Server) ReplaceUser(_ context.Context, req server.ReplaceUserRequestObject) (server.ReplaceUserResponseObject, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	u, ok := s.users[req.Id]
	if !ok {
		return server.ReplaceUser404ApplicationProblemPlusJSONResponse(problem(404, "no such user")), nil
	}
	want := clone(*req.Body)
	if !sameJSON(want, server.UserReplace{DisplayName: u.DisplayName, Disabled: u.Disabled}) {
		if !matchesIfMatch(req.Params.IfMatch, u.Etag) {
			return server.ReplaceUser412ApplicationProblemPlusJSONResponse(problem(412,
				"If-Match does not match the current etag; read the user again")), nil
		}
		u.DisplayName, u.Disabled = want.DisplayName, want.Disabled
		u.Etag = s.nextETag()
		s.events.publish(server.ResourceKindUser, u.Id, server.Updated, "")
	}
	return server.ReplaceUser200JSONResponse{Body: s.userOut(u), Headers: server.ReplaceUser200ResponseHeaders{ETag: quoteETag(u.Etag)}}, nil
}

// DeleteUser deletes a user with their role bindings and tokens.
func (s *Server) DeleteUser(_ context.Context, req server.DeleteUserRequestObject) (server.DeleteUserResponseObject, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if _, ok := s.users[req.Id]; !ok {
		return server.DeleteUser404ApplicationProblemPlusJSONResponse(problem(404, "no such user")), nil
	}
	delete(s.users, req.Id)
	for id, b := range s.roleBindings {
		if b.Subject.Kind == server.SubjectKindUser && b.Subject.Id == req.Id {
			delete(s.roleBindings, id)
			s.events.publish(server.ResourceKindRoleBinding, id, server.Deleted, "")
		}
	}
	for id, t := range s.tokens {
		if t.CreatedBy != nil && *t.CreatedBy == req.Id {
			delete(s.tokens, id)
			s.events.publish(server.ResourceKindToken, id, server.Deleted, "")
		}
	}
	s.events.publish(server.ResourceKindUser, req.Id, server.Deleted, "")
	return server.DeleteUser204Response{}, nil
}

// SignIn records what a sign-in tells the hub of a user: its time and the
// groups of its claim. This server has no sign-in; tests and a developer
// stand-in call it. Unlike the hub, it believes groups for ever: nothing
// here ages.
func (s *Server) SignIn(userID string, groups []string, at time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	u, ok := s.users[userID]
	if !ok {
		return fmt.Errorf("memory: no user %s", userID)
	}
	shown := slices.Clone(groups)
	slices.Sort(shown)
	state, left := server.Present, int32(0)
	u.LastSignInAt, u.Groups, u.GroupsClaim, u.GroupsLeftOut = ptr(at.UTC()), ptr(nonNil(slices.Compact(shown))), &state, &left
	s.events.publish(server.ResourceKindUser, u.Id, server.Updated, "")
	return nil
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

// ListGroups lists the groups of users' last sign-ins; a disabled user is
// not counted.
func (s *Server) ListGroups(_ context.Context, req server.ListGroupsRequestObject) (server.ListGroupsResponseObject, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	p := req.Params
	if p.Sort == nil {
		p.Sort = ptr(server.GroupSortName)
	}
	seen := map[string]*server.Group{}
	words := search.Parse(p.Q)
	for _, u := range s.users {
		if u.LastSignInAt == nil || u.Groups == nil {
			continue
		}
		for _, name := range *u.Groups {
			if (p.NamePrefix != nil && !strings.HasPrefix(name, *p.NamePrefix)) || !words.Match(search.Group(server.Group{Name: name})...) {
				continue
			}
			g := seen[name]
			if g == nil {
				g = &server.Group{Name: name}
				seen[name] = g
			}
			if u.LastSignInAt.After(g.LastSignInAt) {
				g.LastSignInAt = *u.LastSignInAt
			}
			if !u.Disabled {
				g.Users++
			}
		}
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
// takes no clusters, clusters takes at least one, and each must exist.
func (s *Server) checkScope(scope server.Scope, clusterIDs []string, labels *server.ClusterLabelMatch, binding bool) string {
	if scope != server.ScopeLabels && labels != nil {
		return "clusterLabels must be absent unless scope is labels"
	}
	switch scope {
	case server.ScopeFleet:
		if len(clusterIDs) != 0 {
			return "clusterIds must be empty when scope is fleet"
		}
	case server.ScopeLabels:
		if !binding {
			return "a token takes scope fleet or clusters: what it allows is fixed when it is made"
		}
		if len(clusterIDs) != 0 {
			return "clusterIds must be empty when scope is labels"
		}
		if labels == nil || len(*labels) == 0 || len(*labels) > 16 {
			return "clusterLabels must name 1 to 16 labels when scope is labels"
		}
	case server.ScopeClusters:
		if len(clusterIDs) == 0 {
			return "clusterIds must name at least one cluster when scope is clusters"
		}
		for _, id := range clusterIDs {
			if _, ok := s.clusters[id]; !ok {
				return "no cluster " + id
			}
		}
	}
	return ""
}

// matched returns the clusters a binding of scope labels covers now, sorted.
func (s *Server) matched(labels *server.ClusterLabelMatch) []string {
	out := []string{}
	if labels == nil || len(*labels) == 0 {
		return out
	}
	for id, c := range s.clusters {
		if s.labelsHold(*labels, c.Labels) {
			out = append(out, id)
		}
	}
	slices.Sort(out)
	return out
}

// labelsHold reports whether a cluster's labels hold every label of a
// binding, each with its value.
func (s *Server) labelsHold(want server.ClusterLabelMatch, have *server.Labels) bool {
	if len(want) == 0 || have == nil {
		return false
	}
	for k, v := range want {
		if got, ok := (*have)[k]; !ok || got != v {
			return false
		}
	}
	return true
}

// covers reports whether a binding covers a cluster now.
func (s *Server) covers(b *server.RoleBinding, clusterID string) bool {
	switch b.Scope {
	case server.ScopeFleet:
		return true
	case server.ScopeLabels:
		c, ok := s.clusters[clusterID]
		return ok && b.ClusterLabels != nil && s.labelsHold(*b.ClusterLabels, c.Labels)
	}
	return slices.Contains(b.ClusterIds, clusterID)
}

// adminOnClusters is the hub's refusal: admin is granted on the fleet only.
func adminOnClusters(role server.Role, scope server.Scope) bool {
	return role == server.Admin && scope != server.ScopeFleet
}

const refuseAdminOnClusters = "role admin is granted only with scope fleet: admin manages access, which is a right on the whole fleet; for chosen clusters grant operator"

// bindingOut is a binding as a read shows it.
func bindingOut(b *server.RoleBinding) server.RoleBinding {
	out := clone(*b)
	if adminOnClusters(b.Role, b.Scope) {
		out.NotInEffect = ptr(server.AdminOnClusters)
	}
	return out
}

// userOut is a user as a read shows it, with what their own bindings and
// those of their groups grant. The in-memory server has no bootstrap admin.
func (s *Server) userOut(u *server.User) server.User {
	out := clone(*u)
	out.Access = []server.UserAccess{}
	if u.Disabled {
		return out
	}
	var groups []string
	if u.Groups != nil {
		groups = *u.Groups
	}
	ids := make([]string, 0, len(s.roleBindings))
	for id := range s.roleBindings {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	for _, id := range ids {
		b := s.roleBindings[id]
		if adminOnClusters(b.Role, b.Scope) {
			continue
		}
		a := server.UserAccess{Role: b.Role, Scope: b.Scope, ClusterIds: slices.Clone(b.ClusterIds), RoleBindingId: ptr(b.Id)}
		if b.Scope == server.ScopeLabels {
			a.ClusterIds, a.ClusterLabels = s.matched(b.ClusterLabels), ptr(clone(*b.ClusterLabels))
		}
		switch {
		case b.Subject.Kind == server.SubjectKindUser && b.Subject.Id == u.Id:
			a.Source = server.AccessSourceUser
		case b.Subject.Kind == server.SubjectKindGroup && slices.Contains(groups, b.Subject.Id):
			a.Source, a.Group = server.AccessSourceGroup, ptr(b.Subject.Id)
		default:
			continue
		}
		out.Access = append(out.Access, a)
	}
	return out
}

// CreateRoleBinding grants a role.
func (s *Server) CreateRoleBinding(_ context.Context, req server.CreateRoleBindingRequestObject) (server.CreateRoleBindingResponseObject, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	body := clone(*req.Body)
	prev, reqHash, mismatch := s.replay("createRoleBinding", req.Params.IdempotencyKey, body)
	if mismatch {
		return server.CreateRoleBinding422ApplicationProblemPlusJSONResponse(problem(422, idempotencyMismatch)), nil
	}
	if prev != nil {
		return prev.response.(server.CreateRoleBinding201JSONResponse), nil
	}
	if msg := s.checkScope(body.Scope, body.ClusterIds, body.ClusterLabels, true); msg != "" {
		return server.CreateRoleBinding422ApplicationProblemPlusJSONResponse(problem(422, msg)), nil
	}
	if adminOnClusters(body.Role, body.Scope) {
		return server.CreateRoleBinding422ApplicationProblemPlusJSONResponse(problem(422, refuseAdminOnClusters)), nil
	}
	if body.Subject.Kind == server.SubjectKindUser {
		if _, ok := s.users[body.Subject.Id]; !ok {
			return server.CreateRoleBinding422ApplicationProblemPlusJSONResponse(problem(422, "subject.id names no user")), nil
		}
	}
	b := &server.RoleBinding{
		Id:         s.nextID("rb"),
		Subject:    body.Subject,
		Role:       body.Role,
		Scope:      body.Scope,
		ClusterIds: body.ClusterIds,
		CreatedAt:  s.now(),
		Etag:       s.nextETag(),
	}
	if body.Scope == server.ScopeLabels {
		b.ClusterLabels = body.ClusterLabels
	}
	s.roleBindings[b.Id] = b
	s.events.publish(server.ResourceKindRoleBinding, b.Id, server.Created, "")
	resp := server.CreateRoleBinding201JSONResponse{
		Body: bindingOut(b),
		Headers: server.CreateRoleBinding201ResponseHeaders{
			ETag:     quoteETag(b.Etag),
			Location: apiPrefix + "/role-bindings/" + b.Id,
		},
	}
	s.remember("createRoleBinding", req.Params.IdempotencyKey, reqHash, resp, b.Id)
	return resp, nil
}

var roleBindingSorts = map[server.RoleBindingSort]sortSpec[server.RoleBinding]{
	server.RoleBindingSortCreatedAt:      {key: func(b server.RoleBinding) string { return timeKey(b.CreatedAt) }},
	server.RoleBindingSortMinusCreatedAt: {key: func(b server.RoleBinding) string { return timeKey(b.CreatedAt) }, desc: true},
}

// ListRoleBindings lists role bindings.
func (s *Server) ListRoleBindings(_ context.Context, req server.ListRoleBindingsRequestObject) (server.ListRoleBindingsResponseObject, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	p := req.Params
	if p.Sort == nil {
		p.Sort = ptr(server.RoleBindingSortCreatedAt)
	}
	var items []server.RoleBinding
	words := search.Parse(p.Q)
	for _, b := range s.roleBindings {
		// A fleet binding covers every cluster; any other covers those it lists.
		covers := p.ClusterId == nil || len(*p.ClusterId) == 0 || slices.ContainsFunc(*p.ClusterId, func(id string) bool { return s.covers(b, id) })
		if !anyOf(p.SubjectKind, b.Subject.Kind) || !anyOf(p.SubjectId, b.Subject.Id) || !anyOf(p.Role, b.Role) || !covers {
			continue
		}
		if !words.Empty() {
			subject := s.personNames(b.Subject.Kind == server.SubjectKindUser, b.Subject.Id)
			var clusters []string
			for _, id := range b.ClusterIds {
				clusters = append(clusters, s.clusterName(id))
			}
			if b.ClusterLabels != nil {
				for k, v := range *b.ClusterLabels {
					clusters = append(clusters, k+"="+v)
				}
			}
			if !words.Match(search.RoleBinding(*b, subject, clusters)...) {
				continue
			}
		}
		items = append(items, bindingOut(b))
	}
	page, next, err := paginate(items, func(b server.RoleBinding) string { return b.Id }, roleBindingSorts[*p.Sort], signature(p), p.Cursor, p.PageSize)
	if err != nil {
		return server.ListRoleBindings400ApplicationProblemPlusJSONResponse(problem(400, err.Error())), nil
	}
	return server.ListRoleBindings200JSONResponse{Items: nonNil(page), NextCursor: next}, nil
}

// GetRoleBinding reads one role binding.
func (s *Server) GetRoleBinding(_ context.Context, req server.GetRoleBindingRequestObject) (server.GetRoleBindingResponseObject, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	b, ok := s.roleBindings[req.Id]
	if !ok {
		return server.GetRoleBinding404ApplicationProblemPlusJSONResponse(problem(404, "no such role binding")), nil
	}
	return server.GetRoleBinding200JSONResponse{Body: bindingOut(b), Headers: server.GetRoleBinding200ResponseHeaders{ETag: quoteETag(b.Etag)}}, nil
}

// ReplaceRoleBinding replaces role and scope, under the same If-Match rule as
// clusters.
func (s *Server) ReplaceRoleBinding(_ context.Context, req server.ReplaceRoleBindingRequestObject) (server.ReplaceRoleBindingResponseObject, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	b, ok := s.roleBindings[req.Id]
	if !ok {
		return server.ReplaceRoleBinding404ApplicationProblemPlusJSONResponse(problem(404, "no such role binding")), nil
	}
	want := clone(*req.Body)
	if !sameJSON(want, server.RoleBindingReplace{Role: b.Role, Scope: b.Scope, ClusterIds: b.ClusterIds, ClusterLabels: b.ClusterLabels}) {
		if !matchesIfMatch(req.Params.IfMatch, b.Etag) {
			return server.ReplaceRoleBinding412ApplicationProblemPlusJSONResponse(problem(412,
				"If-Match does not match the current etag; read the role binding again")), nil
		}
		if msg := s.checkScope(want.Scope, want.ClusterIds, want.ClusterLabels, true); msg != "" {
			return server.ReplaceRoleBinding422ApplicationProblemPlusJSONResponse(problem(422, msg)), nil
		}
		if adminOnClusters(want.Role, want.Scope) {
			return server.ReplaceRoleBinding422ApplicationProblemPlusJSONResponse(problem(422, refuseAdminOnClusters)), nil
		}
		b.Role, b.Scope, b.ClusterIds, b.ClusterLabels = want.Role, want.Scope, want.ClusterIds, nil
		if want.Scope == server.ScopeLabels {
			b.ClusterLabels = want.ClusterLabels
		}
		b.Etag = s.nextETag()
		s.events.publish(server.ResourceKindRoleBinding, b.Id, server.Updated, "")
	}
	return server.ReplaceRoleBinding200JSONResponse{Body: bindingOut(b), Headers: server.ReplaceRoleBinding200ResponseHeaders{ETag: quoteETag(b.Etag)}}, nil
}

// DeleteRoleBinding removes a grant.
func (s *Server) DeleteRoleBinding(_ context.Context, req server.DeleteRoleBindingRequestObject) (server.DeleteRoleBindingResponseObject, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if _, ok := s.roleBindings[req.Id]; !ok {
		return server.DeleteRoleBinding404ApplicationProblemPlusJSONResponse(problem(404, "no such role binding")), nil
	}
	delete(s.roleBindings, req.Id)
	s.events.publish(server.ResourceKindRoleBinding, req.Id, server.Deleted, "")
	return server.DeleteRoleBinding204Response{}, nil
}

// ---------------------------------------------------------------------------
// Tokens

// CreateToken issues a token. Its secret value is in this response only; the
// server keeps its hash. Nothing authenticates with it here: sign-in and the
// check that a token grants no more than its creator holds are the hub's.
func (s *Server) CreateToken(_ context.Context, req server.CreateTokenRequestObject) (server.CreateTokenResponseObject, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	body := clone(*req.Body)
	prev, reqHash, mismatch := s.replay("createToken", req.Params.IdempotencyKey, body)
	if mismatch {
		return server.CreateToken422ApplicationProblemPlusJSONResponse(problem(422, idempotencyMismatch)), nil
	}
	if prev != nil {
		return server.CreateToken409ApplicationProblemPlusJSONResponse(problem(409, fmt.Sprintf(
			"token %s was created by the first request with this Idempotency-Key; its secret is shown only once, so delete it and create another", prev.createdID))), nil
	}
	now := s.now()
	if ttl := body.ExpiresAt.Sub(now); ttl <= 0 || ttl > tokenMaxTTL {
		return server.CreateToken422ApplicationProblemPlusJSONResponse(problem(422, "expiresAt must be in the future and at most 366 days from now")), nil
	}
	if msg := s.checkScope(body.Scope, body.ClusterIds, nil, false); msg != "" {
		return server.CreateToken422ApplicationProblemPlusJSONResponse(problem(422, msg)), nil
	}
	if body.Limit != nil && (*body.Limit != server.TokenLimitDescription || body.Role != server.Operator || body.Scope != server.ScopeClusters || len(body.ClusterIds) != 1) {
		return server.CreateToken422ApplicationProblemPlusJSONResponse(problem(422, "a token limited to a description is of role operator and scope clusters, with exactly one cluster")), nil
	}
	secret, hash := newSecret("minosd_token_")
	t := &token{
		Token: server.Token{
			Id:          s.nextID("tk"),
			Description: body.Description,
			Role:        body.Role,
			Scope:       body.Scope,
			ClusterIds:  body.ClusterIds,
			ExpiresAt:   body.ExpiresAt.UTC(),
			CreatedAt:   now,
			Kind:        server.Api,
			Limit:       body.Limit,
		},
		hash: hash,
	}
	s.tokens[t.Id] = t
	s.remember("createToken", req.Params.IdempotencyKey, reqHash, nil, t.Id)
	s.events.publish(server.ResourceKindToken, t.Id, server.Created, "")

	v := clone(t.Token)
	return server.CreateToken201JSONResponse{
		Body: server.TokenIssued{
			Id:          v.Id,
			Description: v.Description,
			Role:        v.Role,
			Scope:       v.Scope,
			Kind:        v.Kind,
			ClusterIds:  v.ClusterIds,
			ExpiresAt:   v.ExpiresAt,
			CreatedAt:   v.CreatedAt,
			Limit:       v.Limit,
			Secret:      secret,
		},
		Headers: server.CreateToken201ResponseHeaders{CacheControl: "no-store", Location: apiPrefix + "/tokens/" + t.Id},
	}, nil
}

var tokenSorts = map[server.TokenSort]sortSpec[server.Token]{
	server.TokenSortCreatedAt:      {key: func(t server.Token) string { return timeKey(t.CreatedAt) }},
	server.TokenSortMinusCreatedAt: {key: func(t server.Token) string { return timeKey(t.CreatedAt) }, desc: true},
	server.TokenSortExpiresAt:      {key: func(t server.Token) string { return timeKey(t.ExpiresAt) }},
	server.TokenSortMinusExpiresAt: {key: func(t server.Token) string { return timeKey(t.ExpiresAt) }, desc: true},
}

// ListTokens lists tokens, without their secret values.
func (s *Server) ListTokens(_ context.Context, req server.ListTokensRequestObject) (server.ListTokensResponseObject, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	p := req.Params
	if p.Sort == nil {
		p.Sort = ptr(server.TokenSortCreatedAt)
	}
	var items []server.Token
	for _, t := range s.tokens {
		createdBy := ""
		if t.CreatedBy != nil {
			createdBy = *t.CreatedBy
		}
		if !anyOf(p.Role, t.Role) || (p.CreatedBy != nil && len(*p.CreatedBy) > 0 && !anyOf(p.CreatedBy, createdBy)) {
			continue
		}
		items = append(items, clone(t.Token))
	}
	page, next, err := paginate(items, func(t server.Token) string { return t.Id }, tokenSorts[*p.Sort], signature(p), p.Cursor, p.PageSize)
	if err != nil {
		return server.ListTokens400ApplicationProblemPlusJSONResponse(problem(400, err.Error())), nil
	}
	return server.ListTokens200JSONResponse{Items: nonNil(page), NextCursor: next}, nil
}

// GetToken reads one token, without its secret value.
func (s *Server) GetToken(_ context.Context, req server.GetTokenRequestObject) (server.GetTokenResponseObject, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	t, ok := s.tokens[req.Id]
	if !ok {
		return server.GetToken404ApplicationProblemPlusJSONResponse(problem(404, "no such token")), nil
	}
	return server.GetToken200JSONResponse(clone(t.Token)), nil
}

// DeleteToken revokes a token.
func (s *Server) DeleteToken(_ context.Context, req server.DeleteTokenRequestObject) (server.DeleteTokenResponseObject, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if _, ok := s.tokens[req.Id]; !ok {
		return server.DeleteToken404ApplicationProblemPlusJSONResponse(problem(404, "no such token")), nil
	}
	delete(s.tokens, req.Id)
	s.events.publish(server.ResourceKindToken, req.Id, server.Deleted, "")
	return server.DeleteToken204Response{}, nil
}

// ---------------------------------------------------------------------------
// The caller

// Developer is the one caller of the in-memory server, which checks no
// credential: everyone is this person, and may do everything.
const Developer = "developer"

// GetMe answers that the caller is the developer, a person who is admin of
// the whole fleet. It is not a sign-in: this server has none.
func (s *Server) GetMe(context.Context, server.GetMeRequestObject) (server.GetMeResponseObject, error) {
	return server.GetMe200JSONResponse{
		Kind:   server.CallerKindUser,
		UserId: "us-" + Developer,
		Person: &server.CallerPerson{Issuer: "https://in-memory.invalid", Subject: Developer, DisplayName: ptr("Developer"), Groups: []string{}},
		Grants: []server.Grant{{Role: server.Admin, Scope: server.ScopeFleet, ClusterIds: []string{}}},
		// A time fixed when the server is made, so that two reads give the
		// same answer.
		ExpiresAt: s.started.Add(24 * time.Hour),
	}, nil
}

// ---------------------------------------------------------------------------
// Audit log

// Audit appends an entry for a call that changed something or tried to. The
// HTTP layer reports only calls whose credential was accepted, with bounded
// strings. The actor is anonymous: this server has no sign-in.
func (s *Server) Audit(_ context.Context, call httpapi.Call) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	outcome := server.AuditOutcomeSuccess
	switch {
	case call.Status == 401 || call.Status == 403:
		outcome = server.AuditOutcomeDenied
	case call.Status >= 400:
		outcome = server.AuditOutcomeFailed
	}
	e := &server.AuditEvent{
		Id:      s.nextID("au"),
		Time:    s.now(),
		Actor:   server.Actor{Kind: server.ActorKindAnonymous},
		Action:  call.OperationID,
		Outcome: outcome,
		Status:  int32(call.Status),
	}
	if call.ResourceType != "" {
		e.Resource = &server.AuditResource{Type: call.ResourceType}
		if call.ResourceID != "" {
			e.Resource.Id = ptr(call.ResourceID)
		}
	}
	if call.SourceAddress != "" {
		e.SourceAddress = ptr(call.SourceAddress)
	}
	if call.UserAgent != "" {
		e.UserAgent = ptr(call.UserAgent)
	}
	s.audit[e.Id] = e
	s.events.publish(server.ResourceKindAuditEvent, e.Id, server.Created, "")
	return nil
}

// personNames are the display name and e-mail address of a user, for the
// search; none when the subject or actor is not a user.
func (s *Server) personNames(user bool, id string) []string {
	u := s.users[id]
	if !user || u == nil {
		return nil
	}
	var out []string
	for _, v := range []*string{u.DisplayName, u.Email} {
		if v != nil {
			out = append(out, *v)
		}
	}
	return out
}

var auditSorts = map[server.AuditEventSort]sortSpec[server.AuditEvent]{
	server.Time:      {key: func(e server.AuditEvent) string { return timeKey(e.Time) }},
	server.MinusTime: {key: func(e server.AuditEvent) string { return timeKey(e.Time) }, desc: true},
}

// ListAuditEvents lists the audit log.
func (s *Server) ListAuditEvents(_ context.Context, req server.ListAuditEventsRequestObject) (server.ListAuditEventsResponseObject, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	p := req.Params
	if p.Sort == nil {
		p.Sort = ptr(server.MinusTime)
	}
	var items []server.AuditEvent
	words := search.Parse(p.Q)
	for _, e := range s.audit {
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
		if !anyOf(p.Action, e.Action) || !anyOf(p.Outcome, e.Outcome) || !inWindow(e.Time, p.Since, p.Until) ||
			!anyOf(p.ActorId, actorID) || !anyOf(p.ResourceType, resType) || !anyOf(p.ResourceId, resID) {
			continue
		}
		if !words.Empty() {
			if !words.Match(search.AuditEvent(*e, s.personNames(e.Actor.Kind == server.ActorKindUser, actorID))...) {
				continue
			}
		}
		items = append(items, clone(*e))
	}
	page, next, err := paginate(items, func(e server.AuditEvent) string { return e.Id }, auditSorts[*p.Sort], signature(p), p.Cursor, p.PageSize)
	if err != nil {
		return server.ListAuditEvents400ApplicationProblemPlusJSONResponse(problem(400, err.Error())), nil
	}
	return server.ListAuditEvents200JSONResponse{Items: nonNil(page), NextCursor: next}, nil
}

// GetAuditEvent reads one entry of the audit log.
func (s *Server) GetAuditEvent(_ context.Context, req server.GetAuditEventRequestObject) (server.GetAuditEventResponseObject, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	e, ok := s.audit[req.Id]
	if !ok {
		return server.GetAuditEvent404ApplicationProblemPlusJSONResponse(problem(404, "no such audit event")), nil
	}
	return server.GetAuditEvent200JSONResponse(clone(*e)), nil
}

// ExchangeLoginCode refuses every code: the in-memory server has no sign-in,
// so it never made one.
func (s *Server) ExchangeLoginCode(_ context.Context, _ server.ExchangeLoginCodeRequestObject) (server.ExchangeLoginCodeResponseObject, error) {
	return server.ExchangeLoginCode400ApplicationProblemPlusJSONResponse(problem(400,
		"the login code is not valid: it is unknown, used, expired, or not for this verifier and port; run minosctl login again")), nil
}

// ListClusterAccess lists the users and groups whose role bindings cover a
// cluster now, as the hub does. The in-memory server has no bootstrap admin
// and decides no permission.
func (s *Server) ListClusterAccess(_ context.Context, req server.ListClusterAccessRequestObject) (server.ListClusterAccessResponseObject, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if _, ok := s.clusters[req.ClusterId]; !ok {
		return server.ListClusterAccess404ApplicationProblemPlusJSONResponse(problem(404, "no such cluster")), nil
	}
	rank := map[server.Role]int{server.Admin: 0, server.Operator: 1, server.Viewer: 2}
	ids := make([]string, 0, len(s.roleBindings))
	for id := range s.roleBindings {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	byKey := map[string]*server.ClusterAccessEntry{}
	var keys []string
	for _, id := range ids {
		b := s.roleBindings[id]
		if adminOnClusters(b.Role, b.Scope) || !s.covers(b, req.ClusterId) {
			continue
		}
		name := ""
		if b.Subject.Kind == server.SubjectKindUser {
			u, ok := s.users[b.Subject.Id]
			if !ok || u.Disabled {
				continue
			}
			if u.DisplayName != nil {
				name = *u.DisplayName
			} else if u.Email != nil {
				name = *u.Email
			}
		}
		k := string(b.Subject.Kind) + ":" + b.Subject.Id
		e, ok := byKey[k]
		if !ok {
			e = &server.ClusterAccessEntry{Subject: b.Subject, Role: b.Role}
			if name != "" {
				e.Name = ptr(name)
			}
			byKey[k] = e
			keys = append(keys, k)
		}
		src := server.AccessSourceUser
		if b.Subject.Kind == server.SubjectKindGroup {
			src = server.AccessSourceGroup
		}
		from := server.ClusterAccessSource{Source: src, Role: b.Role, Scope: b.Scope, RoleBindingId: ptr(b.Id)}
		if b.ClusterLabels != nil {
			from.ClusterLabels = ptr(clone(*b.ClusterLabels))
		}
		e.From = append(e.From, from)
		if rank[b.Role] < rank[e.Role] {
			e.Role = b.Role
		}
	}
	items := make([]server.ClusterAccessEntry, 0, len(keys))
	for _, k := range keys {
		e := byKey[k]
		slices.SortStableFunc(e.From, func(a, b server.ClusterAccessSource) int { return rank[a.Role] - rank[b.Role] })
		items = append(items, *e)
	}
	p := req.Params
	if p.Sort == nil {
		p.Sort = ptr(server.HighestRole)
	}
	key := func(e server.ClusterAccessEntry) string { return fmt.Sprint(rank[e.Role]) }
	spec := map[server.ClusterAccessSort]sortSpec[server.ClusterAccessEntry]{
		server.HighestRole: {key: key}, server.MinusHighestRole: {key: key, desc: true}}[*p.Sort]
	page, next, err := paginate(items, func(e server.ClusterAccessEntry) string { return string(e.Subject.Kind) + ":" + e.Subject.Id },
		spec, signature(p, req.ClusterId), p.Cursor, p.PageSize)
	if err != nil {
		return server.ListClusterAccess400ApplicationProblemPlusJSONResponse(problem(400, err.Error())), nil
	}
	return server.ListClusterAccess200JSONResponse{Items: nonNil(page), NextCursor: next}, nil
}
