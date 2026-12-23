package apiserver

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"time"

	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/attach"
	"github.com/minosfleet/minosd/internal/audit"
	"github.com/minosfleet/minosd/internal/auth"
	"github.com/minosfleet/minosd/internal/hub/agentimages"
	"github.com/minosfleet/minosd/internal/hub/events"
	"github.com/minosfleet/minosd/internal/jointoken"
	"github.com/minosfleet/minosd/internal/store"
)

// The bounds of an attach link's life, as the contract states them, and the
// shortest life of the join token its fetch issues.
const (
	attachLinkMinTTL     = 15 * time.Minute
	attachLinkMaxTTL     = 24 * time.Hour
	attachLinkDefaultTTL = time.Hour
	attachJoinMinTTL     = 15 * time.Minute
)

// AttachLinkPath is where the hub serves attach links: the path is this and
// the link's value.
const AttachLinkPath = "/attach/"

// AttachLinks is what the hub needs to serve the agent's manifest behind a
// one-time link. Each value is public. A value left empty makes the hub
// refuse to create links, and say which.
type AttachLinks struct {
	// PublicURL is the https address people reach the hub at; the link is
	// PublicURL + AttachLinkPath + value.
	PublicURL string
	// Images gives the agent's images as the hub has them now: the observe
	// image, which manifests run, and the manage image, only read back by
	// getAgentImages and moved to by agent updates, never served in a
	// manifest. nil: none.
	Images agentimages.Source
	// LinkURL is the address the agent dials, https://host:port.
	LinkURL string
	// LinkCAPEM is the hub's link CA certificate.
	LinkCAPEM []byte
	// LoadLinkCA, when LinkCAPEM is empty, reads the certificate where it
	// is kept for a process that does not run the agent link: the store's
	// record of the link CA, read again at each use, which the gateway may
	// write or the owner start over after this process started. It returns
	// nil and no error while there is none.
	LoadLinkCA func(context.Context) ([]byte, error)
	// PubliclyTrusted: the operator said that the certificate of PublicURL
	// is one a system's default authorities trust.
	PubliclyTrusted bool
	// Pin is the SHA-256 of the public key of that certificate, in curl's
	// form; empty when the hub does not know it.
	Pin string
	// OwnPin, when Pin is empty, gives the pin of the certificate the hub
	// serves itself now, which may be renewed while it runs.
	OwnPin func() string
	// AgentsServeAttach: the agent link of this same process serves the
	// whole attach at LinkURL to a connection without a client
	// certificate, and the link CA, as given in LinkCAPEM, at
	// LinkCAPath. A new link then names its address there too.
	AgentsServeAttach bool
	// ScriptSHA256 is the hex SHA-256 of the attach.sh the hub serves;
	// empty when it carries none, and then no link names the agents'
	// address, where minosctl could not be fetched.
	ScriptSHA256 string
}

// LinkCAPath is where the agents' address serves the link CA certificate,
// the bytes of AttachLinks.LinkCAPEM as they are, to anyone.
const LinkCAPath = "/link-ca.pem"

// agentsAttach is the link on the agents' address, or nil when that address
// does not serve it, with why. A hub without minosctl says that first: the
// line then fails on the public address too. A CA other than the one this
// process's link serves cannot come from linkCA while that link runs; it is
// refused without a word the contract would have to explain.
func (a AttachLinks) agentsAttach(secret string, caPEM []byte) (*server.AgentsAttach, *server.AgentsAttachNotOffered) {
	switch {
	case a.ScriptSHA256 == "":
		return nil, ptr(server.AgentsAttachNoMinosctl)
	case !a.AgentsServeAttach || a.LinkURL == "" || len(a.LinkCAPEM) == 0:
		return nil, ptr(server.AgentsAttachOtherProcess)
	case !bytes.Equal(caPEM, a.LinkCAPEM):
		return nil, nil
	}
	sum := sha256.Sum256(a.LinkCAPEM)
	return &server.AgentsAttach{SecretUrl: a.LinkURL + AttachLinkPath + secret, CaSha256: hex.EncodeToString(sum[:]), ScriptSha256: a.ScriptSHA256}, nil
}

