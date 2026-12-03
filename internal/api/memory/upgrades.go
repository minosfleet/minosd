package memory

import (
	"context"
	"errors"
	"regexp"
	"slices"
	"strings"

	"github.com/minosfleet/minosd/internal/api/server"
)

// Upgrade requests. There is no agent here, as in the hub: a request is
// refused until SetAgentUpgrades says the agent runs them, and then stays
// pending until it ends. SetUpgradeState stands in for an agent that would
// move one.

func upgradeProblem(detail string, why server.UpgradeConflict) server.UpgradeProblem {
	p := problem(409, detail)
	return server.UpgradeProblem{Type: p.Type, Title: p.Title, Status: p.Status, Detail: p.Detail, Conflict: why}
}

func upgradeRefused(detail string, rule server.UpgradeCreateRule) server.CreateUpgradeRequest422ApplicationProblemPlusJSONResponse {
	p := problem(422, detail)
	out := server.CreateUpgradeRequest422ApplicationProblemPlusJSONResponse{Type: p.Type, Title: p.Title, Status: p.Status, Detail: p.Detail}
	if rule != "" {
		out.Rule = &rule
	}
	return out
}

func upgradeFinal(s server.UpgradeRequestState) bool {
	return s == server.UpgradeDone || s == server.UpgradeFailed || s == server.UpgradeCanceled
}

func upgradeLocation(clusterID, id string) string {
	return apiPrefix + "/clusters/" + clusterID + "/upgrade-requests/" + id
}

// talosVersion is the form of toVersion: "v", three numbers, and an
// optional pre-release (group 4).
var talosVersion = regexp.MustCompile(`^v(0|[1-9][0-9]{0,8})\.(0|[1-9][0-9]{0,8})\.(0|[1-9][0-9]{0,8})(-[0-9A-Za-z-]+(\.[0-9A-Za-z-]+)*)?$`)

// openUpgradeOf says that the cluster has an upgrade request that has not
// ended.
func (s *Server) openUpgradeOf(clusterID string) bool {
	for _, r := range s.upgradeRequests {
		if r.ClusterId == clusterID && !upgradeFinal(r.State) {
			return true
		}
	}
	return false
}

func (s *Server) endUpgrade(r *server.UpgradeRequest, state server.UpgradeRequestState, reason server.UpgradeRequestReason) {
	now := s.now()
	r.State, r.UpdatedAt, r.EndedAt = state, now, &now
	r.Reason = nil
	if reason != "" {
		r.Reason = ptr(reason)
	}
	s.events.publish(server.ResourceKindUpgradeRequest, r.Id, server.Updated, r.ClusterId)
}

func (s *Server) cancelUpgrade(r *server.UpgradeRequest) {
	if upgradeFinal(r.State) || r.CancelRequested {
		return
	}
	r.CancelRequested = true
	r.CanceledBy = &server.Actor{Kind: server.ActorKindAnonymous}
	if r.State == server.UpgradePending {
		s.endUpgrade(r, server.UpgradeCanceled, server.UpgradeReasonCanceled)
		return
	}
	r.UpdatedAt = s.now()
	s.events.publish(server.ResourceKindUpgradeRequest, r.Id, server.Updated, r.ClusterId)
}

// SetAgentUpgrades stands in for an agent that says in its Hello whether
// it runs upgrade requests; none does yet, so it is false until a test
// sets it.
func (s *Server) SetAgentUpgrades(clusterID string, upgrades bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.clusters[clusterID]; !ok {
		return errors.New("no cluster " + clusterID)
	}
	s.agentUpgrades[clusterID] = upgrades
	return nil
}

// SetUpgradeState stands in for an agent that moved a request to state.
func (s *Server) SetUpgradeState(id string, state server.UpgradeRequestState) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.upgradeRequests[id]
	if !ok {
		return errors.New("no upgrade request " + id)
	}
	r.State, r.UpdatedAt = state, s.now()
	s.events.publish(server.ResourceKindUpgradeRequest, r.Id, server.Updated, r.ClusterId)
	return nil
}

