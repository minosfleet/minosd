package memory

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/minosfleet/minosd/internal/api/search"
	"github.com/minosfleet/minosd/internal/api/server"
)

const apiPrefix = "/api/v1alpha1"

func (s *Server) nameInUse(name, except string) bool {
	for id, c := range s.clusters {
		if c.Name == name && id != except {
			return true
		}
	}
	return false
}

// CreateCluster creates a pending cluster.
func (s *Server) CreateCluster(_ context.Context, req server.CreateClusterRequestObject) (server.CreateClusterResponseObject, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	body := clone(*req.Body)
	prev, reqHash, mismatch := s.replay("createCluster", req.Params.IdempotencyKey, body)
	if mismatch {
		return server.CreateCluster422ApplicationProblemPlusJSONResponse(problem(422, idempotencyMismatch)), nil
	}
	if prev != nil {
		return prev.response.(server.CreateCluster201JSONResponse), nil
	}
	if badLabelKey(body.Labels) {
		return server.CreateCluster422ApplicationProblemPlusJSONResponse(problem(422, labelKeyProblem)), nil
	}
	if s.nameInUse(body.Name, "") {
		return server.CreateCluster409ApplicationProblemPlusJSONResponse(problem(409, "a cluster named "+body.Name+" exists")), nil
	}

	apply := server.Report
	if body.Apply != nil {
		apply = *body.Apply
	}
	c := &server.Cluster{
		Id:          s.nextID("cl"),
		Name:        body.Name,
		Description: body.Description,
		Labels:      body.Labels,
		Apply:       &apply,
		CreatedAt:   s.now(),
		Etag:        s.nextETag(),
		Attachment:  server.Attachment{State: server.AttachmentStatePending, Mode: server.Observe},
		LeadBy:      server.LeadByHub,
	}
	s.clusters[c.Id] = c
	s.events.publish(server.ResourceKindCluster, c.Id, server.Created, c.Id)

	resp := server.CreateCluster201JSONResponse{
		Body: clone(*c),
		Headers: server.CreateCluster201ResponseHeaders{
			ETag:     quoteETag(c.Etag),
			Location: apiPrefix + "/clusters/" + c.Id,
		},
	}
	s.remember("createCluster", req.Params.IdempotencyKey, reqHash, resp, c.Id)
	return resp, nil
}

var clusterSorts = map[server.ClusterSort]sortSpec[server.Cluster]{
	server.ClusterSortName:           {key: func(c server.Cluster) string { return c.Name }},
	server.ClusterSortMinusName:      {key: func(c server.Cluster) string { return c.Name }, desc: true},
	server.ClusterSortCreatedAt:      {key: func(c server.Cluster) string { return timeKey(c.CreatedAt) }},
	server.ClusterSortMinusCreatedAt: {key: func(c server.Cluster) string { return timeKey(c.CreatedAt) }, desc: true},
}

// ListClusters lists clusters.
func (s *Server) ListClusters(_ context.Context, req server.ListClustersRequestObject) (server.ListClustersResponseObject, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	p := req.Params
	if p.Sort == nil {
		p.Sort = ptr(server.ClusterSortName)
	}
	var items []server.Cluster
	words := search.Parse(p.Q)
	for _, c := range s.clusters {
		health := server.HealthStatusUnknown
		var versions []string
		if c.Observed != nil {
			health, versions = c.Observed.Health, c.Observed.TalosVersions
		}
		if !anyOf(p.Name, c.Name) || !matchLabels(p.Label, c.Labels) || !anyOf(p.AttachmentState, c.Attachment.State) ||
			!anyOf(p.Health, health) || !anyOf(p.Mode, c.Attachment.Mode) || !anyOfList(p.TalosVersion, versions) ||
			!words.Match(search.Cluster(*c)...) {
			continue
		}
		items = append(items, clone(*c))
	}
	page, next, err := paginate(items, func(c server.Cluster) string { return c.Id }, clusterSorts[*p.Sort], signature(p), p.Cursor, p.PageSize)
	if err != nil {
		return server.ListClusters400ApplicationProblemPlusJSONResponse(problem(400, err.Error())), nil
	}
	for i := range page {
		s.withIntentCounts(&page[i])
	}
	return server.ListClusters200JSONResponse{Items: nonNil(page), NextCursor: next}, nil
}

