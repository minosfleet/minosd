package apiserver

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/minosfleet/minosd/internal/agentimage"
	"github.com/minosfleet/minosd/internal/api/ids"
	"github.com/minosfleet/minosd/internal/api/search"
	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/auth"
	"github.com/minosfleet/minosd/internal/hub/events"
	"github.com/minosfleet/minosd/internal/store"
)

// clusterView renders a cluster as the API shows it: the attachment record,
// and what its agent last reported when there is a report. The state is the
// one at the time of the call (AttachmentState).
//
// f is the agent's word that it cannot read the cluster, if any: heard
// after the last report, it counts as hearing the agent and is shown as the
// attachment's readFailure.
func (s *Server) clusterView(c store.Cluster, o *store.ClusterObserved, f *store.ClusterReadFailure) (server.Cluster, error) {
	var lastSeen sql.NullInt64
	if o != nil {
		lastSeen = o.LastSeenAt
	}
	out := server.Cluster{
		Id:          c.ID,
		Name:        c.Name,
		Description: store.StringPtr(c.Description),
		Etag:        c.Etag,
		CreatedAt:   store.Time(c.CreatedAt),
		Apply:       ptr(applySetting(c)),
		LeadBy:      server.LeadByHub,
		Attachment:  server.Attachment{State: AttachmentState(c.AttachmentState, heardAt(lastSeen, f), s.now(), s.stale, s.silence), Mode: agentMode(c), AttachedAt: store.NullTime(c.AttachedAt)},
	}
	// Only of a cluster whose agent is joined: pending and detached say
	// nothing of a read.
	if st := out.Attachment.State; st == server.AttachmentStateConnected || st == server.AttachmentStateStale || st == server.AttachmentStateDisconnected {
		out.Attachment.ReadFailure = readFailureView(lastSeen, f)
	}
	// What the agent said of config imports in its last Hello; nothing for
	// an agent that did not say.
	switch c.AgentConfigImport {
	case store.ConfigImportAllowed:
		out.Attachment.ConfigImport = ptr(server.ConfigImportPermissionAllowed)
	case store.ConfigImportForbidden:
		out.Attachment.ConfigImport = ptr(server.ConfigImportPermissionForbidden)
	}
	if c.Labels.Valid {
		var l server.Labels
		if err := json.Unmarshal([]byte(c.Labels.String), &l); err != nil {
			return out, fmt.Errorf("labels of cluster %s: %w", c.ID, err)
		}
		out.Labels = &l
	}
	if o != nil {
		out.Attachment.LastSeenAt = store.NullTime(o.LastSeenAt)
		out.Attachment.AgentVersion = store.StringPtr(o.AgentVersion)
		if o.Observed.Valid {
			var observed server.ClusterObserved
			if err := json.Unmarshal([]byte(o.Observed.String), &observed); err != nil {
				return out, fmt.Errorf("observed state of cluster %s: %w", c.ID, err)
			}
			out.Observed = &observed
		}
	}
	return out, nil
}

// applySetting is the cluster's setting apply; anything but onRequest is
// report.
func applySetting(c store.Cluster) server.ApplySetting {
	if c.ApplySetting == store.ApplyOnRequest {
		return server.OnRequest
	}
	return server.Report
}

// agentMode is the mode the cluster's agent said in its last Hello;
// anything but manage is observe.
func agentMode(c store.Cluster) server.AgentMode {
	if c.AgentMode == store.AgentManage {
		return server.Manage
	}
	return server.Observe
}

