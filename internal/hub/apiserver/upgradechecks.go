package apiserver

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/audit"
	"github.com/minosfleet/minosd/internal/auth"
	"github.com/minosfleet/minosd/internal/hub/events"
	"github.com/minosfleet/minosd/internal/store"
	"github.com/minosfleet/minosd/internal/upgradetargets"
)

// Checks of an upgrade before a request for it: an operator asks the
// cluster's agent what a request would find now; the agent runs a request's
// own start, changes nothing, and answers with words of closed lists and
// names of objects. What refuses a request refuses a check of it, from the
// same functions (upgradeVersionProblem, upgradeMachinesChosen,
// upgradeAgentProblem, openWork). A request looks at everything again: no
// check is a condition of one, and none is read when one is made.
//
// A check the agent stops speaking of is not left open: pending or checking
// for UpgradeCheckLost, it fails agentLost. Reads show that at once; the
// link and the hub's sweep record it.

// UpgradeCheckLost is how long a check may wait for the agent's answer: its
// own bound of five minutes, and the time to take the check and to send the
// answer.
const UpgradeCheckLost = 8 * time.Minute

const upgradeCheckPrefix = "uc"

func upgradeCheckLocation(clusterID, id string) string {
	return apiPrefix + "/clusters/" + clusterID + "/upgrade-checks/" + id
}

// upgradeCheckAnswer is an answer as the store keeps it.
type upgradeCheckAnswer struct {
	Refused       string                  `json:"refused,omitempty"`
	RefusedOn     string                  `json:"refusedOn,omitempty"`
	Findings      []upgradeFinding        `json:"findings,omitempty"`
	FindingsMore  bool                    `json:"findingsMore,omitempty"`
	Manifests     []server.ManifestChange `json:"manifests,omitempty"`
	ManifestsMore bool                    `json:"manifestsMore,omitempty"`
	ManifestsRead bool                    `json:"manifestsRead,omitempty"`
}

type upgradeFinding struct {
	Kind      string   `json:"kind"`
	Component string   `json:"component,omitempty"`
	Value     string   `json:"value"`
	Machines  []string `json:"machines,omitempty"`
	Objects   int32    `json:"objects,omitempty"`
}

func (f upgradeFinding) name() string { return f.Kind + "/" + f.Component + "/" + f.Value }

// upgradeCheckDue is the state a check is in at now: an open one that
// waited too long is failed agentLost, and a ready one past its expiry is
// expired. changed says that it differs from the row.
func upgradeCheckDue(c store.UpgradeCheck, now time.Time) (state, failure string, changed bool) {
	switch server.UpgradeCheckState(c.State) {
	case server.UpgradeCheckPending, server.UpgradeCheckChecking:
		if !now.Before(store.Time(c.CreatedAt).Add(UpgradeCheckLost)) {
			return string(server.UpgradeCheckFailed), string(server.UpgradeCheckFailureAgentLost), true
		}
	case server.UpgradeCheckReady:
		if c.ExpiresAt.Valid && !now.Before(store.Time(c.ExpiresAt.Int64)) {
			return string(server.UpgradeCheckExpired), "", true
		}
	}
	return c.State, c.Failure.String, false
}

