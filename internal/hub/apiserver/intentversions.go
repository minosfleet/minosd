package apiserver

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/minosfleet/minosd/internal/api/server"
	intent "github.com/minosfleet/minosd/internal/intent/intentview"
	"github.com/minosfleet/minosd/internal/store"
)

// The kept versions of a cluster's intent: a record of what the owner asked
// the hub for, written by the store with each save that gives a version
// (PutClusterIntent) and never changed. They are read with the intent's
// rule: a kept text this hub refuses is served without its text and its
// digest, with its refused parts, judged after the transaction as the
// intent's read judges the current text.

func intentVersionView(r store.IntentVersion) server.ClusterIntentVersion {
	v := server.ClusterIntentVersion{
		Id:        fmt.Sprintf("%s@%d", r.ClusterID, r.Version),
		ClusterId: r.ClusterID,
		Version:   r.Version,
		Digest:    ptr(r.Digest),
		SavedBy:   server.Actor{Kind: server.ActorKind(r.SavedByKind), Id: store.StringPtr(r.SavedByID)},
		SavedAt:   store.Time(r.SavedAt),
		OldForm:   oldFormView(r.Form),
	}
	if v.OldForm == nil && r.Contract != "" {
		v.Contract = ptr(server.TalosLine(r.Contract))
	}
	// A list reads no machines; a read of one version does.
	if v.OldForm == nil && r.MachineIds.Valid {
		ids := coveredMachines(r.MachineIds)
		v.MachineIds = &ids
	}
	return v
}

// intentVersionKey orders versions by number as text.
func intentVersionKey(v server.ClusterIntentVersion) string { return fmt.Sprintf("%020d", v.Version) }

// judgeIntentVersion takes the text and the digest out of a version whose
// text this hub refuses by the checks of the form it was saved in, and gives
// the refused parts instead. withText says whether the text itself is served
// (the read of one version).
func judgeIntentVersion(v *server.ClusterIntentVersion, form, text string, withText bool) {
	if text == "" {
		// A version of targeted layers only has no text of its own.
		v.Digest = nil
		return
	}
	if refused := intent.StoredRefusal(form, text, false); refused != nil {
		v.Patches, v.Digest, v.Refused = nil, nil, &refused
		return
	}
	if withText {
		v.Patches = &text
	}
}

// intentVersionLayers are the layers a version kept, in the order they
// take effect; their texts are judged after the transaction
// (judgeVersionLayers).
func intentVersionLayers(kept []store.IntentLayer) ([]server.ClusterIntentVersionLayer, error) {
	out := make([]server.ClusterIntentVersionLayer, len(kept))
	keys := make(map[string]string, len(kept))
	for i, r := range kept {
		v, rank, err := layerView(r)
		if err != nil {
			return nil, err
		}
		out[i] = server.ClusterIntentVersionLayer{Id: v.Id, Target: v.Target, Patches: v.Patches, Removals: v.Removals, Position: v.Position, SavedBy: v.SavedBy, SavedAt: v.SavedAt}
		keys[v.Id] = intent.LayerOrderKey(rank, v.Position)
	}
	slices.SortFunc(out, func(a, b server.ClusterIntentVersionLayer) int {
		if c := strings.Compare(keys[a.Id], keys[b.Id]); c != 0 {
			return c
		}
		return strings.Compare(a.Id, b.Id)
	})
	return out, nil
}

// judgeVersionLayers takes the text out of a kept layer this hub refuses.
func judgeVersionLayers(layers []server.ClusterIntentVersionLayer, form string) {
	for i := range layers {
		if refused := intent.StoredRefusal(form, textOf(layers[i].Patches), true); refused != nil {
			layers[i].Patches, layers[i].Refused = nil, &refused
		}
	}
}

