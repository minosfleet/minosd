package memory

import (
	"context"
	"errors"

	"github.com/minosfleet/minosd/internal/api/httpapi"
	"github.com/minosfleet/minosd/internal/api/server"
	intent "github.com/minosfleet/minosd/internal/intent/intentview"
)

// CheckClusterDescription is the hub's check with the hub's own code, on
// this server's machines; it knows no machine's documents.
func (s *Server) CheckClusterDescription(ctx context.Context, req server.CheckClusterDescriptionRequestObject) (server.CheckClusterDescriptionResponseObject, error) {
	httpapi.ChangesNothing(ctx)
	u := uploadOf(*req.Body)
	d, problems, err := checkDescription(ctx, u)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	_, found := s.clusters[req.ClusterId]
	machines := s.clusterMachines(req.ClusterId)
	s.mu.Unlock()
	switch {
	case !found:
		return server.CheckClusterDescription404ApplicationProblemPlusJSONResponse(problem(404, "no such cluster")), nil
	case problems != nil:
		return server.CheckClusterDescription422ApplicationProblemPlusJSONResponse(descriptionRefused(problems)), nil
	}
	out, err := intent.CheckDescribed(ctx, u.File, d, intent.FindDescribed(machines, nil), nil)
	if errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil {
		return server.CheckClusterDescription503ApplicationProblemPlusJSONResponse(problem(503, "the check took longer than the hub allows; try again")), nil
	}
	if err != nil {
		return nil, err
	}
	return server.CheckClusterDescription200JSONResponse(out), nil
}
