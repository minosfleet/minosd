package memory

import (
	"context"
	"errors"
	"regexp"
	"slices"
	"strings"

	"github.com/minosfleet/minosd/internal/api/server"
	intentcore "github.com/minosfleet/minosd/internal/intent"
	intent "github.com/minosfleet/minosd/internal/intent/intentview"
)

// Apply requests. There is no agent here: SetAgentMode stands in for the
// mode an agent says in its Hello, and ReportApply for what it reports of a
// request. A request that nobody reports stays as it is: this server does
// not fail a request the agent did not take in time.

func applyProblem(detail string, why server.ApplyConflict) server.ApplyProblem {
	p := problem(409, detail)
	return server.ApplyProblem{Type: p.Type, Title: p.Title, Status: p.Status, Detail: p.Detail, Conflict: why}
}

func applyFinal(s server.ApplyRequestState) bool {
	return s == server.ApplyDone || s == server.ApplyFailed || s == server.ApplyCanceled
}

func applyLocation(clusterID, id string) string {
	return apiPrefix + "/clusters/" + clusterID + "/apply-requests/" + id
}

// applySettingOf is a cluster's setting; absent is report.
func applySettingOf(c *server.Cluster) server.ApplySetting {
	if c.Apply == nil {
		return server.Report
	}
	return *c.Apply
}

// SetAgentMode records the mode the cluster's agent says, and whether it
// takes a request limited to chosen machines; an agent that observes fails
// the cluster's unfinished apply and upgrade requests and agent updates.
func (s *Server) SetAgentMode(clusterID string, manage, chooses bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	c, ok := s.clusters[clusterID]
	if !ok {
		return errors.New("no cluster " + clusterID)
	}
	mode := server.Observe
	if manage {
		mode = server.Manage
	}
	if c.Attachment.Mode != mode {
		c.Attachment.Mode = mode
		s.events.publish(server.ResourceKindCluster, c.Id, server.Updated, c.Id)
	}
	s.agentChooses[clusterID] = manage && chooses
	s.agentLayers[clusterID] = true
	if !manage {
		for _, r := range s.applyRequests {
			if r.ClusterId == clusterID && !applyFinal(r.State) {
				s.endApply(r, server.ApplyFailed, server.ApplyReasonAgentObserves)
			}
		}
		// An agent that observes says no image, and takes no update.
		delete(s.agentImages, clusterID)
		c.Attachment.AgentImage = nil
		for _, u := range s.agentUpdates {
			if u.ClusterId == clusterID && !agentUpdateFinal(u.State) {
				s.endAgentUpdate(u, server.AgentUpdateFailed, server.AgentUpdateReasonAgentObserves)
			}
		}
		for _, u := range s.upgradeRequests {
			if u.ClusterId == clusterID && !upgradeFinal(u.State) {
				s.endUpgrade(u, server.UpgradeFailed, server.UpgradeReasonAgentObserves)
			}
		}
	}
	return nil
}

// ReportApply stands in for the agent's report of a request: its state
// and machines as given.
func (s *Server) ReportApply(id string, state server.ApplyRequestState, reason *server.ApplyRequestReason, machines []server.MachineApplyProgress) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, ok := s.applyRequests[id]
	if !ok {
		return errors.New("no apply request " + id)
	}
	// Nothing of a final request changes: this server ends a request
	// without the agent only by a cancel of one that was not given, or
	// when the agent says it observes.
	if applyFinal(r.State) {
		return nil
	}
	now := s.now()
	r.Machines = clone(machines)
	if r.Machines == nil {
		r.Machines = []server.MachineApplyProgress{}
	}
	// A machine of the cluster's view is named by its id too, as the hub
	// names it.
	for i := range r.Machines {
		r.Machines[i].MachineId = nil
		if id := MachineID(r.ClusterId, r.Machines[i].Machine); s.machines[id] != nil {
			r.Machines[i].MachineId = &id
		}
	}
	if r.StartedAt == nil && state != server.ApplyPending && state != server.ApplySent {
		r.StartedAt = &now
	}
	r.UpdatedAt = now
	if applyFinal(state) {
		var why server.ApplyRequestReason
		if reason != nil {
			why = *reason
		}
		s.endApply(r, state, why)
		return nil
	}
	r.State = state
	if r.SentAt == nil {
		r.SentAt = &now
	}
	s.events.publish(server.ResourceKindApplyRequest, r.Id, server.Updated, r.ClusterId)
	return nil
}

