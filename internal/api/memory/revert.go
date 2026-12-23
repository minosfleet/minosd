package memory

import (
	"context"
	"errors"
	"slices"

	"github.com/minosfleet/minosd/internal/api/httpapi"
	"github.com/minosfleet/minosd/internal/api/server"
	core "github.com/minosfleet/minosd/internal/intent"
	intent "github.com/minosfleet/minosd/internal/intent/intentview"
)

// memoryParts are a kept version's parts as a revert plans them. The
// in-memory server keeps removals only as the API shows them, so a version
// it made by a revert is planned from its texts alone.
func memoryParts(v server.ClusterIntentVersion) []core.RevertPart {
	out := []core.RevertPart{{Patches: textOfBody(v.Patches)}}
	if v.Layers != nil {
		for _, l := range *v.Layers {
			t, _ := intent.ReadTarget(l.Target)
			out = append(out, core.RevertPart{Layer: l.Id, Target: t.JSON, Position: int64(l.Position), Patches: textOfBody(l.Patches)})
		}
	}
	return out
}

// RevertClusterIntent makes the version that reverts an apply, as the hub
// does. The in-memory server keeps nothing of the machines before an
// apply, so every path the reverted version added is unknown here.
func (s *Server) RevertClusterIntent(ctx context.Context, req server.RevertClusterIntentRequestObject) (server.RevertClusterIntentResponseObject, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	body := req.Body
	if body.DryRun != nil && *body.DryRun {
		httpapi.ChangesNothing(ctx) // as the hub: a dry run leaves no audit entry
	}
	choices, err := intent.RevertChoices(body.Choices)
	if err != nil {
		return server.RevertClusterIntent422ApplicationProblemPlusJSONResponse(intent.RevertProblem(problem(422, "a path is chosen for twice"), nil)), nil
	}
	conflict := func(detail string, err error) server.RevertClusterIntentResponseObject {
		return server.RevertClusterIntent409ApplicationProblemPlusJSONResponse(intent.RevertProblem(problem(409, detail), err))
	}
	if _, ok := s.clusters[req.ClusterId]; !ok {
		return server.RevertClusterIntent404ApplicationProblemPlusJSONResponse(problem(404, "no such cluster")), nil
	}
	// Only its description writes a described cluster's intent.
	if _, ok := s.descriptions[req.ClusterId]; ok {
		return server.RevertClusterIntent409ApplicationProblemPlusJSONResponse(intent.RevertProblem(describedProblem(), &core.RevertError{Reason: string(server.IntentRevertRefusedDescribedCluster)})), nil
	}
	in, ok := s.intents[req.ClusterId]
	if !ok {
		return server.RevertClusterIntent404ApplicationProblemPlusJSONResponse(problem(404, "the cluster has no intent")), nil
	}
	if !matchesIfMatch(req.Params.IfMatch, in.Etag) {
		return server.RevertClusterIntent412ApplicationProblemPlusJSONResponse(problem(412, "If-Match does not match the current etag; read the intent again")), nil
	}
	if in.Form == server.IntentFormWhole {
		// As the hub: the whole form has no revert yet.
		return conflict("the intent is the machines' whole configuration, saved from a config import: an apply is not reverted in it. Convert it to settings, or edit the text or a layer, or save a new import", nil), nil
	}
	ar, ok := s.applyRequests[body.ApplyRequestId]
	if !ok || ar.ClusterId != req.ClusterId {
		return server.RevertClusterIntent404ApplicationProblemPlusJSONResponse(problem(404, "no such apply request of the cluster")), nil
	}
	if !applyFinal(ar.State) {
		return conflict("the apply request has not ended: cancel it, or wait for its end", &core.RevertError{Reason: string(server.IntentRevertRefusedApplyOpen)}), nil
	}
	confirmed := false
	for _, m := range ar.Machines {
		confirmed = confirmed || m.State == server.MachineApplyConfirmed
	}
	if !confirmed {
		return conflict("no machine of the request ended confirmed: it changed nothing to revert", &core.RevertError{Reason: string(server.IntentRevertRefusedNotConfirmed)}), nil
	}
	if in.Version != ar.IntentVersion {
		return conflict("the intent's current version is not the one the request applied: revert the later changes first", &core.RevertError{Reason: string(server.IntentRevertRefusedNotLatest)}), nil
	}
	// As the hub: the version the latest earlier request of another
	// version left a machine holding (confirmed, or already meeting it in a
	// request that ended done).
	var prior *server.ApplyRequest
	for _, r := range s.applyRequests {
		if r.ClusterId != req.ClusterId || r.Id == ar.Id || r.IntentVersion == ar.IntentVersion ||
			r.CreatedAt.After(ar.CreatedAt) || !applyFinal(r.State) || (prior != nil && !r.CreatedAt.After(prior.CreatedAt)) {
			continue
		}
		for _, m := range r.Machines {
			if m.State == server.MachineApplyConfirmed || (r.State == server.ApplyDone && m.State == server.MachineApplyRefused && m.Reason != nil && *m.Reason == server.MachineApplyReasonNoChange) {
				prior = r
				break
			}
		}
	}
	var reverted, earlier *server.ClusterIntentVersion
	for i, v := range s.intentHistory[req.ClusterId] {
		switch {
		case v.Version == ar.IntentVersion:
			reverted = &s.intentHistory[req.ClusterId][i]
		case prior != nil && v.Version == prior.IntentVersion:
			earlier = &s.intentHistory[req.ClusterId][i]
		}
	}
	if reverted == nil || earlier == nil {
		return conflict("the hub knows of no other version the machines held before this apply, applied or imported: there is nothing to go back to", &core.RevertError{Reason: string(server.IntentRevertRefusedNoEarlierVersion)}), nil
	}
	if in.Form == server.IntentFormSettings {
		return s.revertSettings(in, ar.Id, *reverted, *earlier, len(choices) > 0, body.DryRun != nil && *body.DryRun)
	}
	if earlier.Form == server.IntentFormWhole || earlier.Form == server.IntentFormSettings {
		// As the hub: a revert writes patches of every machine.
		return conflict("the version the machines held before was saved in the whole or the settings form: a revert cannot go back to it", nil), nil
	}
	eParts, rParts := memoryParts(*earlier), memoryParts(*reverted)
	for _, p := range append(append([]core.RevertPart{}, eParts...), rParts...) {
		if p.Patches != "" && !intent.Serves(p.Patches) {
			return conflict("this hub refuses a kept text of the reverted or the earlier version", &core.RevertError{Reason: core.RevertUnreadable}), nil
		}
	}
	dryRun := body.DryRun != nil && *body.DryRun
	plan, err := core.PlanRevert(eParts, rParts, nil, choices, dryRun)
	var re *core.RevertError
	switch {
	case errors.As(err, &re) && (re.Reason == core.RevertTargetChanged || re.Reason == core.RevertUnreadable):
		return conflict("the revert cannot be made from these versions", err), nil
	case errors.As(err, &re):
		return server.RevertClusterIntent422ApplicationProblemPlusJSONResponse(intent.RevertProblem(problem(422, "a choice of the request is missing, not asked for, or cannot be written"), err)), nil
	case err != nil:
		return nil, err
	}
	out := server.IntentRevert{
		ApplyRequestId: ar.Id, RevertedVersion: reverted.Version, EarlierVersion: earlier.Version,
		CurrentVersion: in.Version, DryRun: dryRun, Paths: intent.RevertPaths(plan.Entries),
	}
	var text string
	var textRemovals []core.Removal
	for _, p := range plan.Parts {
		if refused := checkText(p.Patches); refused != nil {
			pr := intent.RevertProblem(problem(422, "the new text is refused as a save would refuse it"), &core.RevertError{Reason: string(server.IntentRevertRefusedTextRefused)})
			pr.Refused = &refused
			return server.RevertClusterIntent422ApplicationProblemPlusJSONResponse(pr), nil
		}
		if _, err := core.PartLeaves(p.Patches, p.Removals); err != nil && (p.Patches != "" || len(p.Removals) > 0) {
			return server.RevertClusterIntent422ApplicationProblemPlusJSONResponse(intent.RevertProblem(problem(422, "a value cannot stand at its path beside what the part says"), &core.RevertError{Reason: core.RevertValueNotWritable})), nil
		}
		if p.Layer == "" {
			text, textRemovals = p.Patches, p.Removals
			continue
		}
	}
	if dryRun {
		return server.RevertClusterIntent200JSONResponse{Body: out, Headers: server.RevertClusterIntent200ResponseHeaders{ETag: quoteETag(in.Etag)}}, nil
	}
	// As the hub: the plan is judged, and only the write over a whole
	// intent is refused.
	if s.wholeIntent(req.ClusterId) {
		return conflict(wholeHeld, nil), nil
	}
	if err := s.putRevertedLayers(req.ClusterId, plan.Parts); err != nil {
		return nil, err
	}
	next := s.saveIntent(req.ClusterId, text, in)
	next.Removals = intent.RemovalViews(textRemovals)
	if h := s.intentHistory[req.ClusterId]; len(h) > 0 {
		h[len(h)-1].Removals = next.Removals
	}
	s.events.publish(server.ResourceKindClusterIntent, next.Id, server.Updated, req.ClusterId)
	view := readable(next)
	out.Intent = &view
	return server.RevertClusterIntent200JSONResponse{Body: out, Headers: server.RevertClusterIntent200ResponseHeaders{ETag: quoteETag(next.Etag)}}, nil
}

