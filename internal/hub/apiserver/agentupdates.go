package apiserver

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/minosfleet/minosd/internal/agentimage"
	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/audit"
	"github.com/minosfleet/minosd/internal/hub/agentimages"
	"github.com/minosfleet/minosd/internal/hub/agentsig"
	"github.com/minosfleet/minosd/internal/hub/events"
	"github.com/minosfleet/minosd/internal/link/content"
	"github.com/minosfleet/minosd/internal/link/linkv1alpha1"
	"github.com/minosfleet/minosd/internal/store"
)

// Agent updates: the owner asks the agent of a cluster in the manage mode to
// change the image of its own container to the hub's manage image. The
// request carries no image: the hub records its own configured manage image
// (agent-manage-image) and the image the agent said it runs. The agent takes
// it over its link (UpdateLink), in the reply of a poll for apply requests,
// with the signature bundle of the image that the hub read from the
// registry (or from its operator's file), checks the signature itself
// against the Sigstore root built into it, changes that one field of its own
// Deployment on a right only the owner's manage switch grants, and says it
// did or why it refused. It is done when the Hello of a later session says
// the new image's digest: the process that took it says no image, or, once
// it serves again because the update came to nothing, its own old one.
//
// An update the agent stops speaking of is not left open: requested for
// AgentUpdateLost without being taken, it fails notTaken; sent and not back
// with the new image within AgentUpdateLost, it fails notBack. Reads show
// that at once; the writes of the API and of the link, and the hub's sweep,
// record it with an audit entry.

// AgentUpdateLost is how long an update may wait for the agent to take it,
// or to come back with the new image once it took it.
const AgentUpdateLost = 10 * time.Minute

const agentUpdatePrefix = "au"

// The action of the audit entries the hub writes itself.
const auditAgentUpdateEnd = "endAgentUpdate"

// agentRefusalWords are the words an agent may refuse an update with: its
// closed list (internal/agent/apply, UpdateRefusals).
var agentRefusalWords = map[string]bool{
	string(server.AgentUpdateReasonObserveMode):       true,
	string(server.AgentUpdateReasonImageNotPinned):    true,
	string(server.AgentUpdateReasonOtherRepository):   true,
	string(server.AgentUpdateReasonSameImage):         true,
	string(server.AgentUpdateReasonNotAttach):         true,
	string(server.AgentUpdateReasonUnreadable):        true,
	string(server.AgentUpdateReasonDeploymentChanged): true,
	string(server.AgentUpdateReasonNoRight):           true,
	string(server.AgentUpdateReasonEventNotWritten):   true,
	string(server.AgentUpdateReasonUnexpected):        true,
	string(server.AgentUpdateReasonOwnedElsewhere):    true,
	string(server.AgentUpdateReasonNotOnlyImage):      true,
	string(server.AgentUpdateReasonSignatureMissing):  true,
	string(server.AgentUpdateReasonSignatureInvalid):  true,
	string(server.AgentUpdateReasonSignerNotRelease):  true,
	string(server.AgentUpdateReasonOtherDigest):       true,
	string(server.AgentUpdateReasonNotSignature):      true,
	string(server.AgentUpdateReasonOtherAgentImage):   true,
	string(server.AgentUpdateReasonVersionNotSigned):  true,
	string(server.AgentUpdateReasonNotNewer):          true,
	string(server.AgentUpdateReasonOwnVersionUnknown): true,
}

// openAgentUpdate says that the cluster has an agent update open at now:
// requested, or sent and within its bound.
func openAgentUpdate(ctx context.Context, q store.Queries, clusterID string, now time.Time, lost time.Duration) (bool, error) {
	rows, err := q.ListOpenAgentUpdatesOfCluster(ctx, clusterID)
	if err != nil {
		return false, err
	}
	for _, r := range rows {
		if _, _, _, changed := agentUpdateDue(r, now, lost); !changed {
			return true, nil
		}
	}
	return false, nil
}