// MissingSettings names what the hub's settings lack to serve a manifest,
// or nothing. The agent's image is left out: the hub may still be reading
// its own, and says so itself.
func (a AttachLinks) MissingSettings() string {
	return a.missingWith(agentimages.Set{}, false)
}

// images are the agent's images as the hub has them now.
func (a AttachLinks) images() agentimages.Set {
	if a.Images == nil {
		return agentimages.Set{}
	}
	return a.Images.Current()
}

// missing names what the hub lacks to serve a manifest with the images
// img, or nothing.
func (a AttachLinks) missing(img agentimages.Set) string { return a.missingWith(img, true) }

func (a AttachLinks) missingWith(img agentimages.Set, image bool) string {
	switch {
	case image && img.Observe == "" && img.ObserveWhy != "":
		return img.ObserveWhy + ": it cannot serve the agent's manifest"
	case image && img.Observe == "":
		return "this hub has no agent image (agent-image): it cannot serve the agent's manifest"
	case image && attach.ValidAgentImage(img.Observe) != nil:
		return "the hub's agent image is not pinned by digest: it cannot serve the agent's manifest"
	case a.PublicURL == "":
		return "this hub was not given its public address (public-url): it cannot make a link"
	case a.LinkURL == "":
		return "this hub was not given the address agents reach its link at (link-public-address)"
	case len(a.LinkCAPEM) == 0 && a.LoadLinkCA == nil:
		return noLinkCA
	case !a.PubliclyTrusted && a.Pin == "" && a.OwnPin == nil:
		return "this hub knows no way for a fetch to trust its certificate: give it tls-cert-file, public-tls-pin or public-tls-trusted"
	}
	return ""
}

// noLinkCA is why a hub without its link CA certificate makes no link.
const noLinkCA = "this hub could not read its link CA certificate: a process that runs the agent link loads it from link-ca-cert-file; any other reads it from the store, where that process records it at its start"

// linkCA returns the link CA certificate: the one given, or what LoadLinkCA
// reads. nil and no error while the hub has none.
func (a AttachLinks) linkCA(ctx context.Context) ([]byte, error) {
	if len(a.LinkCAPEM) > 0 || a.LoadLinkCA == nil {
		return a.LinkCAPEM, nil
	}
	return a.LoadLinkCA(ctx)
}

// attachLinkView is an attach link as reads show it, with its state brought
// up to date.
func (s *Server) attachLinkView(l store.AttachLink) server.AttachLink {
	v := server.AttachLink{
		Id:        l.ID,
		ClusterId: l.ClusterID,
		ExpiresAt: store.Time(l.ExpiresAt),
		CreatedAt: store.Time(l.CreatedAt),
		State:     server.AttachLinkState(l.State),
		UsedAt:    store.NullTime(l.UsedAt),
	}
	if v.State == server.AttachLinkActive && !s.now().Before(v.ExpiresAt) {
		v.State = server.AttachLinkExpired
	}
	if l.ClaimKey.Valid {
		if v.State == server.AttachLinkActive {
			v.State = server.AttachLinkClaimed
		}
		v.ClaimedAt = store.NullTime(l.ClaimedAt)
		// The address the claim came from is the audit log's, for those who
		// may read it; a viewer of the cluster sees the host the run gave.
		v.ClaimedBy = &server.AttachRun{Host: l.ClaimHost.String}
	}
	v.Progress = progressView(l.Progress)
	return v
}

// talosPatches are the patches of every supported line, oldest first.
func talosPatches() ([]server.TalosPatch, error) {
	out := make([]server.TalosPatch, 0, len(attach.Lines))
	for _, line := range attach.Lines {
		p, err := attach.AttachPatch(line)
		if err != nil {
			return nil, err
		}
		out = append(out, server.TalosPatch{Line: string(line), Patch: string(p)})
	}
	return out, nil
}

