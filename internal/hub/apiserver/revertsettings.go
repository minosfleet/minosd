package apiserver

import (
	"context"
	"encoding/json"
	"errors"
	"slices"

	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/hub/events"
	core "github.com/minosfleet/minosd/internal/intent"
	intent "github.com/minosfleet/minosd/internal/intent/intentview"
	"github.com/minosfleet/minosd/internal/store"
)

// The revert of an apply of the settings form: the settings of the version
// the machines held before are saved again as they were, the text and every
// layer with its target. Unlike a revert of patches it computes no removal
// and asks nothing: the machine's configuration is Talos's base with the
// settings over it, so a setting the version does not say goes back to the
// base by itself.

// The words of the refusals only this form has.
const (
	otherFormHeld     = "the version the machines held before was saved in another form of the intent (patches, or the whole configuration): it cannot be saved as settings. Edit the text or a layer, or save a new import"
	otherContractHeld = "the version the machines held before stands on another Talos base (its contract) than the current one: going back would change every value of the base too. Edit the text or a layer, or save a new import"
	otherMachinesHeld = "the current version covers a machine the version before did not, or names its machines another way (a description's keys, or an import): a machine's settings from before may not be known, and the revert would put it back to Talos's defaults. Edit the text or a layer, or save a new import"
)

// revertsTo says why the settings of the version earlier are not saved over
// the current intent of the settings form; "" when they may.
func revertsTo(cur *store.ClusterIntent, earlier store.IntentVersion) (server.IntentRevertRefusal, string, error) {
	if intentForm(earlier.Form) != server.IntentFormSettings {
		return server.IntentRevertRefusedOtherForm, otherFormHeld, nil
	}
	if earlier.Contract != cur.Contract {
		return server.IntentRevertRefusedOtherContract, otherContractHeld, nil
	}
	if earlier.CoversBy != cur.CoversBy || normalMembers(earlier.Members) != normalMembers(cur.Members) {
		return server.IntentRevertRefusedOtherMachines, otherMachinesHeld, nil
	}
	// The new version covers what the current one does. A machine that left
	// the coverage since is not taken in again.
	was, err := coveredIDs(earlier.MachineIds.String)
	if err != nil {
		return "", "", err
	}
	now, err := coveredIDs(cur.MachineIds.String)
	if err != nil {
		return "", "", err
	}
	if slices.ContainsFunc(now, func(id string) bool { return !slices.Contains(was, id) }) {
		return server.IntentRevertRefusedOtherMachines, otherMachinesHeld, nil
	}
	return "", "", nil
}

func normalMembers(js string) string {
	if js == "[]" {
		return ""
	}
	return js
}

func coveredIDs(js string) (ids []string, err error) {
	if js == "" {
		return nil, nil
	}
	return ids, json.Unmarshal([]byte(js), &ids)
}

// settingsServed says whether this hub takes every text of the parts as a
// save of the settings form would.
func settingsServed(parts []core.RevertPart) bool {
	return !slices.ContainsFunc(parts, func(p core.RevertPart) bool { return p.Patches != "" && checkSettings(p.Patches) != nil })
}

// revertSettings is RevertClusterIntent for an intent of the settings form,
// once the request, its version and the one before are known.
func (s *Server) revertSettings(ctx context.Context, q store.Queries, ev *events.Batch, row store.ClusterIntent, requestID string, reverted, earlier store.IntentVersion,
	choices map[core.PartPath]core.RevertChoice, dryRun bool,
) (server.RevertClusterIntentResponseObject, error) {
	conflict := func(detail string, reason server.IntentRevertRefusal) server.RevertClusterIntentResponseObject {
		return server.RevertClusterIntent409ApplicationProblemPlusJSONResponse(intent.RevertProblem(problem(409, detail), &core.RevertError{Reason: string(reason)}))
	}
	if reason, detail, err := revertsTo(&row, earlier); err != nil || reason != "" {
		return conflict(detail, reason), err
	}
	if len(choices) > 0 {
		return server.RevertClusterIntent422ApplicationProblemPlusJSONResponse(intent.RevertProblem(problem(422, "a revert of settings asks for no choice: every value before is known"),
			&core.RevertError{Reason: core.RevertChoiceNotAsked})), nil
	}
	eParts, err := revertParts(earlier)
	if err != nil {
		return nil, err
	}
	rParts, err := revertParts(reverted)
	if err != nil {
		return nil, err
	}
	if !settingsServed(eParts) || !settingsServed(rParts) {
		return conflict("this hub refuses a kept text of the reverted or the earlier version", server.IntentRevertRefusedUnreadable), nil
	}
	paths, err := intent.SettingsRevertPaths(eParts, rParts)
	var re *core.RevertError
	if errors.As(err, &re) {
		return server.RevertClusterIntent409ApplicationProblemPlusJSONResponse(intent.RevertProblem(problem(409, "a layer was for other machines in the version before: revert it by hand"), err)), nil
	}
	if err != nil {
		return nil, err
	}
	out := server.IntentRevert{ApplyRequestId: requestID, RevertedVersion: reverted.Version, EarlierVersion: earlier.Version, CurrentVersion: row.Version, DryRun: dryRun, Paths: paths}
	if dryRun {
		return server.RevertClusterIntent200JSONResponse{Body: out, Headers: server.RevertClusterIntent200ResponseHeaders{ETag: quoteETag(row.Etag)}}, nil
	}
	if err := s.putRevertedLayers(ctx, q, ev, row.ClusterID, eParts); err != nil {
		return nil, err
	}
	return s.revertedAnswer(ctx, q, ev, row, earlier.Patches, "", server.IntentFormSettings, out)
}