func (s *Server) endApply(r *server.ApplyRequest, state server.ApplyRequestState, reason server.ApplyRequestReason) {
	now := s.now()
	r.State, r.UpdatedAt, r.EndedAt = state, now, &now
	r.Reason = nil
	if reason != "" {
		r.Reason = ptr(reason)
	}
	s.events.publish(server.ResourceKindApplyRequest, r.Id, server.Updated, r.ClusterId)
	s.notifyApplyEnded(r)
}

// cancelOpen cancels a cluster's unfinished requests: its setting went to
// report.
func (s *Server) cancelOpen(clusterID string) {
	for _, r := range s.applyRequests {
		if r.ClusterId == clusterID {
			s.cancelOne(r)
		}
	}
	for _, r := range s.upgradeRequests {
		if r.ClusterId == clusterID {
			s.cancelUpgrade(r)
		}
	}
}

func (s *Server) cancelOne(r *server.ApplyRequest) {
	if applyFinal(r.State) || r.CancelRequested {
		return
	}
	r.CancelRequested = true
	r.CanceledBy = &server.Actor{Kind: server.ActorKindAnonymous}
	if r.State == server.ApplyPending {
		s.endApply(r, server.ApplyCanceled, server.ApplyReasonCanceled)
		return
	}
	r.UpdatedAt = s.now()
	s.events.publish(server.ResourceKindApplyRequest, r.Id, server.Updated, r.ClusterId)
}