// anyOfList reports whether a repeated filter allows at least one of values.
func anyOfList(filter *[]string, values []string) bool {
	if filter == nil || len(*filter) == 0 {
		return true
	}
	for _, v := range values {
		if slices.Contains(*filter, v) {
			return true
		}
	}
	return false
}

func nonNil[T any](items []T) []T {
	if items == nil {
		return []T{}
	}
	return items
}

// GetCluster reads one cluster.
func (s *Server) GetCluster(_ context.Context, req server.GetClusterRequestObject) (server.GetClusterResponseObject, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	c, ok := s.clusters[req.Id]
	if !ok {
		return server.GetCluster404ApplicationProblemPlusJSONResponse(problem(404, "no such cluster")), nil
	}
	body := clone(*c)
	s.withIntentCounts(&body)
	return server.GetCluster200JSONResponse{
		Body:    body,
		Headers: server.GetCluster200ResponseHeaders{ETag: quoteETag(c.Etag)},
	}, nil
}

// ReplaceCluster replaces the fields a client writes. If-Match must name the
// current tag. When it does not, but the cluster already is what the request
// asks for, the request has in effect succeeded and gets 200 (RFC 9110,
// section 13.1.1): the same request sent twice gives the same result.
func (s *Server) ReplaceCluster(_ context.Context, req server.ReplaceClusterRequestObject) (server.ReplaceClusterResponseObject, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	c, ok := s.clusters[req.Id]
	if !ok {
		return server.ReplaceCluster404ApplicationProblemPlusJSONResponse(problem(404, "no such cluster")), nil
	}
	want := clone(*req.Body)
	// Absent is report: a client that does not send it switches requests
	// off, never on.
	if want.Apply == nil {
		want.Apply = ptr(server.Report)
	}
	unchanged := sameJSON(want, server.ClusterReplace{Name: c.Name, Description: c.Description, Labels: c.Labels, Apply: ptr(applySettingOf(c))})
	if !unchanged {
		if !matchesIfMatch(req.Params.IfMatch, c.Etag) {
			return server.ReplaceCluster412ApplicationProblemPlusJSONResponse(problem(412,
				"If-Match does not match the current etag; read the cluster again")), nil
		}
		if badLabelKey(want.Labels) {
			return server.ReplaceCluster422ApplicationProblemPlusJSONResponse(problem(422, labelKeyProblem)), nil
		}
		if s.nameInUse(want.Name, c.Id) {
			return server.ReplaceCluster409ApplicationProblemPlusJSONResponse(problem(409, "a cluster named "+want.Name+" exists")), nil
		}
		if *want.Apply == server.Report && applySettingOf(c) != server.Report {
			s.cancelOpen(c.Id)
		}
		c.Name, c.Description, c.Labels, c.Apply = want.Name, want.Description, want.Labels, want.Apply
		c.Etag = s.nextETag()
		s.events.publish(server.ResourceKindCluster, c.Id, server.Updated, c.Id)
	}
	body := clone(*c)
	s.withLead(&body)
	return server.ReplaceCluster200JSONResponse{
		Body:    body,
		Headers: server.ReplaceCluster200ResponseHeaders{ETag: quoteETag(c.Etag)},
	}, nil
}

