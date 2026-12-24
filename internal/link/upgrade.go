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

// Upgrade requests (docs/design/README-link-protocol.md, "Upgrade
// requests"): the owner asks through the API that the agent of a cluster in
// the manage mode upgrade Talos or Kubernetes on the cluster's machines. The
// agent says in its Hello that it runs them (upgrade_requests); the hub
// offers one in the reply of ApplyPoll, only to the session whose Hello said
// the manage mode and upgrade_requests, and only while no apply request or
// agent update of the cluster is open; the agent reports each machine with
// UpgradeProgress, as states and reasons from closed lists. A request the
// agent paused (after its first worker, after a step in step mode, or on a
// held drain) goes on when a caller
// resumes it: the reply of the next poll carries the resume, which names the
// step the agent said it waits before. The pauses a caller asks while the
// request runs (step mode from the next step, or no pause any more) reach the
// agent in the reply to each report it makes, and in the offer.
//
// The report is held against the record as an apply report is: only the
// active session of the active binding is answered, any other is Fenced and
// changes nothing. It writes nothing the protocol's model knows.

// UpgradeProgressPath is the path of the report.
const UpgradeProgressPath = linkv1alpha1connect.AgentLinkUpgradeProgressProcedure

// UpgradeStopHeader is set, to "1", on the refusal of an upgrade report: the
// hub cannot follow a run whose reports it refuses, so the refusal asks the
// agent to stop it, as a taken report's stop does. linkclient reads the same
// name (a test holds the two equal).
const UpgradeStopHeader = "Minosd-Upgrade-Stop"

// UpgradeRequestIDRE is the form of a request's id, as the API makes it.
var UpgradeRequestIDRE = regexp.MustCompile(`^up-[0-9a-f]{24}$`)

// Bounds of an upgrade report: at most maxApplyMachines machines, each with
// an address, two words, a version, a digest and a node UID in their bounds.
const (
	maxUpgradeVersion = 64
	maxUpgradeDigest  = len("sha256:") + 64
	// maxNodeUID is the length of a Kubernetes UID.
	maxNodeUID = 36
	// maxDeletedPods is the most deleted pods a machine names.
	maxDeletedPods = 32
	// maxUpgradeProgressBytes is the largest body of a report: every
	// machine at its bounds with its framing, and the rest of the request.
	// The manifests step is within the rest's 4096.
	maxUpgradeProgressBytes = maxApplyMachines*(maxApplyMachine+2*maxApplyWord+maxUpgradeVersion+maxUpgradeDigest+maxNodeUID+48) + 4096
)

// UpgradeHooks is what Options.Upgrade is: the API's records of upgrade
// requests, read and written inside the link's transactions, after the
// session was held. An error that wraps content.ErrRefused refuses a report
// for what it carries; any other, that the hub could not decide. announce,
// when not nil, is called after the commit.
type UpgradeHooks interface {
	// Hello records, in the Hello's transaction of the session of epoch,
	// whether the agent runs upgrade requests: upgrades is true only when
	// the Hello said the manage mode and upgrade_requests. When it is false
	// the cluster's open request ends: notTaken when the agent was not
	// given it, agentLost when it was. schematic is true only with
	// upgrades, when the Hello also said upgrade_schematic: the agent takes
	// a request's named schematic. kubernetes likewise, when it said
	// upgrade_kubernetes: the agent runs requests of kind kubernetes. steps
	// likewise, when it said upgrade_steps: the agent runs requests in steps
	// and takes the pauses a caller asks while one runs. drainHolds
	// likewise, with steps, when it said upgrade_drain_holds: the agent
	// pauses on a drain disruption budgets hold, names the held pods and
	// deletes the pods a resume picks. checks likewise, when it said
	// upgrade_checks: the agent answers checks of upgrades and takes a
	// request's accepted findings.
	Hello(ctx context.Context, q store.Queries, clusterID string, epoch int64, upgrades, schematic, kubernetes, steps, drainHolds, checks bool, now time.Time) (announce func(), err error)
	// Offer returns the upgrade request to give the cluster's agent in the
	// session of epoch, marked sent, or what a caller asked of the request
	// it runs: the resume of its pause, or pods picked during its wait; or
	// nothing.
	Offer(ctx context.Context, q store.Queries, clusterID string, epoch int64, now time.Time) (offer *linkv1alpha1.UpgradeOffer, resume *linkv1alpha1.UpgradeResume, picks *linkv1alpha1.UpgradeHeldPicks, announce func(), err error)
	// OfferCheck returns the check of an upgrade to give the cluster's
	// agent in the session of epoch, marked checking, or nil for none. Asked
	// only when Offer and the other hooks gave nothing.
	OfferCheck(ctx context.Context, q store.Queries, clusterID string, epoch int64, now time.Time) (offer *linkv1alpha1.UpgradeCheckOffer, announce func(), err error)
	// AnswerCheck keeps the agent's answer to a check: known is false when
	// the cluster has no such check open in the answer's session. An answer
	// that wraps content.ErrRefused is refused for what it carries.
	AnswerCheck(ctx context.Context, q store.Queries, clusterID string, r *linkv1alpha1.UpgradeCheckReportRequest, now time.Time) (known bool, announce func(), err error)
	// Progress keeps a report of the cluster's agent: known is false when
	// the cluster has no such request offered in the report's session;
	// stop says that the agent stops the run (canceled, or no longer
	// followed); pauses is the pauses the request now runs with, for the
	// agent (UNSPECIFIED when unknown or stopping).
	Progress(ctx context.Context, q store.Queries, clusterID string, r *linkv1alpha1.UpgradeProgressRequest, now time.Time) (known, stop bool, pauses linkv1alpha1.UpgradePauses, announce func(), err error)
	// HandedOver records, in the HandOver's transaction of the active
	// session of epoch, that its agent handed the cluster's upgrade request
	// over at a step's boundary: the request, when it runs or waits paused
	// in that session, is given to the next session without waiting for
	// it to go quiet. A request of another cluster, of another session or
	// not open changes nothing.
	HandedOver(ctx context.Context, q store.Queries, clusterID, request string, epoch int64, now time.Time) error
}