// putRevertedLayers makes the cluster's layers those of the parts, as the
// hub does.
func (s *Server) putRevertedLayers(clusterID string, parts []core.RevertPart) error {
	keep := map[string]bool{}
	for _, p := range parts {
		keep[p.Layer] = true
	}
	for id := range s.intentLayers[clusterID] {
		if !keep[id] {
			delete(s.intentLayers[clusterID], id)
			s.events.publish(server.ResourceKindIntentLayer, id, server.Deleted, clusterID)
		}
	}
	for _, p := range parts {
		if p.Layer == "" {
			continue
		}
		target, _, err := intent.StoredTarget(p.Target)
		if err != nil {
			return err
		}
		if s.intentLayers[clusterID] == nil {
			s.intentLayers[clusterID] = map[string]*server.IntentLayer{}
		}
		l := &server.IntentLayer{Id: p.Layer, ClusterId: clusterID, Target: target, Position: int32(p.Position),
			SavedBy: server.Actor{Kind: server.ActorKindAnonymous}, SavedAt: s.now(), Etag: s.nextETag(), Removals: intent.RemovalViews(p.Removals)}
		if p.Patches != "" {
			l.Patches = ptr(p.Patches)
		}
		s.intentLayers[clusterID][p.Layer] = l
		s.events.publish(server.ResourceKindIntentLayer, p.Layer, server.Updated, clusterID)
	}
	return nil
}

