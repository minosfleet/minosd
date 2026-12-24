package memory

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/describe"
	intent "github.com/minosfleet/minosd/internal/intent/intentview"
)

// Targeted layers of a cluster's intent, as the hub keeps them: each write
// gives the intent its next version, creating it with no text when the
// cluster has none; the intent's delete takes them.

// The bounds of the hub's store (store.IntentLayersKept and
// store.IntentLayerTextsMax); the conformance test holds both to them.
const (
	intentLayersKept    = 100
	intentLayerTextsMax = 1 << 20
)

func layerLocation(clusterID, id string) string { return intentLocation(clusterID) + "/layers/" + id }

// layerRank is a kept layer's rank.
func layerRank(l *server.IntentLayer) int {
	t, _ := intent.ReadTarget(l.Target)
	return t.Rank
}

// orderedLayers are a cluster's layers in the order they take effect.
func (s *Server) orderedLayers(clusterID string) []*server.IntentLayer {
	out := make([]*server.IntentLayer, 0, len(s.intentLayers[clusterID]))
	for _, l := range s.intentLayers[clusterID] {
		out = append(out, l)
	}
	slices.SortFunc(out, func(a, b *server.IntentLayer) int {
		if c := strings.Compare(intent.LayerOrderKey(layerRank(a), a.Position), intent.LayerOrderKey(layerRank(b), b.Position)); c != 0 {
			return c
		}
		return strings.Compare(a.Id, b.Id)
	})
	return out
}

// versionLayers are a cluster's layers as a version keeps them.
func (s *Server) versionLayers(clusterID string) []server.ClusterIntentVersionLayer {
	out := []server.ClusterIntentVersionLayer{}
	for _, l := range s.orderedLayers(clusterID) {
		c := clone(*l)
		out = append(out, server.ClusterIntentVersionLayer{Id: c.Id, Target: c.Target, Patches: c.Patches, Position: c.Position, SavedBy: c.SavedBy, SavedAt: c.SavedAt})
	}
	return out
}

// readableLayer is a layer as a read shows it: without its text, with the
// refused parts, when this hub refuses the text.
func (s *Server) readableLayer(l *server.IntentLayer) server.IntentLayer {
	out := clone(*l)
	if refused := intent.StoredRefusal(s.layersForm(l.ClusterId), textOfBody(l.Patches), true); refused != nil {
		out.Patches, out.Refused = nil, &refused
	}
	return out
}

// saveLayer keeps a layer and gives the intent its next version.
func (s *Server) saveLayer(l *server.IntentLayer) {
	if s.intentLayers[l.ClusterId] == nil {
		s.intentLayers[l.ClusterId] = map[string]*server.IntentLayer{}
	}
	s.intentLayers[l.ClusterId][l.Id] = l
	prev := s.intents[l.ClusterId]
	in := s.saveIntent(l.ClusterId, textOf(prev), prev)
	s.events.publish(server.ResourceKindClusterIntent, in.Id, server.Updated, l.ClusterId)
}

// layerProblem is the status and detail of a write the cluster cannot
// take, as the hub answers it; 0 when it may go on.
func (s *Server) layerProblem(clusterID string, target intent.LayerTarget, text string, old *server.IntentLayer) (int, string) {
	if target.MachineID != "" {
		if m, ok := s.machines[target.MachineID]; !ok || m.ClusterId != clusterID {
			return 422, "the target names no machine of this cluster"
		}
	}
	size := len(text)
	for _, l := range s.intentLayers[clusterID] {
		if old == nil || l.Id != old.Id {
			size += len(textOfBody(l.Patches))
		}
	}
	layers := len(s.intentLayers[clusterID])
	if old == nil {
		layers++
	}
	switch {
	case old == nil && len(s.intentLayers[clusterID]) >= intentLayersKept:
		return 409, fmt.Sprintf("the intent holds %d layers, the most it may; delete one first", intentLayersKept)
	case size > intentLayerTextsMax:
		return 409, "the texts of the intent's layers would pass 1 MiB together"
	case !answerFits(textOf(s.intents[clusterID]), size, layers):
		return 409, answerTooLarge
	}
	return 0, ""
}

// The hub refuses a write that leaves the intent larger than its agent
// reads of one answer, counted on the link's answer itself. Here it is
// counted as the offline rendering of a description counts it: the texts,
// and a frame for each layer (describe.MaxIntentAnswer, IntentLayerFrame).
const answerTooLarge = "the intent's text and layers would be more than an agent reads at once: make them smaller, or use fewer layers"

