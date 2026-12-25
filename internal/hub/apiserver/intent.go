package apiserver

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/auth"
	"github.com/minosfleet/minosd/internal/hub/events"
	core "github.com/minosfleet/minosd/internal/intent"
	intent "github.com/minosfleet/minosd/internal/intent/intentview"
	"github.com/minosfleet/minosd/internal/store"
	"github.com/minosfleet/minosd/internal/talosbase"
)

// A cluster's intent and the agent's reports against it. The text is held
// to package intent before it is kept: a text with key material or a field
// Talos redacts never reaches the store. A refused text is answered with
// lines, paths and reasons only, and nothing of it is logged: the audit
// entry of the call names the operation, the cluster and the status.
//
// The agent reports against an intent over its link (IntentReport):
// a machine without a report, or of a cluster without an intent, is "not
// compared"; a report against an earlier version is "outdated". Paths count
// the machines whose report is current, and every other machine as not
// compared.

const intentPrefix = "in"

func intentProblem(status int, detail string) server.IntentProblem {
	p := problem(status, detail)
	return server.IntentProblem{Type: p.Type, Title: p.Title, Status: p.Status, Detail: p.Detail}
}

func intentLocation(clusterID string) string { return apiPrefix + "/clusters/" + clusterID + "/intent" }

func intentView(r store.ClusterIntent) server.ClusterIntent {
	v := server.ClusterIntent{
		Id:        r.ID,
		ClusterId: r.ClusterID,
		Version:   r.Version,
		SavedBy:   server.Actor{Kind: server.ActorKind(r.SavedByKind), Id: store.StringPtr(r.SavedByID)},
		SavedAt:   store.Time(r.SavedAt),
		CreatedAt: store.Time(r.CreatedAt),
		Etag:      r.Etag,
		OldForm:   oldFormView(r.Form),
	}
	// An intent that holds only targeted layers has no text of its own.
	if r.Patches != "" {
		v.Patches, v.Digest = ptr(r.Patches), ptr(r.Digest)
	}
	v.Removals = removalViews(r.Removals)
	if v.OldForm == nil {
		if r.Contract != "" {
			v.Contract = ptr(server.TalosLine(r.Contract))
		}
		ids := coveredMachines(r.MachineIds)
		v.MachineIds = &ids
	}
	return v
}

// intentViewIn is intentView with the machines a version saved from a
// description covers read now (coveredOf): its members' matches.
func intentViewIn(ctx context.Context, q store.Queries, r store.ClusterIntent) (server.ClusterIntent, error) {
	v := intentView(r)
	if v.MachineIds != nil && r.CoversBy == store.CoversMatch {
		ids, err := coveredOf(ctx, q, r)
		if err != nil {
			return v, err
		}
		v.MachineIds = &ids
	}
	return v, nil
}

// coveredMachines are the machines an intent covers, as stored: none when the list is missing or unreadable (an apply then
// reaches no machine until the cluster is imported again).
func coveredMachines(stored sql.NullString) []string {
	ids := []string{}
	if stored.Valid {
		if err := json.Unmarshal([]byte(stored.String), &ids); err != nil {
			return []string{}
		}
	}
	return ids
}

// oldFormView is a stored form as the API reads it: true for one of an
// earlier release, else absent.
func oldFormView(form string) *bool {
	if intent.OldFormOf(form) == "" {
		return nil
	}
	return ptr(true)
}

// isOld says whether an intent is of an old form: it is shown and deleted,
// or replaced whole by an import or a description, and nothing else.
func isOld(in *store.ClusterIntent) bool { return in != nil && intent.OldFormOf(in.Form) != "" }

// oldIntentType names the problem of a change of an intent of an old form.
const oldIntentType = "https://minosd.io/problems/old-intent"

// oldIntentProblem is the answer to it.
func oldIntentProblem() server.Problem {
	p := problem(409, intent.OldIntentDetail)
	p.Type = ptr(oldIntentType)
	return p
}