// CreateApplyRequest records an apply request, pending.
func (s *Server) CreateApplyRequest(_ context.Context, req server.CreateApplyRequestRequestObject) (server.CreateApplyRequestResponseObject, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	c, ok := s.clusters[req.ClusterId]
	if !ok {
		return server.CreateApplyRequest404ApplicationProblemPlusJSONResponse(problem(404, "no such cluster")), nil
	}
	scope := "createApplyRequest/" + req.ClusterId
	prev, reqHash, mismatch := s.replay(scope, req.Params.IdempotencyKey, req.Body)
	if mismatch {
		p := problem(422, idempotencyMismatch)
		return server.CreateApplyRequest422ApplicationProblemPlusJSONResponse{Type: p.Type, Title: p.Title, Status: p.Status, Detail: p.Detail}, nil
	}
	if b := req.Body; b.Previewed != nil {
		seen := map[string]bool{}
		why := ""
		for _, p := range *b.Previewed {
			if seen[p.MachineId] {
				why = "previewed names machine " + p.MachineId + " twice: name each machine once"
			}
			seen[p.MachineId] = true
		}
		if b.ConfigImportId == nil {
			why = "previewed names previews of a config import: give configImportId with it, or leave previewed out"
		}
		if why != "" {
			p := problem(422, why)
			return server.CreateApplyRequest422ApplicationProblemPlusJSONResponse{Type: p.Type, Title: p.Title, Status: p.Status, Detail: p.Detail}, nil
		}
	}
	if prev != nil {
		return prev.response.(server.CreateApplyRequest201JSONResponse), nil
	}
	var chosen []string
	if ids := req.Body.MachineIds; ids != nil {
		if len(*ids) == 0 {
			// No choice: never a request of every machine.
			rule := server.ApplyMachinesNone
			p := problem(422, "the machines are refused: "+string(rule))
			return server.CreateApplyRequest422ApplicationProblemPlusJSONResponse{Type: p.Type, Title: p.Title, Status: p.Status, Detail: p.Detail, Rule: &rule}, nil
		}
		seen := map[string]bool{}
		for _, id := range *ids {
			rule := server.ApplyMachinesRule("")
			switch m := s.machines[id]; {
			case seen[id]:
				rule = server.ApplyMachinesTwice
			case m == nil || m.ClusterId != req.ClusterId:
				rule = server.ApplyMachinesUnknown
			}
			if rule != "" {
				p := problem(422, "the machines are refused: "+string(rule))
				return server.CreateApplyRequest422ApplicationProblemPlusJSONResponse{Type: p.Type, Title: p.Title, Status: p.Status, Detail: p.Detail, Rule: &rule}, nil
			}
			seen[id] = true
			chosen = append(chosen, id)
		}
	}
	if w := req.Body.WorkersAtOnce; w != nil && !workersForm.MatchString(*w) {
		p := problem(422, "workersAtOnce is a number of machines from 1 to 50 or a percentage of the chosen workers from 1 to 50")
		return server.CreateApplyRequest422ApplicationProblemPlusJSONResponse{Type: p.Type, Title: p.Title, Status: p.Status, Detail: p.Detail}, nil
	}
	in := s.intents[req.ClusterId]
	// A request of the whole or the settings form reaches only the machines the version
	// covers, as the hub keeps them, judged after the version.
	if in != nil && in.Version == req.Body.IntentVersion && in.Form != server.IntentFormPatches {
		covered := []string{}
		if in.MachineIds != nil {
			covered = *in.MachineIds
		}
		if chosen != nil {
			for _, id := range chosen {
				if !slices.Contains(covered, id) {
					return server.CreateApplyRequest409ApplicationProblemPlusJSONResponse(applyProblem("a chosen machine is not in the configuration: leave it out, or import the cluster again (an import replaces the text and every layer)", server.ApplyConflictMachineNotImported)), nil
				}
			}
		} else {
			for _, id := range covered {
				if m := s.machines[id]; m != nil && m.ClusterId == req.ClusterId {
					chosen = append(chosen, id)
				}
			}
			if len(chosen) == 0 {
				return server.CreateApplyRequest409ApplicationProblemPlusJSONResponse(applyProblem("no machine of the cluster is in the configuration: import the cluster again", server.ApplyConflictMachineNotImported)), nil
			}
		}
	}
	switch {
	case applySettingOf(c) != server.OnRequest:
		return server.CreateApplyRequest409ApplicationProblemPlusJSONResponse(applyProblem("the cluster's setting apply is report: the hub takes no apply request for it", server.ApplyConflictApplyOff)), nil
	case c.Attachment.Mode != server.Manage:
		return server.CreateApplyRequest409ApplicationProblemPlusJSONResponse(applyProblem("the cluster's agent observes: the owner switches it to the manage mode in the cluster", server.ApplyConflictAgentObserves)), nil
	case chosen != nil && !s.agentChooses[req.ClusterId]:
		return server.CreateApplyRequest409ApplicationProblemPlusJSONResponse(applyProblem("the cluster's agent has not said in its session that it takes a request limited to chosen machines (it says so at each start of a session): update the agent, or restart its pod after this hub's upgrade", server.ApplyConflictAgentCannotChoose)), nil
	case in == nil || in.Version != req.Body.IntentVersion:
		return server.CreateApplyRequest409ApplicationProblemPlusJSONResponse(applyProblem("the intent version is not the cluster's current one; read the intent again", server.ApplyConflictIntentNotCurrent)), nil
	case textOf(in) == "" && len(s.intentLayers[req.ClusterId]) == 0:
		return server.CreateApplyRequest409ApplicationProblemPlusJSONResponse(applyProblem("the intent has neither a text nor a layer: there is nothing to apply", server.ApplyConflictIntentRefused)), nil
	case len(s.intentLayers[req.ClusterId]) > 0 && !s.agentLayers[req.ClusterId]:
		return server.CreateApplyRequest409ApplicationProblemPlusJSONResponse(applyProblem("the intent has targeted layers and the cluster's agent has not said in its session that it takes them (it says so at each start of a session): update the agent, or restart its pod after this hub's upgrade", server.ApplyConflictAgentCannotLayer)), nil
	case !s.layersServed(req.ClusterId) || textOf(in) != "" && !textServed(in):
		return server.CreateApplyRequest409ApplicationProblemPlusJSONResponse(applyProblem("this hub refuses the stored intent; replace it first", server.ApplyConflictIntentRefused)), nil
	}
	for _, u := range s.agentUpdates {
		if u.ClusterId == req.ClusterId && !agentUpdateFinal(u.State) {
			return server.CreateApplyRequest409ApplicationProblemPlusJSONResponse(applyProblem("an agent update of the cluster is not finished: its agent's pod is about to be replaced", server.ApplyConflictAgentUpdateOpen)), nil
		}
	}
	if s.openUpgradeOf(req.ClusterId) {
		return server.CreateApplyRequest409ApplicationProblemPlusJSONResponse(applyProblem("an upgrade request of the cluster is not finished: cancel it first", server.ApplyConflictUpgradeOpen)), nil
	}
	for _, r := range s.applyRequests {
		if r.ClusterId == req.ClusterId && !applyFinal(r.State) {
			return server.CreateApplyRequest409ApplicationProblemPlusJSONResponse(applyProblem("another apply request of the cluster is not finished", server.ApplyConflictRequestOpen)), nil
		}
	}
	if id := req.Body.ConfigImportId; id != nil {
		if why := s.importBinds(req.ClusterId, *id, in, chosen); why != "" {
			return server.CreateApplyRequest409ApplicationProblemPlusJSONResponse(applyProblem(why, server.ApplyConflictImportNotUsable)), nil
		}
		if p := req.Body.Previewed; p != nil {
			if why := s.previewedHeld(s.configImports[*id], in, chosen, *p); why != "" {
				return server.CreateApplyRequest409ApplicationProblemPlusJSONResponse(applyProblem(why, server.ApplyConflictPreviewChanged)), nil
			}
		}
	}
	now := s.now()
	r := &server.ApplyRequest{
		Id: s.nextID("ar"), ClusterId: req.ClusterId, IntentVersion: in.Version, State: server.ApplyPending,
		RequestedBy: server.Actor{Kind: server.ActorKindAnonymous}, CreatedAt: now, UpdatedAt: now,
		Machines: []server.MachineApplyProgress{}, AcknowledgedWarnings: []server.ApplyWarning{},
	}
	if a := req.Body.AcknowledgedWarnings; a != nil {
		r.AcknowledgedWarnings = append(r.AcknowledgedWarnings, *a...)
	}
	if chosen != nil {
		r.MachineIds = &chosen
	}
	if id := req.Body.ConfigImportId; id != nil {
		v := *id
		r.ConfigImportId = &v
	}
	if w := req.Body.WorkersAtOnce; w != nil {
		v := *w
		r.WorkersAtOnce = &v
	}
	s.applyRequests[r.Id] = r
	s.keepNewest(r.ClusterId)
	s.events.publish(server.ResourceKindApplyRequest, r.Id, server.Created, r.ClusterId)
	resp := server.CreateApplyRequest201JSONResponse{Body: clone(*r), Headers: server.CreateApplyRequest201ResponseHeaders{Location: applyLocation(r.ClusterId, r.Id)}}
	s.remember(scope, req.Params.IdempotencyKey, reqHash, resp, r.Id)
	return resp, nil
}