// DeleteCluster detaches a cluster from the hub side: its join tokens and
// everything observed of it are forgotten. The join tokens go under the same
// lock as the cluster, so none of them can be used once the cluster is gone.
func (s *Server) DeleteCluster(_ context.Context, req server.DeleteClusterRequestObject) (server.DeleteClusterResponseObject, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if _, ok := s.clusters[req.Id]; !ok {
		return server.DeleteCluster404ApplicationProblemPlusJSONResponse(problem(404, "no such cluster")), nil
	}
	for _, r := range s.applyRequests {
		if r.ClusterId == req.Id && !applyFinal(r.State) {
			return server.DeleteCluster409ApplicationProblemPlusJSONResponse(problem(409, "the cluster has an apply request that is not finished; cancel it and wait for its end")), nil
		}
	}
	if s.openUpgradeOf(req.Id) {
		return server.DeleteCluster409ApplicationProblemPlusJSONResponse(problem(409, "the cluster has an upgrade request that is not finished; cancel it and wait for its end")), nil
	}
	delete(s.clusters, req.Id)
	// Each removed join token is announced, as a revoke of it would be: a
	// client that shows join tokens is told they are gone.
	var revoked []string
	for id, t := range s.joinTokens {
		if t.ClusterId == req.Id {
			delete(s.joinTokens, id)
			revoked = append(revoked, id)
		}
	}
	slices.Sort(revoked)
	for _, id := range revoked {
		s.events.publish(server.ResourceKindJoinToken, id, server.Deleted, req.Id)
	}
	var links []string
	for id, l := range s.attachLinks {
		if l.ClusterId == req.Id {
			delete(s.attachLinks, id)
			links = append(links, id)
		}
	}
	slices.Sort(links)
	for _, id := range links {
		s.events.publish(server.ResourceKindAttachLink, id, server.Deleted, req.Id)
	}
	s.forgetObserved(req.Id)
	s.forgetNotifications(req.Id)
	for id, ci := range s.configImports {
		if ci.view.ClusterId == req.Id {
			delete(s.configImports, id)
		}
	}
	delete(s.agentImports, req.Id)
	delete(s.health, req.Id)
	delete(s.components, req.Id)
	delete(s.settings, req.Id)
	delete(s.rewrite, req.Id)
	delete(s.intents, req.Id)
	delete(s.descriptions, req.Id)
	delete(s.leads, req.Id)
	delete(s.descriptionVersions, req.Id)
	delete(s.intentVersions, req.Id)
	delete(s.intentHistory, req.Id)
	delete(s.intentLayers, req.Id)
	delete(s.intentReports, req.Id)
	for id, r := range s.applyRequests {
		if r.ClusterId == req.Id {
			delete(s.applyRequests, id)
		}
	}
	for id, r := range s.upgradeRequests {
		if r.ClusterId == req.Id {
			delete(s.upgradeRequests, id)
		}
	}
	delete(s.agentUpgrades, req.Id)
	delete(s.agentSchematic, req.Id)
	delete(s.agentKubernetes, req.Id)
	delete(s.agentSteps, req.Id)
	delete(s.agentChecks, req.Id)
	for id, c := range s.upgradeChecks {
		if c.ClusterId == req.Id {
			delete(s.upgradeChecks, id)
		}
	}
	for id, ch := range s.changes {
		if ch.ClusterId == req.Id {
			delete(s.changes, id)
		}
	}
	s.events.publish(server.ResourceKindCluster, req.Id, server.Deleted, req.Id)
	return server.DeleteCluster204Response{}, nil
}