// removalViews are stored removals as the API reads them; removals the hub
// cannot read are not shown (the set they are in is given to no agent).
func removalViews(js string) *[]server.IntentRemoval {
	rs, err := core.ParseRemovals(js)
	if err != nil {
		return nil
	}
	return intent.RemovalViews(rs)
}

// textOf is the text a create or a replace sends: empty for none.
func textOf(patches *string) string {
	if patches == nil {
		return ""
	}
	return *patches
}

// checkSettings judges a text, the intent's own or a layer's, as the agent
// judges it before it builds anything (core.CheckSettings); no text is not
// refused.
func checkSettings(text string) []server.IntentRefusedPart {
	return intent.CheckSettingsText(text)
}

// textDigest is the digest kept with a text: empty for none.
func textDigest(text string) string {
	if text == "" {
		return ""
	}
	return intent.Digest(text)
}

// savedBy names the caller as who saved something.
func savedBy(ctx context.Context) (kind string, id sql.NullString) {
	kind = string(server.ActorKindAnonymous)
	if p := auth.From(ctx); p != nil {
		kind, id = p.Kind, store.NullString(ptr(p.ActorID()))
	}
	return kind, id
}

// getIntent reads a cluster's intent; found is false when there is none.
func getIntent(ctx context.Context, q store.Queries, clusterID string) (row store.ClusterIntent, found bool, err error) {
	row, err = q.GetClusterIntent(ctx, clusterID)
	if errors.Is(err, store.ErrNotFound) {
		return row, false, nil
	}
	return row, err == nil, err
}

// saveIntent writes the next version of a cluster's intent from an accepted
// text (empty for none), saved by the caller, with the cluster's layers as
// they are now: over the contract of prev, the intent it replaces, and
// covering the machines it covered, by the same mark and members. Only an
// import or a description gives others (saveIntentOver).
func (s *Server) saveIntent(ctx context.Context, q store.Queries, clusterID, text string, prev *store.ClusterIntent) (store.ClusterIntent, error) {
	if prev == nil || isOld(prev) {
		return store.ClusterIntent{}, errors.New("apiserver: a version with no contract to keep")
	}
	return s.saveIntentOver(ctx, q, clusterID, text, prev, coveringOf(prev), prev.Contract)
}

// covering is what a version covers: by CoversImport, the machines ids
// lists (a JSON list; NULL for none); by CoversMatch, those its members
// (stored JSON) are matched to.
type covering struct {
	ids     sql.NullString
	by      string
	members string
}

// imported is the covering an import saves: the machines it read.
func imported(ids sql.NullString) covering { return covering{ids: ids, by: store.CoversImport} }

// coveringOf is what an intent covers, for a version that keeps it.
func coveringOf(in *store.ClusterIntent) covering {
	return covering{ids: in.MachineIds, by: in.CoversBy, members: in.Members}
}

// unknownContract refuses a contract this hub makes no base for.
const unknownContract = "this minosd has no defaults for the Talos version in contract"

// validContract says whether a contract names one agents make a base for
// (talosbase.Contracts).
func validContract(name string) bool { return talosbase.ContractNamed(name) != nil }

