package apiserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/hub/events"
	intent "github.com/minosfleet/minosd/internal/intent/intentview"
	"github.com/minosfleet/minosd/internal/store"
)

// Targeted layers of a cluster's intent: Talos patches for the machines of
// a role, of node labels or one machine, held to every rule of the intent's
// text. A layer belongs to the intent: creating one on a cluster without an
// intent creates the intent with no text, every write of a layer gives the
// intent its next version (kept with its layers, PutClusterIntent), and the
// intent's delete takes its layers.
//
// An agent that says in its Hello that it takes layers is given them with
// the text (LinkIntent), compares and applies each machine on the text and
// the layers that reach it; any other agent is given no intent that has
// layers.

const layerPrefix = "ly"

func layerLocation(clusterID, id string) string { return intentLocation(clusterID) + "/layers/" + id }

// layerView is a layer as the API shows it, with its rank; its text is
// judged after the transaction (judgeLayer).
func layerView(r store.IntentLayer) (server.IntentLayer, int, error) {
	target, rank, err := intent.StoredTarget(r.Target)
	if err != nil {
		return server.IntentLayer{}, 0, fmt.Errorf("layer %s: %w", r.ID, err)
	}
	return server.IntentLayer{
		Id:        r.ID,
		ClusterId: r.ClusterID,
		Target:    target,
		Patches:   textPtr(r.Patches),
		Removals:  removalViews(r.Removals),
		Position:  int32(r.Position),
		SavedBy:   server.Actor{Kind: server.ActorKind(r.SavedByKind), Id: store.StringPtr(r.SavedByID)},
		SavedAt:   store.Time(r.SavedAt),
		Etag:      r.Etag,
	}, rank, nil
}

// textPtr is a stored text as a read gives it: absent for none (a layer of
// removals only).
func textPtr(text string) *string {
	if text == "" {
		return nil
	}
	return &text
}

// judgeLayer takes the text out of a layer this hub refuses, and gives the
// refused parts instead, as the intent's read does.
func judgeLayer(v *server.IntentLayer, form server.IntentForm) {
	if refused := checkLayerAs(form, textOf(v.Patches)); refused != nil {
		v.Patches, v.Refused = nil, &refused
	}
}

// matchWholeForm refuses a match target on an intent of the whole form.
const matchWholeForm = "a layer that names its machine by keys (match) is of an intent of the patches or the settings form only; target the machine by its id"

// layerProblem is the answer to a write the store would take but the
// cluster cannot: a target that names no machine of it, or a full intent.
// It is empty when the write may go on. old is the layer the write
// replaces, or nil. A match target is of the patches and the settings
// form only: the whole form's renderings (RenderFor) hold a layer for one
// machine to the hub's own ids. The settings form's reports and renderings
// hold it to the machine the agent matched it to (intentSet.machineOf).
func layerProblem(ctx context.Context, q store.Queries, clusterID string, form server.IntentForm, target intent.LayerTarget, text string, old *store.IntentLayer) (status int, detail string, err error) {
	if target.Match != nil && form == server.IntentFormWhole {
		return 422, matchWholeForm, nil
	}
	if target.MachineID != "" {
		m, err := q.GetMachine(ctx, target.MachineID)
		switch {
		case errors.Is(err, store.ErrNotFound) || (err == nil && m.ClusterID != clusterID):
			return 422, "the target names no machine of this cluster", nil
		case err != nil:
			return 0, "", err
		}
	}
	layers, err := q.ListIntentLayers(ctx, clusterID)
	if err != nil {
		return 0, "", err
	}
	size := len(text)
	for _, l := range layers {
		if old == nil || l.ID != old.ID {
			size += len(l.Patches)
		}
	}
	switch {
	case old == nil && len(layers) >= store.IntentLayersKept:
		return 409, fmt.Sprintf("the intent holds %d layers, the most it may; delete one first", store.IntentLayersKept), nil
	case size > store.IntentLayerTextsMax:
		return 409, "the texts of the intent's layers would pass 1 MiB together", nil
	}
	return 0, "", nil
}

// formOf is the form of a cluster's intent: the patches form when it has
// none, as a layer creates it.
func formOf(ctx context.Context, q store.Queries, clusterID string) (server.IntentForm, error) {
	cur, found, err := getIntent(ctx, q, clusterID)
	if err != nil || !found {
		return server.IntentFormPatches, err
	}
	return intentForm(cur.Form), nil
}