// upgradeCheckView renders a check as the API shows it at now; machines are
// the ids of the cluster's machines in its view.
func upgradeCheckView(c store.UpgradeCheck, now time.Time, machines map[string]bool) (server.UpgradeCheckRequest, error) {
	state, failure, _ := upgradeCheckDue(c, now)
	out := server.UpgradeCheckRequest{
		Id: c.ID, ClusterId: c.ClusterID, Kind: server.UpgradeKind(c.Kind), ToVersion: c.ToVersion, AllowPreRelease: c.AllowPreRelease,
		State: server.UpgradeCheckState(state), Findings: []server.UpgradeFinding{}, Manifests: []server.ManifestChange{},
		RequestedBy: server.Actor{Kind: server.ActorKind(c.RequestedByKind), Id: store.StringPtr(c.RequestedByID)},
		CreatedAt:   store.Time(c.CreatedAt), CheckedAt: store.NullTime(c.CheckedAt), ExpiresAt: store.NullTime(c.ExpiresAt),
	}
	if failure != "" {
		out.Failure = ptr(server.UpgradeCheckFailure(failure))
	}
	if c.ChosenMachines.Valid {
		var chosen []string
		if err := json.Unmarshal([]byte(c.ChosenMachines.String), &chosen); err != nil {
			return out, fmt.Errorf("machines of upgrade check %s: %w", c.ID, err)
		}
		ids := make([]string, 0, len(chosen))
		for _, a := range chosen {
			ids = append(ids, MachineID(c.ClusterID, a))
		}
		out.MachineIds = &ids
	}
	if out.State != server.UpgradeCheckReady || !c.Answer.Valid {
		return out, nil
	}
	var a upgradeCheckAnswer
	if err := json.Unmarshal([]byte(c.Answer.String), &a); err != nil {
		return out, fmt.Errorf("answer of upgrade check %s: %w", c.ID, err)
	}
	machine := func(address string) server.UpgradeFindingMachine {
		m := server.UpgradeFindingMachine{Machine: address}
		if id := MachineID(c.ClusterID, address); machines[id] {
			m.MachineId = &id
		}
		return m
	}
	if a.Refused != "" {
		out.RefusedBecause = &a.Refused
		if a.RefusedOn != "" {
			out.RefusedOn = ptr(machine(a.RefusedOn))
		}
	}
	for _, f := range a.Findings {
		v := server.UpgradeFinding{Name: f.name(), Kind: server.UpgradeFindingKind(f.Kind), Value: f.Value, Machines: []server.UpgradeFindingMachine{}}
		if f.Component != "" {
			v.Component = ptr(f.Component)
		}
		for _, m := range f.Machines {
			v.Machines = append(v.Machines, machine(m))
		}
		if f.Objects > 0 {
			v.Objects = ptr(f.Objects)
		}
		out.Findings = append(out.Findings, v)
	}
	out.Manifests = append(out.Manifests, a.Manifests...)
	out.FindingsMore, out.ManifestsMore, out.ManifestsRead = a.FindingsMore, a.ManifestsMore, a.ManifestsRead
	return out, nil
}

func upgradeCheckRefused(detail string, rule server.UpgradeCreateRule) server.CreateUpgradeCheck422ApplicationProblemPlusJSONResponse {
	return server.CreateUpgradeCheck422ApplicationProblemPlusJSONResponse(upgradeRefused(detail, rule))
}