// RefreshCluster starts a refresh and returns at once with the operation.
func (s *Server) RefreshCluster(_ context.Context, req server.RefreshClusterRequestObject) (server.RefreshClusterResponseObject, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if _, ok := s.clusters[req.ClusterId]; !ok {
		return server.RefreshCluster404ApplicationProblemPlusJSONResponse(problem(404, "no such cluster")), nil
	}
	prev, reqHash, mismatch := s.replay("refreshCluster/"+req.ClusterId, req.Params.IdempotencyKey)
	if mismatch {
		return server.RefreshCluster422ApplicationProblemPlusJSONResponse(problem(422, idempotencyMismatch)), nil
	}
	if prev != nil {
		return prev.response.(server.RefreshCluster202JSONResponse), nil
	}
	now := s.now()
	op := &server.Operation{
		Id:         s.nextID("op"),
		Kind:       server.Refresh,
		TargetType: "clusters",
		TargetId:   req.ClusterId,
		State:      server.OperationStatePending,
		CreatedAt:  now,
		UpdatedAt:  now,
	}
	s.operations[op.Id] = op
	s.events.publish(server.ResourceKindOperation, op.Id, server.Created, req.ClusterId)
	go s.runRefresh(op.Id)

	resp := server.RefreshCluster202JSONResponse{
		Body:    clone(*op),
		Headers: server.RefreshCluster202ResponseHeaders{Location: apiPrefix + "/operations/" + op.Id},
	}
	s.remember("refreshCluster/"+req.ClusterId, req.Params.IdempotencyKey, reqHash, resp, op.Id)
	return resp, nil
}

// runRefresh moves a refresh operation through its states. Here a refresh
// succeeds when the cluster has a connected agent: this server has no agent
// link to ask for a report.
func (s *Server) runRefresh(opID string) {
	s.step(opID, func(op *server.Operation) { op.State = server.OperationStateRunning })
	s.step(opID, func(op *server.Operation) {
		c, ok := s.clusters[op.TargetId]
		switch {
		case !ok:
			op.Error = ptr(problem(404, "the cluster was detached during the refresh"))
			op.State = server.OperationStateFailed
		case c.Attachment.State != server.AttachmentStateConnected:
			op.Error = ptr(problem(409, "the cluster has no connected agent"))
			op.State = server.OperationStateFailed
		default:
			op.State = server.OperationStateSucceeded
		}
	})
}

func (s *Server) step(opID string, change func(*server.Operation)) {
	time.Sleep(s.refreshStep)
	s.mu.Lock()
	defer s.mu.Unlock()
	op := s.operations[opID]
	change(op)
	op.UpdatedAt = s.now()
	s.events.publish(server.ResourceKindOperation, op.Id, server.Updated, op.TargetId)
}

// ---------------------------------------------------------------------------
// Join tokens

// CreateJoinToken issues a single-use join token. Its secret value is in this
// response only; the server keeps its hash.
func (s *Server) CreateJoinToken(_ context.Context, req server.CreateJoinTokenRequestObject) (server.CreateJoinTokenResponseObject, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if _, ok := s.clusters[req.ClusterId]; !ok {
		return server.CreateJoinToken404ApplicationProblemPlusJSONResponse(problem(404, "no such cluster")), nil
	}
	scope := "createJoinToken/" + req.ClusterId
	prev, reqHash, mismatch := s.replay(scope, req.Params.IdempotencyKey, req.Body)
	if mismatch {
		return server.CreateJoinToken422ApplicationProblemPlusJSONResponse(problem(422, idempotencyMismatch)), nil
	}
	if prev != nil {
		return server.CreateJoinToken409ApplicationProblemPlusJSONResponse(problem(409, fmt.Sprintf(
			"join token %s was created by the first request with this Idempotency-Key; its secret is shown only once, so revoke it and create another", prev.createdID))), nil
	}
	now := s.now()
	ttl := req.Body.ExpiresAt.Sub(now)
	if ttl < joinTokenMinTTL || ttl > joinTokenMaxTTL {
		return server.CreateJoinToken422ApplicationProblemPlusJSONResponse(problem(422,
			"expiresAt must be at least one minute and at most 24 hours from now")), nil
	}
	secret, hash := newSecret("minosd_join_")
	t := &joinToken{
		JoinToken: server.JoinToken{
			Id:        s.nextID("jt"),
			ClusterId: req.ClusterId,
			ExpiresAt: req.Body.ExpiresAt.UTC(),
			CreatedAt: now,
			State:     server.Active,
		},
		hash: hash,
	}
	s.joinTokens[t.Id] = t
	s.remember(scope, req.Params.IdempotencyKey, reqHash, nil, t.Id)
	s.events.publish(server.ResourceKindJoinToken, t.Id, server.Created, t.ClusterId)

	return server.CreateJoinToken201JSONResponse{
		Body: server.JoinTokenIssued{
			Id:        t.Id,
			ClusterId: t.ClusterId,
			ExpiresAt: t.ExpiresAt,
			CreatedAt: t.CreatedAt,
			State:     t.State,
			Secret:    secret,
		},
		Headers: server.CreateJoinToken201ResponseHeaders{CacheControl: "no-store", Location: apiPrefix + "/clusters/" + t.ClusterId + "/join-tokens/" + t.Id},
	}, nil
}