// getCluster reads a cluster with what was observed of it. found is false
// when it is not there.
func (s *Server) getCluster(ctx context.Context, q store.Queries, id string) (view server.Cluster, row store.Cluster, found bool, err error) {
	row, err = q.GetCluster(ctx, id)
	if errors.Is(err, store.ErrNotFound) {
		return view, row, false, nil
	}
	if err != nil {
		return view, row, false, err
	}
	var obs *store.ClusterObserved
	o, err := q.GetClusterObserved(ctx, id)
	switch {
	case err == nil:
		obs = &o
	case !errors.Is(err, store.ErrNotFound):
		return view, row, false, err
	}
	failure, err := readFailureOf(ctx, q, id)
	if err != nil {
		return view, row, false, err
	}
	view, err = s.clusterView(row, obs, failure)
	if err != nil {
		return view, row, false, err
	}
	if err := setLead(ctx, q, &view); err != nil {
		return view, row, false, err
	}
	image, err := agentImageOf(ctx, q, id)
	withImage(&view, image)
	return view, row, err == nil, err
}

// setLead sets who leads the cluster's configuration: while a move to an
// external writer waits for its first version, the hub.
func setLead(ctx context.Context, q store.Queries, v *server.Cluster) error {
	external, err := ledOutside(ctx, q, v.Id)
	if external {
		v.LeadBy = server.LeadByExternal
	}
	return err
}

// ledOutside says that an external writer leads the cluster's configuration
// now.
func ledOutside(ctx context.Context, q store.Queries, clusterID string) (bool, error) {
	l, err := leadOf(ctx, q, clusterID)
	return err == nil && l.LeadBy == store.LeadExternal && l.State == store.LeadActive, err
}

// withImage shows the image the agent said it runs, only for an agent in
// the manage mode (the only one that says it).
func withImage(v *server.Cluster, image string) {
	if image != "" && v.Attachment.Mode == server.Manage {
		v.Attachment.AgentImage = &image
	}
}

func clusterExists(ctx context.Context, q store.Queries, id string) (bool, error) {
	_, err := q.GetCluster(ctx, id)
	if errors.Is(err, store.ErrNotFound) {
		return false, nil
	}
	return err == nil, err
}

// CreateCluster creates a pending cluster.
func (s *Server) CreateCluster(ctx context.Context, req server.CreateClusterRequestObject) (resp server.CreateClusterResponseObject, err error) {
	body := *req.Body
	scope := idemScope(ctx, "createCluster")
	// A new cluster with labels may at once be in a grant of scope labels.
	if labelsOf(body.Labels) != nil && !isFleetAdmin(ctx) {
		return server.CreateCluster403ApplicationProblemPlusJSONResponse(problem(403, refuseLabelChange)), nil
	}
	var announce func()
	err = s.write(ctx, func(q store.Queries, ev *events.Batch) error {
		announce = nil
		prev, reqHash, mismatch, err := s.replay(ctx, q, scope, req.Params.IdempotencyKey, body)
		if err != nil {
			return err
		}
		if mismatch {
			resp = server.CreateCluster422ApplicationProblemPlusJSONResponse(problem(422, idempotencyMismatch))
			return nil
		}
		if prev != nil {
			var first server.Cluster
			if err := json.Unmarshal([]byte(prev.Response), &first); err != nil {
				return err
			}
			resp = server.CreateCluster201JSONResponse{Body: first, Headers: server.CreateCluster201ResponseHeaders{ETag: quoteETag(first.Etag), Location: apiPrefix + "/clusters/" + first.Id}}
			return nil
		}
		if badLabelKey(body.Labels) {
			resp = server.CreateCluster422ApplicationProblemPlusJSONResponse(problem(422, labelKeyProblem))
			return nil
		}
		if _, err := q.GetClusterByName(ctx, body.Name); err == nil {
			resp = server.CreateCluster409ApplicationProblemPlusJSONResponse(problem(409, "a cluster named "+body.Name+" exists"))
			return nil
		} else if !errors.Is(err, store.ErrNotFound) {
			return err
		}
		row := store.Cluster{
			ID:              newID(ids.ClusterPrefix),
			Name:            body.Name,
			Description:     store.NullString(body.Description),
			Labels:          nullJSON(body.Labels, body.Labels != nil),
			Etag:            newETag(),
			CreatedAt:       store.Micros(s.now()),
			AttachmentState: string(server.AttachmentStatePending),
		}
		if err := q.InsertCluster(ctx, row); err != nil {
			return err
		}
		row.ApplySetting, row.AgentMode = store.ApplyReport, store.AgentObserve
		if after := labelsOf(body.Labels); after != nil {
			if announce, err = s.auditReach(ctx, q, row.ID, nil, after); err != nil {
				return err
			}
		}
		if body.Apply != nil && *body.Apply == server.OnRequest {
			if _, err := q.SetClusterApply(ctx, row.ID, store.ApplyOnRequest); err != nil {
				return err
			}
			row.ApplySetting = store.ApplyOnRequest
		}
		view, err := s.clusterView(row, nil, nil)
		if err != nil {
			return err
		}
		ev.Publish(server.ResourceKindCluster, row.ID, server.Created, row.ID)
		resp = server.CreateCluster201JSONResponse{Body: view, Headers: server.CreateCluster201ResponseHeaders{ETag: quoteETag(view.Etag), Location: apiPrefix + "/clusters/" + view.Id}}
		return s.remember(ctx, q, scope, req.Params.IdempotencyKey, reqHash, view, row.ID)
	})
	if err == nil && announce != nil {
		announce()
	}
	return resp, err
}

