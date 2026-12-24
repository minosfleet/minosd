package memory

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/minosfleet/minosd/internal/api/server"
	intent "github.com/minosfleet/minosd/internal/intent/intentview"
)

// The in-memory server has one caller, the developer, and no token
// authenticates here: while an external writer leads, every write of the
// description is refused, and a pending move never completes. The hub's
// tests hold the writer's token.

const (
	ledElsewhereType = "https://minosd.io/problems/led-elsewhere"
	hubLeadEtag      = "hub"
)

// leadOf is who leads a cluster: the hub when never changed. s.mu is held.
func (s *Server) leadOf(clusterID string) server.ClusterLead {
	if l, ok := s.leads[clusterID]; ok {
		return clone(*l)
	}
	return server.ClusterLead{ClusterId: clusterID, By: server.LeadByHub, State: server.LeadActive, Etag: hubLeadEtag}
}

// ledElsewhere is the refusal of a description's write while an external
// writer leads, or nil. s.mu is held.
func (s *Server) ledElsewhere(clusterID string) *server.Problem {
	l := s.leadOf(clusterID)
	if l.By != server.LeadByExternal || l.State != server.LeadActive {
		return nil
	}
	p := problem(409, fmt.Sprintf("the cluster is led from outside the hub (%s): only its writer's token sends the description; change it there, or take the lead back to the hub", *l.Source))
	p.Type = ptr(ledElsewhereType)
	return &p
}

// GetClusterLead reads who leads the cluster's configuration.
func (s *Server) GetClusterLead(_ context.Context, req server.GetClusterLeadRequestObject) (server.GetClusterLeadResponseObject, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if _, ok := s.clusters[req.ClusterId]; !ok {
		return server.GetClusterLead404ApplicationProblemPlusJSONResponse(problem(404, "no such cluster")), nil
	}
	l := s.withLive(s.leadOf(req.ClusterId))
	return server.GetClusterLead200JSONResponse{Body: l, Headers: server.GetClusterLead200ResponseHeaders{ETag: quoteETag(l.Etag)}}, nil
}

// withLive sets whether the writer's token works. s.mu is held.
func (s *Server) withLive(l server.ClusterLead) server.ClusterLead {
	if l.WriterId != nil {
		t, ok := s.tokens[*l.WriterId]
		l.WriterLive = ptr(ok && t.ExpiresAt.After(s.now()))
	}
	return l
}

