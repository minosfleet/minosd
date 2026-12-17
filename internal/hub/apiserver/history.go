package apiserver

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/history"
	"github.com/minosfleet/minosd/internal/store"
)

// ListClusterHistory lists a cluster's history: its kept intent versions,
// its apply and upgrade requests and its observed changes, newest first. The feed is
// built from those records at each read; only the page's versions have
// their texts read, to list what changed.
func (s *Server) ListClusterHistory(ctx context.Context, req server.ListClusterHistoryRequestObject) (server.ListClusterHistoryResponseObject, error) {
	p := req.Params
	if p.Sort == nil {
		p.Sort = ptr(server.HistoryDescending)
	}
	spec := sortSpec[history.Entry]{key: history.SortKey, desc: *p.Sort == server.HistoryDescending}
	if *p.Sort != server.HistoryAscending && *p.Sort != server.HistoryDescending {
		spec.key = nil
	}
	rows, machineSet, names, found, err := s.applyRows(ctx, req.ClusterId)
	if err != nil {
		return nil, err
	}
	if !found {
		return server.ListClusterHistory404ApplicationProblemPlusJSONResponse(problem(404, "no such cluster")), nil
	}
	now := s.now()
	applies := make([]server.ApplyRequest, 0, len(rows))
	for _, r := range rows {
		v, err := applyView(r, now, s.applyLostAfter(), machineSet)
		if err != nil {
			return nil, err
		}
		named(&v, names)
		applies = append(applies, v)
	}
	ups, upMachines, upNames, found, err := s.upgradeRows(ctx, req.ClusterId)
	if err != nil {
		return nil, err
	}
	if !found {
		return server.ListClusterHistory404ApplicationProblemPlusJSONResponse(problem(404, "no such cluster")), nil
	}
	upgrades := make([]server.UpgradeRequest, 0, len(ups))
	for _, r := range ups {
		v, err := upgradeView(r, now, s.upgradeNotTaken(), s.applyLostAfter(), upMachines)
		if err != nil {
			return nil, err
		}
		upNames.fill(&v.RequestedBy)
		upNames.fill(v.CanceledBy)
		upgrades = append(upgrades, v)
	}
	var kinds []server.HistoryKind
	if p.Kind != nil {
		kinds = *p.Kind
	}
	var (
		items   []server.HistoryEntry
		next    *string
		badPage error
	)
	err = s.store.Read(ctx, func(q store.Queries) error {
		kept, err := q.ListIntentVersions(ctx, req.ClusterId)
		if err != nil {
			return err
		}
		versions := make([]history.Version, len(kept))
		for i, r := range kept {
			versions[i] = history.Version{
				Version: r.Version,
				SavedBy: server.Actor{Kind: server.ActorKind(r.SavedByKind), Id: store.StringPtr(r.SavedByID)},
				SavedAt: store.Time(r.SavedAt),
			}
		}
		all, err := q.ListChanges(ctx)
		if err != nil {
			return err
		}
		var changes []server.Change
		for _, row := range all {
			if row.ClusterID != req.ClusterId {
				continue
			}
			var c server.Change
			if err := json.Unmarshal([]byte(row.Doc), &c); err != nil {
				return fmt.Errorf("change %s: %w", row.ID, err)
			}
			changes = append(changes, c)
		}
		machines, err := clusterMachines(ctx, q, req.ClusterId)
		if err != nil {
			return err
		}
		n := history.NamerFor(machines)
		entries, err := history.Entries(versions, applies, upgrades, changes, kinds, n, now)
		if err != nil {
			return err
		}
		var page []history.Entry
		page, next, badPage = paginate(entries, history.EntryID, spec, signature(p, req.ClusterId), p.Cursor, p.PageSize)
		if badPage != nil {
			return nil
		}
		actors := []*server.Actor{}
		for i := range page {
			if page[i].Kind == server.HistoryKindVersion {
				actors = append(actors, &page[i].Version.SavedBy)
			}
		}
		if err := nameActors(ctx, q, actors...); err != nil {
			return err
		}
		items = make([]server.HistoryEntry, len(page))
		for i, e := range page {
			if e.Kind != server.HistoryKindVersion {
				items[i] = e.Item
				continue
			}
			cur, err := keptText(ctx, q, req.ClusterId, e.Version.Version)
			if err != nil {
				return err
			}
			var prev *history.Text
			if e.Previous > 0 {
				t, err := keptText(ctx, q, req.ClusterId, e.Previous)
				if err != nil {
					return err
				}
				prev = &t
			}
			if items[i], err = history.VersionEntry(e, cur, prev, n); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if badPage != nil {
		return server.ListClusterHistory400ApplicationProblemPlusJSONResponse(problem(400, badPage.Error())), nil
	}
	if !readsText(ctx, req.ClusterId) {
		if err := historyWithoutValues(items); err != nil {
			return nil, err
		}
	}
	return server.ListClusterHistory200JSONResponse{Items: nonNil(items), NextCursor: next}, nil
}

// keptText is what a kept version holds, its layers in the order they take
// effect.
func keptText(ctx context.Context, q store.Queries, clusterID string, version int64) (history.Text, error) {
	r, err := q.GetIntentVersion(ctx, clusterID, version)
	if err != nil {
		return history.Text{}, err
	}
	layers, err := intentVersionLayers(r.Layers)
	if err != nil {
		return history.Text{}, err
	}
	out := history.Text{Text: r.Patches, Whole: intentForm(r.Form) == server.IntentFormWhole}
	for _, l := range layers {
		out.Layers = append(out.Layers, history.Layer{ID: l.Id, Text: textOf(l.Patches)})
	}
	return out, nil
}
