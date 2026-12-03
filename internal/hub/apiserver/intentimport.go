package apiserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/minosfleet/minosd/internal/api/server"
	intent "github.com/minosfleet/minosd/internal/intent/intentview"
	"github.com/minosfleet/minosd/internal/store"
)

// GetIntentImportProposal proposes the intent's first version from the
// agent's last report of the cluster's settings, kept with them. It stores
// nothing. Its answer holds values of the cluster's configuration in clear,
// as an intent's text does: only those who read the text read it. The parts
// are checked after the read's transaction, as a save checks a text.
func (s *Server) GetIntentImportProposal(ctx context.Context, req server.GetIntentImportProposalRequestObject) (server.GetIntentImportProposalResponseObject, error) {
	if !readsText(ctx, req.ClusterId) {
		return server.GetIntentImportProposal403ApplicationProblemPlusJSONResponse(problem(403, "only operators and admins of the cluster read an import proposal")), nil
	}
	var (
		found, hasIntent bool
		machines         []server.Machine
		facts            *intent.ImportFacts
		observedAt       time.Time
	)
	err := s.store.Read(ctx, func(q store.Queries) (err error) {
		if found, err = clusterExists(ctx, q, req.ClusterId); err != nil || !found {
			return err
		}
		if _, hasIntent, err = getIntent(ctx, q, req.ClusterId); err != nil || hasIntent {
			return err
		}
		if machines, err = clusterMachines(ctx, q, req.ClusterId); err != nil {
			return err
		}
		doc, err := q.GetClusterSettings(ctx, req.ClusterId)
		if errors.Is(err, store.ErrNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		var c storedSettings
		if err := json.Unmarshal([]byte(doc.Doc), &c); err != nil {
			return fmt.Errorf("settings of cluster %s: %w", req.ClusterId, err)
		}
		facts = c.Import
		if c.ObservedAt != nil {
			observedAt = *c.ObservedAt
		}
		return nil
	})
	switch {
	case err != nil:
		return nil, err
	case !found:
		return server.GetIntentImportProposal404ApplicationProblemPlusJSONResponse(problem(404, "no such cluster")), nil
	case hasIntent:
		return server.GetIntentImportProposal409ApplicationProblemPlusJSONResponse(problem(409, "the cluster has an intent; the import makes the first version only")), nil
	}
	out, why := intent.Proposal(req.ClusterId, facts, machines, observedAt)
	if why != "" {
		return server.GetIntentImportProposal409ApplicationProblemPlusJSONResponse(problem(409, string(why))), nil
	}
	return server.GetIntentImportProposal200JSONResponse(out), nil
}
