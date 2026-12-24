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

// ApplyPoll and ApplyProgress (docs/design/README-link-protocol.md, "Apply
// requests"): an agent in the manage mode asks for the next apply request
// of its own cluster, which the owner made through the API, and reports the
// machines of the one it runs, as states and reasons from closed lists.
//
// These and UpgradeProgress are the only calls whose answer asks the agent
// to do something: an offer (of an apply request, an agent update or an
// upgrade request), a resume, and "stop". The hub makes an offer only to
// the session whose
// Hello said the manage mode (ApplyHooks.Offer reads the mode the Hello
// recorded); the agent runs one only in the manage mode, which the owner
// sets in the cluster.
//
// Both are held against the record as a chunk is (H2.0 to H2.2): only the
// active session of the active binding is answered, any other is Fenced
// and changes nothing (S1, S16). A taken call is heard by the session
// timer. Neither writes anything the protocol's model knows: a request is
// a row of the API, written in the call's own transaction.
//
// A hub that is not given Options.Apply answers both "unimplemented", as a
// hub of a version without them does, and its sessions do not say
// apply_requests, so that an agent never asks it.

// Bounds of a report. It holds at most maxApplyMachines machines (the
// engine's bound: the agent reads no more machines of a cluster), each with
// an address, a state and a reason in their bounds.
//
// A machine's log holds at most maxApplySteps steps, each with words, an
// address and at most maxApplyStepPaths paths of the intent, on a built
// step only; the paths of a report hold at most maxApplyPathBytes bytes
// together (the agent's bounds, apply.MaxSteps, MaxStepPaths and
// MaxPathBytes; a test holds them equal).
const (
	maxApplyMachines  = 256
	maxApplyMachine   = 64
	maxApplyWord      = 32
	maxApplySteps     = 16
	maxApplyStepPaths = 16
	maxApplyPathBytes = 128 << 10
	// The bounds of one path: the intent's (internal/intent).
	maxApplyDocument = 256
	maxApplyPath     = 1024
	// maxApplySeconds bounds a step's seconds: a day, far past any window.
	maxApplySeconds = 24 * 60 * 60
	// maxApplyStepBytes is a step at its bounds, its paths left aside.
	maxApplyStepBytes = 4*maxApplyWord + maxApplyMachine + 48
	// maxApplyProgressBytes is the largest body of a report: every machine
	// at its bounds with its log, the paths with their framing, and the
	// rest of the request.
	maxApplyProgressBytes = maxApplyMachines*(maxApplyMachine+2*maxApplyWord+48+maxApplySteps*maxApplyStepBytes) +
		maxApplyPathBytes + maxApplyMachines*maxApplySteps*maxApplyStepPaths*8 + 4096
)

// ApplyPollPath and ApplyProgressPath are the paths of the two calls.
const (
	ApplyPollPath     = linkv1alpha1connect.AgentLinkApplyPollProcedure
	ApplyProgressPath = linkv1alpha1connect.AgentLinkApplyProgressProcedure
)

// ApplyStopHeader is set, to "1", on the refusal of an apply report: the
// hub cannot follow a run whose reports it refuses, so the refusal asks
// the agent to stop it, as a taken report's stop does. linkclient reads the
// same name (a test holds the two equal).
const ApplyStopHeader = "Minosd-Apply-Stop"

// ApplyRequestIDRE is the form of a request's id, as the API makes it.
var ApplyRequestIDRE = regexp.MustCompile(`^ar-[0-9a-f]{24}$`)

// wordRE is the form of a state or a reason: a word of a closed list. The
// hook holds it to the list.
var wordRE = regexp.MustCompile(`^[A-Za-z]{1,32}$`)

// ApplyHooks is what Options.Apply is: the API's records of apply
// requests, read and written inside the link's transactions, after the
// session was held. An error that wraps content.ErrRefused refuses a
// report for what it carries; any other, that the hub could not decide.
// announce, when not nil, is called after the commit.
type ApplyHooks interface {
	// Mode records the agent's mode as a granted Hello said it, in the
	// Hello's transaction: manage is false for an agent that said observe
	// or nothing; chooses, that it takes a request limited to chosen
	// machines; layersEpoch, in either mode, the epoch of the session this
	// Hello opens when it says that the agent takes an intent's targeted
	// layers, 0 when it does not; removalsEpoch the same for its removals;
	// batchesEpoch the same, in the manage mode only, for batches. A
	// cluster whose agent says observe has its unfinished requests failed.
	Mode(ctx context.Context, q store.Queries, clusterID string, manage, chooses bool, layersEpoch, removalsEpoch, batchesEpoch int64, now time.Time) (announce func(), err error)
	// Offer returns the request to give the cluster's agent, marked sent,
	// or nil for none: only to an agent whose mode is manage. An offer
	// with machines is a request limited to them, given only to an agent
	// that said it takes one, and sent in the reply of its own (chosen).
	// A request offered in another session than epoch is not offered
	// again: it fails.
	Offer(ctx context.Context, q store.Queries, clusterID string, epoch int64, now time.Time) (offer *linkv1alpha1.ApplyOffer, announce func(), err error)
	// Takeover returns the running request whose session is gone, marked
	// given to the session of epoch, with Takeover and the last report the
	// hub took; nil for none. Asked, before Offer, only of a poll that
	// said it takes one over.
	Takeover(ctx context.Context, q store.Queries, clusterID string, epoch int64, now time.Time) (offer *linkv1alpha1.ApplyOffer, announce func(), err error)
	// Progress keeps a report of the cluster's agent: known is false when
	// the cluster has no such request; stop says that the agent stops the
	// run (canceled, or no longer followed).
	Progress(ctx context.Context, q store.Queries, clusterID string, r *linkv1alpha1.ApplyProgressRequest, now time.Time) (known, stop bool, announce func(), err error)
}

