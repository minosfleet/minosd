package apiserver

import (
	"context"
	"errors"

	"github.com/minosfleet/minosd/internal/api/server"
	intent "github.com/minosfleet/minosd/internal/intent/intentview"
	"github.com/minosfleet/minosd/internal/intent/settingsmerge"
	"github.com/minosfleet/minosd/internal/intent/wholeimport"
	"github.com/minosfleet/minosd/internal/store"
)

// RenderClusterIntent computes one machine's configuration from an intent
// of the whole form: its text and the layers that reach the machine,
// narrower over broader, each field with the part it came from. For an
// intent of the settings form it gives the settings that reach the machine,
// merged as the agent merges them: Talos's base under them is the agent's.
// It stores nothing. Its answer holds the intent's text in clear: only
// those who read the text read it. A text or a layer this hub refuses is
// not rendered.
func (s *Server) RenderClusterIntent(ctx context.Context, req server.RenderClusterIntentRequestObject) (server.RenderClusterIntentResponseObject, error) {
	if !readsText(ctx, req.ClusterId) {
		return server.RenderClusterIntent403ApplicationProblemPlusJSONResponse(problem(403, "only operators and admins of the cluster read a rendering")), nil
	}
	var (
		found, hasIntent bool
		set              intentSet
		machines         []server.Machine
	)
	err := s.store.Read(ctx, func(q store.Queries) (err error) {
		if found, err = clusterExists(ctx, q, req.ClusterId); err != nil || !found {
			return err
		}
		if set, hasIntent, err = readIntentSet(ctx, q, req.ClusterId); err != nil || !hasIntent {
			return err
		}
		machines, err = clusterMachines(ctx, q, req.ClusterId)
		return err
	})
	switch {
	case err != nil:
		return nil, err
	case !found:
		return server.RenderClusterIntent404ApplicationProblemPlusJSONResponse(problem(404, "no such cluster")), nil
	case !hasIntent:
		return server.RenderClusterIntent404ApplicationProblemPlusJSONResponse(problem(404, "the cluster has no intent")), nil
	case isSettings(&set.ClusterIntent):
		return renderSettings(set, machines, req.MachineId)
	case !isWhole(&set.ClusterIntent):
		return server.RenderClusterIntent409ApplicationProblemPlusJSONResponse(problem(409, "the intent is of the patches form: it changes what machines hold and is not their configuration")), nil
	}
	// Judged after the read's transaction, as a save judges a text.
	if checkTextAs(server.IntentFormWhole, set.Patches) != nil {
		return server.RenderClusterIntent409ApplicationProblemPlusJSONResponse(problem(409, "the intent's text is one this hub refuses; save it again")), nil
	}
	for _, l := range set.kept {
		if checkLayerAs(server.IntentFormWhole, l.Patches) != nil {
			return server.RenderClusterIntent409ApplicationProblemPlusJSONResponse(problem(409, "layer "+l.ID+" holds a text this hub refuses; save it again")), nil
		}
	}
	out, ok, err := intent.RenderFor(set.Patches, set.kept, machines, req.MachineId, set.Version)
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

// renderSettings answers a rendering of an intent of the settings form:
// the settings that reach the machine, merged. Each text is judged first,
// as the agent judges it before it builds.
func renderSettings(set intentSet, machines []server.Machine, machineID string) (server.RenderClusterIntentResponseObject, error) {
	if checkSettings(set.Patches) != nil {
		return server.RenderClusterIntent409ApplicationProblemPlusJSONResponse(problem(409, "the intent's text is one this hub refuses; save it again")), nil
	}
	for _, l := range set.kept {
		if checkSettings(l.Patches) != nil {
			return server.RenderClusterIntent409ApplicationProblemPlusJSONResponse(problem(409, "layer "+l.ID+" holds a text this hub refuses; save it again")), nil
		}
	}
	out, ok, err := intent.RenderSettingsFor(set.Patches, set.kept, machines, machineID, set.Version)
	switch {
	case errors.Is(err, intent.ErrRenderTooLarge):
		return server.RenderClusterIntent409ApplicationProblemPlusJSONResponse(problem(409, "the machine's settings hold more fields than a rendering answers")), nil
	case errors.Is(err, settingsmerge.ErrUnder) || errors.Is(err, settingsmerge.ErrUnreadable):
		// The merge refuses parts the agent would refuse for this machine
		// too: a narrower value under a broader one it cannot be set in.
		return server.RenderClusterIntent409ApplicationProblemPlusJSONResponse(problem(409, "the layers that reach the machine do not merge (a narrower value under a broader one it cannot be set in): change the narrower layer")), nil
	case err != nil:
		return nil, err
	case !ok:
		return server.RenderClusterIntent404ApplicationProblemPlusJSONResponse(problem(404, "the machine is not one of the cluster's")), nil
	}
	return server.RenderClusterIntent200JSONResponse(out), nil
}
