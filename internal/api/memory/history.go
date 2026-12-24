package memory

import (
	"context"

	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/history"
	intent "github.com/minosfleet/minosd/internal/intent/intentview"
)

// ListClusterHistory lists a cluster's history, newest first, as the hub
// builds it.
func (s *Server) ListClusterHistory(_ context.Context, req server.ListClusterHistoryRequestObject) (server.ListClusterHistoryResponseObject, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if _, ok := s.clusters[req.ClusterId]; !ok {
		return server.ListClusterHistory404ApplicationProblemPlusJSONResponse(problem(404, "no such cluster")), nil
	}
	p := req.Params
	if p.Sort == nil {
		p.Sort = ptr(server.HistoryDescending)
	}
	spec := sortSpec[history.Entry]{key: history.SortKey, desc: *p.Sort == server.HistoryDescending}
	if *p.Sort != server.HistoryAscending && *p.Sort != server.HistoryDescending {
		spec.key = nil
	}
	kept := s.intentHistory[req.ClusterId]
	versions := make([]history.Version, len(kept))
	texts := map[int64]history.Text{}
	for i, v := range kept {
		versions[i] = history.Version{Version: v.Version, SavedBy: v.SavedBy, SavedAt: v.SavedAt}
		t := history.Text{OldForm: intent.OldFormOf(storedForm(v.OldForm))}
		if v.Patches != nil {
			t.Text = *v.Patches
		}
		if v.Layers != nil {
			for _, l := range *v.Layers {
				t.Layers = append(t.Layers, history.Layer{ID: l.Id, Text: textOfBody(l.Patches)})
			}
		}
		texts[v.Version] = t
	}
	var applies []server.ApplyRequest
	for _, r := range s.applyRequests {
		if r.ClusterId == req.ClusterId {
			applies = append(applies, clone(*r))
		}
	}
	var upgrades []server.UpgradeRequest
	for _, r := range s.upgradeRequests {
		if r.ClusterId == req.ClusterId {
			upgrades = append(upgrades, clone(*r))
		}
	}
	var changes []server.Change
	for _, c := range s.changes {
		if c.ClusterId == req.ClusterId {
			changes = append(changes, clone(*c))
		}
	}
	var machines []server.Machine
	for _, m := range s.machines {
		if m.ClusterId == req.ClusterId {
			machines = append(machines, *m)
		}
	}
	var kinds []server.HistoryKind
	if p.Kind != nil {
		kinds = *p.Kind
	}
	n := history.NamerFor(machines)
	entries, err := history.Entries(versions, applies, upgrades, changes, kinds, n, s.now())
	if err != nil {
		return nil, err
	}
	page, next, err := paginate(entries, history.EntryID, spec, signature(p, req.ClusterId), p.Cursor, p.PageSize)
	if err != nil {
		return server.ListClusterHistory400ApplicationProblemPlusJSONResponse(problem(400, err.Error())), nil
	}
	out := make([]server.HistoryEntry, len(page))
	for i, e := range page {
		if e.Kind != server.HistoryKindVersion {
			out[i] = e.Item
			continue
		}
		var prev *history.Text
		if t, ok := texts[e.Previous]; ok && e.Previous > 0 {
			prev = &t
		}
		if out[i], err = history.VersionEntry(e, texts[e.Version.Version], prev, n); err != nil {
			return nil, err
		}
	}
	return server.ListClusterHistory200JSONResponse{Items: out, NextCursor: next}, nil
}
