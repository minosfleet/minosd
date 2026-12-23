package apiserver

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/hub/events"
	intent "github.com/minosfleet/minosd/internal/intent/intentview"
	"github.com/minosfleet/minosd/internal/intent/wholeimport"
	"github.com/minosfleet/minosd/internal/store"
	"github.com/minosfleet/minosd/internal/talosbase"
)

// Config imports: an operator asks the cluster's agent to read the
// machines' configurations; the agent removes what Talos's own redaction
// removes and the cluster's identity (marked `!kept`), leaves out the image
// fields upgrades own, refuses a machine whose configuration holds a
// private key elsewhere, and sends the rest over its link. The hub keeps
// what it read for ConfigImportValuesFor, proposes from it an intent in the
// whole form (wholeimport) at every read of the proposal, and saves that
// proposal whole as one version of the cluster's intent on the operator's
// word. Nothing changes in the cluster.
//
// An import the agent stops speaking of is not left open: pending or
// reading for ConfigImportLost, it fails agentLost. Reads show that at once;
// the link and the hub's sweep record it.

// ConfigImportLost is how long an import may wait for the agent's read.
const ConfigImportLost = 10 * time.Minute

const configImportPrefix = "ci"

func configImportLocation(clusterID, id string) string {
	return apiPrefix + "/clusters/" + clusterID + "/config-imports/" + id
}

func configImportProblem(detail string, why server.ConfigImportConflict) server.ConfigImportProblem {
	p := problem(409, detail)
	return server.ConfigImportProblem{Type: p.Type, Title: p.Title, Status: p.Status, Detail: p.Detail, Conflict: why}
}

// configImportDue returns the state an import is in at now: an open one
// that waited too long is failed agentLost, and a ready one past its
// expiry is expired. changed says that it differs from the row.
func configImportDue(r store.ConfigImport, now time.Time, lost time.Duration) (state, failure string, changed bool) {
	switch server.ConfigImportState(r.State) {
	case server.ConfigImportStatePending, server.ConfigImportStateReading:
		if !now.Before(store.Time(r.CreatedAt).Add(lost)) {
			return string(server.ConfigImportStateFailed), string(server.ConfigImportFailureAgentLost), true
		}
	case server.ConfigImportStateReady:
		if r.ExpiresAt.Valid && !now.Before(store.Time(r.ExpiresAt.Int64)) {
			return string(server.ConfigImportStateExpired), "", true
		}
	}
	return r.State, r.Failure.String, false
}

func (s *Server) configImportLost() time.Duration {
	if s.importLost > 0 {
		return s.importLost
	}
	return ConfigImportLost
}

func configImportView(r store.ConfigImport, now time.Time, lost time.Duration) (server.ConfigImport, error) {
	state, failure, _ := configImportDue(r, now, lost)
	out := server.ConfigImport{
		Id:          r.ID,
		ClusterId:   r.ClusterID,
		State:       server.ConfigImportState(state),
		RequestedBy: server.Actor{Kind: server.ActorKind(r.RequestedByKind), Id: store.StringPtr(r.RequestedByID)},
		CreatedAt:   store.Time(r.CreatedAt),
		ReadAt:      store.NullTime(r.ReadAt),
		ExpiresAt:   store.NullTime(r.ExpiresAt),
		Machines:    []server.ConfigImportMachine{},
	}
	if failure != "" {
		out.Failure = ptr(server.ConfigImportFailure(failure))
	}
	if r.MachineIds.Valid {
		var ids []string
		if err := json.Unmarshal([]byte(r.MachineIds.String), &ids); err != nil {
			return out, fmt.Errorf("config import %s: machine ids: %w", r.ID, err)
		}
		out.MachineIds = &ids
	}
	if r.Contract != "" {
		out.Contract = ptr(r.Contract)
	}
	if r.Machines != "" {
		if err := json.Unmarshal([]byte(r.Machines), &out.Machines); err != nil {
			return out, fmt.Errorf("config import %s: machines: %w", r.ID, err)
		}
	}
	return out, nil
}