// saveLayer writes a layer and gives the intent its next version with it,
// creating the intent with no text when the cluster has none.
func (s *Server) saveLayer(ctx context.Context, q store.Queries, ev *events.Batch, row store.IntentLayer) error {
	if err := q.PutIntentLayer(ctx, row); err != nil {
		return err
	}
	cur, found, err := getIntent(ctx, q, row.ClusterID)
	if err != nil {
		return err
	}
	var prev *store.ClusterIntent
	action := server.Created
	if found {
		prev, action = &cur, server.Updated
	}
	in, err := s.saveIntent(ctx, q, row.ClusterID, cur.Patches, prev)
	if err != nil {
		return err
	}
	ev.Publish(server.ResourceKindClusterIntent, in.ID, action, row.ClusterID)
	return nil
}

// ListIntentLayers lists a cluster's layers in the order they take effect.
func (s *Server) ListIntentLayers(ctx context.Context, req server.ListIntentLayersRequestObject) (server.ListIntentLayersResponseObject, error) {
	p := req.Params
	if p.Sort == nil {
		p.Sort = ptr(server.IntentLayerOrder)
	}
	var (
		page    []server.IntentLayer
		next    *string
		found   bool
		badPage error
		form    server.IntentForm
	)
	err := s.store.Read(ctx, func(q store.Queries) (err error) {
		if found, err = clusterExists(ctx, q, req.ClusterId); err != nil || !found {
			return err
		}
		if form, err = formNow(ctx, q, req.ClusterId); err != nil {
			return err
		}
		rows, err := q.ListIntentLayers(ctx, req.ClusterId)
		if err != nil {
			return err
		}
		items := make([]server.IntentLayer, len(rows))
		ranks := make(map[string]int, len(rows))
		views := make([]*server.IntentLayer, len(rows))
		for i, r := range rows {
			if items[i], ranks[r.ID], err = layerView(r); err != nil {
				return err
			}
			views[i] = &items[i]
		}
		if err := addMatched(ctx, q, req.ClusterId, rows, views); err != nil {
			return err
		}
		spec := sortSpec[server.IntentLayer]{key: func(l server.IntentLayer) string { return intent.LayerOrderKey(ranks[l.Id], l.Position) }, desc: *p.Sort == server.IntentLayerOrderDesc}
		if *p.Sort != server.IntentLayerOrder && *p.Sort != server.IntentLayerOrderDesc {
			spec.key = nil
		}
		page, next, badPage = paginate(items, func(l server.IntentLayer) string { return l.Id }, spec, signature(p, req.ClusterId), p.Cursor, p.PageSize)
		if badPage != nil {
			return nil
		}
		actors := make([]*server.Actor, len(page))
		for i := range page {
			actors[i] = &page[i].SavedBy
		}
		return nameActors(ctx, q, actors...)
	})
	if err != nil {
		return nil, err
	}
	if !found {
		return server.ListIntentLayers404ApplicationProblemPlusJSONResponse(problem(404, "no such cluster")), nil
	}
	if badPage != nil {
		return server.ListIntentLayers400ApplicationProblemPlusJSONResponse(problem(400, badPage.Error())), nil
	}
	text := readsText(ctx, req.ClusterId)
	for i := range page {
		judgeLayer(&page[i], form)
		if !text {
			layerWithoutText(&page[i])
		}
	}
	return server.ListIntentLayers200JSONResponse{Items: nonNil(page), NextCursor: next}, nil
}

