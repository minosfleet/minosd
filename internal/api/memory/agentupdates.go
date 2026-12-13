package memory

import (
	"context"
	"errors"

	"github.com/minosfleet/minosd/internal/agentimage"
	"github.com/minosfleet/minosd/internal/api/server"
)

// Agent updates. There is no agent here: SayAgentImage stands in for the
// image an agent in the manage mode says in its Hello, and
// ReportAgentUpdate for what it reports of an update. An update nobody
// reports stays as it is: this server does not fail one in time. The hub's
// manage image is the example's, and its signature is taken as read: this
// server checks none (in the hub, the agent checks the bundle it is relayed).

func agentUpdateProblem(detail string, why server.AgentUpdateConflict) server.AgentUpdateProblem {
	p := problem(409, detail)
	return server.AgentUpdateProblem{Type: p.Type, Title: p.Title, Status: p.Status, Detail: p.Detail, Conflict: why}
}

func agentUpdateFinal(s server.AgentUpdateState) bool {
	return s == server.AgentUpdateDone || s == server.AgentUpdateRefused || s == server.AgentUpdateFailed
}

func agentUpdateLocation(clusterID, id string) string {
	return apiPrefix + "/clusters/" + clusterID + "/agent-updates/" + id
}

// SayAgentImage records the image the cluster's agent says it runs, "" for
// none; a Hello that says the digest a sent update goes to ends it done.
func (s *Server) SayAgentImage(clusterID, image string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok := s.clusters[clusterID]
	if !ok {
		return errors.New("no cluster " + clusterID)
	}
	if c.Attachment.Mode != server.Manage || agentimage.Valid(image) != nil {
		image = ""
	}
	s.agentImages[clusterID] = image
	c.Attachment.AgentImage = nil
	if image != "" {
		c.Attachment.AgentImage = ptr(image)
	}
	s.events.publish(server.ResourceKindCluster, c.Id, server.Updated, c.Id)
	for _, u := range s.agentUpdates {
		if u.ClusterId == clusterID && u.State == server.AgentUpdateSent && image != "" && agentimage.Digest(image) == agentimage.Digest(u.ToImage) {
			s.endAgentUpdate(u, server.AgentUpdateDone, "")
		}
	}
	return nil
}

// ReportAgentUpdate stands in for the agent: the update is sent, and the
// agent refuses it with refused, or changed its image ("").
func (s *Server) ReportAgentUpdate(id, refused string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	u, ok := s.agentUpdates[id]
	if !ok {
		return errors.New("no agent update " + id)
	}
	if agentUpdateFinal(u.State) {
		return nil
	}
	now := s.now()
	if u.State == server.AgentUpdateRequested {
		u.State, u.SentAt = server.AgentUpdateSent, &now
	}
	u.UpdatedAt = now
	if refused != "" {
		s.endAgentUpdate(u, server.AgentUpdateRefused, server.AgentUpdateReason(refused))
		return nil
	}
	if u.PatchedAt == nil {
		u.PatchedAt = &now
	}
	s.events.publish(server.ResourceKindAgentUpdate, u.Id, server.Updated, u.ClusterId)
	return nil
}

func (s *Server) endAgentUpdate(u *server.AgentUpdate, state server.AgentUpdateState, reason server.AgentUpdateReason) {
	now := s.now()
	u.State, u.UpdatedAt, u.EndedAt = state, now, &now
	u.Reason = nil
	if reason != "" {
		u.Reason = ptr(reason)
	}
	s.events.publish(server.ResourceKindAgentUpdate, u.Id, server.Updated, u.ClusterId)
}