// saveIntentOver is saveIntent with the contract and what the version
// covers given. Every version is written here, in the one form there is.
func (s *Server) saveIntentOver(ctx context.Context, q store.Queries, clusterID, text string, prev *store.ClusterIntent, covers covering, contract string) (store.ClusterIntent, error) {
	if !validContract(contract) {
		return store.ClusterIntent{}, fmt.Errorf("apiserver: a version with contract %q", contract)
	}
	// Members cover by match.
	if covers.members != "" && covers.members != "[]" && covers.by != store.CoversMatch {
		return store.ClusterIntent{}, fmt.Errorf("apiserver: members in a version covering by %q", covers.by)
	}
	version, err := q.NextClusterIntentVersion(ctx, clusterID)
	if err != nil {
		return store.ClusterIntent{}, err
	}
	now := store.Micros(s.now())
	row := store.ClusterIntent{
		ClusterID:  clusterID,
		ID:         newID(intentPrefix),
		Patches:    text,
		Version:    version,
		Digest:     textDigest(text),
		SavedAt:    now,
		CreatedAt:  now,
		Etag:       newETag(),
		Form:       intent.FormSettings,
		MachineIds: covers.ids, CoversBy: covers.by, Members: covers.members,
		Contract: contract,
	}
	row.SavedByKind, row.SavedByID = savedBy(ctx)
	if prev != nil {
		row.ID, row.CreatedAt = prev.ID, prev.CreatedAt
	}
	if err := q.PutClusterIntent(ctx, row); err != nil {
		return store.ClusterIntent{}, err
	}
	// Every write of the intent, its layers' included, ends here: none
	// keeps an intent its agent could not read. The row is given with the
	// error, for a write that only makes the intent smaller.
	return row, answerFits(ctx, q, clusterID)
}

// CreateClusterIntent declares a cluster's intent.
func (s *Server) CreateClusterIntent(ctx context.Context, req server.CreateClusterIntentRequestObject) (resp server.CreateClusterIntentResponseObject, err error) {
	body := *req.Body
	scope := idemScope(ctx, "createClusterIntent/"+req.ClusterId)
	// The text is read before the transaction: the check takes tens of
	// milliseconds, and the store has one writer. Its answer is given where
	// it was, after the cluster, the replay and the conflict.
	text := textOf(body.Patches)
	refused := checkSettings(text)
	err = s.write(ctx, func(q store.Queries, ev *events.Batch) error {
		if found, err := clusterExists(ctx, q, req.ClusterId); err != nil || !found {
			resp = server.CreateClusterIntent404ApplicationProblemPlusJSONResponse(problem(404, "no such cluster"))
			return err
		}
		// Only its description writes a described cluster's intent.
		if d, err := described(ctx, q, req.ClusterId); err != nil || d {
			if d {
				resp = server.CreateClusterIntent409ApplicationProblemPlusJSONResponse(describedProblem())
			}
			return err
		}
		prev, reqHash, mismatch, err := s.replay(ctx, q, scope, req.Params.IdempotencyKey, body)
		if err != nil {
			return err
		}
		if mismatch {
			resp = server.CreateClusterIntent422ApplicationProblemPlusJSONResponse(intentProblem(422, idempotencyMismatch))
			return nil
		}
		if prev != nil {
			// The record keeps no text: the request that replays it carries
			// the same one (its hash matched). A text this hub refuses now
			// is not echoed as kept.
			if refused != nil {
				resp = server.CreateClusterIntent422ApplicationProblemPlusJSONResponse(intent.Refused(refused))
				return nil
			}
			var first server.ClusterIntent
			if err := json.Unmarshal([]byte(prev.Response), &first); err != nil {
				return err
			}
			first.Patches, first.Refused = body.Patches, nil
			// The record keeps no name: it is read now, as on every read.
			if err := nameActors(ctx, q, &first.SavedBy); err != nil {
				return err
			}
			resp = server.CreateClusterIntent201JSONResponse{Body: first, Headers: server.CreateClusterIntent201ResponseHeaders{ETag: quoteETag(first.Etag), Location: intentLocation(first.ClusterId)}}
			return nil
		}
		if _, found, err := getIntent(ctx, q, req.ClusterId); err != nil {
			return err
		} else if found {
			resp = server.CreateClusterIntent409ApplicationProblemPlusJSONResponse(problem(409, "the cluster already has a configuration; read it and replace it with its etag"))
			return nil
		}
		if body.Contract == nil {
			resp = server.CreateClusterIntent422ApplicationProblemPlusJSONResponse(intentProblem(422, intent.StartNeedsContract))
			return nil
		}
		if refused != nil {
			resp = server.CreateClusterIntent422ApplicationProblemPlusJSONResponse(intent.Refused(refused))
			return nil
		}
		if !validContract(*body.Contract) {
			resp = server.CreateClusterIntent422ApplicationProblemPlusJSONResponse(intentProblem(422, unknownContract))
			return nil
		}
		// It covers no machine: what the text does not say is Talos's
		// default, and nobody has read what the machines hold.
		row, err := s.saveIntentOver(ctx, q, req.ClusterId, text, nil, imported(store.NullString(ptr("[]"))), *body.Contract)
		if err != nil {
			return err
		}
		view, err := intentViewIn(ctx, q, row)
		if err != nil {
			return err
		}
		// The idempotency record keeps the answer without the text and
		// without names: a replay takes the text from its own request and
		// reads the names again.
		kept := view
		kept.Patches = nil
		if err := nameActors(ctx, q, &view.SavedBy); err != nil {
			return err
		}
		ev.Publish(server.ResourceKindClusterIntent, row.ID, server.Created, req.ClusterId)
		resp = server.CreateClusterIntent201JSONResponse{Body: view, Headers: server.CreateClusterIntent201ResponseHeaders{ETag: quoteETag(view.Etag), Location: intentLocation(req.ClusterId)}}
		return s.remember(ctx, q, scope, req.Params.IdempotencyKey, reqHash, kept, row.ID)
	})
	if e, ok := intentTooLarge(err); ok {
		return server.CreateClusterIntent409ApplicationProblemPlusJSONResponse(e.problem()), nil
	}
	return resp, err
}