// GetAgentImages reads the agent's images the hub hands out now; each is
// absent when it has none, and the settings that name an older release
// than the hub are listed.
func (s *Server) GetAgentImages(context.Context, server.GetAgentImagesRequestObject) (server.GetAgentImagesResponseObject, error) {
	var out server.AgentImages
	img := s.attach.images()
	if img.Observe != "" {
		out.AgentImage = &img.Observe
	}
	if img.Manage != "" {
		out.AgentManageImage = &img.Manage
	}
	if len(img.OlderSettings) > 0 {
		out.OlderSettings = &img.OlderSettings
	}
	return server.GetAgentImages200JSONResponse(out), nil
}

// GetTalosAccessPatches reads the Talos patches of attach and detach of every
// supported line. They are the same for every cluster and hold no secret.
func (s *Server) GetTalosAccessPatches(context.Context, server.GetTalosAccessPatchesRequestObject) (server.GetTalosAccessPatchesResponseObject, error) {
	out := server.TalosAccessPatches{Lines: []server.TalosLinePatches{}}
	for _, line := range attach.Lines {
		on, err := attach.AttachPatch(line)
		if err != nil {
			return nil, err
		}
		off, err := attach.DetachPatch(line)
		if err != nil {
			return nil, err
		}
		out.Lines = append(out.Lines, server.TalosLinePatches{Line: string(line), Attach: string(on), Detach: string(off)})
	}
	return server.GetTalosAccessPatches200JSONResponse(out), nil
}