// upgradeProgressForm says whether a report is in the form the link takes.
// That its words are of their closed lists, its versions and digests of
// their forms and its machines the cluster's is the hook's to hold.
func upgradeProgressForm(req *linkv1alpha1.UpgradeProgressRequest) bool {
	if req.GetEpoch() == 0 || req.GetEpoch() > math.MaxInt64 || !nameRE.MatchString(req.GetStream()) ||
		!UpgradeRequestIDRE.MatchString(req.GetRequest()) || len(req.GetMachines()) > maxApplyMachines || req.GetRevision() > math.MaxInt64 {
		return false
	}
	switch req.GetPhase() {
	case linkv1alpha1.UpgradePhase_UPGRADE_PHASE_RUNNING, linkv1alpha1.UpgradePhase_UPGRADE_PHASE_PAUSED:
		if req.GetReason() != "" || req.GetRefused() != "" {
			return false
		}
	case linkv1alpha1.UpgradePhase_UPGRADE_PHASE_ENDED:
		if (req.GetReason() != "" && !wordRE.MatchString(req.GetReason())) || (req.GetRefused() != "" && !wordRE.MatchString(req.GetRefused())) {
			return false
		}
	default:
		return false
	}
	// The step a pause waits before comes only with a pause, whole.
	if n := req.GetNext(); n != nil {
		if req.GetPhase() != linkv1alpha1.UpgradePhase_UPGRADE_PHASE_PAUSED || !upgradeStepForm(n) {
			return false
		}
	}
	// The manifests step, whole: its words in their form, a machine in its
	// bound, its times not before the epoch.
	if m := req.GetManifests(); m != nil {
		if !wordRE.MatchString(m.GetState()) || (m.GetReason() != "" && !wordRE.MatchString(m.GetReason())) ||
			len(m.GetMachine()) > maxApplyMachine || m.GetStartedMicros() < 0 || m.GetEndedMicros() < 0 {
			return false
		}
	}
	for _, m := range req.GetMachines() {
		if m.GetMachine() == "" || len(m.GetMachine()) > maxApplyMachine || !wordRE.MatchString(m.GetState()) ||
			(m.GetReason() != "" && !wordRE.MatchString(m.GetReason())) || m.GetStartedMicros() < 0 || m.GetEndedMicros() < 0 ||
			len(m.GetFromVersion()) > maxUpgradeVersion || len(m.GetInstalledDigest()) > maxUpgradeDigest || len(m.GetNodeUid()) > maxNodeUID || len(m.GetDeletedPods()) > maxDeletedPods {
			return false
		}
	}
	return true
}