// applyPoll answers an ApplyPoll of the verified identity: a request of its
// own cluster, and of no other.
func (s *Server) applyPoll(ctx context.Context, id pki.AgentIdentity, req *linkv1alpha1.ApplyPollRequest, remote string) (*linkv1alpha1.ApplyPollResponse, error) {
	if s.apply == nil {
		return nil, s.unimplemented()
	}
	if req.GetEpoch() == 0 || req.GetEpoch() > math.MaxInt64 || !nameRE.MatchString(req.GetStream()) {
		return nil, s.refusedError(ctx, RefusedRequest, id.ClusterID, remote)
	}
	unlock, err := s.sessions.lock(ctx, id.ClusterID)
	if err != nil {
		return nil, s.unavailable(ctx, "a poll for apply requests gave up waiting for another request of its cluster", id.ClusterID, remote, err)
	}
	defer unlock()
	now := s.now()
	var (
		refusal  Refusal
		fenced   bool
		over     bool
		offer    *linkv1alpha1.ApplyOffer
		update   *linkv1alpha1.AgentUpdateOffer
		upgrade  *linkv1alpha1.UpgradeOffer
		resume   *linkv1alpha1.UpgradeResume
		picks    *linkv1alpha1.UpgradeHeldPicks
		check    *linkv1alpha1.UpgradeCheckOffer
		announce func()
	)
	err = s.store.Write(ctx, func(q store.Queries) error {
		var err error
		offer, update, upgrade, resume, picks, check, announce = nil, nil, nil, nil, nil, nil, nil
		if refusal, fenced, over, err = s.callSession(ctx, q, id, req.GetEpoch(), req.GetStream()); err != nil || refusal != "" || fenced {
			return err
		}
		if req.GetTakesTakeover() {
			if offer, announce, err = s.apply.Takeover(ctx, q, id.ClusterID, int64(req.GetEpoch()), now); err != nil || offer != nil {
				return err
			}
		}
		var offered func()
		if offer, offered, err = s.apply.Offer(ctx, q, id.ClusterID, int64(req.GetEpoch()), now); err != nil || offer != nil {
			announce = joinAnnounce(announce, offered)
			return err
		}
		announce = joinAnnounce(announce, offered)
		if s.update != nil {
			// An agent update only when no apply request is given: the
			// agent asks again after its run, and its pod is replaced by
			// the update.
			var updated func()
			if update, updated, err = s.update.Offer(ctx, q, id.ClusterID, int64(req.GetEpoch()), now); err != nil {
				return err
			}
			announce = joinAnnounce(announce, updated)
			if update != nil {
				return nil
			}
		}
		if s.upgrade != nil {
			// An upgrade request, or its resume, only when neither of the
			// others is given; the hook holds that none of them is open.
			var upgraded func()
			if upgrade, resume, picks, upgraded, err = s.upgrade.Offer(ctx, q, id.ClusterID, int64(req.GetEpoch()), now); err != nil {
				return err
			}
			announce = joinAnnounce(announce, upgraded)
			if upgrade == nil && resume == nil && picks == nil {
				var checked func()
				if check, checked, err = s.upgrade.OfferCheck(ctx, q, id.ClusterID, int64(req.GetEpoch()), now); err != nil {
					return err
				}
				announce = joinAnnounce(announce, checked)
			}
		}
		return nil
	})
	switch {
	case err != nil:
		return nil, s.unavailable(ctx, "the apply requests could not be read", id.ClusterID, remote, err)
	case refusal != "":
		return nil, s.refusedError(ctx, refusal, id.ClusterID, remote)
	case fenced:
		s.fencedIntent(ctx, "a poll for apply requests", id.ClusterID, remote, over)
		return &linkv1alpha1.ApplyPollResponse{Reply: &linkv1alpha1.ApplyPollResponse_Fenced{Fenced: &linkv1alpha1.Fenced{}}}, nil
	}
	s.sessions.hear(id.ClusterID, heard{epoch: int64(req.GetEpoch()), at: now})
	if announce != nil {
		announce()
	}
	if update != nil {
		s.log.InfoContext(ctx, "link: an agent update was given to the cluster's agent", "cluster", id.ClusterID, "request", update.GetRequest(), "image", update.GetImage(), "remote", remote)
		return &linkv1alpha1.ApplyPollResponse{Reply: &linkv1alpha1.ApplyPollResponse_Update{Update: update}}, nil
	}
	if upgrade != nil {
		s.log.InfoContext(ctx, "link: an upgrade request was given to the cluster's agent", "cluster", id.ClusterID, "request", upgrade.GetRequest(),
			"toVersion", upgrade.GetToVersion(), "machines", len(upgrade.GetMachines()), "takeover", upgrade.GetTakeover(), "remote", remote)
		return &linkv1alpha1.ApplyPollResponse{Reply: &linkv1alpha1.ApplyPollResponse_Upgrade{Upgrade: upgrade}}, nil
	}
	if resume != nil {
		s.log.InfoContext(ctx, "link: the resume of an upgrade request was given to the cluster's agent", "cluster", id.ClusterID, "request", resume.GetRequest(), "remote", remote)
		return &linkv1alpha1.ApplyPollResponse{Reply: &linkv1alpha1.ApplyPollResponse_UpgradeResume{UpgradeResume: resume}}, nil
	}
	if picks != nil {
		s.log.DebugContext(ctx, "link: pods picked during the wait of an upgrade request were given to the cluster's agent", "cluster", id.ClusterID, "request", picks.GetRequest(), "pods", len(picks.GetPicks()), "remote", remote)
		return &linkv1alpha1.ApplyPollResponse{Reply: &linkv1alpha1.ApplyPollResponse_UpgradeHeldPicks{UpgradeHeldPicks: picks}}, nil
	}
	if check != nil {
		s.log.InfoContext(ctx, "link: a check of an upgrade was given to the cluster's agent", "cluster", id.ClusterID, "request", check.GetRequest(), "toVersion", check.GetToVersion(), "remote", remote)
		return &linkv1alpha1.ApplyPollResponse{Reply: &linkv1alpha1.ApplyPollResponse_UpgradeCheck{UpgradeCheck: check}}, nil
	}
	if offer == nil {
		return &linkv1alpha1.ApplyPollResponse{Reply: &linkv1alpha1.ApplyPollResponse_None{None: &linkv1alpha1.NoApply{}}}, nil
	}
	s.log.InfoContext(ctx, "link: an apply request was given to the cluster's agent", "cluster", id.ClusterID, "request", offer.GetRequest(),
		"intentVersion", offer.GetIntentVersion(), "chosenMachines", len(offer.GetMachines()), "remote", remote)
	if len(offer.GetMachines()) > 0 {
		// A reply of its own: an agent that does not know it runs nothing,
		// never every machine.
		return &linkv1alpha1.ApplyPollResponse{Reply: &linkv1alpha1.ApplyPollResponse_Chosen{Chosen: offer}}, nil
	}
	return &linkv1alpha1.ApplyPollResponse{Reply: &linkv1alpha1.ApplyPollResponse_Offer{Offer: offer}}, nil
}