// ReplaceClusterLead changes who leads.
func (s *Server) ReplaceClusterLead(_ context.Context, req server.ReplaceClusterLeadRequestObject) (server.ReplaceClusterLeadResponseObject, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	body := clone(*req.Body)
	switch body.By {
	case server.LeadByExternal:
		if body.Source == nil || body.WriterId == nil {
			return server.ReplaceClusterLead422ApplicationProblemPlusJSONResponse(problem(422, "an external writer needs source and writerId")), nil
		}
	case server.LeadByHub:
		if body.Source != nil || body.WriterId != nil {
			return server.ReplaceClusterLead422ApplicationProblemPlusJSONResponse(problem(422, "the hub's lead takes no source and no writerId")), nil
		}
	default:
		return server.ReplaceClusterLead422ApplicationProblemPlusJSONResponse(problem(422, fmt.Sprintf("by %q is not one this hub knows", body.By))), nil
	}
	if _, ok := s.clusters[req.ClusterId]; !ok {
		return server.ReplaceClusterLead404ApplicationProblemPlusJSONResponse(problem(404, "no such cluster")), nil
	}
	cur := s.leadOf(req.ClusterId)
	answer := func(l server.ClusterLead) server.ReplaceClusterLeadResponseObject {
		l = s.withLive(l)
		return server.ReplaceClusterLead200JSONResponse{Body: l, Headers: server.ReplaceClusterLead200ResponseHeaders{ETag: quoteETag(l.Etag)}}
	}
	if cur.By == body.By && strOf(cur.Source) == strOf(body.Source) && strOf(cur.WriterId) == strOf(body.WriterId) && (body.TakeOffer == nil || !*body.TakeOffer) {
		return answer(cur), nil
	}
	take := body.TakeOffer != nil && *body.TakeOffer
	same := cur.By == body.By && strOf(cur.Source) == strOf(body.Source) && strOf(cur.WriterId) == strOf(body.WriterId)
	// The hub's order: a take of another lead, the etag, "*", then the offer.
	if take && !same {
		return leadConflict(server.LeadConflictNoOffer, "takeOffer takes the offer of the lead as it is: send the same by, source and writerId"), nil
	}
	if !matchesIfMatch(req.Params.IfMatch, cur.Etag) {
		return server.ReplaceClusterLead412ApplicationProblemPlusJSONResponse(problem(412, "If-Match does not match the current etag: the lead changed since it was read; read it again")), nil
	}
	if take && strings.TrimSpace(string(req.Params.IfMatch)) == "*" {
		return server.ReplaceClusterLead412ApplicationProblemPlusJSONResponse(problem(412, "a take names the offer it takes: send the etag read with it, not *")), nil
	}
	// No writer authenticates here, so no lead of this server holds an
	// offer to take.
	if take {
		return leadConflict(server.LeadConflictNoOffer, "the lead holds no offer to take: it takes one while pending, after its writer sent a version that differed"), nil
	}
	next := server.ClusterLead{ClusterId: req.ClusterId, By: body.By, State: server.LeadActive, Etag: s.nextETag(), ChangedAt: ptr(s.now()), ChangedBy: &server.Actor{Kind: server.ActorKindUser, Id: ptr("us-" + Developer)}}
	if body.By == server.LeadByExternal {
		t, ok := s.tokens[*body.WriterId]
		why := ""
		switch {
		case !ok:
			why = "no such token"
		case t.Kind != server.Api || t.Limit == nil || *t.Limit != server.TokenLimitDescription:
			why = "the token is not limited to a cluster's description: create one with limit description"
		case !slices.Equal(t.ClusterIds, []string{req.ClusterId}):
			why = "the token is limited to another cluster's description"
		case !t.ExpiresAt.After(s.now()):
			why = "the token has expired"
		}
		if why != "" {
			return leadConflict(server.LeadConflictTokenNotFit, why), nil
		}
		if omitted := s.notDescribable(req.ClusterId); omitted != "" {
			return leadConflict(server.LeadConflictNotDescribable, "the cluster's intent holds what a description cannot say: "+omitted), nil
		}
		next.State, next.Source, next.WriterId = server.LeadPending, body.Source, body.WriterId
		// Only a new label for the same writer: the lead stays as it is.
		if cur.By == server.LeadByExternal && strOf(cur.WriterId) == strOf(body.WriterId) {
			next.State = cur.State
		}
	}
	if cur.WriterId != nil && strOf(cur.WriterId) != strOf(next.WriterId) {
		if _, ok := s.tokens[*cur.WriterId]; ok {
			delete(s.tokens, *cur.WriterId)
			s.events.publish(server.ResourceKindToken, *cur.WriterId, server.Deleted, "")
		}
	}
	s.leads[req.ClusterId] = &next
	s.events.publish(server.ResourceKindClusterLead, req.ClusterId, server.Updated, req.ClusterId)
	return answer(next), nil
}

// LeadFromOutside has source lead a cluster, its move confirmed: the
// stand-in for a writer whose first version was equal, which no writer of
// this server can send.
func (s *Server) LeadFromOutside(clusterID, source string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, ok := s.clusters[clusterID]; !ok {
		return errors.New("no such cluster: " + clusterID)
	}
	s.leads[clusterID] = &server.ClusterLead{ClusterId: clusterID, By: server.LeadByExternal, State: server.LeadActive, Source: ptr(source), WriterId: ptr("tk-outside"), Etag: s.nextETag(), ChangedAt: ptr(s.now()), ChangedBy: &server.Actor{Kind: server.ActorKindUser, Id: ptr("us-" + Developer)}}
	return nil
}

func leadConflict(c server.LeadConflict, detail string) server.ReplaceClusterLead409ApplicationProblemPlusJSONResponse {
	p := problem(409, detail)
	return server.ReplaceClusterLead409ApplicationProblemPlusJSONResponse{Type: p.Type, Title: p.Title, Status: p.Status, Detail: p.Detail, Conflict: &c}
}

func strOf(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

// notDescribable says what of the cluster's intent a description cannot
// say, or "": nothing when it has a description. s.mu is held.
func (s *Server) notDescribable(clusterID string) string {
	if _, ok := s.descriptions[clusterID]; ok {
		return ""
	}
	var in *server.ClusterIntent
	if v, ok := s.intents[clusterID]; ok {
		cp := clone(*v)
		in = &cp
	}
	var layers []server.IntentLayer
	for _, l := range s.intentLayers[clusterID] {
		layers = append(layers, s.readableLayer(l))
	}
	ex, err := intent.ExportOf(s.clusters[clusterID].Name, in, layers, s.clusterMachines(clusterID))
	if err != nil {
		return err.Error()
	}
	var out []string
	for _, o := range ex.Omitted {
		out = append(out, o.Detail)
	}
	return strings.Join(out, "; ")
}