// CreateAgentUpdate records an agent update, requested.
func (s *Server) CreateAgentUpdate(_ context.Context, req server.CreateAgentUpdateRequestObject) (server.CreateAgentUpdateResponseObject, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	c, ok := s.clusters[req.ClusterId]
	if !ok {
		return server.CreateAgentUpdate404ApplicationProblemPlusJSONResponse(problem(404, "no such cluster")), nil
	}
	scope := "createAgentUpdate/" + req.ClusterId
	prev, reqHash, mismatch := s.replay(scope, req.Params.IdempotencyKey, req.ClusterId)
	if mismatch {
		return server.CreateAgentUpdate422ApplicationProblemPlusJSONResponse(problem(422, idempotencyMismatch)), nil
	}
	if prev != nil {
		return prev.response.(server.CreateAgentUpdate201JSONResponse), nil
	}
	from, target := s.agentImages[req.ClusterId], exampleAgentManageImage
	switch {
	case c.Attachment.Mode != server.Manage:
		return server.CreateAgentUpdate409ApplicationProblemPlusJSONResponse(agentUpdateProblem("the cluster's agent observes: an agent in the observe mode is updated by running minosctl attach again", server.AgentUpdateConflictAgentObserves)), nil
	case from == "":
		return server.CreateAgentUpdate409ApplicationProblemPlusJSONResponse(agentUpdateProblem("the cluster's agent has not said in its session which image it runs: an agent of an earlier version, or one whose rights do not let it read its own Deployment or list its own pod (the manage mode switched on by an older minosctl); run minosctl manage on again", server.AgentUpdateConflictImageUnknown)), nil
	case agentimage.Digest(from) == agentimage.Digest(target):
		return server.CreateAgentUpdate409ApplicationProblemPlusJSONResponse(agentUpdateProblem("the cluster's agent runs the hub's manage image already", server.AgentUpdateConflictSameImage)), nil
	case agentimage.Repository(from) != agentimage.Repository(target):
		return server.CreateAgentUpdate409ApplicationProblemPlusJSONResponse(agentUpdateProblem("the hub's manage image is of another repository than the image the agent runs, and the agent would refuse it: update it with minosctl manage on", server.AgentUpdateConflictOtherRepository)), nil
	case applySettingOf(c) != server.OnRequest:
		return server.CreateAgentUpdate409ApplicationProblemPlusJSONResponse(agentUpdateProblem("the cluster's setting apply is report: the hub takes no change for it", server.AgentUpdateConflictApplyOff)), nil
	}
	for _, u := range s.agentUpdates {
		if u.ClusterId == req.ClusterId && !agentUpdateFinal(u.State) {
			return server.CreateAgentUpdate409ApplicationProblemPlusJSONResponse(agentUpdateProblem("another agent update of the cluster is not finished", server.AgentUpdateConflictUpdateOpen)), nil
		}
	}
	for _, r := range s.applyRequests {
		if r.ClusterId == req.ClusterId && !applyFinal(r.State) {
			return server.CreateAgentUpdate409ApplicationProblemPlusJSONResponse(agentUpdateProblem("an apply request of the cluster is not finished: its run would end with the agent's pod", server.AgentUpdateConflictApplyOpen)), nil
		}
	}
	if s.openUpgradeOf(req.ClusterId) {
		return server.CreateAgentUpdate409ApplicationProblemPlusJSONResponse(agentUpdateProblem("an upgrade request of the cluster is not finished: cancel it first", server.AgentUpdateConflictUpgradeOpen)), nil
	}
	now := s.now()
	u := &server.AgentUpdate{
		Id: s.nextID("au"), ClusterId: req.ClusterId, FromImage: from, ToImage: target, State: server.AgentUpdateRequested,
		RequestedBy: server.Actor{Kind: server.ActorKindAnonymous}, CreatedAt: now, UpdatedAt: now,
	}
	s.agentUpdates[u.Id] = u
	s.events.publish(server.ResourceKindAgentUpdate, u.Id, server.Created, u.ClusterId)
	resp := server.CreateAgentUpdate201JSONResponse{Body: clone(*u), Headers: server.CreateAgentUpdate201ResponseHeaders{Location: agentUpdateLocation(u.ClusterId, u.Id)}}
	s.remember(scope, req.Params.IdempotencyKey, reqHash, resp, u.Id)
	return resp, nil
}

var agentUpdateSorts = map[server.AgentUpdateSort]sortSpec[server.AgentUpdate]{
	server.AgentUpdateSortCreatedAt:      {key: func(r server.AgentUpdate) string { return timeKey(r.CreatedAt) }},
	server.AgentUpdateSortMinusCreatedAt: {key: func(r server.AgentUpdate) string { return timeKey(r.CreatedAt) }, desc: true},
}

// ListAgentUpdates lists a cluster's agent updates.
func (s *Server) ListAgentUpdates(_ context.Context, req server.ListAgentUpdatesRequestObject) (server.ListAgentUpdatesResponseObject, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.clusters[req.ClusterId]; !ok {
		return server.ListAgentUpdates404ApplicationProblemPlusJSONResponse(problem(404, "no such cluster")), nil
	}
	p := req.Params
	if p.Sort == nil {
		p.Sort = ptr(server.AgentUpdateSortMinusCreatedAt)
	}
	spec, ok := agentUpdateSorts[*p.Sort]
	if !ok {
		return server.ListAgentUpdates400ApplicationProblemPlusJSONResponse(problem(400, "unknown sort")), nil
	}
	var items []server.AgentUpdate
	for _, u := range s.agentUpdates {
		if u.ClusterId != req.ClusterId {
			continue
		}
		if p.State != nil {
			keep := false
			for _, st := range *p.State {
				keep = keep || st == u.State
			}
			if !keep {
				continue
			}
		}
		items = append(items, clone(*u))
	}
	page, next, err := paginate(items, func(r server.AgentUpdate) string { return r.Id }, spec, signature(p, req.ClusterId), p.Cursor, p.PageSize)
	if err != nil {
		return server.ListAgentUpdates400ApplicationProblemPlusJSONResponse(problem(400, err.Error())), nil
	}
	return server.ListAgentUpdates200JSONResponse{Items: nonNil(page), NextCursor: next}, nil
}

// GetAgentUpdate reads one agent update of a cluster.
func (s *Server) GetAgentUpdate(_ context.Context, req server.GetAgentUpdateRequestObject) (server.GetAgentUpdateResponseObject, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	u, ok := s.agentUpdates[req.Id]
	if !ok || u.ClusterId != req.ClusterId {
		return server.GetAgentUpdate404ApplicationProblemPlusJSONResponse(problem(404, "no such agent update")), nil
	}
	return server.GetAgentUpdate200JSONResponse(clone(*u)), nil
}
