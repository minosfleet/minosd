package memory

import (
	"context"
	"errors"

	"github.com/minosfleet/minosd/internal/api/server"
	intent "github.com/minosfleet/minosd/internal/intent/intentview"
)

// GetClusterDescriptionExport renders the cluster's intent as description
// files, as the hub does. Nothing is stored.
func (s *Server) GetClusterDescriptionExport(_ context.Context, req server.GetClusterDescriptionExportRequestObject) (server.GetClusterDescriptionExportResponseObject, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	c, ok := s.clusters[req.ClusterId]
	if !ok {
		return server.GetClusterDescriptionExport404ApplicationProblemPlusJSONResponse(problem(404, "no such cluster")), nil
	}
	var in *server.ClusterIntent
	if v, ok := s.intents[req.ClusterId]; ok {
		cp := clone(*v)
		in = &cp
	}
	var layers []server.IntentLayer
	for _, l := range s.intentLayers[req.ClusterId] {
		layers = append(layers, s.readableLayer(l))
	}
	ex, err := intent.ExportOf(c.Name, in, layers, s.clusterMachines(req.ClusterId))
	if errors.Is(err, intent.ErrNoVersions) {
		return server.GetClusterDescriptionExport409ApplicationProblemPlusJSONResponse(problem(409, err.Error())), nil
	}
	if err != nil {
		return nil, err
	}
	return server.GetClusterDescriptionExport200JSONResponse(exportView(ex)), nil
}

// exportView is an export as the API answers it.
func exportView(ex intent.Export) server.DescriptionExport {
	v := server.DescriptionExport{File: intent.ExportFile, Files: ex.Files, Omitted: ex.Omitted, Partial: len(ex.Omitted) > 0}
	if ex.IntentVersion > 0 {
		v.IntentVersion = &ex.IntentVersion
	}
	return v
}
