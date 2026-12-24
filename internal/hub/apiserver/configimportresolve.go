package apiserver

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/hub/events"
	intent "github.com/minosfleet/minosd/internal/intent/intentview"
	"github.com/minosfleet/minosd/internal/store"
)

// A resolution adds machines an import read to the intent
// (configimportadd.go). The values are the read's: nothing more leaves a
// cluster.

// resolver holds the parts' texts as a resolution changes them.
type resolver struct {
	texts map[string]string // part id to text; "" is the intent's text
	order []string          // existing parts, broader first
	own   map[string]string // machine id to its layer's part id
	made  []string          // machines given a layer of their own
}

// madeID is the part id of a layer the resolution makes for a machine.
func madeID(machine string) string { return "+" + machine }

// resolution is a resolution computed against one version of the intent.
type resolution struct {
	version int64
	digest  string
	readAt  int64
	text    string // the intent's text as read
	r       *resolver
	added   []string
	covers  []string
	// refused are the parts of a result the hub refuses (422).
	refused []server.IntentRefusedPart
	// layers are the version's layers as read, by id.
	layers map[string]store.IntentLayer
}

// planResolution computes a resolution from what the store holds; a
// problem is the answer to give instead.
func (s *Server) planResolution(ctx context.Context, clusterID, importID string, body server.ConfigImportResolution) (*resolution, *server.ConfigImportProblem, int, error) {
	var (
		found, importFound, hasIntent bool
		row                           store.ConfigImport
		conflict                      *server.ConfigImportProblem
		set                           intentSet
		machines                      []server.Machine
	)
	err := s.store.Read(ctx, func(q store.Queries) (err error) {
		if found, err = clusterExists(ctx, q, clusterID); err != nil || !found {
			return err
		}
		if row, importFound, conflict, err = s.readyImport(ctx, q, clusterID, importID); err != nil || !importFound || conflict != nil {
			return err
		}
		if set, hasIntent, err = readIntentSet(ctx, q, clusterID); err != nil || !hasIntent {
			return err
		}
		machines, err = clusterMachines(ctx, q, clusterID)
		return err
	})
	refuse := func(detail string, why server.ConfigImportConflict) (*resolution, *server.ConfigImportProblem, int, error) {
		p := configImportProblem(detail, why)
		return nil, &p, 409, nil
	}
	switch {
	case err != nil:
		return nil, nil, 0, err
	case !found, !importFound:
		return nil, nil, 404, nil
	case conflict != nil:
		return nil, conflict, 409, nil
	case !hasIntent:
		return refuse("the cluster has no intent to add machines to: save the import instead", server.ConfigImportConflictNoIntent)
	case isOld(&set.ClusterIntent):
		return refuse("the cluster's intent is of an old form, which is read only: save the import in its place", server.ConfigImportConflictNoIntent)
	case set.Version != body.IntentVersion:
		return refuse("intentVersion does not name the cluster's current intent", server.ConfigImportConflictIntentChanged)
	}
	var reading intent.ImportReading
	if err := json.Unmarshal([]byte(row.Reading.String), &reading); err != nil {
		return nil, nil, 0, fmt.Errorf("config import %s: reading: %w", row.ID, err)
	}
	return planAdd(ctx, set, machines, reading, row.ReadAt.Int64, body)
}

// changedPart is a part a resolution changes or makes.
type changedPart struct {
	ID      string // "" for the text; madeID for a layer made
	Machine string // for a layer made
	Text    string
}

func (res *resolution) changed() []changedPart {
	var out []changedPart
	for _, id := range res.r.order {
		if t := res.r.texts[id]; (id == "" && t != res.textBefore()) || (id != "" && t != res.layers[id].Patches) {
			out = append(out, changedPart{ID: id, Text: t})
		}
	}
	for _, m := range res.r.made {
		out = append(out, changedPart{ID: madeID(m), Machine: m, Text: res.r.texts[madeID(m)]})
	}
	return out
}

func (res *resolution) textBefore() string { return res.text }

func (res *resolution) plan() server.ConfigImportResolutionPlan {
	out := server.ConfigImportResolutionPlan{IntentVersion: res.version, Parts: []server.ConfigImportResolutionPart{}}
	for _, p := range res.changed() {
		part := server.ConfigImportResolutionPart{Text: p.Text}
		switch {
		case p.Machine != "":
			part.MachineId = ptr(p.Machine)
		case p.ID != "":
			part.LayerId = ptr(p.ID)
		}
		out.Parts = append(out.Parts, part)
	}
	return out
}