// CreateUpgradeCheck asks the cluster's agent for a check.
func (s *Server) CreateUpgradeCheck(ctx context.Context, req server.CreateUpgradeCheckRequestObject) (resp server.CreateUpgradeCheckResponseObject, err error) {
	body := *req.Body
	scope := idemScope(ctx, "createUpgradeCheck/"+req.ClusterId)
	now := s.now()
	work := s.newOpenWork()
	created := false
	err = s.write(ctx, func(q store.Queries, ev *events.Batch) error {
		work.begin(ev)
		created = false
		c, err := q.GetCluster(ctx, req.ClusterId)
		if errors.Is(err, store.ErrNotFound) {
			resp = server.CreateUpgradeCheck404ApplicationProblemPlusJSONResponse(problem(404, "no such cluster"))
			return nil
		}
		if err != nil {
			return err
		}
		prev, reqHash, mismatch, err := s.replay(ctx, q, scope, req.Params.IdempotencyKey, body)
		if err != nil {
			return err
		}
		if mismatch {
			resp = upgradeCheckRefused(idempotencyMismatch, "")
			return nil
		}
		if prev != nil {
			var first server.UpgradeCheckRequest
			if err := json.Unmarshal([]byte(prev.Response), &first); err != nil {
				return err
			}
			if err := nameActors(ctx, q, &first.RequestedBy); err != nil {
				return err
			}
			resp = server.CreateUpgradeCheck201JSONResponse{Body: first, Headers: server.CreateUpgradeCheck201ResponseHeaders{Location: upgradeCheckLocation(first.ClusterId, first.Id)}}
			return nil
		}
		pre := body.AllowPreRelease != nil && *body.AllowPreRelease
		if detail, rule := upgradeVersionProblem(body.Kind, body.ToVersion, pre); detail != "" {
			resp = upgradeCheckRefused(detail, rule)
			return nil
		}
		form, err := agentForm(ctx, q, req.ClusterId)
		if err != nil {
			return err
		}
		container := form == store.LinkFormTalosContainer
		if rule := upgradetargets.FormMoveRule(body.Kind, body.ToVersion, container); rule != "" {
			resp = upgradeCheckRefused(formMoveDetail(form), rule)
			return nil
		}
		chosen, detail, rule, err := upgradeMachinesChosen(ctx, q, req.ClusterId, body.MachineIds)
		if err != nil {
			return err
		}
		if detail != "" {
			resp = upgradeCheckRefused(detail, rule)
			return nil
		}
		openDetail, open, err := work.problem(ctx, q, s, req.ClusterId, now)
		if err != nil {
			return err
		}
		kube := body.Kind == server.UpgradeKindKubernetes
		detail, why, err := upgradeAgentProblem(ctx, q, c, kube)
		if err != nil {
			return err
		}
		switch {
		case detail != "":
		case !answersChecks(c):
			detail, why = agentCannotCheckDetail, server.UpgradeConflictAgentCannotCheck
		default:
			detail, why = openDetail, open
		}
		if detail != "" {
			resp = server.CreateUpgradeCheck409ApplicationProblemPlusJSONResponse(upgradeProblem(detail, why))
			return nil
		}
		if kube {
			tc, _, err := s.targetsCluster(ctx, q, req.ClusterId, now)
			if err != nil {
				return err
			}
			var ids []string
			if body.MachineIds != nil {
				ids = *body.MachineIds
			}
			if rule := upgradetargets.KubernetesRule(body.ToVersion, tc, ids); rule != "" {
				resp = upgradeCheckRefused(upgradetargets.KubernetesRuleDetail[rule], rule)
				return nil
			}
		}
		kind, id := actorOf(ctx)
		row := store.UpgradeCheck{ID: newID(upgradeCheckPrefix), ClusterID: req.ClusterId, Kind: string(body.Kind), ToVersion: body.ToVersion,
			AllowPreRelease: pre, State: string(server.UpgradeCheckPending), RequestedByKind: kind, RequestedByID: id, CreatedAt: store.Micros(now)}
		if chosen != nil {
			b, err := json.Marshal(chosen)
			if err != nil {
				return err
			}
			row.ChosenMachines = sql.NullString{String: string(b), Valid: true}
		}
		if err := q.InsertUpgradeCheck(ctx, row); err != nil {
			return err
		}
		view, err := upgradeCheckView(row, now, nil)
		if err != nil {
			return err
		}
		kept := view
		if err := nameActors(ctx, q, &view.RequestedBy); err != nil {
			return err
		}
		ev.Publish(server.ResourceKindUpgradeCheck, row.ID, server.Created, row.ClusterID)
		created = true
		resp = server.CreateUpgradeCheck201JSONResponse{Body: view, Headers: server.CreateUpgradeCheck201ResponseHeaders{Location: upgradeCheckLocation(row.ClusterID, row.ID)}}
		return s.remember(ctx, q, scope, req.Params.IdempotencyKey, reqHash, kept, row.ID)
	})
	if err == nil {
		work.flush()
		if created && s.applyWord != nil {
			// The agent asks at once, as for a request.
			s.applyWord(req.ClusterId)
		}
	}
	return resp, err
}

// upgradeCheckViews reads a cluster's checks as the API shows them now;
// found is false when there is no such cluster.
func (s *Server) upgradeCheckViews(ctx context.Context, clusterID string) (views []server.UpgradeCheckRequest, found bool, err error) {
	now := s.now()
	err = s.store.Read(ctx, func(q store.Queries) error {
		views = nil
		if found, err = clusterExists(ctx, q, clusterID); err != nil || !found {
			return err
		}
		rows, err := q.ListUpgradeChecks(ctx, clusterID)
		if err != nil {
			return err
		}
		machines, err := machineIDs(ctx, q, clusterID)
		if err != nil {
			return err
		}
		names := userNames{}
		for _, r := range rows {
			v, err := upgradeCheckView(r, now, machines)
			if err != nil {
				return err
			}
			if err := names.read(ctx, q, &v.RequestedBy); err != nil {
				return err
			}
			names.fill(&v.RequestedBy)
			views = append(views, v)
		}
		return nil
	})
	return views, found, err
}

