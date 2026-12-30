package memory

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/upgradetargets"
)

// Checks of upgrades. There is no agent here: AnswerUpgradeCheck stands in
// for its answer. A check nobody answers stays pending: this server does
// not fail one in time.

// upgradeCheckValuesFor is how long an answer is kept
// (store.UpgradeCheckValuesFor); upgradeChecksKept how many checks a
// cluster keeps (store.UpgradeChecksKept).
const (
	upgradeCheckValuesFor = time.Hour
	upgradeChecksKept     = 20
)

const (
	agentCannotCheckDetail  = "the cluster's agent doesn't support upgrade checks; update the agent"
	agentCannotAcceptDetail = "the cluster's agent doesn't support acceptedFindings and bootstrapManifests; update the agent, or leave them out"
)

func upgradeCheckLocation(clusterID, id string) string {
	return apiPrefix + "/clusters/" + clusterID + "/upgrade-checks/" + id
}

// SetAgentUpgradesChecks is SetAgentUpgradesSteps for an agent that also
// says it answers checks of upgrades, as the manage agent of this release
// does.
func (s *Server) SetAgentUpgradesChecks(clusterID string) error {
	if err := s.SetAgentUpgradesSteps(clusterID); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.agentChecks[clusterID] = s.agentUpgrades[clusterID]
	return nil
}

// AnswerUpgradeCheck stands in for the agent's answer to a pending check:
// the fields of answer that an answer has are taken from it.
func (s *Server) AnswerUpgradeCheck(id string, answer server.UpgradeCheckRequest) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok := s.upgradeChecks[id]
	if !ok || (c.State != server.UpgradeCheckPending && c.State != server.UpgradeCheckChecking) {
		return errors.New("no open check " + id)
	}
	now := s.now()
	c.State, c.CheckedAt, c.ExpiresAt = server.UpgradeCheckReady, &now, ptr(now.Add(upgradeCheckValuesFor))
	c.RefusedBecause, c.RefusedOn = answer.RefusedBecause, answer.RefusedOn
	c.Findings, c.FindingsMore = nonNil(slices.Clone(answer.Findings)), answer.FindingsMore
	c.Manifests, c.ManifestsMore, c.ManifestsRead = nonNil(slices.Clone(answer.Manifests)), answer.ManifestsMore, answer.ManifestsRead
	s.events.publish(server.ResourceKindUpgradeCheck, id, server.Updated, c.ClusterId)
	return nil
}

// checkDue is a check as it stands now: a ready one past its hour is
// expired, its answer dropped.
func (s *Server) checkDue(c *server.UpgradeCheckRequest) {
	if c.State == server.UpgradeCheckReady && c.ExpiresAt != nil && !s.now().Before(*c.ExpiresAt) {
		c.State = server.UpgradeCheckExpired
		c.RefusedBecause, c.RefusedOn, c.FindingsMore, c.ManifestsMore, c.ManifestsRead = nil, nil, false, false, false
		c.Findings, c.Manifests = []server.UpgradeFinding{}, []server.ManifestChange{}
	}
}

func upgradeCheckRefused(detail string, rule server.UpgradeCreateRule) server.CreateUpgradeCheck422ApplicationProblemPlusJSONResponse {
	return server.CreateUpgradeCheck422ApplicationProblemPlusJSONResponse(upgradeRefused(detail, rule))
}

// CreateUpgradeCheck records a check, pending.
func (s *Server) CreateUpgradeCheck(_ context.Context, req server.CreateUpgradeCheckRequestObject) (server.CreateUpgradeCheckResponseObject, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok := s.clusters[req.ClusterId]
	if !ok {
		return server.CreateUpgradeCheck404ApplicationProblemPlusJSONResponse(problem(404, "no such cluster")), nil
	}
	b := req.Body
	scope := "createUpgradeCheck/" + req.ClusterId
	prev, reqHash, mismatch := s.replay(scope, req.Params.IdempotencyKey, b)
	if mismatch {
		return upgradeCheckRefused(idempotencyMismatch, ""), nil
	}
	if prev != nil {
		return prev.response.(server.CreateUpgradeCheck201JSONResponse), nil
	}
	pre := b.AllowPreRelease != nil && *b.AllowPreRelease
	if detail, rule := upgradeVersionProblem(b.Kind, b.ToVersion, pre); detail != "" {
		return upgradeCheckRefused(detail, rule), nil
	}
	// This server's agents run in a Kubernetes Deployment, as an attach
	// makes them: none is taken to the line of the agent Talos runs.
	if rule := upgradetargets.FormMoveRule(b.Kind, b.ToVersion, false); rule != "" {
		return upgradeCheckRefused(upgradetargets.FormMoveDetail, rule), nil
	}
	chosen, detail, rule := s.upgradeMachinesChosen(req.ClusterId, b.MachineIds)
	if detail != "" {
		return upgradeCheckRefused(detail, rule), nil
	}
	kube := b.Kind == server.UpgradeKindKubernetes
	detail, why := s.upgradeAgentProblem(c, kube)
	switch {
	case detail != "":
	case !s.agentChecks[req.ClusterId]:
		detail, why = agentCannotCheckDetail, server.UpgradeConflictAgentCannotCheck
	default:
		detail, why = s.upgradeOpenProblem(req.ClusterId)
	}
	if detail != "" {
		return server.CreateUpgradeCheck409ApplicationProblemPlusJSONResponse(upgradeProblem(detail, why)), nil
	}
	if kube {
		if rule := upgradetargets.KubernetesRule(b.ToVersion, s.targetsClusterOf(req.ClusterId, c), chosen); rule != "" {
			return upgradeCheckRefused(upgradetargets.KubernetesRuleDetail[rule], rule), nil
		}
	}
	r := &server.UpgradeCheckRequest{Id: s.nextID("uc"), ClusterId: req.ClusterId, Kind: b.Kind, ToVersion: b.ToVersion, AllowPreRelease: pre,
		State: server.UpgradeCheckPending, Findings: []server.UpgradeFinding{}, Manifests: []server.ManifestChange{},
		RequestedBy: server.Actor{Kind: server.ActorKindAnonymous}, CreatedAt: s.now()}
	if chosen != nil {
		r.MachineIds = &chosen
	}
	s.upgradeChecks[r.Id] = r
	s.trimUpgradeChecks(req.ClusterId)
	s.events.publish(server.ResourceKindUpgradeCheck, r.Id, server.Created, req.ClusterId)
	resp := server.CreateUpgradeCheck201JSONResponse{Body: clone(*r), Headers: server.CreateUpgradeCheck201ResponseHeaders{Location: upgradeCheckLocation(req.ClusterId, r.Id)}}
	s.remember(scope, req.Params.IdempotencyKey, reqHash, resp, r.Id)
	return resp, nil
}