// joinTokenView is a join token as reads show it, with its state brought up
// to date.
func (s *Server) joinTokenView(t *joinToken) server.JoinToken {
	v := clone(t.JoinToken)
	if v.State == server.Active && !s.now().Before(v.ExpiresAt) {
		v.State = server.Expired
	}
	return v
}

var joinTokenSorts = map[server.JoinTokenSort]sortSpec[server.JoinToken]{
	server.JoinTokenSortCreatedAt:      {key: func(t server.JoinToken) string { return timeKey(t.CreatedAt) }},
	server.JoinTokenSortMinusCreatedAt: {key: func(t server.JoinToken) string { return timeKey(t.CreatedAt) }, desc: true},
	server.JoinTokenSortExpiresAt:      {key: func(t server.JoinToken) string { return timeKey(t.ExpiresAt) }},
	server.JoinTokenSortMinusExpiresAt: {key: func(t server.JoinToken) string { return timeKey(t.ExpiresAt) }, desc: true},
}

// ListJoinTokens lists the join tokens of a cluster.
func (s *Server) ListJoinTokens(_ context.Context, req server.ListJoinTokensRequestObject) (server.ListJoinTokensResponseObject, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if _, ok := s.clusters[req.ClusterId]; !ok {
		return server.ListJoinTokens404ApplicationProblemPlusJSONResponse(problem(404, "no such cluster")), nil
	}
	p := req.Params
	if p.Sort == nil {
		p.Sort = ptr(server.JoinTokenSortCreatedAt)
	}
	var items []server.JoinToken
	for _, t := range s.joinTokens {
		v := s.joinTokenView(t)
		if v.ClusterId == req.ClusterId && anyOf(p.State, v.State) {
			items = append(items, v)
		}
	}
	page, next, err := paginate(items, func(t server.JoinToken) string { return t.Id }, joinTokenSorts[*p.Sort], signature(p, req.ClusterId), p.Cursor, p.PageSize)
	if err != nil {
		return server.ListJoinTokens400ApplicationProblemPlusJSONResponse(problem(400, err.Error())), nil
	}
	return server.ListJoinTokens200JSONResponse{Items: nonNil(page), NextCursor: next}, nil
}

// GetJoinToken reads one join token, without its secret value.
func (s *Server) GetJoinToken(_ context.Context, req server.GetJoinTokenRequestObject) (server.GetJoinTokenResponseObject, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	t, ok := s.joinTokens[req.Id]
	if !ok || t.ClusterId != req.ClusterId {
		return server.GetJoinToken404ApplicationProblemPlusJSONResponse(problem(404, "no such join token in this cluster")), nil
	}
	return server.GetJoinToken200JSONResponse(s.joinTokenView(t)), nil
}