var clusterSorts = map[server.ClusterSort]sortSpec[server.Cluster]{
	server.ClusterSortName:           {key: func(c server.Cluster) string { return c.Name }},
	server.ClusterSortMinusName:      {key: func(c server.Cluster) string { return c.Name }, desc: true},
	server.ClusterSortCreatedAt:      {key: func(c server.Cluster) string { return timeKey(c.CreatedAt) }},
	server.ClusterSortMinusCreatedAt: {key: func(c server.Cluster) string { return timeKey(c.CreatedAt) }, desc: true},
}

// ListClusters lists the clusters the caller may see.
func (s *Server) ListClusters(ctx context.Context, req server.ListClustersRequestObject) (server.ListClustersResponseObject, error) {
	p := req.Params
	if p.Sort == nil {
		p.Sort = ptr(server.ClusterSortName)
	}
	var items []server.Cluster
	words := search.Parse(p.Q)
	err := s.store.Read(ctx, func(q store.Queries) error {
		rows, err := q.ListClusters(ctx)
		if err != nil {
			return err
		}
		observed, err := q.ListClusterObserved(ctx)
		if err != nil {
			return err
		}
		byCluster := map[string]*store.ClusterObserved{}
		for i := range observed {
			byCluster[observed[i].ClusterID] = &observed[i]
		}
		failures, err := readFailures(ctx, q)
		if err != nil {
			return err
		}
		said, err := q.ListAgentImages(ctx)
		if err != nil {
			return err
		}
		images := map[string]string{}
		for _, a := range said {
			if a.Image.Valid && agentimage.Valid(a.Image.String) == nil {
				images[a.ClusterID] = a.Image.String
			}
		}
		for _, row := range rows {
			if !canSee(ctx, row.ID) {
				continue
			}
			c, err := s.clusterView(row, byCluster[row.ID], failures[row.ID])
			if err != nil {
				return err
			}
			withImage(&c, images[row.ID])
			health := server.HealthStatusUnknown
			var versions []string
			if c.Observed != nil {
				health, versions = c.Observed.Health, c.Observed.TalosVersions
			}
			if !anyOf(p.Name, c.Name) || !matchLabels(p.Label, c.Labels) || !anyOf(p.AttachmentState, c.Attachment.State) ||
				!anyOf(p.Health, health) || !anyOf(p.Mode, c.Attachment.Mode) || !anyOfList(p.TalosVersion, versions) ||
				!words.Match(search.Cluster(c)...) {
				continue
			}
			items = append(items, c)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	page, next, err := paginate(items, func(c server.Cluster) string { return c.Id }, clusterSorts[*p.Sort], signature(p), p.Cursor, p.PageSize)
	if err != nil {
		return server.ListClusters400ApplicationProblemPlusJSONResponse(problem(400, err.Error())), nil
	}
	if err := s.withIntentCounts(ctx, page); err != nil {
		return nil, err
	}
	s.withBehind(ctx, page)
	return server.ListClusters200JSONResponse{Items: nonNil(page), NextCursor: next}, nil
}

// GetCluster reads one cluster.
func (s *Server) GetCluster(ctx context.Context, req server.GetClusterRequestObject) (resp server.GetClusterResponseObject, err error) {
	err = s.store.Read(ctx, func(q store.Queries) error {
		c, _, found, err := s.getCluster(ctx, q, req.Id)
		if err != nil {
			return err
		}
		if !found {
			resp = server.GetCluster404ApplicationProblemPlusJSONResponse(problem(404, "no such cluster"))
			return nil
		}
		resp = server.GetCluster200JSONResponse{Body: c, Headers: server.GetCluster200ResponseHeaders{ETag: quoteETag(c.Etag)}}
		return nil
	})
	if ok, is := resp.(server.GetCluster200JSONResponse); err == nil && is {
		one := []server.Cluster{ok.Body}
		if err = s.withIntentCounts(ctx, one); err == nil {
			s.withBehind(ctx, one)
			ok.Body = one[0]
			resp = ok
		}
	}
	return resp, err
}

// ReplaceCluster replaces the fields a client writes. If-Match must name the
// current tag. When it does not, but the cluster already is what the request
// asks for, the request has in effect succeeded and gets 200 (RFC 9110,
// section 13.1.1): the same request sent twice gives the same result.
func (s *Server) ReplaceCluster(ctx context.Context, req server.ReplaceClusterRequestObject) (resp server.ReplaceClusterResponseObject, err error) {
	want := *req.Body
	// Absent is report: a client that does not send it switches requests
	// off, never on.
	if want.Apply == nil {
		want.Apply = ptr(server.Report)
	}
	ender := &applyEnder{audit: s.audit, batch: &events.Batch{}}
	now := s.now()
	var announce func()
	err = s.write(ctx, func(q store.Queries, ev *events.Batch) error {
		ender.batch, ender.announces, ender.woken, announce = ev, nil, nil, nil
		c, row, found, err := s.getCluster(ctx, q, req.Id)
		if err != nil {
			return err
		}
		if !found {
			resp = server.ReplaceCluster404ApplicationProblemPlusJSONResponse(problem(404, "no such cluster"))
			return nil
		}
		if !sameJSON(want, server.ClusterReplace{Name: c.Name, Description: c.Description, Labels: c.Labels, Apply: c.Apply}) {
			relabel := !sameLabels(want.Labels, c.Labels)
			if relabel && !isFleetAdmin(ctx) {
				resp = server.ReplaceCluster403ApplicationProblemPlusJSONResponse(problem(403, refuseLabelChange))
				return nil
			}
			if !matchesIfMatch(req.Params.IfMatch, c.Etag) {
				resp = server.ReplaceCluster412ApplicationProblemPlusJSONResponse(problem(412, "If-Match does not match the current etag; read the cluster again"))
				return nil
			}
			if badLabelKey(want.Labels) {
				resp = server.ReplaceCluster422ApplicationProblemPlusJSONResponse(problem(422, labelKeyProblem))
				return nil
			}
			if other, err := q.GetClusterByName(ctx, want.Name); err == nil && other.ID != c.Id {
				resp = server.ReplaceCluster409ApplicationProblemPlusJSONResponse(problem(409, "a cluster named "+want.Name+" exists"))
				return nil
			} else if err != nil && !errors.Is(err, store.ErrNotFound) {
				return err
			}
			row.Name, row.Description, row.Labels, row.Etag = want.Name, store.NullString(want.Description), nullJSON(want.Labels, want.Labels != nil), newETag()
			if _, err := q.UpdateCluster(ctx, row); err != nil {
				return err
			}
			if relabel {
				if announce, err = s.auditReach(ctx, q, row.ID, labelsOf(c.Labels), labelsOf(want.Labels)); err != nil {
					return err
				}
			}
			if *want.Apply != applySetting(row) {
				if _, err := q.SetClusterApply(ctx, row.ID, string(*want.Apply)); err != nil {
					return err
				}
				// Report takes no request: the open ones are canceled,
				// and one that runs is asked to stop.
				if *want.Apply == server.Report {
					if err := s.cancelAll(ctx, q, ender, row.ID, now); err != nil {
						return err
					}
					ue := &upgradeEnder{audit: s.audit, batch: ev}
					if err := cancelUpgrades(ctx, q, ue, row.ID, now); err != nil {
						return err
					}
					ender.announces = append(ender.announces, ue.announces...)
				}
			}
			c.Name, c.Description, c.Labels, c.Apply, c.Etag = want.Name, want.Description, want.Labels, want.Apply, row.Etag
			ev.Publish(server.ResourceKindCluster, c.Id, server.Updated, c.Id)
		}
		resp = server.ReplaceCluster200JSONResponse{Body: c, Headers: server.ReplaceCluster200ResponseHeaders{ETag: quoteETag(c.Etag)}}
		return nil
	})
	if err == nil {
		ender.flush(nil)
		s.tell(ender)
		if announce != nil {
			announce()
		}
	}
	return resp, err
}

// DeleteCluster detaches a cluster from the hub side: its join tokens, its
// attach links and everything observed of it are forgotten in the same
// transaction, so that none of them can be used once the cluster is gone.
func (s *Server) DeleteCluster(ctx context.Context, req server.DeleteClusterRequestObject) (resp server.DeleteClusterResponseObject, err error) {
	ender := &applyEnder{audit: s.audit, batch: &events.Batch{}}
	now := s.now()
	err = s.write(ctx, func(q store.Queries, ev *events.Batch) error {
		ender.batch, ender.announces, ender.woken = ev, nil, nil
		// A run the hub no longer records could go on in the cluster: a
		// cluster with an unfinished apply request is not deleted.
		open, err := expireOpen(ctx, q, ender, req.Id, now, s.applyLostAfter())
		if err != nil {
			return err
		}
		if len(open) > 0 {
			resp = server.DeleteCluster409ApplicationProblemPlusJSONResponse(problem(409, "the cluster has an apply request that is not finished; cancel it and wait for its end"))
			return nil
		}
		// An upgrade request too.
		if upgrading, err := openUpgrade(ctx, q, req.Id, now, s.upgradeNotTaken(), s.applyLostAfter()); err != nil {
			return err
		} else if upgrading {
			resp = server.DeleteCluster409ApplicationProblemPlusJSONResponse(problem(409, "the cluster has an upgrade request that is not finished; cancel it and wait for its end"))
			return nil
		}
		tokens, err := q.ListJoinTokens(ctx, req.Id)
		if err != nil {
			return err
		}
		links, err := q.ListAttachLinks(ctx, req.Id)
		if err != nil {
			return err
		}
		found, err := q.DeleteCluster(ctx, req.Id)
		if err != nil {
			return err
		}
		if !found {
			resp = server.DeleteCluster404ApplicationProblemPlusJSONResponse(problem(404, "no such cluster"))
			return nil
		}
		// Each removed join token is announced, as a revoke of it would be:
		// a client that shows join tokens is told they are gone.
		for _, t := range tokens {
			ev.Publish(server.ResourceKindJoinToken, t.ID, server.Deleted, req.Id)
		}
		for _, l := range links {
			ev.Publish(server.ResourceKindAttachLink, l.ID, server.Deleted, req.Id)
		}
		ev.Publish(server.ResourceKindCluster, req.Id, server.Deleted, req.Id)
		resp = server.DeleteCluster204Response{}
		return nil
	})
	if err == nil {
		ender.flush(nil)
	}
	return resp, err
}

func operationView(o store.Operation) (server.Operation, error) {
	out := server.Operation{
		Id:         o.ID,
		Kind:       server.OperationKind(o.Kind),
		TargetType: o.TargetType,
		TargetId:   o.TargetID,
		State:      server.OperationState(o.State),
		CreatedAt:  store.Time(o.CreatedAt),
		UpdatedAt:  store.Time(o.UpdatedAt),
	}
	if o.Error.Valid {
		var p server.Problem
		if err := json.Unmarshal([]byte(o.Error.String), &p); err != nil {
			return out, fmt.Errorf("error of operation %s: %w", o.ID, err)
		}
		out.Error = &p
	}
	return out, nil
}

// RefreshCluster records a refresh as a pending operation and returns at
// once. The jobs of the hub carry it out.
func (s *Server) RefreshCluster(ctx context.Context, req server.RefreshClusterRequestObject) (resp server.RefreshClusterResponseObject, err error) {
	scope := idemScope(ctx, "refreshCluster/"+req.ClusterId)
	created := false
	err = s.write(ctx, func(q store.Queries, ev *events.Batch) error {
		created = false
		if ok, err := clusterExists(ctx, q, req.ClusterId); err != nil {
			return err
		} else if !ok {
			resp = server.RefreshCluster404ApplicationProblemPlusJSONResponse(problem(404, "no such cluster"))
			return nil
		}
		prev, reqHash, mismatch, err := s.replay(ctx, q, scope, req.Params.IdempotencyKey)
		if err != nil {
			return err
		}
		if mismatch {
			resp = server.RefreshCluster422ApplicationProblemPlusJSONResponse(problem(422, idempotencyMismatch))
			return nil
		}
		if prev != nil {
			var first server.Operation
			if err := json.Unmarshal([]byte(prev.Response), &first); err != nil {
				return err
			}
			resp = server.RefreshCluster202JSONResponse{Body: first, Headers: server.RefreshCluster202ResponseHeaders{Location: apiPrefix + "/operations/" + first.Id}}
			return nil
		}
		now := store.Micros(s.now())
		row := store.Operation{ID: newID("op"), Kind: string(server.Refresh), TargetType: "clusters", TargetID: req.ClusterId,
			State: string(server.OperationStatePending), CreatedAt: now, UpdatedAt: now}
		if err := q.InsertOperation(ctx, row); err != nil {
			return err
		}
		op, err := operationView(row)
		if err != nil {
			return err
		}
		ev.Publish(server.ResourceKindOperation, op.Id, server.Created, req.ClusterId)
		created = true
		resp = server.RefreshCluster202JSONResponse{Body: op, Headers: server.RefreshCluster202ResponseHeaders{Location: apiPrefix + "/operations/" + op.Id}}
		return s.remember(ctx, q, scope, req.Params.IdempotencyKey, reqHash, op, op.Id)
	})
	if err == nil && created {
		s.wake()
	}
	return resp, err
}

// ---------------------------------------------------------------------------
// Join tokens

// joinTokenView is a join token as reads show it, with its state brought up
// to date.
func (s *Server) joinTokenView(t store.JoinToken) server.JoinToken {
	v := server.JoinToken{
		Id:        t.ID,
		ClusterId: t.ClusterID,
		ExpiresAt: store.Time(t.ExpiresAt),
		CreatedAt: store.Time(t.CreatedAt),
		State:     server.JoinTokenState(t.State),
		UsedAt:    store.NullTime(t.UsedAt),
	}
	if v.State == server.Active && !s.now().Before(v.ExpiresAt) {
		v.State = server.Expired
	}
	return v
}

// CreateJoinToken issues a single-use join token. Its secret value is in this
// response only; the hub keeps its hash.
func (s *Server) CreateJoinToken(ctx context.Context, req server.CreateJoinTokenRequestObject) (resp server.CreateJoinTokenResponseObject, err error) {
	scope := idemScope(ctx, "createJoinToken/"+req.ClusterId)
	err = s.write(ctx, func(q store.Queries, ev *events.Batch) error {
		if ok, err := clusterExists(ctx, q, req.ClusterId); err != nil {
			return err
		} else if !ok {
			resp = server.CreateJoinToken404ApplicationProblemPlusJSONResponse(problem(404, "no such cluster"))
			return nil
		}
		prev, reqHash, mismatch, err := s.replay(ctx, q, scope, req.Params.IdempotencyKey, req.Body)
		if err != nil {
			return err
		}
		if mismatch {
			resp = server.CreateJoinToken422ApplicationProblemPlusJSONResponse(problem(422, idempotencyMismatch))
			return nil
		}
		if prev != nil {
			resp = server.CreateJoinToken409ApplicationProblemPlusJSONResponse(problem(409, fmt.Sprintf(
				"join token %s was created by the first request with this Idempotency-Key; its secret is shown only once, so revoke it and create another", prev.CreatedID)))
			return nil
		}
		now := s.now()
		ttl := req.Body.ExpiresAt.Sub(now)
		if ttl < joinTokenMinTTL || ttl > joinTokenMaxTTL {
			resp = server.CreateJoinToken422ApplicationProblemPlusJSONResponse(problem(422, "expiresAt must be at least one minute and at most 24 hours from now"))
			return nil
		}
		secret, hash := auth.NewSecret(auth.JoinTokenPrefix)
		row := store.JoinToken{ID: newID("jt"), ClusterID: req.ClusterId, SecretHash: hash, State: string(server.Active),
			ExpiresAt: store.Micros(req.Body.ExpiresAt), CreatedAt: store.Micros(now)}
		if err := q.InsertJoinToken(ctx, row); err != nil {
			return err
		}
		if err := s.remember(ctx, q, scope, req.Params.IdempotencyKey, reqHash, nil, row.ID); err != nil {
			return err
		}
		ev.Publish(server.ResourceKindJoinToken, row.ID, server.Created, row.ClusterID)
		v := s.joinTokenView(row)
		resp = server.CreateJoinToken201JSONResponse{
			Body:    server.JoinTokenIssued{Id: v.Id, ClusterId: v.ClusterId, ExpiresAt: v.ExpiresAt, CreatedAt: v.CreatedAt, State: v.State, Secret: secret},
			Headers: server.CreateJoinToken201ResponseHeaders{CacheControl: "no-store", Location: apiPrefix + "/clusters/" + v.ClusterId + "/join-tokens/" + v.Id},
		}
		return nil
	})
	return resp, err
}

var joinTokenSorts = map[server.JoinTokenSort]sortSpec[server.JoinToken]{
	server.JoinTokenSortCreatedAt:      {key: func(t server.JoinToken) string { return timeKey(t.CreatedAt) }},
	server.JoinTokenSortMinusCreatedAt: {key: func(t server.JoinToken) string { return timeKey(t.CreatedAt) }, desc: true},
	server.JoinTokenSortExpiresAt:      {key: func(t server.JoinToken) string { return timeKey(t.ExpiresAt) }},
	server.JoinTokenSortMinusExpiresAt: {key: func(t server.JoinToken) string { return timeKey(t.ExpiresAt) }, desc: true},
}

// ListJoinTokens lists the join tokens of a cluster.
func (s *Server) ListJoinTokens(ctx context.Context, req server.ListJoinTokensRequestObject) (resp server.ListJoinTokensResponseObject, err error) {
	p := req.Params
	if p.Sort == nil {
		p.Sort = ptr(server.JoinTokenSortCreatedAt)
	}
	var items []server.JoinToken
	found := false
	err = s.store.Read(ctx, func(q store.Queries) error {
		if found, err = clusterExists(ctx, q, req.ClusterId); err != nil || !found {
			return err
		}
		rows, err := q.ListJoinTokens(ctx, req.ClusterId)
		if err != nil {
			return err
		}
		for _, row := range rows {
			if v := s.joinTokenView(row); anyOf(p.State, v.State) {
				items = append(items, v)
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if !found {
		return server.ListJoinTokens404ApplicationProblemPlusJSONResponse(problem(404, "no such cluster")), nil
	}
	page, next, err := paginate(items, func(t server.JoinToken) string { return t.Id }, joinTokenSorts[*p.Sort], signature(p, req.ClusterId), p.Cursor, p.PageSize)
	if err != nil {
		return server.ListJoinTokens400ApplicationProblemPlusJSONResponse(problem(400, err.Error())), nil
	}
	return server.ListJoinTokens200JSONResponse{Items: nonNil(page), NextCursor: next}, nil
}

// GetJoinToken reads one join token, without its secret value.
func (s *Server) GetJoinToken(ctx context.Context, req server.GetJoinTokenRequestObject) (resp server.GetJoinTokenResponseObject, err error) {
	err = s.store.Read(ctx, func(q store.Queries) error {
		t, err := q.GetJoinToken(ctx, req.Id)
		if errors.Is(err, store.ErrNotFound) || (err == nil && t.ClusterID != req.ClusterId) {
			resp = server.GetJoinToken404ApplicationProblemPlusJSONResponse(problem(404, "no such join token in this cluster"))
			return nil
		}
		if err != nil {
			return err
		}
		resp = server.GetJoinToken200JSONResponse(s.joinTokenView(t))
		return nil
	})
	return resp, err
}

// DeleteJoinToken revokes a join token.
func (s *Server) DeleteJoinToken(ctx context.Context, req server.DeleteJoinTokenRequestObject) (resp server.DeleteJoinTokenResponseObject, err error) {
	err = s.write(ctx, func(q store.Queries, ev *events.Batch) error {
		t, err := q.GetJoinToken(ctx, req.Id)
		if errors.Is(err, store.ErrNotFound) || (err == nil && t.ClusterID != req.ClusterId) {
			resp = server.DeleteJoinToken404ApplicationProblemPlusJSONResponse(problem(404, "no such join token in this cluster"))
			return nil
		}
		if err != nil {
			return err
		}
		if _, err := q.DeleteJoinToken(ctx, req.Id); err != nil {
			return err
		}
		ev.Publish(server.ResourceKindJoinToken, req.Id, server.Deleted, req.ClusterId)
		resp = server.DeleteJoinToken204Response{}
		return nil
	})
	return resp, err
}

// ---------------------------------------------------------------------------
// Health

// GetClusterHealth reads the observed health of a cluster.
func (s *Server) GetClusterHealth(ctx context.Context, req server.GetClusterHealthRequestObject) (resp server.GetClusterHealthResponseObject, err error) {
	err = s.store.Read(ctx, func(q store.Queries) error {
		if ok, err := clusterExists(ctx, q, req.ClusterId); err != nil {
			return err
		} else if !ok {
			resp = server.GetClusterHealth404ApplicationProblemPlusJSONResponse(problem(404, "no such cluster"))
			return nil
		}
		doc, err := q.GetClusterHealth(ctx, req.ClusterId)
		if errors.Is(err, store.ErrNotFound) {
			resp = server.GetClusterHealth200JSONResponse(server.ClusterHealth{
				ClusterId: req.ClusterId, Status: server.HealthStatusUnknown, Conditions: []server.HealthCondition{}, EtcdMembers: []server.EtcdMember{},
			})
			return nil
		}
		if err != nil {
			return err
		}
		var h server.ClusterHealth
		if err := json.Unmarshal([]byte(doc.Doc), &h); err != nil {
			return fmt.Errorf("health of cluster %s: %w", req.ClusterId, err)
		}
		resp = server.GetClusterHealth200JSONResponse(h)
		return nil
	})
	return resp, err
}