// CreateConfigImport asks the cluster's agent for a read. An agent that
// does not read imports, or whose owner forbade them, fails the import at
// once: the hub knows it from the agent's last Hello.
func (s *Server) CreateConfigImport(ctx context.Context, req server.CreateConfigImportRequestObject) (resp server.CreateConfigImportResponseObject, err error) {
	body := *req.Body
	scope := idemScope(ctx, "createConfigImport/"+req.ClusterId)
	now := s.now()
	created := false
	err = s.write(ctx, func(q store.Queries, ev *events.Batch) error {
		c, err := q.GetCluster(ctx, req.ClusterId)
		if errors.Is(err, store.ErrNotFound) {
			resp = server.CreateConfigImport404ApplicationProblemPlusJSONResponse(problem(404, "no such cluster"))
			return nil
		}
		if err != nil {
			return err
		}
		prev, reqHash, mismatch, err := s.replay(ctx, q, scope, req.Params.IdempotencyKey, body)
		if err != nil {
			return err
		}
		if mismatch {
			resp = server.CreateConfigImport422ApplicationProblemPlusJSONResponse(problem(422, idempotencyMismatch))
			return nil
		}
		if prev != nil {
			var first server.ConfigImport
			if err := json.Unmarshal([]byte(prev.Response), &first); err != nil {
				return err
			}
			if err := nameActors(ctx, q, &first.RequestedBy); err != nil {
				return err
			}
			resp = server.CreateConfigImport201JSONResponse{Body: first, Headers: server.CreateConfigImport201ResponseHeaders{Location: configImportLocation(first.ClusterId, first.Id)}}
			return nil
		}
		row := store.ConfigImport{
			ID: newID(configImportPrefix), ClusterID: req.ClusterId,
			State: string(server.ConfigImportStatePending), Machines: "[]",
			CreatedAt: store.Micros(now),
		}
		row.RequestedByKind, row.RequestedByID = actorOf(ctx)
		if body.MachineIds != nil {
			ids := *body.MachineIds
			if detail, err := importMachinesProblem(ctx, q, req.ClusterId, ids); err != nil || detail != "" {
				if detail != "" {
					resp = server.CreateConfigImport422ApplicationProblemPlusJSONResponse(problem(422, detail))
				}
				return err
			}
			js, err := json.Marshal(ids)
			if err != nil {
				return err
			}
			row.MachineIds = store.NullString(ptr(string(js)))
		}
		if body.Contract != nil {
			// A line this hub makes a base for: the read's settings
			// are kept only of a contract the hub knows.
			if talosbase.ContractNamed(*body.Contract) == nil {
				resp = server.CreateConfigImport422ApplicationProblemPlusJSONResponse(problem(422, unknownContract))
				return nil
			}
			row.Contract = *body.Contract
		}
		reads, err := readsImports(ctx, q, c)
		if err != nil {
			return err
		}
		switch {
		case !reads:
			row.State, row.Failure = string(server.ConfigImportStateFailed), store.NullString(ptr(string(server.ConfigImportFailureAgentTooOld)))
		case c.AgentConfigImport != store.ConfigImportAllowed:
			row.State, row.Failure = string(server.ConfigImportStateFailed), store.NullString(ptr(string(server.ConfigImportFailureImportForbidden)))
		}
		if err := q.InsertConfigImport(ctx, row); err != nil {
			return err
		}
		view, err := configImportView(row, now, s.configImportLost())
		if err != nil {
			return err
		}
		kept := view
		if err := nameActors(ctx, q, &view.RequestedBy); err != nil {
			return err
		}
		ev.Publish(server.ResourceKindConfigImport, row.ID, server.Created, row.ClusterID)
		resp = server.CreateConfigImport201JSONResponse{Body: view, Headers: server.CreateConfigImport201ResponseHeaders{Location: configImportLocation(row.ClusterID, row.ID)}}
		created = row.State == string(server.ConfigImportStatePending)
		return s.remember(ctx, q, scope, req.Params.IdempotencyKey, reqHash, kept, row.ID)
	})
	if err == nil && created && s.applyWord != nil {
		// The agent asks at once, as for an apply request.
		s.applyWord(req.ClusterId)
	}
	return resp, err
}

// importMachinesProblem says why a list of machines cannot be read: one
// named twice, or one that is not of the cluster. "" when it can.
func importMachinesProblem(ctx context.Context, q store.Queries, clusterID string, ids []string) (string, error) {
	if len(ids) == 0 {
		return "machineIds is empty: leave it out to read every machine", nil
	}
	seen := map[string]bool{}
	for _, id := range ids {
		if seen[id] {
			return "machineIds names a machine twice", nil
		}
		seen[id] = true
		m, err := q.GetMachine(ctx, id)
		switch {
		case errors.Is(err, store.ErrNotFound) || (err == nil && m.ClusterID != clusterID):
			return "machineIds names a machine that is not of this cluster", nil
		case err != nil:
			return "", err
		}
	}
	return "", nil
}