// signatureProblem says why the hub has no signature bundle of its manage
// image, in words that name no value of the registry's answer; "" when it
// has one. The full error goes to the hub's log.
func signatureProblem(err error) string {
	switch {
	case err == nil:
		return ""
	case errors.Is(err, agentsig.ErrNoSignature):
		return "the registry of the hub's manage image lists no cosign signature of it: give the signature's bundle with agent-manage-image-bundle-file"
	case errors.Is(err, agentsig.ErrTooLarge), errors.Is(err, agentsig.ErrNotBundle):
		return "the signature of the hub's manage image is not a Sigstore bundle the hub relays"
	}
	return "the hub could not read the signature of its manage image from its registry (see the hub's log); a registry without OCI referrers, or a hub without a way to it, takes agent-manage-image-bundle-file"
}

func agentUpdateFinal(state string) bool {
	switch server.AgentUpdateState(state) {
	case server.AgentUpdateDone, server.AgentUpdateRefused, server.AgentUpdateFailed:
		return true
	}
	return false
}

// agentUpdateDue returns the state an update is in at now: an open one
// that waited too long is failed, at the moment its bound ran out (at).
// changed says that it differs from the row.
func agentUpdateDue(r store.AgentUpdate, now time.Time, lost time.Duration) (state, reason string, at time.Time, changed bool) {
	switch server.AgentUpdateState(r.State) {
	case server.AgentUpdateRequested:
		if end := store.Time(r.CreatedAt).Add(lost); !now.Before(end) {
			return string(server.AgentUpdateFailed), string(server.AgentUpdateReasonNotTaken), end, true
		}
	case server.AgentUpdateSent:
		from := r.CreatedAt
		if r.SentAt.Valid {
			from = r.SentAt.Int64
		}
		if end := store.Time(from).Add(lost); !now.Before(end) {
			return string(server.AgentUpdateFailed), string(server.AgentUpdateReasonNotBack), end, true
		}
	}
	return r.State, r.Reason.String, time.Time{}, false
}

// updateEnder writes the end of agent updates with their audit entries and
// events, inside a transaction of the caller.
type updateEnder struct {
	audit     *audit.Recorder
	batch     *events.Batch
	announces []func()
}

func (e *updateEnder) end(ctx context.Context, q store.Queries, r *store.AgentUpdate, state, reason string, now, ended time.Time) error {
	r.State, r.UpdatedAt = state, store.Micros(now)
	r.Reason = sql.NullString{String: reason, Valid: reason != ""}
	r.EndedAt = sql.NullInt64{Int64: store.Micros(ended), Valid: true}
	if _, err := q.UpdateAgentUpdate(ctx, *r); err != nil {
		return err
	}
	e.batch.Publish(server.ResourceKindAgentUpdate, r.ID, server.Updated, r.ClusterID)
	if e.audit == nil {
		return nil
	}
	outcome := audit.OutcomeSuccess
	if state != string(server.AgentUpdateDone) {
		outcome = audit.OutcomeFailed
	}
	why := state
	if reason != "" {
		why += " " + reason
	}
	announce, err := e.audit.Within(ctx, q, audit.Entry{ActorKind: audit.ActorSystem, Action: auditAgentUpdateEnd, ResourceType: "agent-updates",
		ResourceID: r.ID, Outcome: outcome, Status: 200, Reason: why})
	if err != nil {
		return err
	}
	e.announces = append(e.announces, announce)
	return nil
}

func (e *updateEnder) flush(p events.Publisher) {
	if p != nil {
		e.batch.Flush(p)
	}
	for _, a := range e.announces {
		a()
	}
}

// expireOpenUpdates records the end of the cluster's open updates that
// waited too long, and returns those still open.
func expireOpenUpdates(ctx context.Context, q store.Queries, e *updateEnder, clusterID string, now time.Time, lost time.Duration) ([]store.AgentUpdate, error) {
	rows, err := q.ListOpenAgentUpdatesOfCluster(ctx, clusterID)
	if err != nil {
		return nil, err
	}
	var open []store.AgentUpdate
	for i := range rows {
		if state, reason, at, changed := agentUpdateDue(rows[i], now, lost); changed {
			if err := e.end(ctx, q, &rows[i], state, reason, now, at); err != nil {
				return nil, err
			}
			continue
		}
		open = append(open, rows[i])
	}
	return open, nil
}

