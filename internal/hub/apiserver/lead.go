package apiserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/auth"
	"github.com/minosfleet/minosd/internal/describe"
	"github.com/minosfleet/minosd/internal/hub/events"
	intent "github.com/minosfleet/minosd/internal/intent/intentview"
	"github.com/minosfleet/minosd/internal/store"
)

// The problem types of a write a lead refuses.
const (
	ledElsewhereType  = "https://minosd.io/problems/led-elsewhere"
	leadNotEqualType  = "https://minosd.io/problems/lead-not-equal"
	hubLeadEtag       = "hub"
	leadIfMatchFailed = "If-Match does not match the current etag: the lead changed since it was read; read it again"
)

// leadOf reads who leads a cluster's configuration: the hub when the lead
// was never changed.
func leadOf(ctx context.Context, q store.Queries, clusterID string) (store.ClusterLead, error) {
	l, err := q.GetClusterLead(ctx, clusterID)
	if errors.Is(err, store.ErrNotFound) {
		return store.ClusterLead{ClusterID: clusterID, LeadBy: store.LeadHub, State: store.LeadActive, Etag: hubLeadEtag}, nil
	}
	return l, err
}

// leadView is a lead as the API shows it; tokenLive says whether the
// writer's token still works, readsText whether the caller may read the
// offer's differences, which name machines' keys of the description.
func leadView(l store.ClusterLead, tokenLive, readsText bool) server.ClusterLead {
	v := server.ClusterLead{ClusterId: l.ClusterID, By: server.LeadBy(l.LeadBy), State: server.LeadState(l.State), Etag: l.Etag}
	if l.LeadBy == store.LeadExternal {
		v.Source, v.WriterId, v.WriterLive = ptr(l.Source), ptr(l.TokenID), ptr(tokenLive)
	}
	if l.OfferFingerprint != "" {
		diffs := []string{}
		_ = json.Unmarshal([]byte(l.OfferDifferences), &diffs)
		if diffs == nil {
			diffs = []string{}
		}
		o := server.LeadOffer{At: store.Time(l.OfferAt), Count: int32(offerCount(diffs)), Differences: []string{}, Taken: l.TakenFingerprint == l.OfferFingerprint}
		if readsText {
			o.Differences = diffs
		}
		v.Offer = &o
	}
	if l.ChangedAt != 0 {
		v.ChangedAt = ptr(store.Time(l.ChangedAt))
		v.ChangedBy = &server.Actor{Kind: server.ActorKind(l.ChangedByKind), Id: store.StringPtr(l.ChangedByID)}
	}
	return v
}