// revertSettings is the hub's revert of an apply of the settings form: the
// settings before come back whole, or are refused by the same names.
func (s *Server) revertSettings(in *server.ClusterIntent, requestID string, reverted, earlier server.ClusterIntentVersion, chosen, dryRun bool) (server.RevertClusterIntentResponseObject, error) {
	conflict := func(detail string, reason server.IntentRevertRefusal) server.RevertClusterIntentResponseObject {
		return server.RevertClusterIntent409ApplicationProblemPlusJSONResponse(intent.RevertProblem(problem(409, detail), &core.RevertError{Reason: string(reason)}))
	}
	ids := func(p *[]string) []string {
		if p == nil {
			return nil
		}
		return *p
	}
	switch {
	case earlier.Form != server.IntentFormSettings:
		return conflict("the version the machines held before was saved in another form of the intent", server.IntentRevertRefusedOtherForm), nil
	case earlier.Contract == nil || in.Contract == nil || *earlier.Contract != *in.Contract:
		return conflict("the version the machines held before stands on another Talos base (its contract)", server.IntentRevertRefusedOtherContract), nil
	case slices.ContainsFunc(ids(in.MachineIds), func(id string) bool { return !slices.Contains(ids(earlier.MachineIds), id) }):
		return conflict("the current version covers a machine the version before did not", server.IntentRevertRefusedOtherMachines), nil
	case chosen:
		return server.RevertClusterIntent422ApplicationProblemPlusJSONResponse(intent.RevertProblem(problem(422, "a revert of settings asks for no choice: every value before is known"),
			&core.RevertError{Reason: core.RevertChoiceNotAsked})), nil
	}
	eParts, rParts := memoryParts(earlier), memoryParts(reverted)
	for _, p := range append(slices.Clone(eParts), rParts...) {
		if intent.CheckSettingsText(p.Patches) != nil {
			return conflict("this hub refuses a kept text of the reverted or the earlier version", server.IntentRevertRefusedUnreadable), nil
		}
	}
	paths, err := intent.SettingsRevertPaths(eParts, rParts)
	var re *core.RevertError
	if errors.As(err, &re) {
		return server.RevertClusterIntent409ApplicationProblemPlusJSONResponse(intent.RevertProblem(problem(409, "a layer was for other machines in the version before: revert it by hand"), err)), nil
	}
	if err != nil {
		return nil, err
	}
	out := server.IntentRevert{ApplyRequestId: requestID, RevertedVersion: reverted.Version, EarlierVersion: earlier.Version, CurrentVersion: in.Version, DryRun: dryRun, Paths: paths}
	etag := in.Etag
	if !dryRun {
		if err := s.putRevertedLayers(in.ClusterId, eParts); err != nil {
			return nil, err
		}
		next := s.saveIntent(in.ClusterId, eParts[0].Patches, in)
		s.events.publish(server.ResourceKindClusterIntent, next.Id, server.Updated, in.ClusterId)
		view := readable(next)
		out.Intent, etag = &view, next.Etag
	}
	return server.RevertClusterIntent200JSONResponse{Body: out, Headers: server.RevertClusterIntent200ResponseHeaders{ETag: quoteETag(etag)}}, nil
}
