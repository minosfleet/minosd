package memory

import (
	"context"

	"github.com/minosfleet/minosd/internal/api/httpapi"
	"github.com/minosfleet/minosd/internal/api/server"
	intent "github.com/minosfleet/minosd/internal/intent/intentview"
)

// GetTalosLineFields gives the fields of a Talos line with the hub's own code.
func (s *Server) GetTalosLineFields(_ context.Context, req server.GetTalosLineFieldsRequestObject) (server.GetTalosLineFieldsResponseObject, error) {
	out, ok, err := intent.TalosLineFields(req.Line)
	if err != nil {
		return nil, err
	}
	if !ok {
		return server.GetTalosLineFields404ApplicationProblemPlusJSONResponse(httpapi.Problem(404, "the hub carries no schema for Talos "+string(req.Line))), nil
	}
	return server.GetTalosLineFields200JSONResponse(out), nil
}