// leadTokenLive says whether the lead's writer token still works.
func (s *Server) leadTokenLive(ctx context.Context, q store.Queries, l store.ClusterLead) (bool, error) {
	if l.TokenID == "" {
		return false, nil
	}
	t, err := q.GetToken(ctx, l.TokenID)
	if errors.Is(err, store.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return store.Time(t.ExpiresAt).After(s.now()), nil
}

// tokenFitsLead says why a token may not be an external writer of the
// cluster, or "": a token of the kind api, limited to the description of
// this one cluster, not expired, created by the caller unless the caller is
// an admin of the fleet (so that nobody binds a token whose secret another
// person holds).
func (s *Server) tokenFitsLead(ctx context.Context, t store.Token, clusterID string) string {
	var ids []string
	_ = json.Unmarshal([]byte(t.ClusterIds), &ids)
	p := auth.From(ctx)
	switch {
	case t.Kind != store.TokenKindAPI || t.LimitedTo != store.TokenLimitDescription:
		return "the token is not limited to a cluster's description: create one with limit description"
	case !slices.Equal(ids, []string{clusterID}):
		return "the token is limited to another cluster's description"
	case !store.Time(t.ExpiresAt).After(s.now()):
		return "the token has expired"
	case !isFleetAdmin(ctx) && (p == nil || t.CreatedBy != p.UserID):
		return "the token was created by someone else: only its creator, or an admin of the fleet, makes it a writer"
	}
	return ""
}

// leadReference is what a move to an external writer waits for: the
// cluster's description, or the export of its intent when it has none.
// omitted lists what the intent holds that a description cannot say.
func leadReference(ctx context.Context, q store.Queries, clusterID string) (ref *describe.Description, omitted []string, err error) {
	row, found, err := getDescription(ctx, q, clusterID)
	if err != nil {
		return nil, nil, err
	}
	var u describe.Upload
	if found {
		if u, err = uploadOfRow(row); err != nil {
			return nil, nil, err
		}
	} else {
		ex, _, err := exportIn(ctx, q, clusterID)
		if errors.Is(err, intent.ErrNoVersions) {
			return nil, []string{err.Error()}, nil
		}
		if err != nil {
			return nil, nil, err
		}
		for _, o := range ex.Omitted {
			omitted = append(omitted, o.Detail)
		}
		if len(omitted) > 0 {
			return nil, omitted, nil
		}
		u = describe.Upload{File: intent.ExportFile}
		for _, f := range ex.Files {
			u.Files = append(u.Files, describe.UploadFile{Path: f.Path, Text: textOf(f.Text)})
		}
	}
	ref, err = describe.ParseUpload(u)
	return ref, nil, err
}

// leadGate is what the cluster's lead says of a write of its description
// by the caller, d the description written (nil for a delete): a problem
// that refuses it, or activate when it is the pending writer's first
// version equal to the reference, which moves the lead to the writer.
func (s *Server) leadGate(ctx context.Context, q store.Queries, ev *events.Batch, clusterID string, d *describe.Description) (refusal *server.Problem, activate bool, err error) {
	l, err := leadOf(ctx, q, clusterID)
	if err != nil || l.LeadBy != store.LeadExternal {
		return nil, false, err
	}
	caller := ""
	if p := auth.From(ctx); p != nil && p.Kind == auth.KindToken {
		caller = p.TokenID
	}
	if l.State == store.LeadActive {
		if d == nil || caller == "" || caller != l.TokenID {
			return ledElsewhere(l), false, nil
		}
		return nil, false, nil
	}
	// Pending: the hub still leads, and only the writer's version is judged.
	if d == nil || caller == "" || caller != l.TokenID {
		return nil, false, nil
	}
	ref, omitted, err := leadReference(ctx, q, clusterID)
	if err != nil {
		return nil, false, err
	}
	if omitted != nil {
		p := problem(409, "the cluster's intent holds what a description cannot say ("+strings.Join(omitted, "; ")+"): the lead stays with the hub; take the lead back, simplify the intent, and move it again")
		p.Type = ptr(leadNotEqualType)
		return &p, false, nil
	}
	diffs := describe.Differences(ref, d)
	if len(diffs) == 0 {
		return nil, true, nil
	}
	// A take holds for the version taken, compared with the reference the
	// person saw it against: a change of the hub's side since voids it.
	fp, refFP := describe.Fingerprint(d), describe.Fingerprint(ref)
	sameOffer := fp == l.OfferFingerprint && refFP == l.OfferReference
	if sameOffer && l.TakenFingerprint == fp {
		return nil, true, nil
	}
	if sameOffer {
		// The same version again: the offer the person reads stays theirs
		// to take, and its etag with it.
		l.OfferAt = store.Micros(s.now())
	} else {
		// The version is kept as an offer a person may take; its text is not.
		raw, err := json.Marshal(diffs)
		if err != nil {
			return nil, false, err
		}
		l.OfferAt, l.OfferDifferences, l.OfferFingerprint, l.OfferReference, l.TakenFingerprint, l.Etag = store.Micros(s.now()), string(raw), fp, refFP, "", newETag()
	}
	if err := q.PutClusterLead(ctx, l); err != nil {
		return nil, false, err
	}
	ev.Publish(server.ResourceKindClusterLead, clusterID, server.Updated, clusterID)
	p := problem(409, "this version differs from what the hub holds, so the lead stays with the hub until a version equal to it arrives, or a person takes this one: "+strings.Join(diffs, "; "))
	p.Type = ptr(leadNotEqualType)
	return &p, false, nil
}

// offerCount is how many ways an offer differed, read back from its
// sentences: the last may say how many more there are.
func offerCount(diffs []string) int {
	n := len(diffs)
	if n > 0 {
		var more int
		if _, err := fmt.Sscanf(diffs[n-1], "and %d more", &more); err == nil {
			return n - 1 + more
		}
	}
	return max(n, 1)
}

// ledElsewhere is the refusal of a write while an external writer leads.
func ledElsewhere(l store.ClusterLead) *server.Problem {
	p := problem(409, fmt.Sprintf("the cluster is led from outside the hub (%s): only its writer's token sends the description; change it there, or take the lead back to the hub", l.Source))
	p.Type = ptr(ledElsewhereType)
	return &p
}

// activateLead moves a pending lead to its writer, in the caller's
// transaction.
func (s *Server) activateLead(ctx context.Context, q store.Queries, ev *events.Batch, clusterID string) error {
	l, err := leadOf(ctx, q, clusterID)
	if err != nil {
		return err
	}
	l.State, l.ChangedAt, l.Etag = store.LeadActive, store.Micros(s.now()), newETag()
	l.OfferAt, l.OfferDifferences, l.OfferFingerprint, l.TakenFingerprint, l.OfferReference = 0, "[]", "", "", ""
	l.ChangedByKind, l.ChangedByID = savedBy(ctx)
	if err := q.PutClusterLead(ctx, l); err != nil {
		return err
	}
	ev.Publish(server.ResourceKindClusterLead, clusterID, server.Updated, clusterID)
	return nil
}

// GetClusterLead reads who leads the cluster's configuration.
func (s *Server) GetClusterLead(ctx context.Context, req server.GetClusterLeadRequestObject) (resp server.GetClusterLeadResponseObject, err error) {
	err = s.store.Read(ctx, func(q store.Queries) error {
		if found, err := clusterExists(ctx, q, req.ClusterId); err != nil || !found {
			resp = server.GetClusterLead404ApplicationProblemPlusJSONResponse(problem(404, "no such cluster"))
			return err
		}
		l, err := leadOf(ctx, q, req.ClusterId)
		if err != nil {
			return err
		}
		live, err := s.leadTokenLive(ctx, q, l)
		if err != nil {
			return err
		}
		v := leadView(l, live, readsText(ctx, req.ClusterId))
		if v.ChangedBy != nil {
			if err := nameActors(ctx, q, v.ChangedBy); err != nil {
				return err
			}
		}
		resp = server.GetClusterLead200JSONResponse{Body: v, Headers: server.GetClusterLead200ResponseHeaders{ETag: quoteETag(v.Etag)}}
		return nil
	})
	return resp, err
}

// ReplaceClusterLead changes who leads. A move to an external writer is
// pending until the writer's first equal version; a move back to the hub
// is at once and deletes the writer's token.
func (s *Server) ReplaceClusterLead(ctx context.Context, req server.ReplaceClusterLeadRequestObject) (resp server.ReplaceClusterLeadResponseObject, err error) {
	body := *req.Body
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
	err = s.write(ctx, func(q store.Queries, ev *events.Batch) error {
		if found, err := clusterExists(ctx, q, req.ClusterId); err != nil || !found {
			resp = server.ReplaceClusterLead404ApplicationProblemPlusJSONResponse(problem(404, "no such cluster"))
			return err
		}
		cur, err := leadOf(ctx, q, req.ClusterId)
		if err != nil {
			return err
		}
		same := cur.LeadBy == string(body.By) && cur.Source == textOf(body.Source) && cur.TokenID == textOf(body.WriterId)
		take := body.TakeOffer != nil && *body.TakeOffer
		answer := func(l store.ClusterLead) error {
			live, err := s.leadTokenLive(ctx, q, l)
			if err != nil {
				return err
			}
			v := leadView(l, live, readsText(ctx, req.ClusterId))
			if v.ChangedBy != nil {
				if err := nameActors(ctx, q, v.ChangedBy); err != nil {
					return err
				}
			}
			resp = server.ReplaceClusterLead200JSONResponse{Body: v, Headers: server.ReplaceClusterLead200ResponseHeaders{ETag: quoteETag(v.Etag)}}
			return nil
		}
		if take && !same {
			resp = leadConflict(server.LeadConflictNoOffer, "takeOffer takes the offer of the lead as it is: send the same by, source and writerId")
			return nil
		}
		if same && !take {
			return answer(cur)
		}
		if !matchesIfMatch(req.Params.IfMatch, cur.Etag) {
			resp = server.ReplaceClusterLead412ApplicationProblemPlusJSONResponse(problem(412, leadIfMatchFailed))
			return nil
		}
		if take {
			// The If-Match above ties the take to the offer the person read:
			// a newer offer changed the etag. "*" names no offer.
			if strings.TrimSpace(string(req.Params.IfMatch)) == "*" {
				resp = server.ReplaceClusterLead412ApplicationProblemPlusJSONResponse(problem(412, "a take names the offer it takes: send the etag read with it, not *"))
				return nil
			}
			if cur.State != store.LeadPending || cur.OfferFingerprint == "" {
				resp = leadConflict(server.LeadConflictNoOffer, "the lead holds no offer to take: it takes one while pending, after its writer sent a version that differed")
				return nil
			}
			ref, omitted, err := leadReference(ctx, q, req.ClusterId)
			if err != nil {
				return err
			}
			if omitted != nil || describe.Fingerprint(ref) != cur.OfferReference {
				resp = leadConflict(server.LeadConflictNoOffer, "the hub's side changed since this offer was compared with it, so its differences no longer hold: have the writer send its version again")
				return nil
			}
			cur.TakenFingerprint, cur.Etag, cur.ChangedAt = cur.OfferFingerprint, newETag(), store.Micros(s.now())
			cur.ChangedByKind, cur.ChangedByID = savedBy(ctx)
			if err := q.PutClusterLead(ctx, cur); err != nil {
				return err
			}
			ev.Publish(server.ResourceKindClusterLead, req.ClusterId, server.Updated, req.ClusterId)
			return answer(cur)
		}
		next := store.ClusterLead{ClusterID: req.ClusterId, LeadBy: string(body.By), State: store.LeadActive, ChangedAt: store.Micros(s.now()), Etag: newETag(), OfferDifferences: "[]"}
		next.ChangedByKind, next.ChangedByID = savedBy(ctx)
		if body.By == server.LeadByExternal {
			t, err := q.GetToken(ctx, *body.WriterId)
			if err != nil && !errors.Is(err, store.ErrNotFound) {
				return err
			}
			why := "no such token"
			if err == nil {
				why = s.tokenFitsLead(ctx, t, req.ClusterId)
			}
			if why != "" {
				resp = leadConflict(server.LeadConflictTokenNotFit, why)
				return nil
			}
			_, omitted, err := leadReference(ctx, q, req.ClusterId)
			if err != nil {
				return err
			}
			if omitted != nil {
				resp = leadConflict(server.LeadConflictNotDescribable, "the cluster's intent holds what a description cannot say: "+strings.Join(omitted, "; "))
				return nil
			}
			next.State, next.Source, next.TokenID = store.LeadPending, *body.Source, *body.WriterId
			// Only a new label for the same writer: the lead stays as it is.
			if cur.LeadBy == store.LeadExternal && cur.TokenID == next.TokenID {
				next.State = cur.State
				next.OfferAt, next.OfferDifferences, next.OfferFingerprint, next.TakenFingerprint, next.OfferReference = cur.OfferAt, cur.OfferDifferences, cur.OfferFingerprint, cur.TakenFingerprint, cur.OfferReference
			}
		}
		// The writer's token goes when the lead leaves it.
		if cur.TokenID != "" && cur.TokenID != next.TokenID {
			if gone, err := q.DeleteToken(ctx, cur.TokenID); err != nil {
				return err
			} else if gone {
				ev.Publish(server.ResourceKindToken, cur.TokenID, server.Deleted, "")
			}
		}
		if err := q.PutClusterLead(ctx, next); err != nil {
			return err
		}
		ev.Publish(server.ResourceKindClusterLead, req.ClusterId, server.Updated, req.ClusterId)
		return answer(next)
	})
	return resp, err
}

// leadConflict is a 409 of the lead, with the word that says which.
func leadConflict(c server.LeadConflict, detail string) server.ReplaceClusterLead409ApplicationProblemPlusJSONResponse {
	p := problem(409, detail)
	return server.ReplaceClusterLead409ApplicationProblemPlusJSONResponse{Type: p.Type, Title: p.Title, Status: p.Status, Detail: p.Detail, Conflict: &c}
}