// CreateAttachLink issues a one-time attach link. Its address is in this
// response only; the hub keeps the hash of its value.
func (s *Server) CreateAttachLink(ctx context.Context, req server.CreateAttachLinkRequestObject) (resp server.CreateAttachLinkResponseObject, err error) {
	p := auth.From(ctx)
	if p == nil {
		// Nobody could be named as the link's creator, and the fetch
		// is recorded in the creator's name.
		return nil, errors.New("apiserver: an attach link without a principal")
	}
	scope := idemScope(ctx, "createAttachLink/"+req.ClusterId)
	// The images are taken once: what is checked is what is handed out.
	img := s.attach.images()
	// The link CA certificate is read before the write: a process without
	// the agent link reads it from the store, which the gateway fills.
	caPEM, err := s.attach.linkCA(ctx)
	if err != nil {
		return nil, err
	}
	err = s.write(ctx, func(q store.Queries, ev *events.Batch) error {
		view, _, found, err := s.getCluster(ctx, q, req.ClusterId)
		if err != nil {
			return err
		}
		if !found {
			resp = server.CreateAttachLink404ApplicationProblemPlusJSONResponse(problem(404, "no such cluster"))
			return nil
		}
		prev, reqHash, mismatch, err := s.replay(ctx, q, scope, req.Params.IdempotencyKey, req.Body)
		if err != nil {
			return err
		}
		if mismatch {
			resp = server.CreateAttachLink422ApplicationProblemPlusJSONResponse(problem(422, idempotencyMismatch))
			return nil
		}
		if prev != nil {
			resp = server.CreateAttachLink409ApplicationProblemPlusJSONResponse(problem(409, fmt.Sprintf(
				"attach link %s was created by the first request with this Idempotency-Key; its address is shown only once, so revoke it and create another", prev.CreatedID)))
			return nil
		}
		if why := s.attach.missing(img); why != "" {
			resp = server.CreateAttachLink422ApplicationProblemPlusJSONResponse(problem(422, why))
			return nil
		}
		if len(caPEM) == 0 {
			resp = server.CreateAttachLink422ApplicationProblemPlusJSONResponse(problem(422, noLinkCA))
			return nil
		}
		// The join token of a link replaces the agent a cluster has: a
		// cluster with an agent bound to the hub is detached first.
		if bound, err := jointoken.AgentBound(ctx, q, req.ClusterId); err != nil {
			return err
		} else if bound {
			resp = server.CreateAttachLink409ApplicationProblemPlusJSONResponse(problem(409,
				"the cluster has an agent bound to the hub: a link would replace it; detach the cluster (minosctl detach) first. When it was detached and the hub did not hear its agent's goodbye, minosctl attach with a join token attaches it again"))
			return nil
		}
		ttl := attachLinkDefaultTTL
		if req.Body != nil && req.Body.ExpiresInSeconds != nil {
			ttl = time.Duration(*req.Body.ExpiresInSeconds) * time.Second
		}
		if ttl < attachLinkMinTTL || ttl > attachLinkMaxTTL {
			resp = server.CreateAttachLink422ApplicationProblemPlusJSONResponse(problem(422, "expiresInSeconds must be from 900 to 86400"))
			return nil
		}
		patches, err := talosPatches()
		if err != nil {
			return err
		}
		now := s.now()
		secret, hash := auth.NewSecret(auth.AttachLinkPrefix)
		row := store.AttachLink{ID: newID("al"), ClusterID: req.ClusterId, SecretHash: hash, State: string(server.AttachLinkActive),
			ExpiresAt: store.Micros(now.Add(ttl)), CreatedAt: store.Micros(now),
			CreatedByKind: p.Kind, CreatedByID: sql.NullString{String: p.ActorID(), Valid: p.ActorID() != ""}}
		// One link of a cluster can be fetched at a time: a new one ends
		// the ones before it that were not fetched.
		older, err := jointoken.RevokeAttachLinks(ctx, q, req.ClusterId)
		if err != nil {
			return err
		}
		for _, id := range older {
			ev.Publish(server.ResourceKindAttachLink, id, server.Deleted, req.ClusterId)
		}
		if err := q.InsertAttachLink(ctx, row); err != nil {
			return err
		}
		if err := s.remember(ctx, q, scope, req.Params.IdempotencyKey, reqHash, nil, row.ID); err != nil {
			return err
		}
		ev.Publish(server.ResourceKindAttachLink, row.ID, server.Created, row.ClusterID)
		v := s.attachLinkView(row)
		versions := []string{}
		if view.Observed != nil && view.Observed.TalosVersions != nil {
			versions = view.Observed.TalosVersions
		}
		via, whyNot := s.attach.agentsAttach(secret, caPEM)
		trust := server.FetchTrust{PubliclyTrusted: s.attach.PubliclyTrusted}
		if s.attach.Pin != "" {
			trust.Pin = ptr(s.attach.Pin)
		} else if s.attach.OwnPin != nil {
			trust.Pin = ptr(s.attach.OwnPin())
		}
		resp = server.CreateAttachLink201JSONResponse{
			Body: server.AttachLinkIssued{Id: v.Id, ClusterId: v.ClusterId, ExpiresAt: v.ExpiresAt, CreatedAt: v.CreatedAt, State: v.State,
				SecretUrl: s.attach.PublicURL + AttachLinkPath + secret, FetchTrust: trust, AgentImage: img.Observe,
				TalosPatches: patches, ClusterState: view.Attachment.State, TalosVersions: versions,
				ViaAgents: via, ViaAgentsNotOffered: whyNot},
			Headers: server.CreateAttachLink201ResponseHeaders{CacheControl: "no-store", Location: apiPrefix + "/clusters/" + v.ClusterId + "/attach-links/" + v.Id},
		}
		return nil
	})
	return resp, err
}

var attachLinkSorts = map[server.AttachLinkSort]sortSpec[server.AttachLink]{
	server.AttachLinkSortCreatedAt:      {key: func(l server.AttachLink) string { return timeKey(l.CreatedAt) }},
	server.AttachLinkSortMinusCreatedAt: {key: func(l server.AttachLink) string { return timeKey(l.CreatedAt) }, desc: true},
	server.AttachLinkSortExpiresAt:      {key: func(l server.AttachLink) string { return timeKey(l.ExpiresAt) }},
	server.AttachLinkSortMinusExpiresAt: {key: func(l server.AttachLink) string { return timeKey(l.ExpiresAt) }, desc: true},
}

