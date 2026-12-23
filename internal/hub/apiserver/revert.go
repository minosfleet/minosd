package apiserver

import (
	"context"
	"encoding/json"
	"errors"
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

// pathsBefore is what an apply request keeps of the machines when it is
// asked for: for each path of the set, whether some machine had the field,
// from the reports current against the set; complete only when every
// machine of the cluster has one. Paths and states only.
func pathsBefore(ctx context.Context, q store.Queries, cur intentSet, now time.Time) (string, error) {
	machines, err := clusterMachines(ctx, q, cur.ClusterID)
	if err != nil {
		return "", err
	}
	rows, err := q.ListIntentReports(ctx, cur.ClusterID)
	if err != nil {
		return "", err
	}
	reports := map[string][]server.IntentPathResult{}
	current := map[string]bool{}
	for _, r := range rows {
		var entries []server.IntentPathResult
		if err := json.Unmarshal([]byte(r.Paths), &entries); err != nil {
			continue
		}
		reports[r.MachineID] = entries
		// A kept time in the future (a hub clock that ran ahead) is no
		// record: it would count as fresh for as long as it is ahead.
		age := now.Sub(store.Time(r.ReportedAt))
		current[r.MachineID] = r.IntentVersion == cur.Version && r.IntentDigest == cur.digest &&
			age >= 0 && age <= recordAge
	}
	ids := make([]string, 0, len(machines))
	for _, m := range machines {
		ids = append(ids, m.Id)
	}
	return intent.BeforeOf(ids, reports, current)
}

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

// revertParts are a kept version's parts as a revert plans them: the text,
// then the layers.
func revertParts(v store.IntentVersion) ([]core.RevertPart, error) {
	rs, err := core.ParseRemovals(v.Removals)
	if err != nil {
		return nil, err
	}
	out := []core.RevertPart{{Patches: v.Patches, Removals: rs}}
	for _, l := range v.Layers {
		lrs, err := core.ParseRemovals(l.Removals)
		if err != nil {
			return nil, err
		}
		out = append(out, core.RevertPart{Layer: l.ID, Target: l.Target, Position: l.Position, Patches: l.Patches, Removals: lrs})
	}
	return out, nil
}

// noEarlierHeld is the refusal of a revert when the hub knows of no version
// the machines held before the apply.
const noEarlierHeld = "the hub knows of no other version the machines held before this apply, applied or imported: there is nothing to go back to"

// earlierHeld is the refusal of a revert whose earlier version is of
// another form than the patches a revert writes.
const earlierHeld = "the version the machines held before was saved in the whole or the settings form, and a revert writes patches of every machine: it cannot go back to that version. Edit the text or a layer, or save a new import"

// partsServed says whether this hub keeps every text of the parts.
func partsServed(parts []core.RevertPart) bool {
	for _, p := range parts {
		if p.Patches != "" && !intent.Serves(p.Patches) {
			return false
		}
	}
	return true
}

// RevertClusterIntent makes the version that reverts an apply, or says on
// a dry run what it would be.
func (s *Server) RevertClusterIntent(ctx context.Context, req server.RevertClusterIntentRequestObject) (resp server.RevertClusterIntentResponseObject, err error) {
	body := req.Body
	// A dry run changes nothing on every path, a refused choice included.
	dryRun := body.DryRun != nil && *body.DryRun
	if dryRun {
		httpapi.ChangesNothing(ctx)
	}
	choices, err := intent.RevertChoices(body.Choices)
	if err != nil {
		return server.RevertClusterIntent422ApplicationProblemPlusJSONResponse(intent.RevertProblem(problem(422, "a path is chosen for twice"), nil)), nil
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
		if isWhole(&row) {
			// Said before anything else, on a dry run too: the earlier
			// texts would be refused as unreadable, which is not why.
			resp = server.RevertClusterIntent409ApplicationProblemPlusJSONResponse(intent.RevertProblem(problem(409, wholeHeld), nil))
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
		if isSettings(&row) {
			resp, err = s.revertSettings(ctx, q, ev, row, ar.ID, reverted, earlier, choices, dryRun)
			return err
		}
		if intentForm(earlier.Form) != server.IntentFormPatches {
			// Its text is not patches, and it covered only some machines: as
			// the new version it would reach every one, with another meaning.
			conflict(earlierHeld, nil)
			return nil
		}
		eParts, err := revertParts(earlier)
		if err != nil {
			return err
		}
		rParts, err := revertParts(reverted)
		if err != nil {
			return err
		}
		if !partsServed(eParts) || !partsServed(rParts) {
			conflict("this hub refuses a kept text of the reverted or the earlier version", &core.RevertError{Reason: core.RevertUnreadable})
			return nil
		}
		before, err := intent.ParseBefore(ar.PathsBefore.String)
		if err != nil {
			return err
		}
		plan, err := core.PlanRevert(eParts, rParts, before, choices, dryRun)
		var re *core.RevertError
		switch {
		case errors.As(err, &re) && (re.Reason == core.RevertTargetChanged || re.Reason == core.RevertUnreadable):
			conflict("the revert cannot be made from these versions", err)
			return nil
		case errors.As(err, &re):
			resp = server.RevertClusterIntent422ApplicationProblemPlusJSONResponse(intent.RevertProblem(problem(422, "a choice of the request is missing, not asked for, or cannot be written"), err))
			return nil
		case err != nil:
			return err
		}
		out := server.IntentRevert{
			ApplyRequestId: ar.ID, RevertedVersion: reverted.Version, EarlierVersion: earlier.Version,
			CurrentVersion: row.Version, DryRun: dryRun, Paths: intent.RevertPaths(plan.Entries),
		}
		// Every new text is checked as a save checks it, on a dry run too:
		// a value the owner wrote is held to every rule of the intent.
		var text string
		var textRemovals []core.Removal
		layers := map[string]core.RevertPart{}
		for _, p := range plan.Parts {
			if refused := checkText(p.Patches); refused != nil {
				pr := intent.RevertProblem(problem(422, "the new text is refused as a save would refuse it"), &core.RevertError{Reason: string(server.IntentRevertRefusedTextRefused)})
				pr.Refused = &refused
				resp = server.RevertClusterIntent422ApplicationProblemPlusJSONResponse(pr)
				return nil
			}
			if _, err := core.PartLeaves(p.Patches, p.Removals); err != nil && (p.Patches != "" || len(p.Removals) > 0) {
				// A value written where the part already says something
				// above or below it.
				resp = server.RevertClusterIntent422ApplicationProblemPlusJSONResponse(intent.RevertProblem(problem(422, "a value cannot stand at its path beside what the part says"), &core.RevertError{Reason: core.RevertValueNotWritable}))
				return nil
			}
			if p.Layer == "" {
				text, textRemovals = p.Patches, p.Removals
				continue
			}
			layers[p.Layer] = p
		}
		if dryRun {
			resp = server.RevertClusterIntent200JSONResponse{Body: out, Headers: server.RevertClusterIntent200ResponseHeaders{ETag: quoteETag(row.Etag)}}
			return nil
		}
		parts := make([]core.RevertPart, 0, len(layers))
		for _, p := range plan.Parts {
			if p.Layer != "" {
				parts = append(parts, p)
			}
		}
		if err := s.putRevertedLayers(ctx, q, ev, req.ClusterId, parts); err != nil {
			return err
		}
		js, err := core.RemovalsJSON(textRemovals)
		if err != nil {
			return err
		}
		resp, err = s.revertedAnswer(ctx, q, ev, row, text, js, server.IntentFormPatches, out)
		if err != nil {
			return err
		}
		return nil
	})
	if errors.Is(err, errWholeHeld) {
		return server.RevertClusterIntent409ApplicationProblemPlusJSONResponse(intent.RevertProblem(problem(409, wholeHeld), nil)), nil
	}
	if e, ok := intentTooLarge(err); ok {
		return server.RevertClusterIntent409ApplicationProblemPlusJSONResponse(intent.RevertProblem(e.problem(), nil)), nil
	}
	return resp, err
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
		js, err := core.RemovalsJSON(p.Removals)
		if err != nil {
			return err
		}
		l := store.IntentLayer{ID: p.Layer, ClusterID: clusterID, Target: p.Target, Patches: p.Patches, Position: p.Position,
			SavedByKind: kind, SavedByID: id, SavedAt: store.Micros(s.now()), Etag: newETag(), Removals: js}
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
func (s *Server) revertedAnswer(ctx context.Context, q store.Queries, ev *events.Batch, row store.ClusterIntent, text, removals string, form server.IntentForm, out server.IntentRevert) (server.RevertClusterIntentResponseObject, error) {
	next, err := s.saveIntentWith(ctx, q, row.ClusterID, text, removals, string(form), &row)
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
