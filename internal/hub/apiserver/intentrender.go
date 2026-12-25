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
	"github.com/minosfleet/minosd/internal/store"
)

// RenderClusterIntent computes one machine's settings from the intent: its
// text and the layers that reach the machine, merged as the agent merges
// them, each field with the part it came from. Talos's base under them is
// the agent's; with a config import it gives the machine's whole
// configuration as the agent rendered it there. It stores nothing. Its answer holds the intent's text in clear: only
// those who read the text read it. A text or a layer this hub refuses is
// not rendered.
func (s *Server) RenderClusterIntent(ctx context.Context, req server.RenderClusterIntentRequestObject) (server.RenderClusterIntentResponseObject, error) {
	if !readsText(ctx, req.ClusterId) {
		return server.RenderClusterIntent403ApplicationProblemPlusJSONResponse(problem(403, "only operators and admins of the cluster may read a machine's configuration")), nil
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
		return server.RenderClusterIntent404ApplicationProblemPlusJSONResponse(problem(404, "the cluster has no configuration")), nil
	case isOld(&set.ClusterIntent):
		return server.RenderClusterIntent409ApplicationProblemPlusJSONResponse(oldIntentProblem()), nil
	case req.Params.ConfigImport != nil:
		return renderSettingsWhole(set, machines, req.MachineId, imp)
	}
	return renderSettings(set, machines, req.MachineId)
}

// renderSettings answers a rendering: the settings that reach the machine,
// merged. Each text is judged first,
// as the agent judges it before it builds.
func renderSettings(set intentSet, machines []server.Machine, machineID string) (server.RenderClusterIntentResponseObject, error) {
	if checkSettings(set.Patches) != nil {
		return server.RenderClusterIntent409ApplicationProblemPlusJSONResponse(problem(409, "the saved configuration is invalid; fix it and save again")), nil
	}
	for _, l := range set.kept {
		if checkSettings(l.Patches) != nil {
			return server.RenderClusterIntent409ApplicationProblemPlusJSONResponse(problem(409, "patch "+l.ID+" is invalid; fix it and save again")), nil
		}
	}
	out, ok, err := intent.RenderSettingsFor(set.Patches, set.heldKept(), machines, machineID, set.Version)
	switch {
	case errors.Is(err, intent.ErrRenderTooLarge):
		return server.RenderClusterIntent409ApplicationProblemPlusJSONResponse(problem(409, "the configuration has too many fields to show")), nil
	case errors.Is(err, settingsmerge.ErrUnder) || errors.Is(err, settingsmerge.ErrUnreadable):
		// The merge refuses parts the agent would refuse for this machine
		// too: a narrower value under a broader one it cannot be set in.
		return server.RenderClusterIntent409ApplicationProblemPlusJSONResponse(problem(409, "the patches for this machine conflict; change the more specific one")), nil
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
		return conflict("the machine is not in this import; import again")
	case m.RenderedReason != "":
		return conflict("couldn't build the machine's configuration in this import: " + notRendered(m.RenderedReason))
	case m.Rendered == "":
		return conflict("this import has no result for the machine; import again, or update the agent")
	case m.RenderedVersion != set.Version:
		return conflict(fmt.Sprintf("the import is for version %d, the current version is %d; import again", m.RenderedVersion, set.Version))
	}
	if checkSettings(set.Patches) != nil {
		return conflict("the saved configuration is invalid; fix it and save again")
	}
	for _, l := range set.kept {
		if checkSettings(l.Patches) != nil {
			return conflict("patch " + l.ID + " is invalid; fix it and save again")
		}
	}
	out, ok, err := intent.RenderSettingsWhole(set.Patches, set.heldKept(), machines, machineID, set.Version, m.Rendered)
	switch {
	case errors.Is(err, intent.ErrRenderingUnread):
		return conflict("the imported configuration can't be parsed; import again")
	case errors.Is(err, intent.ErrLabelLayers):
		return conflict("not available when patches select machines by node label")
	case errors.Is(err, intent.ErrRenderTooLarge):
		return conflict("the configuration has too many fields to show")
	case errors.Is(err, settingsmerge.ErrUnder) || errors.Is(err, settingsmerge.ErrUnreadable):
		return conflict("the patches for this machine conflict; change the more specific one")
	case err != nil:
		return nil, err
	case !ok:
		return server.RenderClusterIntent404ApplicationProblemPlusJSONResponse(problem(404, "the machine is not one of the cluster's")), nil
	}
	return server.RenderClusterIntent200JSONResponse(out), nil
}
