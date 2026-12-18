package memory

import (
	"context"
	"fmt"

	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/intent"
)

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

// EditClusterIntent sets fields of the cluster's text, then saves it as a
// replace does, with every check.
func (s *Server) EditClusterIntent(ctx context.Context, req server.EditClusterIntentRequestObject) (server.EditClusterIntentResponseObject, error) {
	s.mu.Lock()
	_, cluster := s.clusters[req.ClusterId]
	in, found := s.intents[req.ClusterId]
	var text, etag string
	if found {
		text, etag = textOf(in), in.Etag
	}
	s.mu.Unlock()
	switch {
	case !cluster:
		return server.EditClusterIntent404ApplicationProblemPlusJSONResponse(problem(404, "no such cluster")), nil
	case !found:
		return server.EditClusterIntent404ApplicationProblemPlusJSONResponse(problem(404, "the cluster has no intent; declare one first")), nil
	}
	// The result first: when the text already is what the edits ask
	// for, the replace answers 200 whatever If-Match says.
	edited, err := intent.ApplyEdits(text, fieldEdits(req.Body))
	if (err != nil || edited != text) && !matchesIfMatch(req.Params.IfMatch, etag) {
		return server.EditClusterIntent412ApplicationProblemPlusJSONResponse(problem(412, "If-Match does not match the current etag; read the intent again")), nil
	}
	if err != nil {
		return server.EditClusterIntent422ApplicationProblemPlusJSONResponse(server.IntentProblem{Title: "Unprocessable Content", Status: 422, Detail: ptr(err.Error())}), nil
	}
	r, err := s.ReplaceClusterIntent(ctx, server.ReplaceClusterIntentRequestObject{ClusterId: req.ClusterId,
		Params: server.ReplaceClusterIntentParams{IfMatch: quoteETag(etag)}, Body: &server.ClusterIntentReplace{Patches: &edited}})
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
	s.mu.Lock()
	_, cluster := s.clusters[req.ClusterId]
	l, found := s.intentLayers[req.ClusterId][req.LayerId]
	var kept server.IntentLayer
	if found {
		kept = *l
	}
	s.mu.Unlock()
	switch {
	case !cluster:
		return server.EditIntentLayer404ApplicationProblemPlusJSONResponse(problem(404, "no such cluster")), nil
	case !found:
		return server.EditIntentLayer404ApplicationProblemPlusJSONResponse(problem(404, "the intent has no such layer")), nil
	}
	edited, err := intent.ApplyEdits(textOfBody(kept.Patches), fieldEdits(req.Body))
	if (err != nil || edited != textOfBody(kept.Patches)) && !matchesIfMatch(req.Params.IfMatch, kept.Etag) {
		return server.EditIntentLayer412ApplicationProblemPlusJSONResponse(problem(412, "If-Match does not match the layer's etag; read the layer again")), nil
	}
	if err != nil {
		return server.EditIntentLayer422ApplicationProblemPlusJSONResponse(server.IntentProblem{Title: "Unprocessable Content", Status: 422, Detail: ptr(err.Error())}), nil
	}
	pos := kept.Position
	r, err := s.ReplaceIntentLayer(ctx, server.ReplaceIntentLayerRequestObject{ClusterId: req.ClusterId, LayerId: req.LayerId,
		Params: server.ReplaceIntentLayerParams{IfMatch: quoteETag(kept.Etag)},
		Body:   &server.IntentLayerWrite{Target: kept.Target, Patches: edited, Position: &pos}})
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
	return nil, fmt.Errorf("edit of a layer: the replace answered %T", r)
}