// ListAttachLinks lists the attach links of a cluster.
func (s *Server) ListAttachLinks(ctx context.Context, req server.ListAttachLinksRequestObject) (resp server.ListAttachLinksResponseObject, err error) {
	p := req.Params
	if p.Sort == nil {
		p.Sort = ptr(server.AttachLinkSortCreatedAt)
	}
	var items []server.AttachLink
	found := false
	err = s.store.Read(ctx, func(q store.Queries) error {
		if found, err = clusterExists(ctx, q, req.ClusterId); err != nil || !found {
			return err
		}
		rows, err := q.ListAttachLinks(ctx, req.ClusterId)
		if err != nil {
			return err
		}
		for _, row := range rows {
			if v := s.attachLinkView(row); anyOf(p.State, v.State) {
				items = append(items, v)
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if !found {
		return server.ListAttachLinks404ApplicationProblemPlusJSONResponse(problem(404, "no such cluster")), nil
	}
	page, next, err := paginate(items, func(l server.AttachLink) string { return l.Id }, attachLinkSorts[*p.Sort], signature(p, req.ClusterId), p.Cursor, p.PageSize)
	if err != nil {
		return server.ListAttachLinks400ApplicationProblemPlusJSONResponse(problem(400, err.Error())), nil
	}
	return server.ListAttachLinks200JSONResponse{Items: nonNil(page), NextCursor: next}, nil
}

// GetAttachLink reads one attach link, without its address.
func (s *Server) GetAttachLink(ctx context.Context, req server.GetAttachLinkRequestObject) (resp server.GetAttachLinkResponseObject, err error) {
	err = s.store.Read(ctx, func(q store.Queries) error {
		l, err := q.GetAttachLink(ctx, req.Id)
		if errors.Is(err, store.ErrNotFound) || (err == nil && l.ClusterID != req.ClusterId) {
			resp = server.GetAttachLink404ApplicationProblemPlusJSONResponse(problem(404, "no such attach link in this cluster"))
			return nil
		}
		if err != nil {
			return err
		}
		resp = server.GetAttachLink200JSONResponse(s.attachLinkView(l))
		return nil
	})
	return resp, err
}

// DeleteAttachLink revokes an attach link. A join token its fetch issued
// stays: it is a join token of the cluster like any other, and like one
// issued by hand it then replaces an agent that is there (jointoken.usable).
func (s *Server) DeleteAttachLink(ctx context.Context, req server.DeleteAttachLinkRequestObject) (resp server.DeleteAttachLinkResponseObject, err error) {
	err = s.write(ctx, func(q store.Queries, ev *events.Batch) error {
		l, err := q.GetAttachLink(ctx, req.Id)
		if errors.Is(err, store.ErrNotFound) || (err == nil && l.ClusterID != req.ClusterId) {
			resp = server.DeleteAttachLink404ApplicationProblemPlusJSONResponse(problem(404, "no such attach link in this cluster"))
			return nil
		}
		if err != nil {
			return err
		}
		if _, err := q.DeleteAttachLink(ctx, req.Id); err != nil {
			return err
		}
		ev.Publish(server.ResourceKindAttachLink, req.Id, server.Deleted, req.ClusterId)
		resp = server.DeleteAttachLink204Response{}
		return nil
	})
	return resp, err
}

// ErrAttachLinkRefused is the one answer to a fetch of a link that is
// unknown, used, expired or revoked, or whose cluster is gone. They are not
// told apart: the answer says nothing about a link the caller does not hold.
var ErrAttachLinkRefused = errors.New("attach link refused")

// ErrAttachLinkUnavailable: the hub cannot serve links now (it lacks a
// setting, or its store failed). Nothing was spent.
var ErrAttachLinkUnavailable = errors.New("attach links cannot be served now")

// Fetcher is who fetched a link, as the hub's log and audit log name them.
type Fetcher struct {
	SourceAddress string
	UserAgent     string
	RequestID     string
	// Run is the request as signed, for a link a run claimed.
	Run *RunRequest
}

// maxDeniedAudits is how many refused fetches of one link the audit log
// records: enough to show that a link was seen by something else, and no
// more for whoever holds a spent link to fill the log with.
const maxDeniedAudits = 5

// spendable reports whether a link could be served now.
func spendable(l store.AttachLink, now time.Time) bool {
	return l.State == string(server.AttachLinkActive) && now.Before(store.Time(l.ExpiresAt))
}

// FetchAttachLink serves an attach link once. The first fetch of a link that
// is active marks it used, issues a single-use join token for its cluster
// and returns the agent's manifest with that token inside, all in one
// write: when anything fails, nothing is spent and nothing is issued. Every
// other fetch gets ErrAttachLinkRefused. A value the hub does not hold, or a
// link it has recorded enough refusals of, is refused on a read: only a
// link the hub holds takes the store's one writer. A claimed link, still
// active, takes it for every fetch, its signature checked inside the write.
//
// A link is refused, too, while its cluster has an agent bound to the hub
// (jointoken.AgentBound): its join token would replace that agent. Detach first.
//
// A link a run claimed is served to that run only: a fetch without its
// signature gets a ClaimedError, and the link stays as it was.
//
// value is a secret, and so is the manifest. Neither is logged, kept or put
// into an error; the audit log names the link by its id.
func (s *Server) FetchAttachLink(ctx context.Context, value string, who Fetcher) ([]byte, error) {
	if !auth.WellFormed(value, auth.AttachLinkPrefix) {
		return nil, ErrAttachLinkRefused
	}
	hash := auth.HashSecret(value)
	// The images are taken once: what is checked is what is served.
	img := s.attach.images()
	var (
		held  store.AttachLink
		found bool
	)
	err := s.store.Read(ctx, func(q store.Queries) error {
		l, err := q.GetAttachLinkByHash(ctx, hash)
		if errors.Is(err, store.ErrNotFound) {
			return nil
		}
		held, found = l, err == nil
		return err
	})
	if err != nil {
		s.log.ErrorContext(ctx, "an attach link could not be looked up; nothing was spent", "error", err.Error())
		return nil, ErrAttachLinkUnavailable
	}
	if !found {
		return nil, ErrAttachLinkRefused
	}
	if !spendable(held, s.now()) {
		if held.DeniedFetches >= maxDeniedAudits || s.audit == nil {
			return nil, ErrAttachLinkRefused
		}
	} else if why := s.attach.missing(img); why != "" || s.audit == nil {
		// A link the hub made and can no longer serve: the hub was
		// started without what a manifest needs. It is not spent.
		s.log.WarnContext(ctx, "an attach link was fetched and cannot be served; it is not spent", "reason", why)
		return nil, ErrAttachLinkUnavailable
	}
	var caPEM []byte
	if spendable(held, s.now()) {
		caPEM, err = s.attach.linkCA(ctx)
		switch {
		case err != nil:
			s.log.WarnContext(ctx, "an attach link was fetched and cannot be served; it is not spent", "reason", "the link CA certificate could not be read", "error", err.Error())
			return nil, ErrAttachLinkUnavailable
		case len(caPEM) == 0:
			s.log.WarnContext(ctx, "an attach link was fetched and cannot be served; it is not spent", "reason", noLinkCA)
			return nil, ErrAttachLinkUnavailable
		}
	}

	var (
		manifest []byte
		refused  bool
		claimed  error
		announce func()
	)
	err = s.write(ctx, func(q store.Queries, ev *events.Batch) error {
		manifest, refused, claimed, announce = nil, false, nil, nil
		l, err := q.GetAttachLinkByHash(ctx, hash)
		if errors.Is(err, store.ErrNotFound) {
			refused = true
			return nil
		}
		if err != nil {
			return err
		}
		entry := audit.Entry{ActorKind: l.CreatedByKind, ActorID: l.CreatedByID.String, Action: "fetchAttachLink",
			ResourceType: "attach-links", ResourceID: l.ID, SourceAddress: who.SourceAddress, UserAgent: who.UserAgent, RequestID: who.RequestID}
		// deny records a refused fetch of a link the hub holds, the first
		// few times: it may have been seen by something it was not meant
		// for, and the creator's audit trail says so.
		deny := func(reason string) error {
			refused = true
			if s.audit == nil {
				return nil
			}
			if counted, err := q.NoteDeniedAttachLinkFetch(ctx, l.ID, maxDeniedAudits); err != nil || !counted {
				return err
			}
			entry.Outcome, entry.Status, entry.Reason = audit.OutcomeDenied, 404, reason
			if claimed != nil {
				entry.Status = 409
			}
			announce, err = s.audit.Within(ctx, q, entry)
			return err
		}
		now := s.now()
		expiresAt := store.Time(l.ExpiresAt)
		switch {
		case l.State != string(server.AttachLinkActive):
			return deny("the link was already used")
		case !now.Before(expiresAt):
			return deny("the link has expired")
		}
		if claimed = checkRun(l, who.Run, now); claimed != nil {
			return deny("the link is claimed by a run, and this fetch was not signed by it")
		}
		cluster, err := q.GetCluster(ctx, l.ClusterID)
		if err != nil {
			if errors.Is(err, store.ErrNotFound) {
				refused = true
				return nil
			}
			return err
		}
		// An agent bound to the hub would be replaced by the enrolment of
		// the join token this fetch issues.
		if bound, err := jointoken.AgentBound(ctx, q, l.ClusterID); err != nil {
			return err
		} else if bound {
			return deny("the cluster has an agent bound to the hub; detach it first")
		}
		// The join token lives as long as the link would have, and at
		// least long enough for an agent to start.
		life := max(expiresAt.Sub(now), attachJoinMinTTL)
		token, tokenHash := auth.NewSecret(auth.JoinTokenPrefix)
		jt := store.JoinToken{ID: newID("jt"), ClusterID: l.ClusterID, SecretHash: tokenHash, State: string(server.Active),
			ExpiresAt: store.Micros(now.Add(life)), CreatedAt: store.Micros(now)}
		if err := q.InsertJoinToken(ctx, jt); err != nil {
			return err
		}
		if used, err := q.UseAttachLink(ctx, l.ID, store.Micros(now), jt.ID); err != nil {
			return err
		} else if !used {
			refused = true
			return errAttachLinkRace
		}
		// An agent that said its owner forbids imports keeps that through
		// an attach again by the link.
		importSetting := ""
		if cluster.AgentConfigImport == store.ConfigImportForbidden {
			importSetting = attach.ConfigImportForbidden
		}
		m, err := attach.RenderServed(attach.Served{ClusterID: l.ClusterID, HubURL: s.attach.LinkURL, HubCAPEM: caPEM,
			AgentImage: img.Observe, JoinToken: token, ConfigImport: importSetting})
		if err != nil {
			// The words of a refusal never quote the token.
			return fmt.Errorf("the manifest of attach link %s cannot be rendered: %w", l.ID, err)
		}
		entry.Outcome, entry.Status = audit.OutcomeSuccess, 200
		entry.Reason = "served once; issued join token " + jt.ID
		if announce, err = s.audit.Within(ctx, q, entry); err != nil {
			return err
		}
		ev.Publish(server.ResourceKindAttachLink, l.ID, server.Updated, l.ClusterID)
		ev.Publish(server.ResourceKindJoinToken, jt.ID, server.Created, l.ClusterID)
		manifest = m
		return nil
	})
	if errors.Is(err, errAttachLinkRace) {
		return nil, ErrAttachLinkRefused
	}
	if err != nil {
		s.log.ErrorContext(ctx, "an attach link could not be served; nothing was spent", "error", err.Error())
		return nil, ErrAttachLinkUnavailable
	}
	if announce != nil {
		announce()
	}
	if claimed != nil {
		return nil, claimed
	}
	if refused {
		return nil, ErrAttachLinkRefused
	}
	return manifest, nil
}

// errAttachLinkRace rolls back a fetch that lost the link to another one.
// The store's one writer makes it unreachable; it is kept so that a store
// whose writes overlap would still serve a link once.
var errAttachLinkRace = errors.New("the attach link was used by another fetch")