// trimUpgradeChecks keeps a cluster's newest upgradeChecksKept checks.
func (s *Server) trimUpgradeChecks(clusterID string) {
	var mine []*server.UpgradeCheckRequest
	for _, c := range s.upgradeChecks {
		if c.ClusterId == clusterID {
			mine = append(mine, c)
		}
	}
	slices.SortFunc(mine, func(a, b *server.UpgradeCheckRequest) int {
		return strings.Compare(timeKey(b.CreatedAt)+b.Id, timeKey(a.CreatedAt)+a.Id)
	})
	for i, c := range mine {
		if i >= upgradeChecksKept {
			delete(s.upgradeChecks, c.Id)
		}
	}
}

var upgradeCheckSorts = map[server.UpgradeCheckSort]sortSpec[server.UpgradeCheckRequest]{
	server.UpgradeCheckSortCreatedAt:      {key: func(r server.UpgradeCheckRequest) string { return timeKey(r.CreatedAt) }},
	server.UpgradeCheckSortMinusCreatedAt: {key: func(r server.UpgradeCheckRequest) string { return timeKey(r.CreatedAt) }, desc: true},
}

// ListUpgradeChecks lists a cluster's checks.
func (s *Server) ListUpgradeChecks(_ context.Context, req server.ListUpgradeChecksRequestObject) (server.ListUpgradeChecksResponseObject, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.clusters[req.ClusterId]; !ok {
		return server.ListUpgradeChecks404ApplicationProblemPlusJSONResponse(problem(404, "no such cluster")), nil
	}
	p := req.Params
	if p.Sort == nil {
		p.Sort = ptr(server.UpgradeCheckSortMinusCreatedAt)
	}
	spec, ok := upgradeCheckSorts[*p.Sort]
	if !ok {
		return server.ListUpgradeChecks400ApplicationProblemPlusJSONResponse(problem(400, "unknown sort")), nil
	}
	var items []server.UpgradeCheckRequest
	for _, c := range s.upgradeChecks {
		if c.ClusterId == req.ClusterId {
			s.checkDue(c)
			items = append(items, clone(*c))
		}
	}
	page, next, err := paginate(items, func(r server.UpgradeCheckRequest) string { return r.Id }, spec, signature(p, req.ClusterId), p.Cursor, p.PageSize)
	if err != nil {
		return server.ListUpgradeChecks400ApplicationProblemPlusJSONResponse(problem(400, err.Error())), nil
	}
	return server.ListUpgradeChecks200JSONResponse{Items: nonNil(page), NextCursor: next}, nil
}

// GetUpgradeCheck reads one check.
func (s *Server) GetUpgradeCheck(_ context.Context, req server.GetUpgradeCheckRequestObject) (server.GetUpgradeCheckResponseObject, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok := s.upgradeChecks[req.Id]
	if !ok || c.ClusterId != req.ClusterId {
		return server.GetUpgradeCheck404ApplicationProblemPlusJSONResponse(problem(404, "no such check of an upgrade")), nil
	}
	s.checkDue(c)
	return server.GetUpgradeCheck200JSONResponse(clone(*c)), nil
}

// DeleteUpgradeCheck drops a check and its answer.
func (s *Server) DeleteUpgradeCheck(_ context.Context, req server.DeleteUpgradeCheckRequestObject) (server.DeleteUpgradeCheckResponseObject, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok := s.upgradeChecks[req.Id]
	if !ok || c.ClusterId != req.ClusterId {
		return server.DeleteUpgradeCheck404ApplicationProblemPlusJSONResponse(problem(404, "no such check of an upgrade")), nil
	}
	delete(s.upgradeChecks, req.Id)
	s.events.publish(server.ResourceKindUpgradeCheck, req.Id, server.Deleted, req.ClusterId)
	return server.DeleteUpgradeCheck204Response{}, nil
}
