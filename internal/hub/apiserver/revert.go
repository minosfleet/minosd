package apiserver

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/minosfleet/minosd/internal/api/httpapi"
	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/hub/events"
	core "github.com/minosfleet/minosd/internal/intent"
	intent "github.com/minosfleet/minosd/internal/intent/intentview"
	"github.com/minosfleet/minosd/internal/store"
)

// recordAge is how long before the request a machine's report may last
// have been received for the record to count it: an older one counts as
// none. The time judged is the report's kept time, which the same report
// received again moves forward (writeReport, reportRefresh): an agent that
// keeps reporting keeps its record current, a silent one lets it age.
const recordAge = 10 * time.Minute

// anyConfirmed says whether a machine of the request ended confirmed.
func anyConfirmed(r store.ApplyRequest) (bool, error) {
	var steps []applyStep
	if err := json.Unmarshal([]byte(r.Machines), &steps); err != nil {
		return false, err
	}
	for _, st := range steps {
		if st.State == string(server.MachineApplyConfirmed) {
			return true, nil
		}
	}
	return false, nil
}

// anyHeld says whether the request left its machines holding its version:
// a machine confirmed (as before), or a request that ended done where a
// machine already met the version and was refused with noChange, as the
// apply of an imported configuration ends. A request that failed or was
// called off counts only by a confirmed machine. Like a confirmed one, a
// request of chosen machines counts for the cluster: the revert's preview
// shows what each machine would get.
func anyHeld(r store.ApplyRequest) (bool, error) {
	var steps []applyStep
	if err := json.Unmarshal([]byte(r.Machines), &steps); err != nil {
		return false, err
	}
	for _, st := range steps {
		if st.State == string(server.MachineApplyConfirmed) ||
			(r.State == string(server.ApplyDone) && st.State == string(server.MachineApplyRefused) && st.Reason == string(server.MachineApplyReasonNoChange)) {
			return true, nil
		}
	}
	return false, nil
}

// appliedBefore is the version of the latest request of reqs made before
// ar that ended with a machine holding another version than ar's (anyHeld):
// what the machines held before ar's version reached them. An apply that
// found its machines already meeting its version counts: the import of a
// running cluster's configuration is applied so. found is false when no
// kept request did.
func appliedBefore(reqs []store.ApplyRequest, ar store.ApplyRequest) (version int64, found bool, err error) {
	var at int64
	for _, r := range reqs {
		if r.ID == ar.ID || r.CreatedAt > ar.CreatedAt || r.IntentVersion == ar.IntentVersion || !applyFinal(r.State) {
			continue
		}
		if (found && r.CreatedAt <= at) || r.Machines == "" {
			continue
		}
		held, err := anyHeld(r)
		if err != nil {
			return 0, false, err
		}
		if held {
			version, at, found = r.IntentVersion, r.CreatedAt, true
		}
	}
	return version, found, nil
}

// heldBefore is the version the machines held before ar's version reached
// them: the later of the one an earlier request applied (appliedBefore) and
// the one an import read from them. The version saved before is not it: it
// may never have reached them. found is false when the hub knows of none.
func heldBefore(ctx context.Context, q store.Queries, ar store.ApplyRequest) (version int64, found bool, err error) {
	reqs, err := q.ListApplyRequests(ctx, ar.ClusterID)
	if err != nil {
		return 0, false, err
	}
	applied, _, err := appliedBefore(reqs, ar)
	if err != nil {
		return 0, false, err
	}
	read, err := q.HeldIntentVersionBefore(ctx, ar.ClusterID, ar.IntentVersion)
	if err != nil {
		return 0, false, err
	}
	version = max(applied, read)
	return version, version > 0, nil
}

// revertParts are a kept version's parts as a revert reads them: the text,
// then the layers.
func revertParts(v store.IntentVersion) []core.RevertPart {
	out := []core.RevertPart{{Patches: v.Patches}}
	for _, l := range v.Layers {
		out = append(out, core.RevertPart{Layer: l.ID, Target: l.Target, Position: l.Position, Patches: l.Patches})
	}
	return out
}

// noEarlierHeld is the refusal of a revert when the hub knows of no version
// the machines held before the apply.
const noEarlierHeld = "the hub knows of no other version the machines held before this apply, applied or imported: there is nothing to go back to"