// CreateUpgradeRequest records an upgrade request, pending.
func (s *Server) CreateUpgradeRequest(_ context.Context, req server.CreateUpgradeRequestRequestObject) (server.CreateUpgradeRequestResponseObject, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	c, ok := s.clusters[req.ClusterId]
	if !ok {
		return server.CreateUpgradeRequest404ApplicationProblemPlusJSONResponse(problem(404, "no such cluster")), nil
	}
	scope := "createUpgradeRequest/" + req.ClusterId
	prev, reqHash, mismatch := s.replay(scope, req.Params.IdempotencyKey, req.Body)
	if mismatch {
		return upgradeRefused(idempotencyMismatch, ""), nil
	}
	if prev != nil {
		return prev.response.(server.CreateUpgradeRequest201JSONResponse), nil
	}
	b := req.Body
	pre := b.AllowPreRelease != nil && *b.AllowPreRelease
	switch m := talosVersion.FindStringSubmatch(b.ToVersion); {
	case len(b.ToVersion) > 64 || m == nil:
		return upgradeRefused("toVersion is not a Talos version", server.UpgradeRuleNotAVersion), nil
	case m[4] != "" && !pre:
		return upgradeRefused("toVersion is a pre-release: set allowPreRelease to upgrade to it", server.UpgradeRulePreRelease), nil
	}
	var chosen []string
	if ids := b.MachineIds; ids != nil {
		if len(*ids) == 0 {
			return upgradeRefused("the list of machines is empty", server.UpgradeRuleNoMachine), nil
		}
		seen := map[string]bool{}
		for _, id := range *ids {
			switch m := s.machines[id]; {
			case seen[id]:
				return upgradeRefused("a machine is named twice", server.UpgradeRuleMachineTwice), nil
			case m == nil || m.ClusterId != req.ClusterId:
				return upgradeRefused("a machine id is not one of the cluster's machines now", server.UpgradeRuleUnknownMachine), nil
			}
			seen[id] = true
			chosen = append(chosen, id)
		}
	}
	if w := b.WorkersAtOnce; w != nil && !workersForm.MatchString(*w) {
		return upgradeRefused("workersAtOnce is a number of machines from 1 to 50 or a percentage of the chosen workers from 1 to 50", ""), nil
	}
	switch {
	case applySettingOf(c) != server.OnRequest:
		return server.CreateUpgradeRequest409ApplicationProblemPlusJSONResponse(upgradeProblem("the cluster's setting apply is report: the hub takes no upgrade request for it", server.UpgradeConflictApplyOff)), nil
	case c.Attachment.Mode != server.Manage:
		return server.CreateUpgradeRequest409ApplicationProblemPlusJSONResponse(upgradeProblem("the cluster's agent observes: the owner switches it to the manage mode in the cluster", server.UpgradeConflictAgentObserves)), nil
	case !s.agentUpgrades[req.ClusterId]:
		return server.CreateUpgradeRequest409ApplicationProblemPlusJSONResponse(upgradeProblem("the cluster's agent has not said that it runs upgrade requests, and no agent of this release does: upgrade Talos with talosctl", server.UpgradeConflictAgentCannotUpgrade)), nil
	case s.openUpgradeOf(req.ClusterId):
		return server.CreateUpgradeRequest409ApplicationProblemPlusJSONResponse(upgradeProblem("another upgrade request of the cluster is not finished", server.UpgradeConflictRequestOpen)), nil
	}
	for _, r := range s.applyRequests {
		if r.ClusterId == req.ClusterId && !applyFinal(r.State) {
			return server.CreateUpgradeRequest409ApplicationProblemPlusJSONResponse(upgradeProblem("an apply request of the cluster is not finished", server.UpgradeConflictApplyOpen)), nil
		}
	}
	for _, u := range s.agentUpdates {
		if u.ClusterId == req.ClusterId && !agentUpdateFinal(u.State) {
			return server.CreateUpgradeRequest409ApplicationProblemPlusJSONResponse(upgradeProblem("an agent update of the cluster is not finished: its agent's pod is about to be replaced", server.UpgradeConflictAgentUpdateOpen)), nil
		}
	}
	or := func(p *bool, d bool) bool {
		if p == nil {
			return d
		}
		return *p
	}
	timeout := int32(600)
	if b.DrainTimeoutSeconds != nil {
		timeout = *b.DrainTimeoutSeconds
	}
	now := s.now()
	r := &server.UpgradeRequest{
		Id: s.nextID("up"), ClusterId: req.ClusterId, Kind: b.Kind, ToVersion: b.ToVersion, AllowPreRelease: pre,
		Drain: or(b.Drain, true), DrainTimeoutSeconds: timeout, PauseAfterFirstWorker: or(b.PauseAfterFirstWorker, false),
		AllowTwoControlPlanes: or(b.AllowTwoControlPlanes, false), State: server.UpgradePending,
		RequestedBy: server.Actor{Kind: server.ActorKindAnonymous}, CreatedAt: now, UpdatedAt: now,
		Machines: []server.MachineUpgradeProgress{},
	}
	if chosen != nil {
		r.MachineIds = &chosen
	}
	if w := b.WorkersAtOnce; w != nil {
		v := *w
		r.WorkersAtOnce = &v
	}
	s.upgradeRequests[r.Id] = r
	s.keepNewestUpgrades(r.ClusterId)
	s.events.publish(server.ResourceKindUpgradeRequest, r.Id, server.Created, r.ClusterId)
	resp := server.CreateUpgradeRequest201JSONResponse{Body: clone(*r), Headers: server.CreateUpgradeRequest201ResponseHeaders{Location: upgradeLocation(r.ClusterId, r.Id)}}
	s.remember(scope, req.Params.IdempotencyKey, reqHash, resp, r.Id)
	return resp, nil
}