// GetClusterIntent reads a cluster's intent. A stored text this hub
// refuses is not served: the read carries its refused parts instead,
// judged after the transaction.
func (s *Server) GetClusterIntent(ctx context.Context, req server.GetClusterIntentRequestObject) (resp server.GetClusterIntentResponseObject, err error) {
	var view *server.ClusterIntent
	form := intent.FormSettings
	err = s.store.Read(ctx, func(q store.Queries) error {
		if found, err := clusterExists(ctx, q, req.ClusterId); err != nil || !found {
			resp = server.GetClusterIntent404ApplicationProblemPlusJSONResponse(problem(404, "no such cluster"))
			return err
		}
		row, found, err := getIntent(ctx, q, req.ClusterId)
		if err != nil {
			return err
		}
		if !found {
			resp = server.GetClusterIntent404ApplicationProblemPlusJSONResponse(problem(404, "the cluster has no configuration"))
			return nil
		}
		v, err := intentViewIn(ctx, q, row)
		if err != nil {
			return err
		}
		view, form = &v, row.Form
		if d, found, err := getDescription(ctx, q, req.ClusterId); err != nil {
			return err
		} else if found {
			v.DescriptionVersion = &d.Version
		}
		if readsText(ctx, req.ClusterId) {
			if set, found, err := readIntentSet(ctx, q, req.ClusterId); err != nil {
				return err
			} else if found && set.served() {
				w, err := setWarnings(ctx, q, set, s.now())
				if err != nil {
					return err
				}
				if w != nil {
					v.ApplyWarnings = &w
				}
			}
		}
		return nameActors(ctx, q, &v.SavedBy)
	})
	if err != nil || view == nil {
		return resp, err
	}
	if refused := intent.StoredRefusal(form, textOf(view.Patches), false); refused != nil {
		// The digest goes with the text: an unkeyed hash of it would let
		// a reader confirm a guessed value. The etag is random.
		view.Patches, view.Digest, view.Refused = nil, nil, &refused
	}
	if !readsText(ctx, req.ClusterId) {
		withoutText(view)
	}
	return server.GetClusterIntent200JSONResponse{Body: *view, Headers: server.GetClusterIntent200ResponseHeaders{ETag: quoteETag(view.Etag)}}, nil
}

