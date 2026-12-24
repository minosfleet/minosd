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

// memoryParts are a kept version's parts as a revert reads them.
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
// does: the settings before come back whole.
func (s *Server) RevertClusterIntent(ctx context.Context, req server.RevertClusterIntentRequestObject) (server.RevertClusterIntentResponseObject, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	body := req.Body
	if body.DryRun != nil && *body.DryRun {
		httpapi.ChangesNothing(ctx) // as the hub: a dry run leaves no audit entry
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
	if intent.OldForm(in) {
		return server.RevertClusterIntent409ApplicationProblemPlusJSONResponse(intent.RevertProblem(oldIntentProblem(), nil)), nil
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
	return s.revertSettings(in, ar.Id, *reverted, *earlier, body.DryRun != nil && *body.DryRun)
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
			SavedBy: server.Actor{Kind: server.ActorKindAnonymous}, SavedAt: s.now(), Etag: s.nextETag(), Patches: ptr(p.Patches)}
		s.intentLayers[clusterID][p.Layer] = l
		s.events.publish(server.ResourceKindIntentLayer, p.Layer, server.Updated, clusterID)
	}
	return nil
}

// revertSettings is the hub's revert: the settings before come back whole,
// or are refused by the same names.
func (s *Server) revertSettings(in *server.ClusterIntent, requestID string, reverted, earlier server.ClusterIntentVersion, dryRun bool) (server.RevertClusterIntentResponseObject, error) {
	conflict := func(detail string, reason server.IntentRevertRefusal) server.RevertClusterIntentResponseObject {
		return server.RevertClusterIntent409ApplicationProblemPlusJSONResponse(intent.RevertProblem(problem(409, detail), &core.RevertError{Reason: string(reason)}))
	}
	switch {
	case earlier.OldForm != nil:
		return conflict("the version the machines held before was saved in another form of the intent", server.IntentRevertRefusedOtherForm), nil
	case earlier.Contract == nil || in.Contract == nil || *earlier.Contract != *in.Contract:
		return conflict("the version the machines held before stands on another Talos base (its contract)", server.IntentRevertRefusedOtherContract), nil
	case slices.ContainsFunc(listOf(in.MachineIds), func(id string) bool { return !slices.Contains(listOf(earlier.MachineIds), id) }):
		return conflict("the current version covers a machine the version before did not", server.IntentRevertRefusedOtherMachines), nil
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