// ListClusterIntentVersions lists the kept versions of a cluster's intent,
// without their text.
func (s *Server) ListClusterIntentVersions(ctx context.Context, req server.ListClusterIntentVersionsRequestObject) (server.ListClusterIntentVersionsResponseObject, error) {
	p := req.Params
	if p.Sort == nil {
		p.Sort = ptr(server.IntentVersionDescending)
	}
	var (
		page    []server.ClusterIntentVersion
		texts   []string
		forms   []string
		next    *string
		found   bool
		badPage error
	)
	err := s.store.Read(ctx, func(q store.Queries) (err error) {
		if found, err = clusterExists(ctx, q, req.ClusterId); err != nil || !found {
			return err
		}
		rows, err := q.ListIntentVersions(ctx, req.ClusterId)
		if err != nil {
			return err
		}
		items := make([]server.ClusterIntentVersion, len(rows))
		for i, r := range rows {
			items[i] = intentVersionView(r)
		}
		spec := sortSpec[server.ClusterIntentVersion]{key: intentVersionKey, desc: *p.Sort == server.IntentVersionDescending}
		if *p.Sort != server.IntentVersionAscending && *p.Sort != server.IntentVersionDescending {
			spec.key = nil
		}
		page, next, badPage = paginate(items, intentVersionKey, spec, signature(p, req.ClusterId), p.Cursor, p.PageSize)
		if badPage != nil {
			return nil
		}
		// Only the page's texts are read, to be judged.
		texts, forms = make([]string, len(page)), make([]string, len(page))
		actors := make([]*server.Actor, len(page))
		for i := range page {
			r, err := q.GetIntentVersion(ctx, req.ClusterId, page[i].Version)
			if err != nil {
				return err
			}
			texts[i], forms[i] = r.Patches, r.Form
			actors[i] = &page[i].SavedBy
		}
		return nameActors(ctx, q, actors...)
	})
	if err != nil {
		return nil, err
	}
	if !found {
		return server.ListClusterIntentVersions404ApplicationProblemPlusJSONResponse(problem(404, "no such cluster")), nil
	}
	if badPage != nil {
		return server.ListClusterIntentVersions400ApplicationProblemPlusJSONResponse(problem(400, badPage.Error())), nil
	}
	text := readsText(ctx, req.ClusterId)
	for i := range page {
		judgeIntentVersion(&page[i], forms[i], texts[i], false)
		if !text {
			versionWithoutText(&page[i])
		}
	}
	return server.ListClusterIntentVersions200JSONResponse{Items: nonNil(page), NextCursor: next}, nil
}

// GetClusterIntentVersion reads one kept version with its text.
func (s *Server) GetClusterIntentVersion(ctx context.Context, req server.GetClusterIntentVersionRequestObject) (resp server.GetClusterIntentVersionResponseObject, err error) {
	var (
		view       *server.ClusterIntentVersion
		form, text string
	)
	err = s.store.Read(ctx, func(q store.Queries) error {
		if found, err := clusterExists(ctx, q, req.ClusterId); err != nil || !found {
			resp = server.GetClusterIntentVersion404ApplicationProblemPlusJSONResponse(problem(404, "no such cluster"))
			return err
		}
		r, err := q.GetIntentVersion(ctx, req.ClusterId, req.Version)
		if errors.Is(err, store.ErrNotFound) {
			resp = server.GetClusterIntentVersion404ApplicationProblemPlusJSONResponse(problem(404, "the cluster has no such version of its intent, or it is no longer kept"))
			return nil
		}
		if err != nil {
			return err
		}
		v := intentVersionView(r)
		if v.OldForm == nil && r.CoversBy == store.CoversMatch {
			// A version saved from a description covers the machines its
			// members are matched to now: read now, not kept with it.
			ids, err := coveredOf(ctx, q, store.ClusterIntent{ClusterID: r.ClusterID, CoversBy: r.CoversBy, Members: r.Members})
			if err != nil {
				return err
			}
			v.MachineIds = &ids
		}
		v.Removals = removalViews(r.Removals)
		view, form, text = &v, r.Form, r.Patches
		layers, err := intentVersionLayers(r.Layers)
		if err != nil {
			return err
		}
		v.Layers = &layers
		actors := []*server.Actor{&v.SavedBy}
		for i := range layers {
			actors = append(actors, &layers[i].SavedBy)
		}
		return nameActors(ctx, q, actors...)
	})
	if err != nil || view == nil {
		return resp, err
	}
	judgeIntentVersion(view, form, text, true)
	judgeVersionLayers(*view.Layers, form)
	if !readsText(ctx, req.ClusterId) {
		versionWithoutText(view)
	}
	return server.GetClusterIntentVersion200JSONResponse(*view), nil
}