// ReplaceClusterIntent replaces the text, or the contract. The same text
// over the same contract keeps the version and answers 200 whatever
// If-Match says (RFC 9110, section 13.1.1).
func (s *Server) ReplaceClusterIntent(ctx context.Context, req server.ReplaceClusterIntentRequestObject) (resp server.ReplaceClusterIntentResponseObject, err error) {
	text := textOf(req.Body.Patches)
	// Read before the transaction, as on create; and the stored text too,
	// so that the transaction knows whether the reports kept against it
	// stand (a report against a text this hub refuses goes with it).
	refused := checkSettings(text)
	var (
		stored   store.ClusterIntent
		layers   []store.IntentLayer
		machines []server.Machine
	)
	if err := s.store.Read(ctx, func(q store.Queries) (err error) {
		if stored, _, err = getIntent(ctx, q, req.ClusterId); err != nil || req.Body.Contract == nil {
			return err
		}
		if layers, err = q.ListIntentLayers(ctx, req.ClusterId); err != nil {
			return err
		}
		machines, err = clusterMachines(ctx, q, req.ClusterId)
		return err
	}); err != nil {
		return nil, err
	}
	storedServed := checkSettings(stored.Patches) == nil
	kept := make([]intent.SetLayer, len(layers))
	for i, l := range layers {
		kept[i] = intent.SetLayer{ID: l.ID, Target: l.Target, Patches: l.Patches}
	}
	// Another contract is another base under every part: each is tried over
	// it, as a description's push tries its layers.
	var unfit string
	if c := req.Body.Contract; c != nil && *c != stored.Contract && refused == nil {
		if !validContract(*c) {
			unfit = unknownContract
		} else if unfit, err = intent.OverContract(ctx, *c, text, kept, machines); err != nil {
			return nil, err
		}
	}
	err = s.write(ctx, func(q store.Queries, ev *events.Batch) error {
		if found, err := clusterExists(ctx, q, req.ClusterId); err != nil || !found {
			resp = server.ReplaceClusterIntent404ApplicationProblemPlusJSONResponse(problem(404, "no such cluster"))
			return err
		}
		// Only its description writes a described cluster's intent.
		if d, err := described(ctx, q, req.ClusterId); err != nil || d {
			if d {
				resp = server.ReplaceClusterIntent409ApplicationProblemPlusJSONResponse(describedProblem())
			}
			return err
		}
		row, found, err := getIntent(ctx, q, req.ClusterId)
		if err != nil {
			return err
		}
		if !found {
			resp = server.ReplaceClusterIntent404ApplicationProblemPlusJSONResponse(problem(404, "the cluster has no configuration"))
			return nil
		}
		if isOld(&row) {
			resp = server.ReplaceClusterIntent409ApplicationProblemPlusJSONResponse(oldIntentProblem())
			return nil
		}
		contract := row.Contract
		if req.Body.Contract != nil {
			contract = *req.Body.Contract
		}
		if row.Patches != text || row.Contract != contract {
			if !matchesIfMatch(req.Params.IfMatch, row.Etag) {
				resp = server.ReplaceClusterIntent412ApplicationProblemPlusJSONResponse(problem(412, "the configuration changed since it was read; read it again (If-Match)"))
				return nil
			}
			if refused != nil {
				resp = server.ReplaceClusterIntent422ApplicationProblemPlusJSONResponse(intent.Refused(refused))
				return nil
			}
			if unfit != "" {
				resp = server.ReplaceClusterIntent422ApplicationProblemPlusJSONResponse(intentProblem(422, unfit))
				return nil
			}
			if row.Contract != contract && row.Etag != stored.Etag {
				// Its layers are not the ones tried over the contract.
				resp = server.ReplaceClusterIntent412ApplicationProblemPlusJSONResponse(problem(412, "the configuration changed meanwhile; reload and try again"))
				return nil
			}
			// The text replaced is one this hub refuses, or one it did
			// not judge (saved since the read above): its reports go, so
			// that none of their states comes back as outdated.
			if row.Patches != stored.Patches || !storedServed {
				if _, err := q.DeleteIntentReports(ctx, req.ClusterId); err != nil {
					return err
				}
			}
			if row, err = s.saveIntentOver(ctx, q, req.ClusterId, text, &row, coveringOf(&row), contract); err != nil {
				return err
			}
			ev.Publish(server.ResourceKindClusterIntent, row.ID, server.Updated, req.ClusterId)
		} else if refused != nil {
			// The same text, which this hub refuses: not kept as it is.
			resp = server.ReplaceClusterIntent422ApplicationProblemPlusJSONResponse(intent.Refused(refused))
			return nil
		}
		view, err := intentViewIn(ctx, q, row)
		if err != nil {
			return err
		}
		if err := nameActors(ctx, q, &view.SavedBy); err != nil {
			return err
		}
		resp = server.ReplaceClusterIntent200JSONResponse{Body: view, Headers: server.ReplaceClusterIntent200ResponseHeaders{ETag: quoteETag(row.Etag)}}
		return nil
	})
	if e, ok := intentTooLarge(err); ok {
		return server.ReplaceClusterIntent409ApplicationProblemPlusJSONResponse(e.problem()), nil
	}
	return resp, err
}