// agentUpdateView renders an update as the API shows it at now.
func agentUpdateView(r store.AgentUpdate, now time.Time, lost time.Duration) server.AgentUpdate {
	state, reason, lostAt, _ := agentUpdateDue(r, now, lost)
	out := server.AgentUpdate{
		Id:          r.ID,
		ClusterId:   r.ClusterID,
		FromImage:   r.FromImage,
		ToImage:     r.ToImage,
		State:       server.AgentUpdateState(state),
		RequestedBy: server.Actor{Kind: server.ActorKind(r.RequestedByKind), Id: store.StringPtr(r.RequestedByID)},
		CreatedAt:   store.Time(r.CreatedAt),
		UpdatedAt:   store.Time(r.UpdatedAt),
		SentAt:      store.NullTime(r.SentAt),
		PatchedAt:   store.NullTime(r.PatchedAt),
		EndedAt:     store.NullTime(r.EndedAt),
	}
	if reason != "" {
		out.Reason = ptr(server.AgentUpdateReason(reason))
	}
	if state != r.State {
		out.EndedAt = ptr(lostAt.UTC().Truncate(time.Microsecond))
	}
	return out
}

func agentUpdateLocation(clusterID, id string) string {
	return apiPrefix + "/clusters/" + clusterID + "/agent-updates/" + id
}

func agentUpdateProblem(detail string, why server.AgentUpdateConflict) server.AgentUpdateProblem {
	p := problem(409, detail)
	return server.AgentUpdateProblem{Type: p.Type, Title: p.Title, Status: p.Status, Detail: p.Detail, Conflict: why}
}

func (s *Server) agentUpdateLost() time.Duration {
	if s.applyLost > 0 {
		return s.applyLost
	}
	return AgentUpdateLost
}

// agentImageOf is the image the cluster's agent said in its last Hello, ""
// for none.
func agentImageOf(ctx context.Context, q store.Queries, clusterID string) (string, error) {
	a, err := q.GetAgentImage(ctx, clusterID)
	switch {
	case errors.Is(err, store.ErrNotFound):
		return "", nil
	case err != nil:
		return "", err
	case !a.Image.Valid || agentimage.Valid(a.Image.String) != nil:
		return "", nil
	}
	return a.Image.String, nil
}