// answerFits says whether an intent of the text and of layers whose texts
// hold layerBytes together is one its agent reads.
func answerFits(text string, layerBytes, layers int) bool {
	return len(text)+layerBytes+layers*describe.IntentLayerFrame <= describe.MaxIntentAnswer
}

// layerBytes is how many bytes the texts of a cluster's layers hold.
func (s *Server) layerBytes(clusterID string) int {
	n := 0
	for _, l := range s.intentLayers[clusterID] {
		n += len(textOfBody(l.Patches))
	}
	return n
}

// ListIntentLayers lists a cluster's layers in the order they take effect.
func (s *Server) ListIntentLayers(_ context.Context, req server.ListIntentLayersRequestObject) (server.ListIntentLayersResponseObject, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if _, ok := s.clusters[req.ClusterId]; !ok {
		return server.ListIntentLayers404ApplicationProblemPlusJSONResponse(problem(404, "no such cluster")), nil
	}
	p := req.Params
	var items []server.IntentLayer
	for _, l := range s.intentLayers[req.ClusterId] {
		items = append(items, s.readableLayer(l))
	}
	if p.Sort == nil {
		p.Sort = ptr(server.IntentLayerOrder)
	}
	spec := sortSpec[server.IntentLayer]{key: func(l server.IntentLayer) string { return intent.LayerOrderKey(layerRank(&l), l.Position) }, desc: *p.Sort == server.IntentLayerOrderDesc}
	if *p.Sort != server.IntentLayerOrder && *p.Sort != server.IntentLayerOrderDesc {
		spec.key = nil
	}
	page, next, err := paginate(items, func(l server.IntentLayer) string { return l.Id }, spec, signature(p, req.ClusterId), p.Cursor, p.PageSize)
	if err != nil {
		return server.ListIntentLayers400ApplicationProblemPlusJSONResponse(problem(400, err.Error())), nil
	}
	return server.ListIntentLayers200JSONResponse{Items: nonNil(page), NextCursor: next}, nil
}

// CreateIntentLayer adds a layer to a cluster's intent.
func (s *Server) CreateIntentLayer(_ context.Context, req server.CreateIntentLayerRequestObject) (server.CreateIntentLayerResponseObject, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if _, ok := s.clusters[req.ClusterId]; !ok {
		return server.CreateIntentLayer404ApplicationProblemPlusJSONResponse(problem(404, "no such cluster")), nil
	}
	// Only its description writes a described cluster's intent.
	if _, ok := s.descriptions[req.ClusterId]; ok {
		return server.CreateIntentLayer409ApplicationProblemPlusJSONResponse(describedProblem()), nil
	}
	body := *req.Body
	scope := "createIntentLayer/" + req.ClusterId
	prev, reqHash, mismatch := s.replay(scope, req.Params.IdempotencyKey, req.Body)
	if mismatch {
		return server.CreateIntentLayer422ApplicationProblemPlusJSONResponse(intentProblem(422, idempotencyMismatch)), nil
	}
	if prev != nil {
		return prev.response.(server.CreateIntentLayer201JSONResponse), nil
	}
	if in, ok := s.intents[req.ClusterId]; !ok {
		return server.CreateIntentLayer409ApplicationProblemPlusJSONResponse(problem(409, intent.LayerNeedsIntent)), nil
	} else if intent.OldForm(in) {
		return server.CreateIntentLayer409ApplicationProblemPlusJSONResponse(oldIntentProblem()), nil
	}
	target, bad := intent.ReadTarget(body.Target)
	if bad != "" {
		return server.CreateIntentLayer422ApplicationProblemPlusJSONResponse(intentProblem(422, bad)), nil
	}
	if refused := intent.CheckSettingsText(body.Patches); refused != nil {
		return server.CreateIntentLayer422ApplicationProblemPlusJSONResponse(intent.Refused(refused)), nil
	}
	switch status, detail := s.layerProblem(req.ClusterId, target, body.Patches, nil); status {
	case 422:
		return server.CreateIntentLayer422ApplicationProblemPlusJSONResponse(intentProblem(422, detail)), nil
	case 409:
		return server.CreateIntentLayer409ApplicationProblemPlusJSONResponse(problem(409, detail)), nil
	}
	t, _, err := intent.StoredTarget(target.JSON)
	if err != nil {
		return nil, err
	}
	l := &server.IntentLayer{
		Id: s.nextID("ly"), ClusterId: req.ClusterId, Target: t, Patches: ptr(body.Patches), Position: derefInt32(body.Position),
		SavedBy: server.Actor{Kind: server.ActorKindAnonymous}, SavedAt: s.now(), Etag: s.nextETag(),
	}
	s.saveLayer(l)
	s.events.publish(server.ResourceKindIntentLayer, l.Id, server.Created, req.ClusterId)
	resp := server.CreateIntentLayer201JSONResponse{
		Body:    clone(*l),
		Headers: server.CreateIntentLayer201ResponseHeaders{ETag: quoteETag(l.Etag), Location: layerLocation(req.ClusterId, l.Id)},
	}
	s.remember(scope, req.Params.IdempotencyKey, reqHash, resp, l.Id)
	return resp, nil
}

