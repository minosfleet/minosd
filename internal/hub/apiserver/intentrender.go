package apiserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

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
		imp              renderImport
	)
	err := s.store.Read(ctx, func(q store.Queries) (err error) {
		if found, err = clusterExists(ctx, q, req.ClusterId); err != nil || !found {
			return err
		}
		if set, hasIntent, err = readIntentSet(ctx, q, req.ClusterId); err != nil || !hasIntent {
			return err
		}
		if machines, err = clusterMachines(ctx, q, req.ClusterId); err != nil || req.Params.ConfigImport == nil {
			return err
		}
		imp.row, imp.found, imp.conflict, err = s.readyImport(ctx, q, req.ClusterId, *req.Params.ConfigImport)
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
		if req.Params.ConfigImport != nil {
			return renderSettingsWhole(set, machines, req.MachineId, imp)
		}
		return renderSettings(set, machines, req.MachineId)
	case req.Params.ConfigImport != nil:
		return server.RenderClusterIntent409ApplicationProblemPlusJSONResponse(problem(409, "a whole configuration is read from an import for an intent of the settings form only")), nil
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
	out, ok, err := intent.RenderSettingsFor(set.Patches, set.heldKept(), machines, machineID, set.Version)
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

// renderImport is the config import a rendering reads the machine's whole
// configuration from.
type renderImport struct {
	row      store.ConfigImport
	found    bool
	conflict *server.ConfigImportProblem
}

// renderSettingsWhole answers the machine's whole configuration as the
// agent rendered it in the import's read, from the intent's current
// version, each field with what gives it.
func renderSettingsWhole(set intentSet, machines []server.Machine, machineID string, imp renderImport) (server.RenderClusterIntentResponseObject, error) {
	conflict := func(detail string) (server.RenderClusterIntentResponseObject, error) {
		return server.RenderClusterIntent409ApplicationProblemPlusJSONResponse(problem(409, detail)), nil
	}
	if !slices.ContainsFunc(machines, func(m server.Machine) bool { return m.Id == machineID }) {
		return server.RenderClusterIntent404ApplicationProblemPlusJSONResponse(problem(404, "the machine is not one of the cluster's")), nil
	}
	switch {
	case !imp.found:
		return server.RenderClusterIntent404ApplicationProblemPlusJSONResponse(problem(404, "no such config import of the cluster")), nil
	case imp.conflict != nil:
		detail := "the import is not ready"
		if imp.conflict.Detail != nil {
			detail = *imp.conflict.Detail
		}
		return conflict(detail)
	}
	var reading intent.ImportReading
	if err := json.Unmarshal([]byte(imp.row.Reading.String), &reading); err != nil {
		return nil, fmt.Errorf("config import %s: reading: %w", imp.row.ID, err)
	}
	var m *intent.ImportMachine
	for i := range reading.Machines {
		if reading.Machines[i].ID == machineID {
			m = &reading.Machines[i]
		}
	}
	switch {
	case m == nil:
		return conflict("the import did not read the machine")
	case m.RenderedReason != "":
		return conflict("the agent did not render the machine in this import: " + m.RenderedReason)
	case m.Rendered == "":
		return conflict("the agent did not render the machine in this import: it held no intent of the settings form, or its version does not render")
	case m.RenderedVersion != set.Version:
		return conflict(fmt.Sprintf("the import rendered version %d and the intent is at version %d: import again", m.RenderedVersion, set.Version))
	}
	if checkSettings(set.Patches) != nil {
		return conflict("the intent's text is one this hub refuses; save it again")
	}
	for _, l := range set.kept {
		if checkSettings(l.Patches) != nil {
			return conflict("layer " + l.ID + " holds a text this hub refuses; save it again")
		}
	}
	out, ok, err := intent.RenderSettingsWhole(set.Patches, set.heldKept(), machines, machineID, set.Version, m.Rendered)
	switch {
	case errors.Is(err, intent.ErrRenderingUnread):
		return conflict("the agent's rendering in this import cannot be read as a configuration: import again")
	case errors.Is(err, intent.ErrLabelLayers):
		return conflict("the intent has layers targeted by node labels: which reach the machine, and so where its values come from, the hub cannot tell")
	case errors.Is(err, intent.ErrRenderTooLarge):
		return conflict("the machine's configuration holds more fields than a rendering answers")
	case errors.Is(err, settingsmerge.ErrUnder) || errors.Is(err, settingsmerge.ErrUnreadable):
		return conflict("the layers that reach the machine do not merge (a narrower value under a broader one it cannot be set in): change the narrower layer")
	case err != nil:
		return nil, err
	case !ok:
		return server.RenderClusterIntent404ApplicationProblemPlusJSONResponse(problem(404, "the machine is not one of the cluster's")), nil
	}
	return server.RenderClusterIntent200JSONResponse(out), nil
}
