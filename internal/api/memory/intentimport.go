package memory

import (
	"context"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/minosfleet/minosd/internal/api/server"
	intent "github.com/minosfleet/minosd/internal/intent/intentview"
)

// GetIntentImportProposal proposes the intent's first version with the
// hub's own code, from the import facts given with the server's last
// report of the cluster's settings. Nothing is kept. As everywhere in this
// server, no credential is checked.
func (s *Server) GetIntentImportProposal(_ context.Context, req server.GetIntentImportProposalRequestObject) (server.GetIntentImportProposalResponseObject, error) {
	s.mu.Lock()
	_, found := s.clusters[req.ClusterId]
	_, hasIntent := s.intents[req.ClusterId]
	var machines []server.Machine
	for _, m := range s.machines {
		if m.ClusterId == req.ClusterId {
			machines = append(machines, clone(*m))
		}
	}
	var facts *intent.ImportFacts
	if f := s.imports[req.ClusterId]; f != nil {
		facts = new(clone(*f))
	}
	var documents map[string][]string
	if f := s.rewrite[req.ClusterId]; f != nil {
		documents = maps.Clone(f.Documents)
	}
	var observedAt time.Time
	if set := s.settings[req.ClusterId]; set != nil && set.ObservedAt != nil {
		observedAt = *set.ObservedAt
	}
	s.mu.Unlock()
	switch {
	case !found:
		return server.GetIntentImportProposal404ApplicationProblemPlusJSONResponse(problem(404, "no such cluster")), nil
	case hasIntent:
		return importConflict(intent.ImportProblem{Conflict: server.IntentImportConflictHasIntent, Detail: "the cluster has an intent; the import makes the first version only"}), nil
	}
	slices.SortFunc(machines, func(a, b server.Machine) int { return strings.Compare(a.Id, b.Id) })
	out, why := intent.Proposal(req.ClusterId, facts, machines, observedAt)
	if why != nil {
		return importConflict(*why), nil
	}
	intent.WithUnreadDocuments(&out, facts.Machines, documents)
	return server.GetIntentImportProposal200JSONResponse(out), nil
}

// importConflict is the 409 of an import proposal, with its reason.
func importConflict(p intent.ImportProblem) server.GetIntentImportProposal409ApplicationProblemPlusJSONResponse {
	base := problem(409, p.Detail)
	return server.GetIntentImportProposal409ApplicationProblemPlusJSONResponse{Type: base.Type, Title: base.Title, Status: base.Status, Detail: base.Detail, Conflict: p.Conflict}
}
