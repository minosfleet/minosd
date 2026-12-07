package link

import (
	"context"
	"errors"
	"fmt"
	"math"
	"regexp"
	"time"

	"connectrpc.com/connect"

	"github.com/minosfleet/minosd/internal/link/content"
	"github.com/minosfleet/minosd/internal/link/linkv1alpha1"
	"github.com/minosfleet/minosd/internal/link/linkv1alpha1/linkv1alpha1connect"
	"github.com/minosfleet/minosd/internal/pki"
	"github.com/minosfleet/minosd/internal/store"
)

// Agent updates (docs/design/README-link-protocol.md, "Agent updates"):
// the owner asks through the API that the agent of a cluster in the manage
// mode change the image of its own container to the hub's manage image. The
// hub offers it in the reply of ApplyPoll, only to the session whose Hello
// said the manage mode and agent_updates; the agent says with
// AgentUpdateReport that it changed its image or why it refused. That the
// update is done is told by a later Hello whose agent_image is the new
// image (UpdateHooks.Hello).
//
// The report is held against the record as an apply report is: only the
// active session of the active binding is answered, any other is Fenced
// and changes nothing. It writes nothing the protocol's model knows.

// AgentUpdateReportPath is the path of the report.
const AgentUpdateReportPath = linkv1alpha1connect.AgentLinkAgentUpdateReportProcedure

// AgentUpdateIDRE is the form of an update's id, as the API makes it.
var AgentUpdateIDRE = regexp.MustCompile(`^au-[0-9a-f]{24}$`)

// UpdateHooks is what Options.Update is: the API's records of agent
// updates, read and written inside the link's transactions, after the
// session was held. An error that wraps content.ErrRefused refuses a report
// for what it carries; any other, that the hub could not decide. announce,
// when not nil, is called after the commit.
type UpdateHooks interface {
	// Hello records, in the Hello's transaction of the session of epoch,
	// the image the agent said it runs ("" for none, and always "" outside
	// the manage mode) and whether it takes an agent update in this session
	// (epoch, or 0).
	Hello(ctx context.Context, q store.Queries, clusterID string, epoch int64, manage bool, image string, updatesEpoch int64, now time.Time) (announce func(), err error)
	// Offer returns the agent update to give the cluster's agent in the
	// session of epoch, marked sent, or nil for none.
	Offer(ctx context.Context, q store.Queries, clusterID string, epoch int64, now time.Time) (offer *linkv1alpha1.AgentUpdateOffer, announce func(), err error)
	// Report keeps what the agent did with an update offered in the
	// session of epoch: known is false when the cluster has no such
	// update offered in it.
	Report(ctx context.Context, q store.Queries, clusterID string, epoch int64, request, refused string, now time.Time) (known bool, announce func(), err error)
}

// updateReportForm says whether a report is in the form the link takes.
// That its word is of the closed list is the hook's to hold.
func updateReportForm(req *linkv1alpha1.AgentUpdateReportRequest) bool {
	return req.GetEpoch() != 0 && req.GetEpoch() <= math.MaxInt64 && nameRE.MatchString(req.GetStream()) &&
		AgentUpdateIDRE.MatchString(req.GetRequest()) && (req.GetRefused() == "" || wordRE.MatchString(req.GetRefused()))
}

// agentUpdateReport answers an AgentUpdateReport of the verified identity.
func (s *Server) agentUpdateReport(ctx context.Context, id pki.AgentIdentity, req *linkv1alpha1.AgentUpdateReportRequest, remote string) (*linkv1alpha1.AgentUpdateReportResponse, error) {
	if s.update == nil || s.apply == nil {
		return nil, s.unimplemented()
	}
	if !updateReportForm(req) {
		return nil, s.refusedError(ctx, RefusedRequest, id.ClusterID, remote)
	}
	unlock, err := s.sessions.lock(ctx, id.ClusterID)
	if err != nil {
		return nil, s.unavailable(ctx, "an agent update report gave up waiting for another request of its cluster", id.ClusterID, remote, err)
	}
	defer unlock()
	now := s.now()
	var (
		refusal  Refusal
		fenced   bool
		over     bool
		known    bool
		announce func()
	)
	err = s.store.Write(ctx, func(q store.Queries) error {
		var err error
		known, announce = false, nil
		if refusal, fenced, over, err = s.callSession(ctx, q, id, req.GetEpoch(), req.GetStream()); err != nil || refusal != "" || fenced {
			return err
		}
		known, announce, err = s.update.Report(ctx, q, id.ClusterID, int64(req.GetEpoch()), req.GetRequest(), req.GetRefused(), now)
		return err
	})
	switch {
	case errors.Is(err, content.ErrRefused):
		s.refused(RefusedReport)
		// The words name a rule, never what the agent sent.
		s.log.WarnContext(ctx, "link: an agent update report was refused", "reason", string(RefusedReport), "cluster", id.ClusterID, "remote", remote, "rule", err.Error())
		cerr := connect.NewError(connect.CodeInvalidArgument, fmt.Errorf("%s", RefusedReport))
		cerr.Meta().Set(RefusedHeader, string(RefusedReport))
		return nil, cerr
	case err != nil:
		return nil, s.unavailable(ctx, "an agent update report could not be kept", id.ClusterID, remote, err)
	case refusal != "":
		return nil, s.refusedError(ctx, refusal, id.ClusterID, remote)
	case fenced:
		s.fencedIntent(ctx, "an agent update report", id.ClusterID, remote, over)
		return &linkv1alpha1.AgentUpdateReportResponse{Reply: &linkv1alpha1.AgentUpdateReportResponse_Fenced{Fenced: &linkv1alpha1.Fenced{}}}, nil
	}
	s.sessions.hear(id.ClusterID, heard{epoch: int64(req.GetEpoch()), at: now})
	if announce != nil {
		announce()
	}
	if !known {
		s.log.InfoContext(ctx, "link: an agent update report names no update offered to this session", "cluster", id.ClusterID, "remote", remote)
		return &linkv1alpha1.AgentUpdateReportResponse{Reply: &linkv1alpha1.AgentUpdateReportResponse_Unknown{Unknown: &linkv1alpha1.AgentUpdateUnknown{}}}, nil
	}
	s.log.InfoContext(ctx, "link: the cluster's agent reported an agent update", "cluster", id.ClusterID, "request", req.GetRequest(), "refused", req.GetRefused(), "remote", remote)
	return &linkv1alpha1.AgentUpdateReportResponse{Reply: &linkv1alpha1.AgentUpdateReportResponse_Taken{Taken: &linkv1alpha1.AgentUpdateTaken{}}}, nil
}

func (l linkService) AgentUpdateReport(ctx context.Context, req *connect.Request[linkv1alpha1.AgentUpdateReportRequest]) (*connect.Response[linkv1alpha1.AgentUpdateReportResponse], error) {
	id, err := l.caller(ctx, req.Peer().Addr)
	if err != nil {
		return nil, err
	}
	resp, err := l.s.agentUpdateReport(ctx, id, req.Msg, req.Peer().Addr)
	if err != nil {
		return nil, err
	}
	return connect.NewResponse(resp), nil
}

// joinAnnounce calls both announcements, either of which may be nil.
func joinAnnounce(a, b func()) func() {
	switch {
	case a == nil:
		return b
	case b == nil:
		return a
	}
	return func() { a(); b() }
}
