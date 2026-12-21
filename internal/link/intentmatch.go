package link

import (
	"context"
	"errors"
	"math"
	"time"

	"github.com/minosfleet/minosd/internal/link/content"
	"github.com/minosfleet/minosd/internal/link/linkv1alpha1"
	"github.com/minosfleet/minosd/internal/link/linkv1alpha1/linkv1alpha1connect"
	"github.com/minosfleet/minosd/internal/pki"
	"github.com/minosfleet/minosd/internal/store"
)

// maxIntentMatches bounds the outcomes of one IntentMatch: a cluster has at
// most 100 layers.
const maxIntentMatches = 100

// maxIntentMatchMachines bounds the machines one outcome names: the agent
// takes a cluster of at most 256 machines.
const maxIntentMatchMachines = 256

// maxIntentMembers bounds the members' outcomes of one IntentMatch: a
// description names at most 1000 machines. A member that matches several
// names at most maxMemberSeveral of them: which machines it is of is not
// one of them, and the owner reads the rest in the cluster.
const (
	maxIntentMembers = 1000
	maxMemberSeveral = 8
)

// IntentMatchPath is the path of the call, and maxIntentMatchBytes the
// largest body it takes: the layers' outcomes within MaxCallBytes, as
// before members, and every member's at its bounds.
const (
	IntentMatchPath     = linkv1alpha1connect.AgentLinkIntentMatchProcedure
	maxIntentMatchBytes = MaxCallBytes + maxIntentMembers*(maxIntentLayer+maxMemberSeveral*(maxIntentMachine+2)+16)
)

// IntentMatchFunc keeps, in the caller's transaction, what the agent of the
// cluster said of the layers that name their machine by keys: changed when
// the intent is not of the version and digest said (nothing kept), and
// what to announce once the transaction is committed. An error that wraps
// content.ErrRefused refuses the call for what it carries.
type IntentMatchFunc func(ctx context.Context, q store.Queries, clusterID string, req *linkv1alpha1.IntentMatchRequest, now time.Time) (changed bool, announce func(), err error)

// IntentMatchWords are the states an agent may say, in the words the hub
// keeps: the protocol's closed list. Any other value is refused.
var IntentMatchWords = map[linkv1alpha1.IntentMatchState]string{
	linkv1alpha1.IntentMatchState_INTENT_MATCH_STATE_MATCHED: store.IntentMatchMatched,
	linkv1alpha1.IntentMatchState_INTENT_MATCH_STATE_NONE:    store.IntentMatchNone,
	linkv1alpha1.IntentMatchState_INTENT_MATCH_STATE_SEVERAL: store.IntentMatchSeveral,
	linkv1alpha1.IntentMatchState_INTENT_MATCH_STATE_UNREAD:  store.IntentMatchUnread,
	// Of a layer that says a role: its one machine is of the other.
	linkv1alpha1.IntentMatchState_INTENT_MATCH_STATE_OTHER_ROLE: store.IntentMatchOtherRole,
}

// intentMatchForm says whether an IntentMatch is in the form the link
// takes: at least one outcome, of a layer or of a member; each layer once
// and each member once, a state of the list, one machine when matched or
// of another role, two to maxIntentMatchMachines when several (a member's
// two to maxMemberSeveral), none otherwise, each named once.
func intentMatchForm(req *linkv1alpha1.IntentMatchRequest) bool {
	if req.GetEpoch() == 0 || req.GetEpoch() > math.MaxInt64 || !nameRE.MatchString(req.GetStream()) ||
		req.GetIntentVersion() == 0 || req.GetIntentVersion() > math.MaxInt64 || !digestRE.MatchString(req.GetIntentDigest()) ||
		len(req.GetOutcomes())+len(req.GetMembers()) == 0 || len(req.GetOutcomes()) > maxIntentMatches || len(req.GetMembers()) > maxIntentMembers {
		return false
	}
	return outcomesForm(req.GetOutcomes(), maxIntentMatchMachines) && outcomesForm(req.GetMembers(), maxMemberSeveral)
}