// keepNewestUpgrades deletes the cluster's ended upgrade requests beyond
// the newest kept, as the hub's store keeps them.
func (s *Server) keepNewestUpgrades(clusterID string) {
	var of []*server.UpgradeRequest
	for _, r := range s.upgradeRequests {
		if r.ClusterId == clusterID {
			of = append(of, r)
		}
	}
	slices.SortFunc(of, func(a, b *server.UpgradeRequest) int {
		if c := b.CreatedAt.Compare(a.CreatedAt); c != 0 {
			return c
		}
		return strings.Compare(b.Id, a.Id)
	})
	for i, r := range of {
		if i >= applyRequestsKept && upgradeFinal(r.State) {
			delete(s.upgradeRequests, r.Id)
			s.events.publish(server.ResourceKindUpgradeRequest, r.Id, server.Deleted, clusterID)
		}
	}
}

var upgradeSorts = map[server.UpgradeRequestSort]sortSpec[server.UpgradeRequest]{
	server.UpgradeRequestSortCreatedAt:      {key: func(r server.UpgradeRequest) string { return timeKey(r.CreatedAt) }},
	server.UpgradeRequestSortMinusCreatedAt: {key: func(r server.UpgradeRequest) string { return timeKey(r.CreatedAt) }, desc: true},
}

// ListUpgradeRequests lists a cluster's upgrade requests.
func (s *Server) ListUpgradeRequests(_ context.Context, req server.ListUpgradeRequestsRequestObject) (server.ListUpgradeRequestsResponseObject, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.clusters[req.ClusterId]; !ok {
		return server.ListUpgradeRequests404ApplicationProblemPlusJSONResponse(problem(404, "no such cluster")), nil
	}
	p := req.Params
	if p.Sort == nil {
		p.Sort = ptr(server.UpgradeRequestSortMinusCreatedAt)
	}
	spec, ok := upgradeSorts[*p.Sort]
	if !ok {
		return server.ListUpgradeRequests400ApplicationProblemPlusJSONResponse(problem(400, "unknown sort")), nil
	}
	var items []server.UpgradeRequest
	for _, r := range s.upgradeRequests {
		if r.ClusterId != req.ClusterId || (p.State != nil && !slices.Contains(*p.State, r.State)) {
			continue
		}
		items = append(items, clone(*r))
	}
	page, next, err := paginate(items, func(r server.UpgradeRequest) string { return r.Id }, spec, signature(p, req.ClusterId), p.Cursor, p.PageSize)
	if err != nil {
		return server.ListUpgradeRequests400ApplicationProblemPlusJSONResponse(problem(400, err.Error())), nil
	}
	return server.ListUpgradeRequests200JSONResponse{Items: nonNil(page), NextCursor: next}, nil
}

// GetUpgradeRequest reads one upgrade request of a cluster.
func (s *Server) GetUpgradeRequest(_ context.Context, req server.GetUpgradeRequestRequestObject) (server.GetUpgradeRequestResponseObject, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.upgradeRequests[req.Id]
	if !ok || r.ClusterId != req.ClusterId {
		return server.GetUpgradeRequest404ApplicationProblemPlusJSONResponse(problem(404, "no such upgrade request")), nil
	}
	return server.GetUpgradeRequest200JSONResponse(clone(*r)), nil
}

// CancelUpgradeRequest cancels an upgrade request.
func (s *Server) CancelUpgradeRequest(_ context.Context, req server.CancelUpgradeRequestRequestObject) (server.CancelUpgradeRequestResponseObject, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.upgradeRequests[req.Id]
	if !ok || r.ClusterId != req.ClusterId {
		return server.CancelUpgradeRequest404ApplicationProblemPlusJSONResponse(problem(404, "no such upgrade request")), nil
	}
	s.cancelUpgrade(r)
	if upgradeFinal(r.State) && r.State != server.UpgradeCanceled {
		return server.CancelUpgradeRequest409ApplicationProblemPlusJSONResponse(upgradeProblem("the request has ended: it can no longer be canceled", server.UpgradeConflictEnded)), nil
	}
	return server.CancelUpgradeRequest200JSONResponse(clone(*r)), nil
}

// ResumeUpgradeRequest takes a paused request back to running.
func (s *Server) ResumeUpgradeRequest(_ context.Context, req server.ResumeUpgradeRequestRequestObject) (server.ResumeUpgradeRequestResponseObject, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.upgradeRequests[req.Id]
	if !ok || r.ClusterId != req.ClusterId {
		return server.ResumeUpgradeRequest404ApplicationProblemPlusJSONResponse(problem(404, "no such upgrade request")), nil
	}
	if r.State != server.UpgradePaused || r.CancelRequested {
		return server.ResumeUpgradeRequest409ApplicationProblemPlusJSONResponse(upgradeProblem("the request is not paused: only a paused request is resumed", server.UpgradeConflictNotPaused)), nil
	}
	r.State, r.UpdatedAt = server.UpgradeRunning, s.now()
	s.events.publish(server.ResourceKindUpgradeRequest, r.Id, server.Updated, r.ClusterId)
	return server.ResumeUpgradeRequest200JSONResponse(clone(*r)), nil
}