// GetIntentLayer reads one layer.
func (s *Server) GetIntentLayer(_ context.Context, req server.GetIntentLayerRequestObject) (server.GetIntentLayerResponseObject, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if _, ok := s.clusters[req.ClusterId]; !ok {
		return server.GetIntentLayer404ApplicationProblemPlusJSONResponse(problem(404, "no such cluster")), nil
	}
	l, ok := s.intentLayers[req.ClusterId][req.LayerId]
	if !ok {
		return server.GetIntentLayer404ApplicationProblemPlusJSONResponse(problem(404, "the intent has no such layer")), nil
	}
	return server.GetIntentLayer200JSONResponse{Body: s.readableLayer(l), Headers: server.GetIntentLayer200ResponseHeaders{ETag: quoteETag(l.Etag)}}, nil
}

// ReplaceIntentLayer replaces a layer's target, text and position; the same
// ones keep it and the intent's version.
func (s *Server) ReplaceIntentLayer(_ context.Context, req server.ReplaceIntentLayerRequestObject) (server.ReplaceIntentLayerResponseObject, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if _, ok := s.clusters[req.ClusterId]; !ok {
		return server.ReplaceIntentLayer404ApplicationProblemPlusJSONResponse(problem(404, "no such cluster")), nil
	}
	// Only its description writes a described cluster's intent.
	if _, ok := s.descriptions[req.ClusterId]; ok {
		return server.ReplaceIntentLayer409ApplicationProblemPlusJSONResponse(describedProblem()), nil
	}
	l, ok := s.intentLayers[req.ClusterId][req.LayerId]
	if !ok {
		return server.ReplaceIntentLayer404ApplicationProblemPlusJSONResponse(problem(404, "the intent has no such layer")), nil
	}
	if intent.OldForm(s.intents[req.ClusterId]) {
		return server.ReplaceIntentLayer409ApplicationProblemPlusJSONResponse(oldIntentProblem()), nil
	}
	body := *req.Body
	target, bad := intent.ReadTarget(body.Target)
	refused := intent.CheckSettingsText(body.Patches)
	position := derefInt32(body.Position)
	kept, _ := intent.ReadTarget(l.Target)
	same := bad == "" && kept.JSON == target.JSON && textOfBody(l.Patches) == body.Patches && l.Position == position
	switch {
	case same && refused != nil:
		return server.ReplaceIntentLayer422ApplicationProblemPlusJSONResponse(intent.Refused(refused)), nil
	case !same:
		if !matchesIfMatch(req.Params.IfMatch, l.Etag) {
			return server.ReplaceIntentLayer412ApplicationProblemPlusJSONResponse(problem(412, "If-Match does not match the layer's etag; read the layer again")), nil
		}
		if bad != "" {
			return server.ReplaceIntentLayer422ApplicationProblemPlusJSONResponse(intentProblem(422, bad)), nil
		}
		if refused != nil {
			return server.ReplaceIntentLayer422ApplicationProblemPlusJSONResponse(intent.Refused(refused)), nil
		}
		switch status, detail := s.layerProblem(req.ClusterId, target, body.Patches, l); status {
		case 422:
			return server.ReplaceIntentLayer422ApplicationProblemPlusJSONResponse(intentProblem(422, detail)), nil
		case 409:
			return server.ReplaceIntentLayer409ApplicationProblemPlusJSONResponse(problem(409, detail)), nil
		}
		t, _, err := intent.StoredTarget(target.JSON)
		if err != nil {
			return nil, err
		}
		l = &server.IntentLayer{
			Id: l.Id, ClusterId: l.ClusterId, Target: t, Patches: ptr(body.Patches), Position: position,
			SavedBy: server.Actor{Kind: server.ActorKindAnonymous}, SavedAt: s.now(), Etag: s.nextETag(),
		}
		s.saveLayer(l)
		s.events.publish(server.ResourceKindIntentLayer, l.Id, server.Updated, req.ClusterId)
	}
	return server.ReplaceIntentLayer200JSONResponse{Body: clone(*l), Headers: server.ReplaceIntentLayer200ResponseHeaders{ETag: quoteETag(l.Etag)}}, nil
}