// applyProgressForm says whether a report is in the form the link takes.
// That its states and reasons are of their closed lists is the hook's to
// hold.
func applyProgressForm(req *linkv1alpha1.ApplyProgressRequest) bool {
	if req.GetEpoch() == 0 || req.GetEpoch() > math.MaxInt64 || !nameRE.MatchString(req.GetStream()) ||
		!ApplyRequestIDRE.MatchString(req.GetRequest()) || len(req.GetMachines()) > maxApplyMachines {
		return false
	}
	switch req.GetPhase() {
	case linkv1alpha1.ApplyPhase_APPLY_PHASE_RUNNING:
		if req.GetRefused() != "" {
			return false
		}
	case linkv1alpha1.ApplyPhase_APPLY_PHASE_ENDED:
		if req.GetRefused() != "" && (!wordRE.MatchString(req.GetRefused()) || len(req.GetMachines()) != 0) {
			return false
		}
	default:
		return false
	}
	pathBytes := 0
	for _, m := range req.GetMachines() {
		if m.GetMachine() == "" || len(m.GetMachine()) > maxApplyMachine || !wordRE.MatchString(m.GetState()) ||
			(m.GetReason() != "" && !wordRE.MatchString(m.GetReason())) || m.GetStartedMicros() < 0 || m.GetEndedMicros() < 0 ||
			len(m.GetSteps()) > maxApplySteps {
			return false
		}
		for _, st := range m.GetSteps() {
			n, ok := applyLogStepForm(st)
			if !ok {
				return false
			}
			pathBytes += n
		}
	}
	return pathBytes <= maxApplyPathBytes
}