// DeleteClusterIntent deletes a cluster's intent; its version numbers stay
// given.
func (s *Server) DeleteClusterIntent(ctx context.Context, req server.DeleteClusterIntentRequestObject) (resp server.DeleteClusterIntentResponseObject, err error) {
	err = s.write(ctx, func(q store.Queries, ev *events.Batch) error {
		if found, err := clusterExists(ctx, q, req.ClusterId); err != nil || !found {
			resp = server.DeleteClusterIntent404ApplicationProblemPlusJSONResponse(problem(404, "no such cluster"))
			return err
		}
		// Only its description writes a described cluster's intent.
		if d, err := described(ctx, q, req.ClusterId); err != nil || d {
			if d {
				resp = server.DeleteClusterIntent409ApplicationProblemPlusJSONResponse(describedProblem())
			}
			return err
		}
		row, found, err := getIntent(ctx, q, req.ClusterId)
		if err != nil {
			return err
		}
		if !found {
			resp = server.DeleteClusterIntent404ApplicationProblemPlusJSONResponse(problem(404, "the cluster has no configuration"))
			return nil
		}
		// A delete that names what its caller read deletes only that: a
		// version saved since stays, with everything it holds.
		if req.Params.IfMatch != nil && !matchesIfMatch(*req.Params.IfMatch, row.Etag) {
			resp = server.DeleteClusterIntent412ApplicationProblemPlusJSONResponse(problem(412, "the configuration changed since it was read; read it again (If-Match)"))
			return nil
		}
		layers, err := q.ListIntentLayers(ctx, req.ClusterId)
		if err != nil {
			return err
		}
		// The layers go with the intent.
		if _, err := q.DeleteClusterIntent(ctx, req.ClusterId); err != nil {
			return err
		}
		for _, l := range layers {
			ev.Publish(server.ResourceKindIntentLayer, l.ID, server.Deleted, req.ClusterId)
		}
		// The reports go with the intent.
		if _, err := q.DeleteIntentReports(ctx, req.ClusterId); err != nil {
			return err
		}
		ev.Publish(server.ResourceKindClusterIntent, row.ID, server.Deleted, req.ClusterId)
		resp = server.DeleteClusterIntent204Response{}
		return nil
	})
	return resp, err
}