// DeleteIntentLayer deletes a layer; the intent gets its next version.
func (s *Server) DeleteIntentLayer(_ context.Context, req server.DeleteIntentLayerRequestObject) (server.DeleteIntentLayerResponseObject, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if _, ok := s.clusters[req.ClusterId]; !ok {
		return server.DeleteIntentLayer404ApplicationProblemPlusJSONResponse(problem(404, "no such cluster")), nil
	}
	// Only its description writes a described cluster's intent.
	if _, ok := s.descriptions[req.ClusterId]; ok {
		return server.DeleteIntentLayer409ApplicationProblemPlusJSONResponse(describedProblem()), nil
	}
	if intent.OldForm(s.intents[req.ClusterId]) {
		return server.DeleteIntentLayer409ApplicationProblemPlusJSONResponse(oldIntentProblem()), nil
	}
	l, ok := s.intentLayers[req.ClusterId][req.LayerId]
	if !ok {
		return server.DeleteIntentLayer404ApplicationProblemPlusJSONResponse(problem(404, "the intent has no such layer")), nil
	}
	if req.Params.IfMatch != nil && !matchesIfMatch(*req.Params.IfMatch, l.Etag) {
		return server.DeleteIntentLayer412ApplicationProblemPlusJSONResponse(problem(412, "If-Match does not match the current etag; read the layer again")), nil
	}
	delete(s.intentLayers[req.ClusterId], req.LayerId)
	in := s.intents[req.ClusterId]
	in = s.saveIntent(req.ClusterId, textOf(in), in)
	s.events.publish(server.ResourceKindIntentLayer, req.LayerId, server.Deleted, req.ClusterId)
	s.events.publish(server.ResourceKindClusterIntent, in.Id, server.Updated, req.ClusterId)
	return server.DeleteIntentLayer204Response{}, nil
}

// derefInt32 is the value of an optional number, 0 when absent.
func derefInt32(v *int32) int32 {
	if v == nil {
		return 0
	}
	return *v
}

// setLayers are a cluster's layers in the order they take effect, with
// the machine a layer for one machine reaches ("" for any other).
func (s *Server) setLayers(clusterID string) ([]intent.SetLayer, map[string]string) {
	var out []intent.SetLayer
	machine := map[string]string{}
	for _, l := range s.intentLayers[clusterID] {
		t, _ := intent.ReadTarget(l.Target)
		out = append(out, intent.SetLayer{ID: l.Id, Target: t.JSON, Rank: t.Rank, Position: int64(l.Position), Patches: textOfBody(l.Patches)})
		machine[l.Id] = t.MachineID
	}
	intent.OrderLayers(out)
	return out, machine
}

// none says that an intent holds nothing to compare or apply, as the hub
// says it.
func (s *Server) none(in *server.ClusterIntent) bool {
	return textOf(in) == "" && len(s.intentLayers[in.ClusterId]) == 0
}

// served says whether this hub takes the text of the intent and of every
// layer.
func (s *Server) served(in *server.ClusterIntent) bool {
	if intent.OldForm(in) || intent.CheckSettingsText(textOf(in)) != nil {
		return false
	}
	for _, l := range s.intentLayers[in.ClusterId] {
		if intent.CheckSettingsText(textOfBody(l.Patches)) != nil {
			return false
		}
	}
	return true
}

// setSummaries are the paths of the intent and of its layers, counted
// against the reports as the hub counts them.
func (s *Server) setSummaries(in *server.ClusterIntent) []server.IntentPathSummary {
	layers, _ := s.setLayers(in.ClusterId)
	machines := s.clusterMachines(in.ClusterId)
	reports := make([]server.IntentReport, 0, len(machines))
	for _, m := range machines {
		reports = append(reports, s.reportOf(m))
	}
	reach := intent.NewSetReach(layers, machines)
	notCompared := func(i int) int {
		if i < 0 {
			return reach.Count("")
		}
		return reach.Count(layers[i].ID)
	}
	sums := intent.SetSummaries(textOf(in), layers, notCompared)
	intent.CountSet(sums, reports, func(i int, machineID string) bool {
		id := ""
		if sums[i].LayerId != nil {
			id = *sums[i].LayerId
		}
		return reach.ReachesID(id, machineID)
	})
	return sums
}