// applyLogStepForm says whether a step of a machine's log is in the form
// the link takes, and the bytes of its paths. That its words are of their
// closed lists, and its paths the intent's, is the hook's to hold.
func applyLogStepForm(st *linkv1alpha1.ApplyLogStep) (pathBytes int, ok bool) {
	if !wordRE.MatchString(st.GetStep()) || !wordRE.MatchString(st.GetOutcome()) || st.GetAtMicros() <= 0 ||
		(st.GetReason() != "" && !wordRE.MatchString(st.GetReason())) ||
		(st.GetGate() != "" && !wordRE.MatchString(st.GetGate())) ||
		len(st.GetGateMachine()) > maxApplyMachine || (st.GetGateMachine() != "" && st.GetGate() == "") ||
		st.GetSeconds() > maxApplySeconds || len(st.GetPaths()) > maxApplyStepPaths {
		return 0, false
	}
	for _, p := range st.GetPaths() {
		// An empty path is in form: released agents name a document their
		// change adds so, and the hook leaves it out of the log.
		if p.GetDocument() == "" || len(p.GetDocument()) > maxApplyDocument || len(p.GetPath()) > maxApplyPath {
			return 0, false
		}
		pathBytes += len(p.GetDocument()) + len(p.GetPath())
	}
	return pathBytes, true
}

// applyProgress answers an ApplyProgress of the verified identity.
func (s *Server) applyProgress(ctx context.Context, id pki.AgentIdentity, req *linkv1alpha1.ApplyProgressRequest, remote string) (*linkv1alpha1.ApplyProgressResponse, error) {
	if s.apply == nil {
		return nil, s.unimplemented()
	}
	if !applyProgressForm(req) {
		err := s.refusedError(ctx, RefusedRequest, id.ClusterID, remote)
		var cerr *connect.Error
		if errors.As(err, &cerr) {
			cerr.Meta().Set(ApplyStopHeader, "1")
		}
		return nil, err
	}
	unlock, err := s.sessions.lock(ctx, id.ClusterID)
	if err != nil {
		return nil, s.unavailable(ctx, "an apply report gave up waiting for another request of its cluster", id.ClusterID, remote, err)
	}
	defer unlock()
	now := s.now()
	var (
		refusal     Refusal
		fenced      bool
		over        bool
		known, stop bool
		announce    func()
	)
	err = s.store.Write(ctx, func(q store.Queries) error {
		var err error
		known, stop, announce = false, false, nil
		if refusal, fenced, over, err = s.callSession(ctx, q, id, req.GetEpoch(), req.GetStream()); err != nil || refusal != "" || fenced {
			return err
		}
		known, stop, announce, err = s.apply.Progress(ctx, q, id.ClusterID, req, now)
		return err
	})
	switch {
	case errors.Is(err, content.ErrRefused):
		s.refused(RefusedReport)
		// The words name a rule, never what the agent sent.
		s.log.WarnContext(ctx, "link: an apply report was refused", "reason", string(RefusedReport), "cluster", id.ClusterID, "remote", remote, "rule", err.Error())
		cerr := connect.NewError(connect.CodeInvalidArgument, fmt.Errorf("%s", RefusedReport))
		cerr.Meta().Set(RefusedHeader, string(RefusedReport))
		cerr.Meta().Set(ApplyStopHeader, "1")
		return nil, cerr
	case err != nil:
		return nil, s.unavailable(ctx, "an apply report could not be kept", id.ClusterID, remote, err)
	case refusal != "":
		return nil, s.refusedError(ctx, refusal, id.ClusterID, remote)
	case fenced:
		s.fencedIntent(ctx, "an apply report", id.ClusterID, remote, over)
		return &linkv1alpha1.ApplyProgressResponse{Reply: &linkv1alpha1.ApplyProgressResponse_Fenced{Fenced: &linkv1alpha1.Fenced{}}}, nil
	}
	s.sessions.hear(id.ClusterID, heard{epoch: int64(req.GetEpoch()), at: now})
	if announce != nil {
		announce()
	}
	if !known {
		s.log.InfoContext(ctx, "link: an apply report names no request of its cluster; the agent is told to stop", "cluster", id.ClusterID, "remote", remote)
		return &linkv1alpha1.ApplyProgressResponse{Reply: &linkv1alpha1.ApplyProgressResponse_Unknown{Unknown: &linkv1alpha1.ApplyUnknown{}}}, nil
	}
	return &linkv1alpha1.ApplyProgressResponse{Reply: &linkv1alpha1.ApplyProgressResponse_Taken{Taken: &linkv1alpha1.ApplyProgressTaken{Stop: stop}}}, nil
}