// outcomesForm is intentMatchForm of one list of outcomes, several naming
// at most most machines.
func outcomesForm(outcomes []*linkv1alpha1.IntentMatchOutcome, most int) bool {
	seen := map[string]bool{}
	for _, o := range outcomes {
		if o.GetLayer() == "" || len(o.GetLayer()) > maxIntentLayer || seen[o.GetLayer()] {
			return false
		}
		seen[o.GetLayer()] = true
		if _, ok := IntentMatchWords[o.GetState()]; !ok {
			return false
		}
		n := len(o.GetMachines())
		switch o.GetState() {
		case linkv1alpha1.IntentMatchState_INTENT_MATCH_STATE_MATCHED, linkv1alpha1.IntentMatchState_INTENT_MATCH_STATE_OTHER_ROLE:
			if n != 1 {
				return false
			}
		case linkv1alpha1.IntentMatchState_INTENT_MATCH_STATE_SEVERAL:
			if n < 2 || n > most {
				return false
			}
		default:
			if n != 0 {
				return false
			}
		}
		named := map[string]bool{}
		for _, m := range o.GetMachines() {
			if m == "" || len(m) > maxIntentMachine || named[m] {
				return false
			}
			named[m] = true
		}
	}
	return true
}

// intentMatch answers an IntentMatch of the verified identity. It is held
// against the record as any call of a session is: only the active session
// of the active binding is taken, any other is Fenced and changes nothing.
func (s *Server) intentMatch(ctx context.Context, id pki.AgentIdentity, req *linkv1alpha1.IntentMatchRequest, remote string) (*linkv1alpha1.IntentMatchResponse, error) {
	if s.intentMatchFn == nil {
		return nil, s.unimplemented()
	}
	if !intentMatchForm(req) {
		return nil, s.refusedError(ctx, RefusedRequest, id.ClusterID, remote)
	}
	unlock, err := s.sessions.lock(ctx, id.ClusterID)
	if err != nil {
		return nil, s.unavailable(ctx, "a match of the intent's layers gave up waiting for another request of its cluster", id.ClusterID, remote, err)
	}
	defer unlock()
	now := s.now()
	var (
		refusal  Refusal
		fenced   bool
		over     bool
		changed  bool
		announce func()
	)
	err = s.store.Write(ctx, func(q store.Queries) error {
		var err error
		changed, announce = false, nil
		if refusal, fenced, over, err = s.callSession(ctx, q, id, req.GetEpoch(), req.GetStream()); err != nil || refusal != "" || fenced {
			return err
		}
		changed, announce, err = s.intentMatchFn(ctx, q, id.ClusterID, req, now)
		return err
	})
	switch {
	case errors.Is(err, content.ErrRefused):
		return nil, s.intentReportRefused(ctx, "a match of the intent's layers", id.ClusterID, remote, err)
	case err != nil:
		return nil, s.unavailable(ctx, "a match of the intent's layers could not be kept", id.ClusterID, remote, err)
	case refusal != "":
		return nil, s.refusedError(ctx, refusal, id.ClusterID, remote)
	case fenced:
		s.fencedIntent(ctx, "a match of the intent's layers", id.ClusterID, remote, over)
		return &linkv1alpha1.IntentMatchResponse{Reply: &linkv1alpha1.IntentMatchResponse_Fenced{Fenced: &linkv1alpha1.Fenced{}}}, nil
	}
	s.sessions.hear(id.ClusterID, heard{epoch: int64(req.GetEpoch()), at: now})
	if changed {
		return &linkv1alpha1.IntentMatchResponse{Reply: &linkv1alpha1.IntentMatchResponse_Changed{Changed: &linkv1alpha1.IntentChanged{}}}, nil
	}
	if announce != nil {
		announce()
	}
	return &linkv1alpha1.IntentMatchResponse{Reply: &linkv1alpha1.IntentMatchResponse_Taken{Taken: &linkv1alpha1.IntentMatchTaken{}}}, nil
}