// textServed says whether this hub takes the intent's own text, by the
// checks of its form.
func textServed(in *server.ClusterIntent) bool {
	if in.Form == server.IntentFormWhole || in.Form == server.IntentFormSettings {
		return checkTextAs(in.Form, textOf(in)) == nil
	}
	return intent.Serves(textOf(in))
}

// workersForm is the form of workersAtOnce: 1 to 50, or 1 % to 50 %.
var workersForm = regexp.MustCompile(`^([1-9]|[1-4][0-9]|50)%?$`)

var applySorts = map[server.ApplyRequestSort]sortSpec[server.ApplyRequest]{
	server.ApplyRequestSortCreatedAt:      {key: func(r server.ApplyRequest) string { return timeKey(r.CreatedAt) }},
	server.ApplyRequestSortMinusCreatedAt: {key: func(r server.ApplyRequest) string { return timeKey(r.CreatedAt) }, desc: true},
}

// ListApplyRequests lists a cluster's requests.
func (s *Server) ListApplyRequests(_ context.Context, req server.ListApplyRequestsRequestObject) (server.ListApplyRequestsResponseObject, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if _, ok := s.clusters[req.ClusterId]; !ok {
		return server.ListApplyRequests404ApplicationProblemPlusJSONResponse(problem(404, "no such cluster")), nil
	}
	p := req.Params
	if p.Sort == nil {
		p.Sort = ptr(server.ApplyRequestSortMinusCreatedAt)
	}
	spec, ok := applySorts[*p.Sort]
	if !ok {
		return server.ListApplyRequests400ApplicationProblemPlusJSONResponse(problem(400, "unknown sort")), nil
	}
	var items []server.ApplyRequest
	for _, r := range s.applyRequests {
		if r.ClusterId != req.ClusterId {
			continue
		}
		if p.State != nil {
			keep := false
			for _, st := range *p.State {
				keep = keep || st == r.State
			}
			if !keep {
				continue
			}
		}
		items = append(items, clone(*r))
	}
	page, next, err := paginate(items, func(r server.ApplyRequest) string { return r.Id }, spec, signature(p, req.ClusterId), p.Cursor, p.PageSize)
	if err != nil {
		return server.ListApplyRequests400ApplicationProblemPlusJSONResponse(problem(400, err.Error())), nil
	}
	return server.ListApplyRequests200JSONResponse{Items: nonNil(page), NextCursor: next}, nil
}

