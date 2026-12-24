package memory

import (
	"context"
	"errors"
	"slices"
	"strings"

	"github.com/minosfleet/minosd/internal/api/server"
	intent "github.com/minosfleet/minosd/internal/intent/intentview"
	"github.com/minosfleet/minosd/internal/intent/settingsmerge"
)

// RenderClusterIntent renders the settings that reach a machine with the
// hub's own code; with a config import, over the rendering the import's read
// gave of it. Nothing is kept. As everywhere in this server, no credential is
// checked.
func (s *Server) RenderClusterIntent(_ context.Context, req server.RenderClusterIntentRequestObject) (server.RenderClusterIntentResponseObject, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	conflict := func(detail string) (server.RenderClusterIntentResponseObject, error) {
		return server.RenderClusterIntent409ApplicationProblemPlusJSONResponse(problem(409, detail)), nil
	}
	if _, ok := s.clusters[req.ClusterId]; !ok {
		return server.RenderClusterIntent404ApplicationProblemPlusJSONResponse(problem(404, "no such cluster")), nil
	}
	in, ok := s.intents[req.ClusterId]
	if !ok {
		return server.RenderClusterIntent404ApplicationProblemPlusJSONResponse(problem(404, "the cluster has no intent")), nil
	}
	if intent.OldForm(in) {
		return server.RenderClusterIntent409ApplicationProblemPlusJSONResponse(oldIntentProblem()), nil
	}
	if !s.served(in) {
		return conflict("the intent or a layer holds a text this hub refuses; save it again")
	}
	layers, _ := s.setLayers(req.ClusterId)
	machines := s.clusterMachines(req.ClusterId)
	slices.SortFunc(machines, func(a, b server.Machine) int { return strings.Compare(a.Id, b.Id) })
	var (
		out   server.IntentRendering
		found bool
		err   error
	)
	if id := req.Params.ConfigImport; id == nil {
		out, found, err = intent.RenderSettingsFor(textOf(in), layers, machines, req.MachineId, in.Version)
	} else {
		ci, ok := s.configImportOf(req.ClusterId, *id)
		if !ok {
			return server.RenderClusterIntent404ApplicationProblemPlusJSONResponse(problem(404, "no such config import of the cluster")), nil
		}
		if c := conflictOf(ci); c != nil {
			return conflict(*c.Detail)
		}
		i := slices.IndexFunc(ci.reading.Machines, func(m intent.ImportMachine) bool { return m.ID == req.MachineId })
		if i < 0 || ci.reading.Machines[i].Rendered == "" || ci.reading.Machines[i].RenderedVersion != in.Version {
			return conflict("the import holds no rendering of the machine by the intent's current version: import again")
		}
		out, found, err = intent.RenderSettingsWhole(textOf(in), layers, machines, req.MachineId, in.Version, ci.reading.Machines[i].Rendered)
	}
	switch {
	case errors.Is(err, intent.ErrRenderTooLarge):
		return conflict("the machine's settings hold more fields than a rendering answers")
	case errors.Is(err, intent.ErrRenderingUnread), errors.Is(err, intent.ErrLabelLayers):
		return conflict(err.Error())
	case errors.Is(err, settingsmerge.ErrUnder), errors.Is(err, settingsmerge.ErrUnreadable):
		return conflict("the layers that reach the machine do not merge (a narrower value under a broader one it cannot be set in): change the narrower layer")
	case err != nil:
		return nil, err
	case !found:
		return server.RenderClusterIntent404ApplicationProblemPlusJSONResponse(problem(404, "the machine is not one of the cluster's")), nil
	}
	return server.RenderClusterIntent200JSONResponse(out), nil
}