// upgradeStepForm says whether a step named over the link is in its form:
// an address in its bound and a known part.
func upgradeStepForm(n *linkv1alpha1.UpgradeStep) bool {
	if n.GetMachine() == "" || len(n.GetMachine()) > maxApplyMachine {
		return false
	}
	switch n.GetPart() {
	case linkv1alpha1.UpgradeStepPart_UPGRADE_STEP_PART_MACHINE, linkv1alpha1.UpgradeStepPart_UPGRADE_STEP_PART_CONTROL_PLANE_IMAGES,
		linkv1alpha1.UpgradeStepPart_UPGRADE_STEP_PART_KUBELET, linkv1alpha1.UpgradeStepPart_UPGRADE_STEP_PART_MANIFESTS:
		return true
	}
	return false
}

// upgradeProgress answers an UpgradeProgress of the verified identity.
func (s *Server) upgradeProgress(ctx context.Context, id pki.AgentIdentity, req *linkv1alpha1.UpgradeProgressRequest, remote string) (*linkv1alpha1.UpgradeProgressResponse, error) {
	if s.upgrade == nil || s.apply == nil {
		return nil, s.unimplemented()
	}
	if !upgradeProgressForm(req) {
		err := s.refusedError(ctx, RefusedRequest, id.ClusterID, remote)
		var cerr *connect.Error
		if errors.As(err, &cerr) {
			cerr.Meta().Set(UpgradeStopHeader, "1")
		}
		return nil, err
	}
	unlock, err := s.sessions.lock(ctx, id.ClusterID)
	if err != nil {
		return nil, s.unavailable(ctx, "an upgrade report gave up waiting for another request of its cluster", id.ClusterID, remote, err)
	}
	defer unlock()
	now := s.now()
	var (
		refusal     Refusal
		fenced      bool
		over        bool
		known, stop bool
		pauses      linkv1alpha1.UpgradePauses
		announce    func()
	)
	err = s.store.Write(ctx, func(q store.Queries) error {
		var err error
		known, stop, pauses, announce = false, false, linkv1alpha1.UpgradePauses_UPGRADE_PAUSES_UNSPECIFIED, nil
		if refusal, fenced, over, err = s.callSession(ctx, q, id, req.GetEpoch(), req.GetStream()); err != nil || refusal != "" || fenced {
			return err
		}
		known, stop, pauses, announce, err = s.upgrade.Progress(ctx, q, id.ClusterID, req, now)
		return err
	})
	switch {
	case errors.Is(err, content.ErrRefused):
		s.refused(RefusedReport)
		// The words name a rule, never what the agent sent.
		s.log.WarnContext(ctx, "link: an upgrade report was refused", "reason", string(RefusedReport), "cluster", id.ClusterID, "remote", remote, "rule", err.Error())
		cerr := connect.NewError(connect.CodeInvalidArgument, fmt.Errorf("%s", RefusedReport))
		cerr.Meta().Set(RefusedHeader, string(RefusedReport))
		cerr.Meta().Set(UpgradeStopHeader, "1")
		return nil, cerr
	case err != nil:
		return nil, s.unavailable(ctx, "an upgrade report could not be kept", id.ClusterID, remote, err)
	case refusal != "":
		return nil, s.refusedError(ctx, refusal, id.ClusterID, remote)
	case fenced:
		s.fencedIntent(ctx, "an upgrade report", id.ClusterID, remote, over)
		return &linkv1alpha1.UpgradeProgressResponse{Reply: &linkv1alpha1.UpgradeProgressResponse_Fenced{Fenced: &linkv1alpha1.Fenced{}}}, nil
	}
	s.sessions.hear(id.ClusterID, heard{epoch: int64(req.GetEpoch()), at: now})
	if announce != nil {
		announce()
	}
	if !known {
		s.log.InfoContext(ctx, "link: an upgrade report names no request offered to this session; the agent is told to stop", "cluster", id.ClusterID, "remote", remote)
		return &linkv1alpha1.UpgradeProgressResponse{Reply: &linkv1alpha1.UpgradeProgressResponse_Unknown{Unknown: &linkv1alpha1.UpgradeUnknown{}}}, nil
	}
	return &linkv1alpha1.UpgradeProgressResponse{Reply: &linkv1alpha1.UpgradeProgressResponse_Taken{Taken: &linkv1alpha1.UpgradeProgressTaken{Stop: stop, Pauses: pauses}}}, nil
}

func (l linkService) UpgradeProgress(ctx context.Context, req *connect.Request[linkv1alpha1.UpgradeProgressRequest]) (*connect.Response[linkv1alpha1.UpgradeProgressResponse], error) {
	id, err := l.caller(ctx, req.Peer().Addr)
	if err != nil {
		return nil, err
	}
	resp, err := l.s.upgradeProgress(ctx, id, req.Msg, req.Peer().Addr)
	if err != nil {
		return nil, err
	}
	return connect.NewResponse(resp), nil
}