// The words of the refusals of a version that cannot be saved again.
const (
	otherFormHeld     = "the version the machines held before was saved by an earlier release in a form that is no more: it cannot be saved again. Edit the text or a layer, or save a new import"
	otherContractHeld = "the version the machines held before stands on another Talos base (its contract) than the current one: going back would change every value of the base too. Edit the text or a layer, or save a new import"
	otherMachinesHeld = "the current version covers a machine the version before did not, or names its machines another way (a description's keys, or an import): a machine's settings from before may not be known, and the revert would put it back to Talos's defaults. Edit the text or a layer, or save a new import"
)

// revertsTo says why the settings of the version earlier are not saved over
// the current intent; "" when they may.
func revertsTo(cur *store.ClusterIntent, earlier store.IntentVersion) (server.IntentRevertRefusal, string, error) {
	if intent.OldFormOf(earlier.Form) != "" {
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
// save would.
func settingsServed(parts []core.RevertPart) bool {
	return !slices.ContainsFunc(parts, func(p core.RevertPart) bool { return checkSettings(p.Patches) != nil })
}

// RevertClusterIntent makes the version that reverts an apply, or says on
// a dry run what it would be: the settings of the version the machines held
// before are saved again as they were, the text and every layer with its
// target. It computes no removal and asks nothing: the machine's
// configuration is Talos's base with the settings over it, so a setting the
// version does not say goes back to the base by itself.
func (s *Server) RevertClusterIntent(ctx context.Context, req server.RevertClusterIntentRequestObject) (resp server.RevertClusterIntentResponseObject, err error) {
	body := req.Body
	// A dry run changes nothing on every path.
	dryRun := body.DryRun != nil && *body.DryRun
	if dryRun {
		httpapi.ChangesNothing(ctx)
	}
	conflict := func(detail string, err error) {
		resp = server.RevertClusterIntent409ApplicationProblemPlusJSONResponse(intent.RevertProblem(problem(409, detail), err))
	}
	err = s.write(ctx, func(q store.Queries, ev *events.Batch) error {
		if found, err := clusterExists(ctx, q, req.ClusterId); err != nil || !found {
			resp = server.RevertClusterIntent404ApplicationProblemPlusJSONResponse(problem(404, "no such cluster"))
			return err
		}
		// Only its description writes a described cluster's intent.
		if d, err := described(ctx, q, req.ClusterId); err != nil || d {
			if d {
				resp = server.RevertClusterIntent409ApplicationProblemPlusJSONResponse(intent.RevertProblem(describedProblem(), &core.RevertError{Reason: string(server.IntentRevertRefusedDescribedCluster)}))
			}
			return err
		}
		row, found, err := getIntent(ctx, q, req.ClusterId)
		if err != nil {
			return err
		}
		if !found {
			resp = server.RevertClusterIntent404ApplicationProblemPlusJSONResponse(problem(404, "the cluster has no intent"))
			return nil
		}
		if !matchesIfMatch(req.Params.IfMatch, row.Etag) {
			resp = server.RevertClusterIntent412ApplicationProblemPlusJSONResponse(problem(412, "If-Match does not match the current etag; read the intent again"))
			return nil
		}
		if isOld(&row) {
			resp = server.RevertClusterIntent409ApplicationProblemPlusJSONResponse(intent.RevertProblem(oldIntentProblem(), nil))
			return nil
		}
		ar, err := requestOf(ctx, q, req.ClusterId, body.ApplyRequestId)
		if err != nil {
			return err
		}
		if ar == nil {
			resp = server.RevertClusterIntent404ApplicationProblemPlusJSONResponse(problem(404, "no such apply request of the cluster"))
			return nil
		}
		if !applyFinal(ar.State) {
			conflict("the apply request has not ended: cancel it, or wait for its end", &core.RevertError{Reason: string(server.IntentRevertRefusedApplyOpen)})
			return nil
		}
		confirmed, err := anyConfirmed(*ar)
		if err != nil {
			return err
		}
		if !confirmed {
			conflict("no machine of the request ended confirmed: it changed nothing to revert", &core.RevertError{Reason: string(server.IntentRevertRefusedNotConfirmed)})
			return nil
		}
		if row.Version != ar.IntentVersion {
			conflict("the intent's current version is not the one the request applied: revert the later changes first", &core.RevertError{Reason: string(server.IntentRevertRefusedNotLatest)})
			return nil
		}
		reverted, err := q.GetIntentVersion(ctx, req.ClusterId, ar.IntentVersion)
		var earlier store.IntentVersion
		if err == nil {
			v, found, herr := heldBefore(ctx, q, *ar)
			switch {
			case herr != nil:
				err = herr
			case !found:
				err = store.ErrNotFound
			default:
				earlier, err = q.GetIntentVersion(ctx, req.ClusterId, v)
			}
		}
		if errors.Is(err, store.ErrNotFound) {
			conflict(noEarlierHeld, &core.RevertError{Reason: string(server.IntentRevertRefusedNoEarlierVersion)})
			return nil
		}
		if err != nil {
			return err
		}
		resp, err = s.revertSettings(ctx, q, ev, row, ar.ID, reverted, earlier, dryRun)
		return err
	})
	if e, ok := intentTooLarge(err); ok {
		return server.RevertClusterIntent409ApplicationProblemPlusJSONResponse(intent.RevertProblem(e.problem(), nil)), nil
	}
	return resp, err
}

// revertSettings is RevertClusterIntent once the request, its version and the one before are known.
func (s *Server) revertSettings(ctx context.Context, q store.Queries, ev *events.Batch, row store.ClusterIntent, requestID string, reverted, earlier store.IntentVersion, dryRun bool) (server.RevertClusterIntentResponseObject, error) {
	conflict := func(detail string, reason server.IntentRevertRefusal) server.RevertClusterIntentResponseObject {
		return server.RevertClusterIntent409ApplicationProblemPlusJSONResponse(intent.RevertProblem(problem(409, detail), &core.RevertError{Reason: string(reason)}))
	}
	if reason, detail, err := revertsTo(&row, earlier); err != nil || reason != "" {
		return conflict(detail, reason), err
	}
	eParts, rParts := revertParts(earlier), revertParts(reverted)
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
	return s.revertedAnswer(ctx, q, ev, row, earlier.Patches, out)
}

// putRevertedLayers makes the cluster's layers those of the parts: a layer
// not among them goes.
func (s *Server) putRevertedLayers(ctx context.Context, q store.Queries, ev *events.Batch, clusterID string, parts []core.RevertPart) error {
	keep := map[string]bool{}
	for _, p := range parts {
		keep[p.Layer] = true
	}
	cur, err := q.ListIntentLayers(ctx, clusterID)
	if err != nil {
		return err
	}
	have := map[string]bool{}
	for _, l := range cur {
		have[l.ID] = true
		if keep[l.ID] {
			continue
		}
		if _, err := q.DeleteIntentLayer(ctx, clusterID, l.ID); err != nil {
			return err
		}
		ev.Publish(server.ResourceKindIntentLayer, l.ID, server.Deleted, clusterID)
	}
	kind, id := savedBy(ctx)
	for _, p := range parts {
		if p.Layer == "" {
			continue
		}
		l := store.IntentLayer{ID: p.Layer, ClusterID: clusterID, Target: p.Target, Patches: p.Patches, Position: p.Position,
			SavedByKind: kind, SavedByID: id, SavedAt: store.Micros(s.now()), Etag: newETag()}
		if err := q.PutIntentLayer(ctx, l); err != nil {
			return err
		}
		action := server.Created
		if have[l.ID] {
			action = server.Updated
		}
		ev.Publish(server.ResourceKindIntentLayer, l.ID, action, clusterID)
	}
	return nil
}

// revertedAnswer saves the version a revert makes and answers with it.
func (s *Server) revertedAnswer(ctx context.Context, q store.Queries, ev *events.Batch, row store.ClusterIntent, text string, out server.IntentRevert) (server.RevertClusterIntentResponseObject, error) {
	next, err := s.saveIntent(ctx, q, row.ClusterID, text, &row)
	if err != nil {
		return nil, err
	}
	ev.Publish(server.ResourceKindClusterIntent, next.ID, server.Updated, row.ClusterID)
	view, err := intentViewIn(ctx, q, next)
	if err != nil {
		return nil, err
	}
	if err := nameActors(ctx, q, &view.SavedBy); err != nil {
		return nil, err
	}
	out.Intent = &view
	return server.RevertClusterIntent200JSONResponse{Body: out, Headers: server.RevertClusterIntent200ResponseHeaders{ETag: quoteETag(next.Etag)}}, nil
}
