package apiserver

import (
	"context"

	"github.com/minosfleet/minosd/internal/api/server"
	intent "github.com/minosfleet/minosd/internal/intent/intentview"
	"github.com/minosfleet/minosd/internal/store"
)

// GetIntentImportProposal answers where the first intent comes from now: a
// config import, which reads the machines' whole configuration. The
// operation goes with the patches form.
func (s *Server) GetIntentImportProposal(ctx context.Context, req server.GetIntentImportProposalRequestObject) (server.GetIntentImportProposalResponseObject, error) {
	var found bool
	if err := s.store.Read(ctx, func(q store.Queries) (err error) {
		found, err = clusterExists(ctx, q, req.ClusterId)
		return err
	}); err != nil {
		return nil, err
	}
	if !found {
		return server.GetIntentImportProposal404ApplicationProblemPlusJSONResponse(problem(404, "no such cluster")), nil
	}
	base := problem(409, intent.UseConfigImport)
	return server.GetIntentImportProposal409ApplicationProblemPlusJSONResponse{Type: base.Type, Title: base.Title, Status: base.Status, Detail: base.Detail, Conflict: server.IntentImportConflictUseConfigImport}, nil
}