var upgradeCheckSorts = map[server.UpgradeCheckSort]sortSpec[server.UpgradeCheckRequest]{
	server.UpgradeCheckSortCreatedAt:      {key: func(r server.UpgradeCheckRequest) string { return r.CreatedAt.UTC().Format(sortableTime) }},
	server.UpgradeCheckSortMinusCreatedAt: {key: func(r server.UpgradeCheckRequest) string { return r.CreatedAt.UTC().Format(sortableTime) }, desc: true},
}

// ListUpgradeChecks lists a cluster's checks.
func (s *Server) ListUpgradeChecks(ctx context.Context, req server.ListUpgradeChecksRequestObject) (server.ListUpgradeChecksResponseObject, error) {
	items, found, err := s.upgradeCheckViews(ctx, req.ClusterId)
	if err != nil {
		return nil, err
	}
	if !found {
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
	page, next, err := paginate(items, func(r server.UpgradeCheckRequest) string { return r.Id }, spec, signature(p, req.ClusterId), p.Cursor, p.PageSize)
	if err != nil {
		return server.ListUpgradeChecks400ApplicationProblemPlusJSONResponse(problem(400, err.Error())), nil
	}
	return server.ListUpgradeChecks200JSONResponse{Items: nonNil(page), NextCursor: next}, nil
}

// GetUpgradeCheck reads one check.
func (s *Server) GetUpgradeCheck(ctx context.Context, req server.GetUpgradeCheckRequestObject) (server.GetUpgradeCheckResponseObject, error) {
	items, _, err := s.upgradeCheckViews(ctx, req.ClusterId)
	if err != nil {
		return nil, err
	}
	for _, v := range items {
		if v.Id == req.Id {
			return server.GetUpgradeCheck200JSONResponse(v), nil
		}
	}
	return server.GetUpgradeCheck404ApplicationProblemPlusJSONResponse(problem(404, "no such check of an upgrade")), nil
}

// DeleteUpgradeCheck drops a check and its answer.
func (s *Server) DeleteUpgradeCheck(ctx context.Context, req server.DeleteUpgradeCheckRequestObject) (resp server.DeleteUpgradeCheckResponseObject, err error) {
	err = s.write(ctx, func(q store.Queries, ev *events.Batch) error {
		gone, err := q.DeleteUpgradeCheck(ctx, req.ClusterId, req.Id)
		if err != nil {
			return err
		}
		if !gone {
			resp = server.DeleteUpgradeCheck404ApplicationProblemPlusJSONResponse(problem(404, "no such check of an upgrade"))
			return nil
		}
		ev.Publish(server.ResourceKindUpgradeCheck, req.Id, server.Deleted, req.ClusterId)
		resp = server.DeleteUpgradeCheck204Response{}
		return nil
	})
	return resp, err
}

// auditAccept is the audit entry of each finding a request accepted.
const auditAccept = "acceptUpgradeFinding"

// auditAccepted adds one audit entry per finding the caller's request
// accepts, in the request's transaction: the request is deleted one day, the
// log says who accepted what. It returns what announces them after it.
func (s *Server) auditAccepted(ctx context.Context, q store.Queries, r store.UpgradeRequest, accepted []string) (func(), error) {
	if s.audit == nil || len(accepted) == 0 {
		return nil, nil
	}
	kind, id := actorOf(ctx)
	source, userAgent := auth.RequestClient(ctx)
	var announces []func()
	for _, name := range accepted {
		why := name + ", removed by " + r.ToVersion
		if len(why) > 256 {
			why = why[:256]
		}
		a, err := s.audit.Within(ctx, q, audit.Entry{ActorKind: kind, ActorID: id.String, Action: auditAccept,
			ResourceType: "upgrade-requests", ResourceID: r.ID, Outcome: audit.OutcomeSuccess, Status: 200,
			SourceAddress: source, UserAgent: userAgent, RequestID: auth.RequestID(ctx), Reason: why})
		if err != nil {
			return nil, err
		}
		announces = append(announces, a)
	}
	return func() {
		for _, a := range announces {
			a()
		}
	}, nil
}