// PlanConfigImportResolution computes a resolution and says what it
// would change.
func (s *Server) PlanConfigImportResolution(ctx context.Context, req server.PlanConfigImportResolutionRequestObject) (server.PlanConfigImportResolutionResponseObject, error) {
	if !readsText(ctx, req.ClusterId) {
		return server.PlanConfigImportResolution403ApplicationProblemPlusJSONResponse(problem(403, "only operators and admins of the cluster add machines from an import")), nil
	}
	res, p, status, err := s.planResolution(ctx, req.ClusterId, req.Id, *req.Body)
	switch {
	case err != nil:
		return nil, err
	case status == 404:
		return server.PlanConfigImportResolution404ApplicationProblemPlusJSONResponse(problem(404, "no such cluster or config import")), nil
	case p != nil:
		return server.PlanConfigImportResolution409ApplicationProblemPlusJSONResponse(*p), nil
	case status == 422:
		return server.PlanConfigImportResolution422ApplicationProblemPlusJSONResponse(intent.Refused(res.refused)), nil
	}
	return server.PlanConfigImportResolution200JSONResponse(res.plan()), nil
}

// ResolveConfigImport saves a resolution as the intent's next version.
func (s *Server) ResolveConfigImport(ctx context.Context, req server.ResolveConfigImportRequestObject) (resp server.ResolveConfigImportResponseObject, err error) {
	if !readsText(ctx, req.ClusterId) {
		return server.ResolveConfigImport403ApplicationProblemPlusJSONResponse(problem(403, "only operators and admins of the cluster add machines from an import")), nil
	}
	body := *req.Body
	scope := idemScope(ctx, "resolveConfigImport/"+req.ClusterId+"/"+req.Id)
	res, p, status, err := s.planResolution(ctx, req.ClusterId, req.Id, body)
	if err != nil {
		return nil, err
	}
	err = s.write(ctx, func(q store.Queries, ev *events.Batch) error {
		if found, err := clusterExists(ctx, q, req.ClusterId); err != nil || !found {
			resp = server.ResolveConfigImport404ApplicationProblemPlusJSONResponse(problem(404, "no such cluster"))
			return err
		}
		// Only its description writes a described cluster's intent.
		if d, err := described(ctx, q, req.ClusterId); err != nil || d {
			if d {
				resp = server.ResolveConfigImport409ApplicationProblemPlusJSONResponse(describedConfigImportProblem())
			}
			return err
		}
		prev, reqHash, mismatch, err := s.replay(ctx, q, scope, req.Params.IdempotencyKey, body)
		if err != nil {
			return err
		}
		if mismatch {
			resp = server.ResolveConfigImport422ApplicationProblemPlusJSONResponse(intentProblem(422, idempotencyMismatch))
			return nil
		}
		if prev != nil {
			var first server.ClusterIntent
			if err := json.Unmarshal([]byte(prev.Response), &first); err != nil {
				return err
			}
			if err := nameActors(ctx, q, &first.SavedBy); err != nil {
				return err
			}
			if err := replayText(ctx, q, req.ClusterId, &first); err != nil {
				return err
			}
			resp = server.ResolveConfigImport201JSONResponse{Body: first, Headers: server.ResolveConfigImport201ResponseHeaders{Location: intentLocation(req.ClusterId)}}
			return nil
		}
		switch {
		case status == 404:
			resp = server.ResolveConfigImport404ApplicationProblemPlusJSONResponse(problem(404, "no such cluster or config import"))
			return nil
		case p != nil:
			resp = server.ResolveConfigImport409ApplicationProblemPlusJSONResponse(*p)
			return nil
		case status == 422:
			resp = server.ResolveConfigImport422ApplicationProblemPlusJSONResponse(intent.Refused(res.refused))
			return nil
		}
		// What was computed holds only while the intent and the import
		// are those it was computed from.
		now, found, conflict, err := s.readyImport(ctx, q, req.ClusterId, req.Id)
		if err != nil {
			return err
		}
		cur, has, err := readIntentSet(ctx, q, req.ClusterId)
		if err != nil {
			return err
		}
		switch {
		case !found:
			resp = server.ResolveConfigImport404ApplicationProblemPlusJSONResponse(problem(404, "no such config import"))
			return nil
		case conflict != nil:
			resp = server.ResolveConfigImport409ApplicationProblemPlusJSONResponse(*conflict)
			return nil
		case now.ReadAt.Int64 != res.readAt || !has || cur.Version != res.version || cur.digest != res.digest:
			resp = server.ResolveConfigImport409ApplicationProblemPlusJSONResponse(configImportProblem("the intent or the import changed while the resolution was made: read the intent again", server.ConfigImportConflictIntentChanged))
			return nil
		}
		changed := res.changed()
		if len(changed) == 0 && len(res.added) == 0 {
			resp = server.ResolveConfigImport409ApplicationProblemPlusJSONResponse(configImportProblem("the resolution adds no machine: the intent stays as it is", server.ConfigImportConflictNotResolved))
			return nil
		}
		layers, err := q.ListIntentLayers(ctx, req.ClusterId)
		if err != nil {
			return err
		}
		size, count := 0, len(layers)
		for _, l := range layers {
			size += len(l.Patches)
		}
		text := cur.Patches
		kind, by := savedBy(ctx)
		var writes []store.IntentLayer
		// A layer the resolution leaves with nothing goes: an empty layer
		// is a text no save takes, and the version would hold a part the
		// hub itself refuses.
		var emptied []string
		for _, c := range changed {
			switch {
			case c.ID == "":
				text = c.Text
			case c.Machine != "" && strings.TrimSpace(c.Text) == "":
				// The machine holds what reaches it: it needs no layer.
			case c.Machine == "" && strings.TrimSpace(c.Text) == "":
				count--
				size -= len(res.layers[c.ID].Patches)
				emptied = append(emptied, c.ID)
			case c.Machine != "":
				target, bad := intent.ReadTarget(machineTarget(c.Machine))
				if bad != "" {
					return fmt.Errorf("a machine layer's target: %s", bad)
				}
				count++
				size += len(c.Text)
				writes = append(writes, store.IntentLayer{ID: newID(layerPrefix), ClusterID: req.ClusterId, Target: target.JSON, Patches: c.Text,
					SavedByKind: kind, SavedByID: by, SavedAt: store.Micros(s.now()), Etag: newETag()})
			default:
				l := res.layers[c.ID]
				size += len(c.Text) - len(l.Patches)
				l.Patches, l.SavedByKind, l.SavedByID, l.SavedAt, l.Etag = c.Text, kind, by, store.Micros(s.now()), newETag()
				writes = append(writes, l)
			}
		}
		switch {
		case count > store.IntentLayersKept:
			resp = server.ResolveConfigImport409ApplicationProblemPlusJSONResponse(configImportProblem(fmt.Sprintf("the intent would hold more than %d layers: save a new import instead", store.IntentLayersKept), server.ConfigImportConflictNotResolved))
			return nil
		case size > store.IntentLayerTextsMax:
			resp = server.ResolveConfigImport409ApplicationProblemPlusJSONResponse(configImportProblem("the texts of the intent's layers would pass 1 MiB together", server.ConfigImportConflictNotResolved))
			return nil
		}
		for _, l := range writes {
			action := server.Updated
			if _, old := res.layers[l.ID]; !old {
				action = server.Created
			}
			if err := q.PutIntentLayer(ctx, l); err != nil {
				return err
			}
			ev.Publish(server.ResourceKindIntentLayer, l.ID, action, req.ClusterId)
		}
		for _, id := range emptied {
			if _, err := q.DeleteIntentLayer(ctx, req.ClusterId, id); err != nil {
				return err
			}
			ev.Publish(server.ResourceKindIntentLayer, id, server.Deleted, req.ClusterId)
		}
		covers, err := json.Marshal(res.covers)
		if err != nil {
			return err
		}
		next, err := s.saveIntentOver(ctx, q, req.ClusterId, text, &cur.ClusterIntent, imported(store.NullString(ptr(string(covers)))), cur.Contract)
		if err != nil {
			return err
		}
		ev.Publish(server.ResourceKindClusterIntent, next.ID, server.Updated, req.ClusterId)
		view, err := intentViewIn(ctx, q, next)
		if err != nil {
			return err
		}
		// The record keeps no text: a replay reads it from the version.
		kept := view
		kept.Patches = nil
		if err := nameActors(ctx, q, &view.SavedBy); err != nil {
			return err
		}
		resp = server.ResolveConfigImport201JSONResponse{Body: view, Headers: server.ResolveConfigImport201ResponseHeaders{Location: intentLocation(req.ClusterId)}}
		return s.remember(ctx, q, scope, req.Params.IdempotencyKey, reqHash, kept, next.ID)
	})
	if e, ok := intentTooLarge(err); ok {
		p := configImportProblem(e.detail(), server.ConfigImportConflictNotResolved)
		p.Type = ptr(intentTooLargeType)
		return server.ResolveConfigImport409ApplicationProblemPlusJSONResponse(p), nil
	}
	return resp, err
}

func machineTarget(machine string) server.IntentLayerTarget {
	var t server.IntentLayerTarget
	_ = t.FromIntentLayerMachineTarget(server.IntentLayerMachineTarget{Kind: server.IntentLayerTargetMachine, MachineId: machine})
	return t
}