// CreateIntentLayer adds a layer to a cluster's intent.
func (s *Server) CreateIntentLayer(ctx context.Context, req server.CreateIntentLayerRequestObject) (resp server.CreateIntentLayerResponseObject, err error) {
	body := *req.Body
	scope := idemScope(ctx, "createIntentLayer/"+req.ClusterId)
	// Judged before the transaction, as the intent's text is, in both
	// forms: the transaction reads the intent's.
	target, bad := intent.ReadTarget(body.Target)
	both := judgeBoth(body.Patches, true)
	err = s.write(ctx, func(q store.Queries, ev *events.Batch) error {
		if found, err := clusterExists(ctx, q, req.ClusterId); err != nil || !found {
			resp = server.CreateIntentLayer404ApplicationProblemPlusJSONResponse(problem(404, "no such cluster"))
			return err
		}
		// Only its description writes a described cluster's intent.
		if d, err := described(ctx, q, req.ClusterId); err != nil || d {
			if d {
				resp = server.CreateIntentLayer409ApplicationProblemPlusJSONResponse(describedProblem())
			}
			return err
		}
		form, err := formOf(ctx, q, req.ClusterId)
		if err != nil {
			return err
		}
		if bad == "" && target.Match != nil && form == server.IntentFormWhole {
			// Said before the text is judged: the target is wrong whatever
			// the text holds.
			bad = matchWholeForm
		}
		refused := both.as(form)
		prev, reqHash, mismatch, err := s.replay(ctx, q, scope, req.Params.IdempotencyKey, body)
		if err != nil {
			return err
		}
		if mismatch {
			resp = server.CreateIntentLayer422ApplicationProblemPlusJSONResponse(intentProblem(422, idempotencyMismatch))
			return nil
		}
		if prev != nil {
			// The record keeps no text, as the intent's: the request that
			// replays it carries the same one.
			if refused != nil {
				resp = server.CreateIntentLayer422ApplicationProblemPlusJSONResponse(intent.Refused(refused))
				return nil
			}
			var first server.IntentLayer
			if err := json.Unmarshal([]byte(prev.Response), &first); err != nil {
				return err
			}
			first.Patches, first.Refused = ptr(body.Patches), nil
			if err := nameActors(ctx, q, &first.SavedBy); err != nil {
				return err
			}
			resp = server.CreateIntentLayer201JSONResponse{Body: first, Headers: server.CreateIntentLayer201ResponseHeaders{ETag: quoteETag(first.Etag), Location: layerLocation(req.ClusterId, first.Id)}}
			return nil
		}
		if _, found, err := getIntent(ctx, q, req.ClusterId); err != nil {
			return err
		} else if !found && !s.patchesStart {
			resp = server.CreateIntentLayer409ApplicationProblemPlusJSONResponse(problem(409, intent.LayerNeedsIntent))
			return nil
		}
		switch {
		case bad != "":
			resp = server.CreateIntentLayer422ApplicationProblemPlusJSONResponse(intentProblem(422, bad))
			return nil
		case refused != nil:
			resp = server.CreateIntentLayer422ApplicationProblemPlusJSONResponse(intent.Refused(refused))
			return nil
		}
		status, detail, err := layerProblem(ctx, q, req.ClusterId, form, target, body.Patches, nil)
		switch {
		case err != nil:
			return err
		case status == 422:
			resp = server.CreateIntentLayer422ApplicationProblemPlusJSONResponse(intentProblem(422, detail))
			return nil
		case status == 409:
			resp = server.CreateIntentLayer409ApplicationProblemPlusJSONResponse(problem(409, detail))
			return nil
		}
		row := store.IntentLayer{
			ID: newID(layerPrefix), ClusterID: req.ClusterId, Target: target.JSON, Patches: body.Patches,
			Position: int64(deref(body.Position)), SavedAt: store.Micros(s.now()), Etag: newETag(),
		}
		row.SavedByKind, row.SavedByID = savedBy(ctx)
		if err := s.saveLayer(ctx, q, ev, row); err != nil {
			return err
		}
		view, _, err := layerView(row)
		if err != nil {
			return err
		}
		if err := addMatched(ctx, q, req.ClusterId, []store.IntentLayer{row}, []*server.IntentLayer{&view}); err != nil {
			return err
		}
		kept := view
		kept.Patches = nil
		if err := nameActors(ctx, q, &view.SavedBy); err != nil {
			return err
		}
		ev.Publish(server.ResourceKindIntentLayer, row.ID, server.Created, req.ClusterId)
		resp = server.CreateIntentLayer201JSONResponse{Body: view, Headers: server.CreateIntentLayer201ResponseHeaders{ETag: quoteETag(view.Etag), Location: layerLocation(req.ClusterId, row.ID)}}
		return s.remember(ctx, q, scope, req.Params.IdempotencyKey, reqHash, kept, row.ID)
	})
	if e, ok := intentTooLarge(err); ok {
		return server.CreateIntentLayer409ApplicationProblemPlusJSONResponse(e.problem()), nil
	}
	return resp, err
}

// getLayer reads a layer of a cluster; found is false when there is none.
func getLayer(ctx context.Context, q store.Queries, clusterID, id string) (row store.IntentLayer, found bool, err error) {
	row, err = q.GetIntentLayer(ctx, clusterID, id)
	if errors.Is(err, store.ErrNotFound) {
		return row, false, nil
	}
	return row, err == nil, err
}