// CreateAgentUpdate records an agent update, requested.
func (s *Server) CreateAgentUpdate(ctx context.Context, req server.CreateAgentUpdateRequestObject) (resp server.CreateAgentUpdateResponseObject, err error) {
	scope := idemScope(ctx, "createAgentUpdate/"+req.ClusterId)
	// The images are taken once: what is checked is what is recorded.
	img := s.attach.images()
	target := img.Manage
	ender := &updateEnder{audit: s.audit, batch: &events.Batch{}}
	applyEnds := &applyEnder{audit: s.audit, batch: &events.Batch{}}
	// The signature is read before the store's transaction: it may ask the
	// registry. It is kept, so that the link offers what was found here.
	sigErr := agentsig.ErrNoImage
	if img.ManageBundle != nil {
		_, sigErr = img.ManageBundle.Bundle(ctx)
		if sigErr != nil {
			s.log.WarnContext(ctx, "the signature of the hub's manage image could not be read; agent updates are refused", "image", target, "error", sigErr.Error())
		}
	}
	now := s.now()
	err = s.write(ctx, func(q store.Queries, ev *events.Batch) error {
		ender.batch, ender.announces = ev, nil
		applyEnds.batch, applyEnds.announces, applyEnds.woken = ev, nil, nil
		c, err := q.GetCluster(ctx, req.ClusterId)
		if errors.Is(err, store.ErrNotFound) {
			resp = server.CreateAgentUpdate404ApplicationProblemPlusJSONResponse(problem(404, "no such cluster"))
			return nil
		}
		if err != nil {
			return err
		}
		// The request has no body: what is repeated under a key is the
		// cluster alone.
		prev, reqHash, mismatch, err := s.replay(ctx, q, scope, req.Params.IdempotencyKey, req.ClusterId)
		if err != nil {
			return err
		}
		if mismatch {
			resp = server.CreateAgentUpdate422ApplicationProblemPlusJSONResponse(problem(422, idempotencyMismatch))
			return nil
		}
		if prev != nil {
			var first server.AgentUpdate
			if err := json.Unmarshal([]byte(prev.Response), &first); err != nil {
				return err
			}
			if err := nameActors(ctx, q, &first.RequestedBy); err != nil {
				return err
			}
			resp = server.CreateAgentUpdate201JSONResponse{Body: first, Headers: server.CreateAgentUpdate201ResponseHeaders{Location: agentUpdateLocation(first.ClusterId, first.Id)}}
			return nil
		}
		open, err := expireOpenUpdates(ctx, q, ender, req.ClusterId, now, s.agentUpdateLost())
		if err != nil {
			return err
		}
		from, err := agentImageOf(ctx, q, req.ClusterId)
		if err != nil {
			return err
		}
		applying, err := expireOpen(ctx, q, applyEnds, req.ClusterId, now, s.applyLostAfter())
		if err != nil {
			return err
		}
		upgrading, err := openUpgrade(ctx, q, req.ClusterId, now, s.upgradeNotTaken(), s.applyLostAfter())
		if err != nil {
			return err
		}
		switch {
		case c.AgentMode != store.AgentManage:
			resp = server.CreateAgentUpdate409ApplicationProblemPlusJSONResponse(agentUpdateProblem("the cluster's agent observes: an agent in the observe mode is updated by running minosctl attach again", server.AgentUpdateConflictAgentObserves))
			return nil
		case from == "":
			resp = server.CreateAgentUpdate409ApplicationProblemPlusJSONResponse(agentUpdateProblem("the cluster's agent has not said in its session which image it runs: an agent of an earlier version, or one whose rights do not let it read its own Deployment or list its own pod (the manage mode switched on by an older minosctl); run minosctl manage on again", server.AgentUpdateConflictImageUnknown))
			return nil
		case agentimage.Valid(target) != nil:
			why := "this hub has no manage image of the agent (agent-manage-image)"
			if img.ManageWhy != "" {
				why = img.ManageWhy
			}
			resp = server.CreateAgentUpdate409ApplicationProblemPlusJSONResponse(agentUpdateProblem(why, server.AgentUpdateConflictNoManageImage))
			return nil
		case agentimage.Digest(from) == agentimage.Digest(target):
			resp = server.CreateAgentUpdate409ApplicationProblemPlusJSONResponse(agentUpdateProblem("the cluster's agent runs the hub's manage image already", server.AgentUpdateConflictSameImage))
			return nil
		case agentimage.Repository(from) != agentimage.Repository(target):
			resp = server.CreateAgentUpdate409ApplicationProblemPlusJSONResponse(agentUpdateProblem("the hub's manage image is of another repository than the image the agent runs, and the agent would refuse it: update it with minosctl manage on", server.AgentUpdateConflictOtherRepository))
			return nil
		case c.ApplySetting != store.ApplyOnRequest:
			resp = server.CreateAgentUpdate409ApplicationProblemPlusJSONResponse(agentUpdateProblem("the cluster's setting apply is report: the hub takes no change for it", server.AgentUpdateConflictApplyOff))
			return nil
		case sigErr != nil:
			resp = server.CreateAgentUpdate409ApplicationProblemPlusJSONResponse(agentUpdateProblem(signatureProblem(sigErr), server.AgentUpdateConflictNoSignature))
			return nil
		case len(open) > 0:
			resp = server.CreateAgentUpdate409ApplicationProblemPlusJSONResponse(agentUpdateProblem("another agent update of the cluster is not finished", server.AgentUpdateConflictUpdateOpen))
			return nil
		case len(applying) > 0:
			resp = server.CreateAgentUpdate409ApplicationProblemPlusJSONResponse(agentUpdateProblem("an apply request of the cluster is not finished: its run would end with the agent's pod", server.AgentUpdateConflictApplyOpen))
			return nil
		case upgrading:
			resp = server.CreateAgentUpdate409ApplicationProblemPlusJSONResponse(agentUpdateProblem("an upgrade request of the cluster is not finished: cancel it first", server.AgentUpdateConflictUpgradeOpen))
			return nil
		}
		kind, id := actorOf(ctx)
		row := store.AgentUpdate{
			ID: newID(agentUpdatePrefix), ClusterID: req.ClusterId, FromImage: from, ToImage: target,
			State: string(server.AgentUpdateRequested), RequestedByKind: kind, RequestedByID: id,
			CreatedAt: store.Micros(now), UpdatedAt: store.Micros(now),
		}
		if err := q.InsertAgentUpdate(ctx, row); err != nil {
			return err
		}
		gone, err := q.DeleteAgentUpdatesBeyond(ctx, req.ClusterId, store.AgentUpdatesKept)
		if err != nil {
			return err
		}
		for _, g := range gone {
			ev.Publish(server.ResourceKindAgentUpdate, g, server.Deleted, req.ClusterId)
		}
		view := agentUpdateView(row, now, s.agentUpdateLost())
		kept := view
		if err := nameActors(ctx, q, &view.RequestedBy); err != nil {
			return err
		}
		ev.Publish(server.ResourceKindAgentUpdate, row.ID, server.Created, row.ClusterID)
		resp = server.CreateAgentUpdate201JSONResponse{Body: view, Headers: server.CreateAgentUpdate201ResponseHeaders{Location: agentUpdateLocation(row.ClusterID, row.ID)}}
		return s.remember(ctx, q, scope, req.Params.IdempotencyKey, reqHash, kept, row.ID)
	})
	if err == nil {
		ender.flush(nil)
		applyEnds.flush(nil)
		if s.applyWord != nil {
			// The agent asks at once, as for an apply request.
			s.applyWord(req.ClusterId)
		}
	}
	return resp, err
}

