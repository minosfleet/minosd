package link

import (
	"context"
	"errors"
	"fmt"
	"math"
	"regexp"

	"connectrpc.com/connect"

	"github.com/minosfleet/minosd/internal/link/content"
	"github.com/minosfleet/minosd/internal/link/linkv1alpha1"
	"github.com/minosfleet/minosd/internal/link/linkv1alpha1/linkv1alpha1connect"
	"github.com/minosfleet/minosd/internal/pki"
	"github.com/minosfleet/minosd/internal/store"
)

// Checks of upgrades: the hub gives one in the answer to a poll, the agent
// looks and answers with UpgradeCheckReport.

// UpgradeCheckReportPath is the path of the answer.
const UpgradeCheckReportPath = linkv1alpha1connect.AgentLinkUpgradeCheckReportProcedure

// UpgradeCheckIDRE is the form of a check's id, as the API makes it.
var UpgradeCheckIDRE = regexp.MustCompile(`^uc-[0-9a-f]{24}$`)

// The bounds of an answer. The agent holds the same numbers of findings
// and manifests.
const (
	maxCheckFindings  = 64
	maxCheckManifests = 256
	maxFindingName    = 256
	maxObjectName     = 253
	// maxUpgradeCheckBytes is the largest body of an answer: every finding
	// on every machine and every manifest, each at its bounds with its
	// framing, and the rest.
	maxUpgradeCheckBytes = maxCheckFindings*(maxFindingName+maxApplyMachines*(maxApplyMachine+4)+32) + maxCheckManifests*(4*maxObjectName+32) + 4096
)

// upgradeCheckNames says whether an answer names its session and its check.
func upgradeCheckNames(req *linkv1alpha1.UpgradeCheckReportRequest) bool {
	return req.GetEpoch() != 0 && req.GetEpoch() <= math.MaxInt64 && nameRE.MatchString(req.GetStream()) && UpgradeCheckIDRE.MatchString(req.GetRequest())
}

// upgradeCheckForm says whether an answer is in the form the link takes.
// That its words are of their closed lists is the hook's to hold.
func upgradeCheckForm(req *linkv1alpha1.UpgradeCheckReportRequest) bool {
	if !upgradeCheckNames(req) || len(req.GetFindings()) > maxCheckFindings || len(req.GetManifests()) > maxCheckManifests ||
		(req.GetRefused() != "" && !wordRE.MatchString(req.GetRefused())) || len(req.GetMachine()) > maxApplyMachine {
		return false
	}
	if req.GetTimedOut() && (req.GetRefused() != "" || req.GetMachine() != "" || len(req.GetFindings()) > 0 || len(req.GetManifests()) > 0 ||
		req.GetFindingsMore() || req.GetManifestsMore() || req.GetManifestsRead()) {
		return false
	}
	if !req.GetManifestsRead() && (len(req.GetManifests()) > 0 || req.GetManifestsMore()) {
		return false
	}
	for _, f := range req.GetFindings() {
		if len(f.GetKind())+len(f.GetComponent())+len(f.GetValue())+2 > maxFindingName || len(f.GetMachines()) > maxApplyMachines {
			return false
		}
		for _, m := range f.GetMachines() {
			if m == "" || len(m) > maxApplyMachine {
				return false
			}
		}
	}
	for _, m := range req.GetManifests() {
		if !wordRE.MatchString(m.GetAction()) || max(len(m.GetGroup()), len(m.GetKind()), len(m.GetNamespace()), len(m.GetName())) > maxObjectName {
			return false
		}
	}
	return true
}

// upgradeCheckReport answers an UpgradeCheckReport of the verified identity.
func (s *Server) upgradeCheckReport(ctx context.Context, id pki.AgentIdentity, req *linkv1alpha1.UpgradeCheckReportRequest, remote string) (*linkv1alpha1.UpgradeCheckReportResponse, error) {
	if s.upgrade == nil || s.apply == nil {
		return nil, s.unimplemented()
	}
	if !upgradeCheckForm(req) {
		return nil, s.refusedError(ctx, RefusedRequest, id.ClusterID, remote)
	}
	unlock, err := s.sessions.lock(ctx, id.ClusterID)
	if err != nil {
		return nil, s.unavailable(ctx, "the answer to a check of an upgrade gave up waiting for another request of its cluster", id.ClusterID, remote, err)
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
		known, announce, err = s.upgrade.AnswerCheck(ctx, q, id.ClusterID, req, now)
		return err
	})
	switch {
	case errors.Is(err, content.ErrRefused):
		s.refused(RefusedReport)
		// The words name a rule, never what the agent sent.
		s.log.WarnContext(ctx, "link: the answer to a check of an upgrade was refused", "reason", string(RefusedReport), "cluster", id.ClusterID, "remote", remote, "rule", err.Error())
		cerr := connect.NewError(connect.CodeInvalidArgument, fmt.Errorf("%s", RefusedReport))
		cerr.Meta().Set(RefusedHeader, string(RefusedReport))
		return nil, cerr
	case err != nil:
		return nil, s.unavailable(ctx, "the answer to a check of an upgrade could not be kept", id.ClusterID, remote, err)
	case refusal != "":
		return nil, s.refusedError(ctx, refusal, id.ClusterID, remote)
	case fenced:
		s.fencedIntent(ctx, "the answer to a check of an upgrade", id.ClusterID, remote, over)
		return &linkv1alpha1.UpgradeCheckReportResponse{Reply: &linkv1alpha1.UpgradeCheckReportResponse_Fenced{Fenced: &linkv1alpha1.Fenced{}}}, nil
	}
	s.sessions.hear(id.ClusterID, heard{epoch: int64(req.GetEpoch()), at: now})
	if announce != nil {
		announce()
	}
	if !known {
		s.log.InfoContext(ctx, "link: an answer names no check of an upgrade open in this session", "cluster", id.ClusterID, "remote", remote)
		return &linkv1alpha1.UpgradeCheckReportResponse{Reply: &linkv1alpha1.UpgradeCheckReportResponse_Unknown{Unknown: &linkv1alpha1.UpgradeCheckUnknown{}}}, nil
	}
	return &linkv1alpha1.UpgradeCheckReportResponse{Reply: &linkv1alpha1.UpgradeCheckReportResponse_Taken{Taken: &linkv1alpha1.UpgradeCheckTaken{}}}, nil
}

func (l linkService) UpgradeCheckReport(ctx context.Context, req *connect.Request[linkv1alpha1.UpgradeCheckReportRequest]) (*connect.Response[linkv1alpha1.UpgradeCheckReportResponse], error) {
	id, err := l.caller(ctx, req.Peer().Addr)
	if err != nil {
		return nil, err
	}
	resp, err := l.s.upgradeCheckReport(ctx, id, req.Msg, req.Peer().Addr)
	if err != nil {
		return nil, err
	}
	return connect.NewResponse(resp), nil
}
