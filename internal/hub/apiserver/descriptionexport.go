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
		ex    intent.Export
		found bool
	)
	err := s.store.Read(ctx, func(q store.Queries) (err error) {
		ex, found, err = exportIn(ctx, q, req.ClusterId)
		return err
	})
	if errors.Is(err, intent.ErrNoVersions) {
		return server.GetClusterDescriptionExport409ApplicationProblemPlusJSONResponse(problem(409, err.Error())), nil
	}
	if err != nil {
		return nil, err
	}
	if !found {
		return server.GetClusterDescriptionExport404ApplicationProblemPlusJSONResponse(problem(404, "no such cluster")), nil
	}
	body := exportView(ex)
	if !readsText(ctx, req.ClusterId) {
		for i := range body.Files {
			body.Files[i].Text = nil
		}
	}
	return server.GetClusterDescriptionExport200JSONResponse(body), nil
}

// exportIn renders a cluster's intent as description files, in the
// caller's transaction; found is false for no such cluster, and the error
// intent.ErrNoVersions when the machines report no released versions.
func exportIn(ctx context.Context, q store.Queries, clusterID string) (ex intent.Export, found bool, err error) {
	c, err := q.GetCluster(ctx, clusterID)
	if errors.Is(err, store.ErrNotFound) {
		return ex, false, nil
	}
	if err != nil {
		return ex, false, err
	}
	machines, err := clusterMachines(ctx, q, clusterID)
	if err != nil {
		return ex, true, err
	}
	var in *server.ClusterIntent
	var layers []server.IntentLayer
	row, has, err := getIntent(ctx, q, clusterID)
	if err != nil {
		return ex, true, err
	}
	if has {
		v, err := intentViewIn(ctx, q, row)
		if err != nil {
			return ex, true, err
		}
		in = &v
		rows, err := q.ListIntentLayers(ctx, clusterID)
		if err != nil {
			return ex, true, err
		}
		layers = make([]server.IntentLayer, len(rows))
		views := make([]*server.IntentLayer, len(rows))
		for i, r := range rows {
			if layers[i], _, err = layerView(r); err != nil {
				return ex, true, err
			}
			views[i] = &layers[i]
		}
		if err := addMatched(ctx, q, clusterID, rows, views); err != nil {
			return ex, true, err
		}
	}
	ex, err = intent.ExportOf(c.Name, in, layers, machines)
	return ex, true, err
}

// exportView is an export as the API answers it.
func exportView(ex intent.Export) server.DescriptionExport {
	v := server.DescriptionExport{File: intent.ExportFile, Files: ex.Files, Omitted: ex.Omitted, Partial: len(ex.Omitted) > 0}
	if ex.IntentVersion > 0 {
		v.IntentVersion = &ex.IntentVersion
	}
	return v
}