// agentUpdateRows reads a cluster's updates with the names of who asked;
// found is false when there is no such cluster.
func (s *Server) agentUpdateRows(ctx context.Context, clusterID string) (rows []store.AgentUpdate, names userNames, found bool, err error) {
	names = userNames{}
	err = s.store.Read(ctx, func(q store.Queries) error {
		if found, err = clusterExists(ctx, q, clusterID); err != nil || !found {
			return err
		}
		if rows, err = q.ListAgentUpdates(ctx, clusterID); err != nil {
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

var agentUpdateSorts = map[server.AgentUpdateSort]sortSpec[server.AgentUpdate]{
	server.AgentUpdateSortCreatedAt:      {key: func(r server.AgentUpdate) string { return r.CreatedAt.UTC().Format(sortableTime) }},
	server.AgentUpdateSortMinusCreatedAt: {key: func(r server.AgentUpdate) string { return r.CreatedAt.UTC().Format(sortableTime) }, desc: true},
}

// ListAgentUpdates lists a cluster's agent updates.
func (s *Server) ListAgentUpdates(ctx context.Context, req server.ListAgentUpdatesRequestObject) (server.ListAgentUpdatesResponseObject, error) {
	rows, names, found, err := s.agentUpdateRows(ctx, req.ClusterId)
	if err != nil {
		return nil, err
	}
	if !found {
		return server.ListAgentUpdates404ApplicationProblemPlusJSONResponse(problem(404, "no such cluster")), nil
	}
	p := req.Params
	if p.Sort == nil {
		p.Sort = ptr(server.AgentUpdateSortMinusCreatedAt)
	}
	spec, ok := agentUpdateSorts[*p.Sort]
	if !ok {
		return server.ListAgentUpdates400ApplicationProblemPlusJSONResponse(problem(400, "unknown sort")), nil
	}
	now := s.now()
	var items []server.AgentUpdate
	for _, r := range rows {
		v := agentUpdateView(r, now, s.agentUpdateLost())
		if p.State != nil && !contains(*p.State, v.State) {
			continue
		}
		names.fill(&v.RequestedBy)
		items = append(items, v)
	}
	page, next, err := paginate(items, func(r server.AgentUpdate) string { return r.Id }, spec, signature(p, req.ClusterId), p.Cursor, p.PageSize)
	if err != nil {
		return server.ListAgentUpdates400ApplicationProblemPlusJSONResponse(problem(400, err.Error())), nil
	}
	return server.ListAgentUpdates200JSONResponse{Items: nonNil(page), NextCursor: next}, nil
}

// GetAgentUpdate reads one agent update of a cluster.
func (s *Server) GetAgentUpdate(ctx context.Context, req server.GetAgentUpdateRequestObject) (server.GetAgentUpdateResponseObject, error) {
	rows, names, found, err := s.agentUpdateRows(ctx, req.ClusterId)
	if err != nil {
		return nil, err
	}
	for _, r := range rows {
		if found && r.ID == req.Id {
			v := agentUpdateView(r, s.now(), s.agentUpdateLost())
			names.fill(&v.RequestedBy)
			return server.GetAgentUpdate200JSONResponse(v), nil
		}
	}
	return server.GetAgentUpdate404ApplicationProblemPlusJSONResponse(problem(404, "no such agent update")), nil
}

// UpdateLink is the hub's side of agent updates on the agent link
// (link.UpdateHooks). It writes inside the link's transactions.
type UpdateLink struct {
	// Audit records the end of an update; nil records nothing.
	Audit *audit.Recorder
	// Events gives where the events go; nil for none.
	Events func() events.Publisher
	// Images gives the hub's manage image (an update to another is not
	// given) and its signature bundle, relayed in the offer (without one no
	// update is given); nil: none.
	Images agentimages.Source
	// Lost overrides AgentUpdateLost.
	Lost time.Duration
}

func (u *UpdateLink) lost() time.Duration {
	if u.Lost > 0 {
		return u.Lost
	}
	return AgentUpdateLost
}

func (u *UpdateLink) ender() *updateEnder {
	return &updateEnder{audit: u.Audit, batch: &events.Batch{}}
}

func (u *UpdateLink) announce(e *updateEnder) func() {
	if len(e.announces) == 0 && e.batch.Empty() {
		return nil
	}
	return func() {
		var p events.Publisher
		if u.Events != nil {
			p = u.Events()
		}
		e.flush(p)
	}
}

// Hello records what the agent said of itself, and ends the cluster's open
// update that this Hello decides: done when the agent of a later session
// than the one the update was given in says the new image's digest, failed
// agentObserves when it says the observe mode.
func (u *UpdateLink) Hello(ctx context.Context, q store.Queries, clusterID string, epoch int64, manage bool, image string, updatesEpoch int64, now time.Time) (func(), error) {
	// Only an agent in the manage mode says its image and takes updates.
	if !manage {
		image, updatesEpoch = "", 0
	}
	if agentimage.Valid(image) != nil {
		image = ""
	}
	e := u.ender()
	prev, err := q.GetAgentImage(ctx, clusterID)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return nil, err
	}
	said := sql.NullString{String: image, Valid: image != ""}
	if err != nil || prev.Image != said || prev.UpdatesEpoch != updatesEpoch {
		if err := q.SetAgentImage(ctx, store.AgentImage{ClusterID: clusterID, Image: said, UpdatesEpoch: updatesEpoch, SaidAt: store.Micros(now)}); err != nil {
			return nil, err
		}
		if prev.Image != said {
			e.batch.Publish(server.ResourceKindCluster, clusterID, server.Updated, clusterID)
		}
	}
	open, err := expireOpenUpdates(ctx, q, e, clusterID, now, u.lost())
	if err != nil {
		return nil, err
	}
	for i := range open {
		r := &open[i]
		switch {
		case !manage:
			if err := e.end(ctx, q, r, string(server.AgentUpdateFailed), string(server.AgentUpdateReasonAgentObserves), now, now); err != nil {
				return nil, err
			}
		case r.State == string(server.AgentUpdateSent) && r.SentEpoch.Valid && epoch > r.SentEpoch.Int64 &&
			image != "" && agentimage.Digest(image) == agentimage.Digest(r.ToImage):
			// A session after the one the update was given in, whose agent
			// says the new image's digest. The process that took it says no
			// image or, when it serves again, its own old one, which an
			// update never names as its new image: this is a new pod's word.
			if err := e.end(ctx, q, r, string(server.AgentUpdateDone), "", now, now); err != nil {
				return nil, err
			}
		}
	}
	return u.announce(e), nil
}

// Offer gives the cluster's agent its requested update, marked sent, in a
// session whose Hello said that it takes updates. An update the hub's image
// no longer names is not given: it fails.
func (u *UpdateLink) Offer(ctx context.Context, q store.Queries, clusterID string, epoch int64, now time.Time) (*linkv1alpha1.AgentUpdateOffer, func(), error) {
	c, err := q.GetCluster(ctx, clusterID)
	if err != nil {
		return nil, nil, err
	}
	e := u.ender()
	open, err := expireOpenUpdates(ctx, q, e, clusterID, now, u.lost())
	if err != nil {
		return nil, nil, err
	}
	var r *store.AgentUpdate
	for i := range open {
		if open[i].State == string(server.AgentUpdateRequested) {
			r = &open[i]
			break
		}
	}
	if r == nil || c.AgentMode != store.AgentManage {
		return nil, u.announce(e), nil
	}
	said, err := q.GetAgentImage(ctx, clusterID)
	if errors.Is(err, store.ErrNotFound) || (err == nil && said.UpdatesEpoch != epoch) {
		// The agent did not say in this session that it takes updates.
		return nil, u.announce(e), nil
	}
	if err != nil {
		return nil, nil, err
	}
	// Nor while an upgrade request of the cluster is open (the API refuses
	// an update then; a hub of an earlier version on the same database
	// does not), or one the hub ended may still run unheard
	// (upgradeHolds): the agent's pod would be replaced under the run. The
	// update waits.
	if upgrading, err := upgradeBusy(ctx, q, clusterID, now, UpgradeNotTaken, ApplyLost); err != nil || upgrading {
		return nil, u.announce(e), err
	}
	var img agentimages.Set
	if u.Images != nil {
		img = u.Images.Current()
	}
	why := ""
	var bundle []byte
	switch {
	case c.ApplySetting != store.ApplyOnRequest:
		why = string(server.AgentUpdateReasonApplyOff)
	case img.Manage == "" && img.ManagePending:
		// The hub is still reading its own manage image (a process
		// that just started): the update waits for it.
		return nil, u.announce(e), nil
	case r.ToImage != img.Manage || agentimage.Valid(r.ToImage) != nil:
		why = string(server.AgentUpdateReasonHubImageChanged)
	case !said.Image.Valid || agentimage.Valid(said.Image.String) != nil:
		// The agent said no image in this session: it cannot be offered
		// one against what it runs. It is asked at its next session.
		return nil, u.announce(e), nil
	case agentimage.Digest(said.Image.String) != agentimage.Digest(r.FromImage) || agentimage.Repository(said.Image.String) != agentimage.Repository(r.FromImage):
		// The agent runs another image than the one the update was asked
		// against (and the console's way back would name): ask again.
		why = string(server.AgentUpdateReasonAgentChanged)
	case img.ManageBundle == nil:
		why = string(server.AgentUpdateReasonNoSignature)
	default:
		var known bool
		var err error
		bundle, err, known = img.ManageBundle.Peek()
		switch {
		case !known:
			// Not read yet: the source reads it now, and the agent asks
			// again at its next poll.
			return nil, u.announce(e), nil
		case err != nil || len(bundle) == 0 || len(bundle) > agentimage.MaxBundle:
			why = string(server.AgentUpdateReasonNoSignature)
		}
	}
	if why != "" {
		if err := e.end(ctx, q, r, string(server.AgentUpdateFailed), why, now, now); err != nil {
			return nil, nil, err
		}
		return nil, u.announce(e), nil
	}
	r.State, r.UpdatedAt = string(server.AgentUpdateSent), store.Micros(now)
	r.SentAt = sql.NullInt64{Int64: store.Micros(now), Valid: true}
	r.SentEpoch = sql.NullInt64{Int64: epoch, Valid: true}
	if _, err := q.UpdateAgentUpdate(ctx, *r); err != nil {
		return nil, nil, err
	}
	e.batch.Publish(server.ResourceKindAgentUpdate, r.ID, server.Updated, clusterID)
	return &linkv1alpha1.AgentUpdateOffer{Request: r.ID, Image: r.ToImage, Bundle: bundle}, u.announce(e), nil
}

// errUpdateReportRefused is wrapped, with content.ErrRefused, by a refusal
// of an update report: its words name a rule.
var errUpdateReportRefused = errors.New("apiserver: an agent update report")

// Report keeps what the agent did with an update offered in the session of
// epoch: a refusal ends it refused; a change marks when it was patched.
func (u *UpdateLink) Report(ctx context.Context, q store.Queries, clusterID string, epoch int64, request, refused string, now time.Time) (bool, func(), error) {
	if refused != "" && !agentRefusalWords[refused] {
		return false, nil, errors.Join(content.ErrRefused, errUpdateReportRefused, errors.New("a refusal that is not a word of the list"))
	}
	r, err := q.GetAgentUpdate(ctx, request)
	switch {
	case errors.Is(err, store.ErrNotFound):
		return false, nil, nil
	case err != nil:
		return false, nil, err
	case r.ClusterID != clusterID || !r.SentEpoch.Valid || r.SentEpoch.Int64 != epoch:
		return false, nil, nil
	}
	e := u.ender()
	if r.State != string(server.AgentUpdateSent) {
		// Ended already (done by a Hello, or by its bound): taken, and
		// nothing changes.
		return true, u.announce(e), nil
	}
	if refused != "" {
		if err := e.end(ctx, q, &r, string(server.AgentUpdateRefused), refused, now, now); err != nil {
			return false, nil, err
		}
		return true, u.announce(e), nil
	}
	if !r.PatchedAt.Valid {
		r.PatchedAt, r.UpdatedAt = sql.NullInt64{Int64: store.Micros(now), Valid: true}, store.Micros(now)
		if _, err := q.UpdateAgentUpdate(ctx, r); err != nil {
			return false, nil, err
		}
		e.batch.Publish(server.ResourceKindAgentUpdate, r.ID, server.Updated, clusterID)
	}
	return true, u.announce(e), nil
}

// SweepAgentUpdates records the end of every open update that waited too
// long, with its audit entry: the hub's jobs call it.
func SweepAgentUpdates(ctx context.Context, st store.Store, rec *audit.Recorder, p events.Publisher, lost time.Duration, now time.Time) error {
	if lost <= 0 {
		lost = AgentUpdateLost
	}
	e := &updateEnder{audit: rec, batch: &events.Batch{}}
	err := st.Write(ctx, func(q store.Queries) error {
		e.batch, e.announces = &events.Batch{}, nil
		rows, err := q.ListOpenAgentUpdates(ctx)
		if err != nil {
			return err
		}
		for i := range rows {
			if state, reason, at, changed := agentUpdateDue(rows[i], now, lost); changed {
				if err := e.end(ctx, q, &rows[i], state, reason, now, at); err != nil {
					return err
				}
			}
		}
		return nil
	})
	if err == nil {
		e.flush(p)
	}
	return err
}