// ListFleetApplyRequests lists the requests of every cluster: this
// implementation checks no credential, so every cluster is the caller's.
func (s *Server) ListFleetApplyRequests(_ context.Context, req server.ListFleetApplyRequestsRequestObject) (server.ListFleetApplyRequestsResponseObject, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	p := req.Params
	if p.Sort == nil {
		p.Sort = ptr(server.ApplyRequestSortMinusCreatedAt)
	}
	spec, ok := applySorts[*p.Sort]
	if !ok {
		return server.ListFleetApplyRequests400ApplicationProblemPlusJSONResponse(problem(400, "unknown sort")), nil
	}
	var items []server.ApplyRequest
	for _, r := range s.applyRequests {
		if p.State != nil && !slices.Contains(*p.State, r.State) {
			continue
		}
		items = append(items, clone(*r))
	}
	page, next, err := paginate(items, func(r server.ApplyRequest) string { return r.Id }, spec, signature(p), p.Cursor, p.PageSize)
	if err != nil {
		return server.ListFleetApplyRequests400ApplicationProblemPlusJSONResponse(problem(400, err.Error())), nil
	}
	return server.ListFleetApplyRequests200JSONResponse{Items: nonNil(page), NextCursor: next}, nil
}

// GetApplyRequest reads one request of a cluster.
func (s *Server) GetApplyRequest(_ context.Context, req server.GetApplyRequestRequestObject) (server.GetApplyRequestResponseObject, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	r, ok := s.applyRequests[req.Id]
	if !ok || r.ClusterId != req.ClusterId {
		return server.GetApplyRequest404ApplicationProblemPlusJSONResponse(problem(404, "no such apply request")), nil
	}
	return server.GetApplyRequest200JSONResponse(clone(*r)), nil
}

// CancelApplyRequest cancels a request.
func (s *Server) CancelApplyRequest(_ context.Context, req server.CancelApplyRequestRequestObject) (server.CancelApplyRequestResponseObject, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	r, ok := s.applyRequests[req.Id]
	if !ok || r.ClusterId != req.ClusterId {
		return server.CancelApplyRequest404ApplicationProblemPlusJSONResponse(problem(404, "no such apply request")), nil
	}
	s.cancelOne(r)
	if applyFinal(r.State) && r.State != server.ApplyCanceled {
		return server.CancelApplyRequest409ApplicationProblemPlusJSONResponse(applyProblem("the request has ended: it can no longer be canceled", server.ApplyConflictEnded)), nil
	}
	return server.CancelApplyRequest200JSONResponse(clone(*r)), nil
}

// applyRequestsKept is how many requests of a cluster are kept, as the
// hub's store keeps them.
const applyRequestsKept = 100

// keepNewest deletes the cluster's ended requests beyond the newest kept.
func (s *Server) keepNewest(clusterID string) {
	var of []*server.ApplyRequest
	for _, r := range s.applyRequests {
		if r.ClusterId == clusterID {
			of = append(of, r)
		}
	}
	slices.SortFunc(of, func(a, b *server.ApplyRequest) int {
		if c := b.CreatedAt.Compare(a.CreatedAt); c != 0 {
			return c
		}
		return strings.Compare(b.Id, a.Id)
	})
	for i, r := range of {
		if i >= applyRequestsKept && applyFinal(r.State) {
			delete(s.applyRequests, r.Id)
			s.events.publish(server.ResourceKindApplyRequest, r.Id, server.Deleted, clusterID)
		}
	}
}

// importBinds says why the config import id cannot bind a request of the
// intent on the chosen machines (every machine of the cluster when chosen
// is nil), or "": it must be the cluster's, ready, of an intent of the
// whole form, and hold a read with its digest of every such machine. The
// stand-in has no agent to check the reads; it keeps the id.
func (s *Server) importBinds(clusterID, id string, in *server.ClusterIntent, chosen []string) string {
	ci, ok := s.configImports[id]
	switch {
	case in.Form != server.IntentFormWhole:
		return "the intent is of the patches form: a config import binds only a request of the whole form; leave configImportId out"
	case !ok || ci.view.ClusterId != clusterID:
		return "the cluster has no such config import"
	case ci.view.State != server.ConfigImportStateReady || ci.reading == nil:
		return "the config import is not ready, or its values were dropped: import again"
	}
	read := map[string]bool{}
	for _, m := range ci.reading.Machines {
		if intentcore.ReadDigestForm.MatchString(m.Read) {
			read[m.ID] = true
		}
	}
	ids := chosen
	if ids == nil {
		for mid, m := range s.machines {
			if m.ClusterId == clusterID {
				ids = append(ids, mid)
			}
		}
	}
	for _, mid := range ids {
		if !read[mid] {
			return "the config import did not read every machine of the request with its digest (a machine not reached, or an agent before the digest): import again, or choose the machines it read"
		}
	}
	return ""
}
