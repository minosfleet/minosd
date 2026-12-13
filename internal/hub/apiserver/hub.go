package apiserver

import (
	"context"

	"github.com/minosfleet/minosd/internal/api/server"
)

// GetHub reads the hub's own version, as `minosd --version` prints it.
// A hub built without one says "(devel)".
func (s *Server) GetHub(context.Context, server.GetHubRequestObject) (server.GetHubResponseObject, error) {
	v := s.version
	if v == "" {
		v = "(devel)"
	}
	return server.GetHub200JSONResponse(server.HubInfo{Version: v}), nil
}
