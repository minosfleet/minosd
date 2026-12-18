package apiserver

import (
	"context"
	"errors"

	"github.com/minosfleet/minosd/internal/api/server"
	intent "github.com/minosfleet/minosd/internal/intent/intentview"
	"github.com/minosfleet/minosd/internal/store"
)

// GetClusterDescriptionExport renders the cluster's intent as description
// files. Nothing is stored. The intent holds no cluster secret, and a text
// this hub now refuses is left out; a viewer reads the files without their
// text, as the description.
func (s *Server) GetClusterDescriptionExport(ctx context.Context, req server.GetClusterDescriptionExportRequestObject) (server.GetClusterDescriptionExportResponseObject, error) {
	var (
		name     string
		in       *server.ClusterIntent
		layers   []server.IntentLayer
		machines []server.Machine
		found    bool
	)
	err := s.store.Read(ctx, func(q store.Queries) error {
		c, err := q.GetCluster(ctx, req.ClusterId)
		if errors.Is(err, store.ErrNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		found, name = true, c.Name
		if machines, err = clusterMachines(ctx, q, req.ClusterId); err != nil {
			return err
		}
		row, has, err := getIntent(ctx, q, req.ClusterId)
		if err != nil || !has {
			return err
		}
		v := intentView(row)
		in = &v
		rows, err := q.ListIntentLayers(ctx, req.ClusterId)
		if err != nil {
			return err
		}
		layers = make([]server.IntentLayer, len(rows))
		views := make([]*server.IntentLayer, len(rows))
		for i, r := range rows {
			if layers[i], _, err = layerView(r); err != nil {
				return err
			}
			views[i] = &layers[i]
		}
		return addMatched(ctx, q, req.ClusterId, rows, views)
	})
	if err != nil {
		return nil, err
	}
	if !found {
		return server.GetClusterDescriptionExport404ApplicationProblemPlusJSONResponse(problem(404, "no such cluster")), nil
	}
	ex, err := intent.ExportOf(name, in, layers, machines)
	if errors.Is(err, intent.ErrNoVersions) {
		return server.GetClusterDescriptionExport409ApplicationProblemPlusJSONResponse(problem(409, err.Error())), nil
	}
	if err != nil {
		return nil, err
	}
	body := exportView(ex)
	if !readsText(ctx, req.ClusterId) {
		for i := range body.Files {
			body.Files[i].Text = nil
		}
	}
	return server.GetClusterDescriptionExport200JSONResponse(body), nil
}

// exportView is an export as the API answers it.
func exportView(ex intent.Export) server.DescriptionExport {
	v := server.DescriptionExport{File: intent.ExportFile, Files: ex.Files, Omitted: ex.Omitted, Partial: len(ex.Omitted) > 0}
	if ex.IntentVersion > 0 {
		v.IntentVersion = &ex.IntentVersion
	}
	return v
}