// GetIntentLayer reads one layer.
func (s *Server) GetIntentLayer(ctx context.Context, req server.GetIntentLayerRequestObject) (resp server.GetIntentLayerResponseObject, err error) {
	var view *server.IntentLayer
	form := server.IntentFormPatches
	err = s.store.Read(ctx, func(q store.Queries) error {
		if found, err := clusterExists(ctx, q, req.ClusterId); err != nil || !found {
			resp = server.GetIntentLayer404ApplicationProblemPlusJSONResponse(problem(404, "no such cluster"))
			return err
		}
		var err error
		if form, err = formNow(ctx, q, req.ClusterId); err != nil {
			return err
		}
		row, found, err := getLayer(ctx, q, req.ClusterId, req.LayerId)
		if err != nil {
			return err
		}
		if !found {
			resp = server.GetIntentLayer404ApplicationProblemPlusJSONResponse(problem(404, "the intent has no such layer"))
			return nil
		}
		v, _, err := layerView(row)
		if err != nil {
			return err
		}
		view = &v
		if err := addMatched(ctx, q, req.ClusterId, []store.IntentLayer{row}, []*server.IntentLayer{view}); err != nil {
			return err
		}
		return nameActors(ctx, q, &v.SavedBy)
	})
	if err != nil || view == nil {
		return resp, err
	}
	judgeLayer(view, form)
	if !readsText(ctx, req.ClusterId) {
		layerWithoutText(view)
	}
	return server.GetIntentLayer200JSONResponse{Body: *view, Headers: server.GetIntentLayer200ResponseHeaders{ETag: quoteETag(view.Etag)}}, nil
}

// ReplaceIntentLayer replaces a layer's target, text and position. The
// same ones keep the layer and the intent's version, and answer 200
// whatever If-Match says, as the intent's replace does.
func (s *Server) ReplaceIntentLayer(ctx context.Context, req server.ReplaceIntentLayerRequestObject) (resp server.ReplaceIntentLayerResponseObject, err error) {
	body := *req.Body
	target, bad := intent.ReadTarget(body.Target)
	both := judgeBoth(body.Patches, true)
	position := int64(deref(body.Position))
	err = s.write(ctx, func(q store.Queries, ev *events.Batch) error {
		if found, err := clusterExists(ctx, q, req.ClusterId); err != nil || !found {
			resp = server.ReplaceIntentLayer404ApplicationProblemPlusJSONResponse(problem(404, "no such cluster"))
			return err
		}
		// Only its description writes a described cluster's intent.
		if d, err := described(ctx, q, req.ClusterId); err != nil || d {
			if d {
				resp = server.ReplaceIntentLayer409ApplicationProblemPlusJSONResponse(describedProblem())
			}
			return err
		}
		form, err := formOf(ctx, q, req.ClusterId)
		if err != nil {
			return err
		}
		if bad == "" && target.Match != nil && form == server.IntentFormWhole {
			// Said before the text is judged: the target is wrong whatever
			// the text holds.
			bad = matchWholeForm
		}
		refused := both.as(form)
		row, found, err := getLayer(ctx, q, req.ClusterId, req.LayerId)
		if err != nil {
			return err
		}
		if !found {
			resp = server.ReplaceIntentLayer404ApplicationProblemPlusJSONResponse(problem(404, "the intent has no such layer"))
			return nil
		}
		same := bad == "" && row.Target == target.JSON && row.Patches == body.Patches && row.Position == position
		switch {
		case same && refused != nil:
			// The same text, which this hub refuses: not kept as it is.
			resp = server.ReplaceIntentLayer422ApplicationProblemPlusJSONResponse(intent.Refused(refused))
			return nil
		case !same:
			if !matchesIfMatch(req.Params.IfMatch, row.Etag) {
				resp = server.ReplaceIntentLayer412ApplicationProblemPlusJSONResponse(problem(412, "If-Match does not match the layer's etag; read the layer again"))
				return nil
			}
			if bad != "" {
				resp = server.ReplaceIntentLayer422ApplicationProblemPlusJSONResponse(intentProblem(422, bad))
				return nil
			}
			if refused != nil {
				resp = server.ReplaceIntentLayer422ApplicationProblemPlusJSONResponse(intent.Refused(refused))
				return nil
			}
			old := row
			status, detail, err := layerProblem(ctx, q, req.ClusterId, form, target, body.Patches, &old)
			switch {
			case err != nil:
				return err
			case status == 422:
				resp = server.ReplaceIntentLayer422ApplicationProblemPlusJSONResponse(intentProblem(422, detail))
				return nil
			case status == 409:
				resp = server.ReplaceIntentLayer409ApplicationProblemPlusJSONResponse(problem(409, detail))
				return nil
			}
			row.Target, row.Patches, row.Position = target.JSON, body.Patches, position
			// A write of a layer drops its removals, as a write of the
			// text drops the text's: they were the revert's, of this
			// layer as it was.
			row.Removals = ""
			row.SavedAt, row.Etag = store.Micros(s.now()), newETag()
			row.SavedByKind, row.SavedByID = savedBy(ctx)
			if err := s.saveLayer(ctx, q, ev, row); err != nil {
				return err
			}
			ev.Publish(server.ResourceKindIntentLayer, row.ID, server.Updated, req.ClusterId)
		}
		view, _, err := layerView(row)
		if err != nil {
			return err
		}
		if err := addMatched(ctx, q, req.ClusterId, []store.IntentLayer{row}, []*server.IntentLayer{&view}); err != nil {
			return err
		}
		if err := nameActors(ctx, q, &view.SavedBy); err != nil {
			return err
		}
		resp = server.ReplaceIntentLayer200JSONResponse{Body: view, Headers: server.ReplaceIntentLayer200ResponseHeaders{ETag: quoteETag(view.Etag)}}
		return nil
	})
	if e, ok := intentTooLarge(err); ok {
		return server.ReplaceIntentLayer409ApplicationProblemPlusJSONResponse(e.problem()), nil
	}
	return resp, err
}