// clusterMachines reads the machines of a cluster as the API shows them.
func clusterMachines(ctx context.Context, q store.Queries, clusterID string) ([]server.Machine, error) {
	rows, err := q.ListClusterMachines(ctx, clusterID)
	if err != nil {
		return nil, err
	}
	out := make([]server.Machine, 0, len(rows))
	for _, row := range rows {
		var m server.Machine
		if err := json.Unmarshal([]byte(row.Doc), &m); err != nil {
			return nil, fmt.Errorf("machine %s: %w", row.ID, err)
		}
		out = append(out, m)
	}
	return out, nil
}

// ListIntentPaths lists the paths of a cluster's intent with their counts.
func (s *Server) ListIntentPaths(ctx context.Context, req server.ListIntentPathsRequestObject) (server.ListIntentPathsResponseObject, error) {
	p := req.Params
	if p.Sort == nil {
		p.Sort = ptr(server.Position)
	}
	var (
		items    []server.IntentPathSummary
		set      intentSet
		has      bool
		reports  []server.IntentReport
		machines []server.Machine
	)
	found := false
	err := s.store.Read(ctx, func(q store.Queries) (err error) {
		if found, err = clusterExists(ctx, q, req.ClusterId); err != nil || !found {
			return err
		}
		set, has, err = readIntentSet(ctx, q, req.ClusterId)
		if err != nil || !has {
			return err
		}
		if machines, err = clusterMachines(ctx, q, req.ClusterId); err != nil {
			return err
		}
		cur, kept, err := clusterReports(ctx, q, req.ClusterId)
		if err != nil {
			return err
		}
		reports = make([]server.IntentReport, 0, len(machines))
		for _, m := range machines {
			reports = append(reports, intent.ReportOf(m, cur, kept[m.Id]))
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if !found {
		return server.ListIntentPaths404ApplicationProblemPlusJSONResponse(problem(404, "no such cluster")), nil
	}
	if has && !set.none() {
		// The stored texts are judged on every read, after the transaction:
		// a hub with a newer machinery may refuse what an older one kept,
		// and then lists the refused parts. The verdict of a text this
		// process has read is kept, so a read does not check it again.
		// The reports were taken against the set judged in the
		// transaction; a refused part leaves every machine not compared.
		judged := set.current()
		judged.Judge()
		if judged.Refused {
			for i := range reports {
				reports[i].Comparison = server.None
			}
		}
		sums := set.pathSummaries(reports, machines)
		for _, sum := range sums {
			if intent.KeepPath(sum, p) {
				items = append(items, sum)
			}
		}
	}
	key, desc := intent.PathSortKey(*p.Sort)
	page, next, err := paginate(items, intent.PathID, sortSpec[server.IntentPathSummary]{key: key, desc: desc}, signature(p, req.ClusterId), p.Cursor, p.PageSize)
	if err != nil {
		return server.ListIntentPaths400ApplicationProblemPlusJSONResponse(problem(400, err.Error())), nil
	}
	return server.ListIntentPaths200JSONResponse{Items: nonNil(page), NextCursor: next}, nil
}

// ListIntentReports lists every machine of a cluster with its report.
func (s *Server) ListIntentReports(ctx context.Context, req server.ListIntentReportsRequestObject) (server.ListIntentReportsResponseObject, error) {
	p := req.Params
	if p.Sort == nil {
		p.Sort = ptr(server.IntentReportHostname)
	}
	var (
		items    []server.IntentReport
		machines []server.Machine
		cur      *intent.Current
		kept     map[string]*server.IntentReport
	)
	found := false
	err := s.store.Read(ctx, func(q store.Queries) (err error) {
		if found, err = clusterExists(ctx, q, req.ClusterId); err != nil || !found {
			return err
		}
		if machines, err = clusterMachines(ctx, q, req.ClusterId); err != nil {
			return err
		}
		cur, kept, err = clusterReports(ctx, q, req.ClusterId)
		return err
	})
	if err != nil {
		return nil, err
	}
	if !found {
		return server.ListIntentReports404ApplicationProblemPlusJSONResponse(problem(404, "no such cluster")), nil
	}
	judge(cur)
	for _, m := range machines {
		if r := intent.ReportOf(m, cur, kept[m.Id]); intent.KeepReport(r, p) {
			items = append(items, r)
		}
	}
	key, desc := intent.ReportSortKey(*p.Sort)
	page, next, err := paginate(items, func(r server.IntentReport) string { return r.MachineId }, sortSpec[server.IntentReport]{key: key, desc: desc}, signature(p, req.ClusterId), p.Cursor, p.PageSize)
	if err != nil {
		return server.ListIntentReports400ApplicationProblemPlusJSONResponse(problem(400, err.Error())), nil
	}
	if !readsText(ctx, req.ClusterId) {
		for i := range page {
			page[i].IntentDigest = nil
		}
	}
	return server.ListIntentReports200JSONResponse{Items: nonNil(page), NextCursor: next}, nil
}

// GetMachineIntentReport reads one machine's report; a machine of a cluster
// the caller may not read is not there for them.
func (s *Server) GetMachineIntentReport(ctx context.Context, req server.GetMachineIntentReportRequestObject) (resp server.GetMachineIntentReportResponseObject, err error) {
	var (
		m    server.Machine
		cur  *intent.Current
		kept map[string]*server.IntentReport
	)
	err = s.store.Read(ctx, func(q store.Queries) error {
		row, err := q.GetMachine(ctx, req.MachineId)
		if errors.Is(err, store.ErrNotFound) || (err == nil && !canSee(ctx, row.ClusterID)) {
			resp = server.GetMachineIntentReport404ApplicationProblemPlusJSONResponse(problem(404, "no such machine"))
			return nil
		}
		if err != nil {
			return err
		}
		if err := json.Unmarshal([]byte(row.Doc), &m); err != nil {
			return fmt.Errorf("machine %s: %w", row.ID, err)
		}
		cur, kept, err = clusterReports(ctx, q, row.ClusterID)
		return err
	})
	if err != nil || resp != nil {
		return resp, err
	}
	judge(cur)
	r := intent.ReportOf(m, cur, kept[m.Id])
	if !readsText(ctx, m.ClusterId) {
		r.IntentDigest = nil
	}
	return server.GetMachineIntentReport200JSONResponse(r), nil
}

// withIntentCounts sets observed.intent on each cluster that has a view:
// its machines counted by their worst path against the current intent, as
// the Intent tab counts them, so that a list of clusters says what the
// cluster's own page says. One cluster is read and counted at a time, each
// in a transaction of its own and judged outside it: a page of clusters
// holds the reports of one. A cluster whose intent or reports cannot be
// read is left without counts and logged: the read of the clusters never
// fails for one cluster's intent.
func (s *Server) withIntentCounts(ctx context.Context, clusters []server.Cluster) error {
	for i, c := range clusters {
		if c.Observed == nil {
			continue
		}
		var (
			cur      *intent.Current
			kept     map[string]*server.IntentReport
			machines []server.Machine
		)
		if err := s.store.Read(ctx, func(q store.Queries) (err error) {
			if cur, kept, err = clusterReports(ctx, q, c.Id); err != nil || cur == nil {
				return err
			}
			machines, err = clusterMachines(ctx, q, c.Id)
			return err
		}); err != nil {
			s.log.WarnContext(ctx, "the intent counts of a cluster could not be read", "cluster", c.Id, "error", err.Error())
			if ctx.Err() != nil {
				return nil
			}
			continue
		}
		if cur == nil {
			continue
		}
		judge(cur)
		reports := make([]server.IntentReport, 0, len(machines))
		for _, m := range machines {
			reports = append(reports, intent.ReportOf(m, cur, kept[m.Id]))
		}
		clusters[i].Observed.Intent = intent.NodeCounts(reports, cur, s.now())
	}
	return nil
}
