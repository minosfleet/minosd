package apiserver

import (
	"context"

	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/intent/intentview"
)

// GetTalosLineFields reads the fields of a Talos line's configuration from
// the schema the hub carries for it, for the console's completion. It holds
// nothing of any cluster and is the same for every caller.
func (s *Server) GetTalosLineFields(_ context.Context, req server.GetTalosLineFieldsRequestObject) (server.GetTalosLineFieldsResponseObject, error) {
	out, ok, err := intentview.TalosLineFields(req.Line)
	if err != nil {
		return nil, err
	}
	if !ok {
		return server.GetTalosLineFields404ApplicationProblemPlusJSONResponse(problem(404, "the hub carries no schema for Talos "+string(req.Line))), nil
	}
	return server.GetTalosLineFields200JSONResponse(out), nil
}