// DeleteIntentLayer deletes a layer; the intent gets its next version.
func (s *Server) DeleteIntentLayer(ctx context.Context, req server.DeleteIntentLayerRequestObject) (resp server.DeleteIntentLayerResponseObject, err error) {
	err = s.write(ctx, func(q store.Queries, ev *events.Batch) error {
		if found, err := clusterExists(ctx, q, req.ClusterId); err != nil || !found {
			resp = server.DeleteIntentLayer404ApplicationProblemPlusJSONResponse(problem(404, "no such cluster"))
			return err
		}
		// Only its description writes a described cluster's intent.
		if d, err := described(ctx, q, req.ClusterId); err != nil || d {
			if d {
				resp = server.DeleteIntentLayer409ApplicationProblemPlusJSONResponse(describedProblem())
			}
			return err
		}
		if req.Params.IfMatch != nil {
			// A delete that names the layer its caller read deletes only
			// that one: a layer saved since stays.
			l, err := q.GetIntentLayer(ctx, req.ClusterId, req.LayerId)
			switch {
			case errors.Is(err, store.ErrNotFound):
				resp = server.DeleteIntentLayer404ApplicationProblemPlusJSONResponse(problem(404, "the intent has no such layer"))
				return nil
			case err != nil:
				return err
			case !matchesIfMatch(*req.Params.IfMatch, l.Etag):
				resp = server.DeleteIntentLayer412ApplicationProblemPlusJSONResponse(problem(412, "If-Match does not match the current etag; read the layer again"))
				return nil
			}
		}
		ok, err := q.DeleteIntentLayer(ctx, req.ClusterId, req.LayerId)
		if err != nil {
			return err
		}
		if !ok {
			resp = server.DeleteIntentLayer404ApplicationProblemPlusJSONResponse(problem(404, "the intent has no such layer"))
			return nil
		}
		cur, found, err := getIntent(ctx, q, req.ClusterId)
		if err != nil {
			return err
		}
		if !found {
			return fmt.Errorf("the layer %s of cluster %s had no intent", req.LayerId, req.ClusterId)
		}
		// A layer of an intent of the whole or the settings form may go:
		// what is left is still the import's text and layers, of its form.
		form := string(server.IntentFormPatches)
		if heldForm(&cur) {
			form = cur.Form
		}
		in, err := s.saveIntentWith(ctx, q, req.ClusterId, cur.Patches, cur.Removals, form, &cur)
		if _, large := intentTooLarge(err); large {
			// A delete only makes the intent smaller: it is how an intent
			// an earlier hub kept past the bound is made smaller.
			err = nil
		}
		if err != nil {
			return err
		}
		ev.Publish(server.ResourceKindIntentLayer, req.LayerId, server.Deleted, req.ClusterId)
		ev.Publish(server.ResourceKindClusterIntent, in.ID, server.Updated, req.ClusterId)
		resp = server.DeleteIntentLayer204Response{}
		return nil
	})
	return resp, err
}

// deref is the value of an optional number, 0 when absent.
func deref(v *int32) int32 {
	if v == nil {
		return 0
	}
	return *v
}
