package memory

import (
	"context"
	"errors"
	"slices"
	"strings"

	"github.com/minosfleet/minosd/internal/api/server"
	intent "github.com/minosfleet/minosd/internal/intent/intentview"
	"github.com/minosfleet/minosd/internal/intent/wholeimport"
)

// RenderClusterIntent renders a machine's configuration from an intent of
// the whole form with the hub's own code. Nothing is kept. As everywhere in
// this server, no credential is checked.
func (s *Server) RenderClusterIntent(_ context.Context, req server.RenderClusterIntentRequestObject) (server.RenderClusterIntentResponseObject, error) {
	s.mu.Lock()
	_, found := s.clusters[req.ClusterId]
	in, hasIntent := s.intents[req.ClusterId]
	var (
		text    string
		version int64
		whole   bool
		layers  []intent.SetLayer
	)
	if hasIntent {
		text, version, whole = textOf(in), in.Version, in.Form == server.IntentFormWhole
		layers, _ = s.setLayers(req.ClusterId)
	}
	machines := s.clusterMachines(req.ClusterId)
	s.mu.Unlock()
	switch {
	case !found:
		return server.RenderClusterIntent404ApplicationProblemPlusJSONResponse(problem(404, "no such cluster")), nil
	case !hasIntent:
		return server.RenderClusterIntent404ApplicationProblemPlusJSONResponse(problem(404, "the cluster has no intent")), nil
	case req.Params.ConfigImport != nil:
		// This server keeps no intent of the settings form.
		return server.RenderClusterIntent409ApplicationProblemPlusJSONResponse(problem(409, "a whole configuration is read from an import for an intent of the settings form only")), nil
	case !whole:
		return server.RenderClusterIntent409ApplicationProblemPlusJSONResponse(problem(409, "the intent is of the patches form: it changes what machines hold and is not their configuration")), nil
	}
	if checkTextAs(server.IntentFormWhole, text) != nil {
		return server.RenderClusterIntent409ApplicationProblemPlusJSONResponse(problem(409, "the intent's text is one this hub refuses; save it again")), nil
	}
	for _, l := range layers {
		if checkLayerAs(server.IntentFormWhole, l.Patches) != nil {
			return server.RenderClusterIntent409ApplicationProblemPlusJSONResponse(problem(409, "layer "+l.ID+" holds a text this hub refuses; save it again")), nil
		}
	}
	slices.SortFunc(machines, func(a, b server.Machine) int { return strings.Compare(a.Id, b.Id) })
	out, ok, err := intent.RenderFor(text, layers, machines, req.MachineId, version)
	switch {
	case errors.Is(err, intent.ErrRenderTooLarge):
		return server.RenderClusterIntent409ApplicationProblemPlusJSONResponse(problem(409, "the machine's configuration holds more fields than a rendering answers")), nil
	case errors.Is(err, wholeimport.ErrNotRendered):
		// Each part was checked alone when it was saved: a narrower layer
		// may still put a value over one the machine keeps.
		return server.RenderClusterIntent409ApplicationProblemPlusJSONResponse(problem(409, "a layer that reaches the machine puts a value over one the machine keeps, or a part the hub cannot render: change that layer")), nil
	case err != nil:
		return nil, err
	case !ok:
		return server.RenderClusterIntent404ApplicationProblemPlusJSONResponse(problem(404, "the machine is not one of the cluster's")), nil
	}
	return server.RenderClusterIntent200JSONResponse(out), nil
}