// DeleteJoinToken revokes a join token.
func (s *Server) DeleteJoinToken(_ context.Context, req server.DeleteJoinTokenRequestObject) (server.DeleteJoinTokenResponseObject, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	t, ok := s.joinTokens[req.Id]
	if !ok || t.ClusterId != req.ClusterId {
		return server.DeleteJoinToken404ApplicationProblemPlusJSONResponse(problem(404, "no such join token in this cluster")), nil
	}
	delete(s.joinTokens, req.Id)
	s.events.publish(server.ResourceKindJoinToken, req.Id, server.Deleted, req.ClusterId)
	return server.DeleteJoinToken204Response{}, nil
}

// ---------------------------------------------------------------------------
// Health

// GetClusterHealth reads the observed health of a cluster.
func (s *Server) GetClusterHealth(_ context.Context, req server.GetClusterHealthRequestObject) (server.GetClusterHealthResponseObject, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if _, ok := s.clusters[req.ClusterId]; !ok {
		return server.GetClusterHealth404ApplicationProblemPlusJSONResponse(problem(404, "no such cluster")), nil
	}
	h, ok := s.health[req.ClusterId]
	if !ok {
		return server.GetClusterHealth200JSONResponse(server.ClusterHealth{
			ClusterId:   req.ClusterId,
			Status:      server.HealthStatusUnknown,
			Conditions:  []server.HealthCondition{},
			EtcdMembers: []server.EtcdMember{},
		}), nil
	}
	return server.GetClusterHealth200JSONResponse(clone(*h)), nil
}

// GetClusterComponents reads the system components of a cluster.
func (s *Server) GetClusterComponents(_ context.Context, req server.GetClusterComponentsRequestObject) (server.GetClusterComponentsResponseObject, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if _, ok := s.clusters[req.ClusterId]; !ok {
		return server.GetClusterComponents404ApplicationProblemPlusJSONResponse(problem(404, "no such cluster")), nil
	}
	c, ok := s.components[req.ClusterId]
	if !ok {
		return server.GetClusterComponents200JSONResponse(server.ClusterComponents{
			ClusterId: req.ClusterId, Kubernetes: server.KubernetesComponentsReadNotReported, Components: []server.Component{}, TalosNotRead: []server.TalosComponentPart{},
		}), nil
	}
	return server.GetClusterComponents200JSONResponse(clone(*c)), nil
}

// ListClusterMachines lists the machines of one cluster.
func (s *Server) ListClusterMachines(_ context.Context, req server.ListClusterMachinesRequestObject) (server.ListClusterMachinesResponseObject, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if _, ok := s.clusters[req.ClusterId]; !ok {
		return server.ListClusterMachines404ApplicationProblemPlusJSONResponse(problem(404, "no such cluster")), nil
	}
	p := req.Params
	f := machineFilter{
		Sort: p.Sort, Hostname: p.Hostname, Role: p.Role, Stage: p.Stage, Ready: p.Ready,
		TalosVersion: p.TalosVersion, ClusterID: &[]string{req.ClusterId}, Q: p.Q, Scope: "cluster",
	}
	page, next, err := s.listMachines(f, p.Cursor, p.PageSize)
	if err != nil {
		return server.ListClusterMachines400ApplicationProblemPlusJSONResponse(problem(400, err.Error())), nil
	}
	return server.ListClusterMachines200JSONResponse{Items: page, NextCursor: next}, nil
}

// GetClusterSettings reads the settings of a cluster.
func (s *Server) GetClusterSettings(_ context.Context, req server.GetClusterSettingsRequestObject) (server.GetClusterSettingsResponseObject, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if _, ok := s.clusters[req.ClusterId]; !ok {
		return server.GetClusterSettings404ApplicationProblemPlusJSONResponse(problem(404, "no such cluster")), nil
	}
	c, ok := s.settings[req.ClusterId]
	if !ok {
		return server.GetClusterSettings200JSONResponse(server.ClusterSettings{
			ClusterId: req.ClusterId, Read: server.SettingsReadNotReported, NotRead: []string{}, Sections: []server.SettingsSection{},
		}), nil
	}
	return server.GetClusterSettings200JSONResponse(clone(*c)), nil
}