// readsImports says whether the cluster's agent reads config imports now:
// its Hello said so in the epoch of the cluster's active session.
func readsImports(ctx context.Context, q store.Queries, c store.Cluster) (bool, error) {
	if c.AgentConfigImportEpoch == 0 {
		return false, nil
	}
	sess, err := q.GetLinkSession(ctx, c.ID)
	if errors.Is(err, store.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return sess.Epoch == c.AgentConfigImportEpoch, nil
}

// configImportRows reads a cluster's imports with the names of who asked;
// found is false when there is no such cluster.
func (s *Server) configImportRows(ctx context.Context, clusterID string) (rows []store.ConfigImport, names userNames, found bool, err error) {
	names = userNames{}
	err = s.store.Read(ctx, func(q store.Queries) error {
		if found, err = clusterExists(ctx, q, clusterID); err != nil || !found {
			return err
		}
		if rows, err = q.ListConfigImports(ctx, clusterID); err != nil {
			return err
		}
		for _, r := range rows {
			if err := names.read(ctx, q, &server.Actor{Kind: server.ActorKind(r.RequestedByKind), Id: store.StringPtr(r.RequestedByID)}); err != nil {
				return err
			}
		}
		return nil
	})
	return rows, names, found, err
}

var configImportSorts = map[server.ConfigImportSort]sortSpec[server.ConfigImport]{
	server.ConfigImportSortCreatedAt:      {key: func(r server.ConfigImport) string { return r.CreatedAt.UTC().Format(sortableTime) }},
	server.ConfigImportSortMinusCreatedAt: {key: func(r server.ConfigImport) string { return r.CreatedAt.UTC().Format(sortableTime) }, desc: true},
}

// ListConfigImports lists a cluster's imports, without their values.
func (s *Server) ListConfigImports(ctx context.Context, req server.ListConfigImportsRequestObject) (server.ListConfigImportsResponseObject, error) {
	rows, names, found, err := s.configImportRows(ctx, req.ClusterId)
	if err != nil {
		return nil, err
	}
	if !found {
		return server.ListConfigImports404ApplicationProblemPlusJSONResponse(problem(404, "no such cluster")), nil
	}
	p := req.Params
	if p.Sort == nil {
		p.Sort = ptr(server.ConfigImportSortMinusCreatedAt)
	}
	spec, ok := configImportSorts[*p.Sort]
	if !ok {
		return server.ListConfigImports400ApplicationProblemPlusJSONResponse(problem(400, "unknown sort")), nil
	}
	now := s.now()
	items := make([]server.ConfigImport, 0, len(rows))
	for _, r := range rows {
		v, err := configImportView(r, now, s.configImportLost())
		if err != nil {
			return nil, err
		}
		names.fill(&v.RequestedBy)
		items = append(items, v)
	}
	page, next, err := paginate(items, func(r server.ConfigImport) string { return r.Id }, spec, signature(p, req.ClusterId), p.Cursor, p.PageSize)
	if err != nil {
		return server.ListConfigImports400ApplicationProblemPlusJSONResponse(problem(400, err.Error())), nil
	}
	return server.ListConfigImports200JSONResponse{Items: nonNil(page), NextCursor: next}, nil
}

// GetConfigImport reads one import, without its values.
func (s *Server) GetConfigImport(ctx context.Context, req server.GetConfigImportRequestObject) (server.GetConfigImportResponseObject, error) {
	rows, names, found, err := s.configImportRows(ctx, req.ClusterId)
	if err != nil {
		return nil, err
	}
	for _, r := range rows {
		if found && r.ID == req.Id {
			v, err := configImportView(r, s.now(), s.configImportLost())
			if err != nil {
				return nil, err
			}
			names.fill(&v.RequestedBy)
			return server.GetConfigImport200JSONResponse(v), nil
		}
	}
	return server.GetConfigImport404ApplicationProblemPlusJSONResponse(problem(404, "no such config import")), nil
}

// DeleteConfigImport drops an import and its values.
func (s *Server) DeleteConfigImport(ctx context.Context, req server.DeleteConfigImportRequestObject) (resp server.DeleteConfigImportResponseObject, err error) {
	err = s.write(ctx, func(q store.Queries, ev *events.Batch) error {
		gone, err := q.DeleteConfigImport(ctx, req.ClusterId, req.Id)
		if err != nil {
			return err
		}
		if !gone {
			resp = server.DeleteConfigImport404ApplicationProblemPlusJSONResponse(problem(404, "no such config import"))
			return nil
		}
		ev.Publish(server.ResourceKindConfigImport, req.Id, server.Deleted, req.ClusterId)
		resp = server.DeleteConfigImport204Response{}
		return nil
	})
	return resp, err
}

// importProposal is a proposal as the hub computes it from a read.
type importProposal struct {
	view   server.ConfigImportProposal
	parts  []wholeimport.Part
	readAt int64
}

// readyImport reads an import whose values the hub holds. It gives the
// conflict instead when there are none, and found false when there is no
// such import.
func (s *Server) readyImport(ctx context.Context, q store.Queries, clusterID, id string) (row store.ConfigImport, found bool, conflict *server.ConfigImportProblem, err error) {
	row, err = q.GetConfigImport(ctx, clusterID, id)
	if errors.Is(err, store.ErrNotFound) {
		return row, false, nil, nil
	}
	if err != nil {
		return row, false, nil, err
	}
	state, _, _ := configImportDue(row, s.now(), s.configImportLost())
	switch server.ConfigImportState(state) {
	case server.ConfigImportStateReady:
		if !row.Reading.Valid {
			p := configImportProblem("the hub holds no values of this import: import again", server.ConfigImportConflictNotAvailable)
			return row, true, &p, nil
		}
		return row, true, nil, nil
	case server.ConfigImportStatePending, server.ConfigImportStateReading:
		p := configImportProblem("the agent has not sent its read yet", server.ConfigImportConflictNotReady)
		return row, true, &p, nil
	}
	p := configImportProblem("the import failed or its values were dropped: import again", server.ConfigImportConflictNotAvailable)
	return row, true, &p, nil
}

// proposeFrom computes the proposal of a read in a form, whole or
// settings. It is the same for the same read: the proposal is computed
// again at every read and at the save.
func proposeFrom(row store.ConfigImport, form server.IntentForm) (importProposal, error) {
	var reading intent.ImportReading
	if err := json.Unmarshal([]byte(row.Reading.String), &reading); err != nil {
		return importProposal{}, fmt.Errorf("config import %s: reading: %w", row.ID, err)
	}
	propose := intent.ProposeImport
	if form == server.IntentFormSettings {
		propose = intent.ProposeSettingsImport
	}
	view, parts, err := propose(row.ID, row.ClusterID, store.Time(row.ReadAt.Int64), reading)
	if err != nil {
		return importProposal{}, fmt.Errorf("config import %s: %w", row.ID, err)
	}
	return importProposal{view: view, parts: parts, readAt: row.ReadAt.Int64}, nil
}

// importForm is the form an import is proposed or saved in: whole when
// none is asked; ok is false for the patches form, which an import does
// not propose.
func importForm(f *server.IntentForm) (server.IntentForm, bool) {
	switch {
	case f == nil || *f == server.IntentFormWhole:
		return server.IntentFormWhole, true
	case *f == server.IntentFormSettings:
		return server.IntentFormSettings, true
	}
	return "", false
}

// notThisForm is the conflict of a form an import does not propose.
func notThisForm() server.ConfigImportProblem {
	return configImportProblem("an import proposes the whole form or the settings form: ask for form whole or settings", server.ConfigImportConflictNotThisForm)
}

// GetConfigImportProposal reads the intent an import proposes.
func (s *Server) GetConfigImportProposal(ctx context.Context, req server.GetConfigImportProposalRequestObject) (server.GetConfigImportProposalResponseObject, error) {
	form, ok := importForm(req.Params.Form)
	if !ok {
		return server.GetConfigImportProposal409ApplicationProblemPlusJSONResponse(notThisForm()), nil
	}
	var (
		row      store.ConfigImport
		found    bool
		conflict *server.ConfigImportProblem
		version  *int64
	)
	err := s.store.Read(ctx, func(q store.Queries) error {
		var err error
		row, found, conflict, err = s.readyImport(ctx, q, req.ClusterId, req.Id)
		if err != nil || !found || conflict != nil {
			return err
		}
		cur, has, err := getIntent(ctx, q, req.ClusterId)
		if has {
			version = ptr(cur.Version)
		}
		return err
	})
	switch {
	case err != nil:
		return nil, err
	case !found:
		return server.GetConfigImportProposal404ApplicationProblemPlusJSONResponse(problem(404, "no such config import")), nil
	case conflict != nil:
		return server.GetConfigImportProposal409ApplicationProblemPlusJSONResponse(*conflict), nil
	}
	p, err := proposeFrom(row, form)
	if err != nil {
		return nil, err
	}
	p.view.ReplacesVersion = version
	return server.GetConfigImportProposal200JSONResponse(p.view), nil
}

// SaveConfigImport saves an import's proposal whole as the cluster's
// intent in the whole form: one version with its text and every layer, the
// intent's earlier layers deleted.
func (s *Server) SaveConfigImport(ctx context.Context, req server.SaveConfigImportRequestObject) (resp server.SaveConfigImportResponseObject, err error) {
	body := *req.Body
	form, ok := importForm(body.Form)
	if !ok {
		return server.SaveConfigImport409ApplicationProblemPlusJSONResponse(notThisForm()), nil
	}
	scope := idemScope(ctx, "saveConfigImport/"+req.ClusterId+"/"+req.Id)
	// The proposal is computed before the write transaction (it parses
	// every machine's configuration), and the write takes it only while
	// the import is the one it was computed from.
	var (
		row      store.ConfigImport
		found    bool
		conflict *server.ConfigImportProblem
	)
	if err := s.store.Read(ctx, func(q store.Queries) error {
		var err error
		row, found, conflict, err = s.readyImport(ctx, q, req.ClusterId, req.Id)
		return err
	}); err != nil {
		return nil, err
	}
	var prop importProposal
	if found && conflict == nil {
		if prop, err = proposeFrom(row, form); err != nil {
			return nil, err
		}
	}
	err = s.write(ctx, func(q store.Queries, ev *events.Batch) error {
		if found, err := clusterExists(ctx, q, req.ClusterId); err != nil || !found {
			resp = server.SaveConfigImport404ApplicationProblemPlusJSONResponse(problem(404, "no such cluster"))
			return err
		}
		// Only its description writes a described cluster's intent.
		if d, err := described(ctx, q, req.ClusterId); err != nil || d {
			if d {
				resp = server.SaveConfigImport409ApplicationProblemPlusJSONResponse(describedConfigImportProblem())
			}
			return err
		}
		prev, reqHash, mismatch, err := s.replay(ctx, q, scope, req.Params.IdempotencyKey, body)
		if err != nil {
			return err
		}
		if mismatch {
			resp = server.SaveConfigImport422ApplicationProblemPlusJSONResponse(intentProblem(422, idempotencyMismatch))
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
			resp = server.SaveConfigImport201JSONResponse{Body: first, Headers: server.SaveConfigImport201ResponseHeaders{Location: intentLocation(req.ClusterId)}}
			return nil
		}
		now, found2, conflict2, err := s.readyImport(ctx, q, req.ClusterId, req.Id)
		if err != nil {
			return err
		}
		switch {
		case !found2:
			resp = server.SaveConfigImport404ApplicationProblemPlusJSONResponse(problem(404, "no such config import"))
			return nil
		case conflict2 != nil:
			resp = server.SaveConfigImport409ApplicationProblemPlusJSONResponse(*conflict2)
			return nil
		case !found || conflict != nil || now.ReadAt != row.ReadAt:
			// The import changed between the two reads: what was computed
			// is not what is there.
			resp = server.SaveConfigImport409ApplicationProblemPlusJSONResponse(configImportProblem("the import changed while it was being saved: save again", server.ConfigImportConflictNotReady))
			return nil
		case prop.view.Settings != nil && prop.view.Settings.State != server.ConfigImportSettingsReady:
			resp = server.SaveConfigImport409ApplicationProblemPlusJSONResponse(configImportProblem("the read gives no settings to propose: the proposal's settings says why", server.ConfigImportConflictSettingsNotReady))
			return nil
		case len(prop.view.RefusedParts) > 0:
			resp = server.SaveConfigImport409ApplicationProblemPlusJSONResponse(configImportProblem("the proposal holds parts this hub refuses; refusedParts of the proposal lists them", server.ConfigImportConflictRefusedParts))
			return nil
		}
		cur, has, err := getIntent(ctx, q, req.ClusterId)
		if err != nil {
			return err
		}
		if has != (body.IntentVersion != nil) || (has && *body.IntentVersion != cur.Version) {
			resp = server.SaveConfigImport409ApplicationProblemPlusJSONResponse(configImportProblem("intentVersion does not name the cluster's current intent", server.ConfigImportConflictIntentChanged))
			return nil
		}
		var replaced *store.ClusterIntent
		if has {
			replaced = &cur
		}
		var next store.ClusterIntent
		// The version covers the machines the import read, and no other:
		// an apply reaches no machine whose configuration nobody saw.
		covers, err := json.Marshal(slices.Sorted(slices.Values(prop.view.MachineIds)))
		if err != nil {
			return err
		}
		coversJSON := sql.NullString{String: string(covers), Valid: true}
		if form == server.IntentFormSettings {
			next, err = s.saveParts(ctx, q, ev, req.ClusterId, prop.parts, string(form), string(*prop.view.Contract), coversJSON, replaced)
		} else {
			next, err = s.saveParts(ctx, q, ev, req.ClusterId, prop.parts, string(server.IntentFormWhole), "", coversJSON, replaced)
		}
		if err != nil {
			return err
		}
		// What was read is what the machines hold, unless an apply was at
		// work since the read began: a revert may go back to this version.
		wrote, err := appliedSince(ctx, q, req.ClusterId, now.CreatedAt)
		if err != nil {
			return err
		}
		if !wrote {
			if _, err := q.MarkIntentVersionHeld(ctx, req.ClusterId, next.Version); err != nil {
				return err
			}
		}
		action := server.Created
		if has {
			action = server.Updated
		}
		ev.Publish(server.ResourceKindClusterIntent, next.ID, action, req.ClusterId)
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
		resp = server.SaveConfigImport201JSONResponse{Body: view, Headers: server.SaveConfigImport201ResponseHeaders{Location: intentLocation(req.ClusterId)}}
		return s.remember(ctx, q, scope, req.Params.IdempotencyKey, reqHash, kept, next.ID)
	})
	if e, ok := intentTooLarge(err); ok {
		// An import read by an earlier hub, before its proposal was held
		// to the agent's read.
		p := configImportProblem(e.detail(), server.ConfigImportConflictTooLarge)
		p.Type = ptr(intentTooLargeType)
		return server.SaveConfigImport409ApplicationProblemPlusJSONResponse(p), nil
	}
	return resp, err
}

// saveParts replaces the cluster's intent with the parts of a proposal,
// in a form, with its contract and the machines it covers: every earlier
// layer goes, each part that has a target is a layer, and the text is the
// next version.
func (s *Server) saveParts(ctx context.Context, q store.Queries, ev *events.Batch, clusterID string, parts []wholeimport.Part, form, contract string, covers sql.NullString, prev *store.ClusterIntent) (store.ClusterIntent, error) {
	cur, err := q.ListIntentLayers(ctx, clusterID)
	if err != nil {
		return store.ClusterIntent{}, err
	}
	for _, l := range cur {
		if _, err := q.DeleteIntentLayer(ctx, clusterID, l.ID); err != nil {
			return store.ClusterIntent{}, err
		}
		ev.Publish(server.ResourceKindIntentLayer, l.ID, server.Deleted, clusterID)
	}
	kind, id := savedBy(ctx)
	text := ""
	for _, p := range parts {
		target, err := intent.PartTarget(p.Target)
		if err != nil {
			return store.ClusterIntent{}, err
		}
		if target == nil {
			text = p.Text
			continue
		}
		read, bad := intent.ReadTarget(*target)
		if bad != "" {
			return store.ClusterIntent{}, fmt.Errorf("a proposal part's target: %s", bad)
		}
		l := store.IntentLayer{ID: newID(layerPrefix), ClusterID: clusterID, Target: read.JSON, Patches: p.Text,
			SavedByKind: kind, SavedByID: id, SavedAt: store.Micros(s.now()), Etag: newETag()}
		if err := q.PutIntentLayer(ctx, l); err != nil {
			return store.ClusterIntent{}, err
		}
		ev.Publish(server.ResourceKindIntentLayer, l.ID, server.Created, clusterID)
	}
	return s.saveIntentContract(ctx, q, clusterID, text, "", form, prev, imported(covers), contract)
}

// replayText puts back into a replayed answer the text its idempotency
// record leaves out, read from the version the answer saved. A version no
// longer kept (newer versions pushed it out), or a text this hub now
// refuses, is answered without the text; the answer is otherwise the one
// first given.
func replayText(ctx context.Context, q store.Queries, clusterID string, v *server.ClusterIntent) error {
	v.Patches = nil
	row, err := q.GetIntentVersion(ctx, clusterID, v.Version)
	if errors.Is(err, store.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if row.Patches != "" && checkTextAs(server.IntentForm(row.Form), row.Patches) == nil {
		v.Patches = ptr(row.Patches)
	}
	return nil
}
