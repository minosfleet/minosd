package apiserver

import (
	"context"
	"errors"
	"fmt"

	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/intent"
	"github.com/minosfleet/minosd/internal/store"
)

// Structured edits merge field edits into the one document of their kind
// of a part of the intent (its text, or a layer's), and save the result
// through the replace of that part: every check of a replace runs on it,
// and If-Match is held twice, against the part that was edited and by the
// replace's own transaction.

func fieldEdits(b *server.IntentFieldEdits) []intent.FieldEdit {
	if b == nil {
		return nil
	}
	out := make([]intent.FieldEdit, len(b.Edits))
	for i, e := range b.Edits {
		out[i] = intent.FieldEdit{Document: e.Document, Path: e.Path, Value: e.Value, Kind: string(e.Type)}
	}
	return out
}

// editRefusal is the 422 of an edit that cannot be made: the rule, never a
// value.
func editRefusal(err error) server.IntentProblem {
	return intentProblem(422, err.Error())
}

// EditClusterIntent sets fields of the cluster's text.
func (s *Server) EditClusterIntent(ctx context.Context, req server.EditClusterIntentRequestObject) (server.EditClusterIntentResponseObject, error) {
	var (
		row     store.ClusterIntent
		cluster bool
		found   bool
	)
	if err := s.store.Read(ctx, func(q store.Queries) error {
		var err error
		if cluster, err = clusterExists(ctx, q, req.ClusterId); err != nil || !cluster {
			return err
		}
		row, found, err = getIntent(ctx, q, req.ClusterId)
		return err
	}); err != nil {
		return nil, err
	}
	switch {
	case !cluster:
		return server.EditClusterIntent404ApplicationProblemPlusJSONResponse(problem(404, "no such cluster")), nil
	case !found:
		return server.EditClusterIntent404ApplicationProblemPlusJSONResponse(problem(404, "the cluster has no intent; declare one first")), nil
	}
	// The result first: when the text already is what the edits ask
	// for, the replace answers 200 whatever If-Match says (RFC 9110,
	// section 13.1.1), so the same request twice gives the same result.
	text, err := intent.ApplyEdits(row.Patches, fieldEdits(req.Body))
	if (err != nil || text != row.Patches) && !matchesIfMatch(req.Params.IfMatch, row.Etag) {
		return server.EditClusterIntent412ApplicationProblemPlusJSONResponse(problem(412, "If-Match does not match the current etag; read the intent again")), nil
	}
	if err != nil {
		return server.EditClusterIntent422ApplicationProblemPlusJSONResponse(editRefusal(err)), nil
	}
	r, err := s.ReplaceClusterIntent(ctx, server.ReplaceClusterIntentRequestObject{ClusterId: req.ClusterId,
		Params: server.ReplaceClusterIntentParams{IfMatch: quoteETag(row.Etag)}, Body: &server.ClusterIntentReplace{Patches: &text}})
	if err != nil {
		return nil, err
	}
	switch v := r.(type) {
	case server.ReplaceClusterIntent200JSONResponse:
		return server.EditClusterIntent200JSONResponse{Body: v.Body, Headers: server.EditClusterIntent200ResponseHeaders{ETag: v.Headers.ETag}}, nil
	case server.ReplaceClusterIntent404ApplicationProblemPlusJSONResponse:
		return server.EditClusterIntent404ApplicationProblemPlusJSONResponse(v), nil
	case server.ReplaceClusterIntent409ApplicationProblemPlusJSONResponse:
		return server.EditClusterIntent409ApplicationProblemPlusJSONResponse(v), nil
	case server.ReplaceClusterIntent412ApplicationProblemPlusJSONResponse:
		return server.EditClusterIntent412ApplicationProblemPlusJSONResponse(v), nil
	case server.ReplaceClusterIntent422ApplicationProblemPlusJSONResponse:
		return server.EditClusterIntent422ApplicationProblemPlusJSONResponse(v), nil
	}
	return nil, fmt.Errorf("edit of an intent: the replace answered %T", r)
}

// EditIntentLayer sets fields of a layer's text.
func (s *Server) EditIntentLayer(ctx context.Context, req server.EditIntentLayerRequestObject) (server.EditIntentLayerResponseObject, error) {
	var (
		row     store.IntentLayer
		cluster bool
		found   bool
	)
	if err := s.store.Read(ctx, func(q store.Queries) error {
		var err error
		if cluster, err = clusterExists(ctx, q, req.ClusterId); err != nil || !cluster {
			return err
		}
		row, found, err = getLayer(ctx, q, req.ClusterId, req.LayerId)
		return err
	}); err != nil {
		return nil, err
	}
	switch {
	case !cluster:
		return server.EditIntentLayer404ApplicationProblemPlusJSONResponse(problem(404, "no such cluster")), nil
	case !found:
		return server.EditIntentLayer404ApplicationProblemPlusJSONResponse(problem(404, "the intent has no such layer")), nil
	}
	view, _, err := layerView(row)
	if err != nil {
		return nil, err
	}
	// The result first, as for the cluster's text.
	text, err := intent.ApplyEdits(row.Patches, fieldEdits(req.Body))
	if (err != nil || text != row.Patches) && !matchesIfMatch(req.Params.IfMatch, row.Etag) {
		return server.EditIntentLayer412ApplicationProblemPlusJSONResponse(problem(412, "If-Match does not match the layer's etag; read the layer again")), nil
	}
	if err != nil {
		return server.EditIntentLayer422ApplicationProblemPlusJSONResponse(editRefusal(err)), nil
	}
	pos := int32(row.Position)
	r, err := s.ReplaceIntentLayer(ctx, server.ReplaceIntentLayerRequestObject{ClusterId: req.ClusterId, LayerId: req.LayerId,
		Params: server.ReplaceIntentLayerParams{IfMatch: quoteETag(row.Etag)},
		Body:   &server.IntentLayerWrite{Target: view.Target, Patches: text, Position: &pos}})
	if err != nil {
		return nil, err
	}
	switch v := r.(type) {
	case server.ReplaceIntentLayer200JSONResponse:
		return server.EditIntentLayer200JSONResponse{Body: v.Body, Headers: server.EditIntentLayer200ResponseHeaders{ETag: v.Headers.ETag}}, nil
	case server.ReplaceIntentLayer404ApplicationProblemPlusJSONResponse:
		return server.EditIntentLayer404ApplicationProblemPlusJSONResponse(v), nil
	case server.ReplaceIntentLayer409ApplicationProblemPlusJSONResponse:
		return server.EditIntentLayer409ApplicationProblemPlusJSONResponse(v), nil
	case server.ReplaceIntentLayer412ApplicationProblemPlusJSONResponse:
		return server.EditIntentLayer412ApplicationProblemPlusJSONResponse(v), nil
	case server.ReplaceIntentLayer422ApplicationProblemPlusJSONResponse:
		return server.EditIntentLayer422ApplicationProblemPlusJSONResponse(v), nil
	}
	return nil, errors.New("edit of a layer: the replace answered " + fmt.Sprintf("%T", r))
}
