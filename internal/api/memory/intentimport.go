package memory

import (
	"context"

	"github.com/minosfleet/minosd/internal/api/server"
	intent "github.com/minosfleet/minosd/internal/intent/intentview"
)

// GetIntentImportProposal answers that a config import makes the first
// intent, as the hub does.
func (s *Server) GetIntentImportProposal(_ context.Context, req server.GetIntentImportProposalRequestObject) (server.GetIntentImportProposalResponseObject, error) {
	s.mu.Lock()
	_, found := s.clusters[req.ClusterId]
	s.mu.Unlock()
	if !found {
		return server.GetIntentImportProposal404ApplicationProblemPlusJSONResponse(problem(404, "no such cluster")), nil
	}
	base := problem(409, intent.UseConfigImport)
	return server.GetIntentImportProposal409ApplicationProblemPlusJSONResponse{Type: base.Type, Title: base.Title, Status: base.Status, Detail: base.Detail, Conflict: server.IntentImportConflictUseConfigImport}, nil
}
