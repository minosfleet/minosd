package link

import (
	"context"
	"math"
	"time"

	"github.com/minosfleet/minosd/internal/link/linkv1alpha1"
	"github.com/minosfleet/minosd/internal/pki"
	"github.com/minosfleet/minosd/internal/store"
)

// ReadFailureFunc keeps, in the caller's transaction, that the agent of the
// cluster could not read it and why (a word of ReadFailureWords), said at
// now; it returns what to announce once the transaction is committed.
type ReadFailureFunc func(ctx context.Context, q store.Queries, clusterID, reason string, now time.Time) (announce func(), err error)

// ReadFailureWords are the reasons an agent may give, in the words the hub
// keeps: the protocol's closed list. Any other value is refused.
var ReadFailureWords = map[linkv1alpha1.ReadFailure]string{
	linkv1alpha1.ReadFailure_READ_FAILURE_TALOS_UNREACHABLE:       "talosUnreachable",
	linkv1alpha1.ReadFailure_READ_FAILURE_NO_MACHINES_LISTED:      "noMachinesListed",
	linkv1alpha1.ReadFailure_READ_FAILURE_NO_DIGEST_KEY:           "noDigestKey",
	linkv1alpha1.ReadFailure_READ_FAILURE_READ_FAILED:             "readFailed",
	linkv1alpha1.ReadFailure_READ_FAILURE_NO_API_SERVER_ADDRESSES: "noAPIServerAddresses",
}

// readFailed answers a ReadFailed of the verified identity. It is held
// against the record as any call of a session is: only the active session
// of the active binding is taken, any other is Fenced and changes nothing.
// Taken, it counts as hearing the session, as a snapshot does.
func (s *Server) readFailed(ctx context.Context, id pki.AgentIdentity, req *linkv1alpha1.ReadFailedRequest, remote string) (*linkv1alpha1.ReadFailedResponse, error) {
	if s.readFailure == nil {
		return nil, s.unimplemented()
	}
	word, known := ReadFailureWords[req.GetReason()]
	if req.GetEpoch() == 0 || req.GetEpoch() > math.MaxInt64 || !nameRE.MatchString(req.GetStream()) || !known {
		return nil, s.refusedError(ctx, RefusedRequest, id.ClusterID, remote)
	}
	unlock, err := s.sessions.lock(ctx, id.ClusterID)
	if err != nil {
		return nil, s.unavailable(ctx, "a word that the agent cannot read its cluster gave up waiting for another request of its cluster", id.ClusterID, remote, err)
	}
	defer unlock()
	now := s.now()
	var (
		refusal  Refusal
		fenced   bool
		over     bool
		announce func()
	)
	err = s.store.Write(ctx, func(q store.Queries) error {
		var err error
		announce = nil
		if refusal, fenced, over, err = s.callSession(ctx, q, id, req.GetEpoch(), req.GetStream()); err != nil || refusal != "" || fenced {
			return err
		}
		announce, err = s.readFailure(ctx, q, id.ClusterID, word, now)
		return err
	})
	switch {
	case err != nil:
		return nil, s.unavailable(ctx, "a word that the agent cannot read its cluster was not kept", id.ClusterID, remote, err)
	case refusal != "":
		return nil, s.refusedError(ctx, refusal, id.ClusterID, remote)
	case fenced:
		s.fencedIntent(ctx, "a word that the agent cannot read its cluster", id.ClusterID, remote, over)
		return &linkv1alpha1.ReadFailedResponse{Reply: &linkv1alpha1.ReadFailedResponse_Fenced{Fenced: &linkv1alpha1.Fenced{}}}, nil
	}
	s.sessions.hear(id.ClusterID, heard{epoch: int64(req.GetEpoch()), at: now})
	if announce != nil {
		announce()
	}
	s.log.InfoContext(ctx, "link: the cluster's agent cannot read its cluster", "cluster", id.ClusterID, "reason", word, "remote", remote)
	return &linkv1alpha1.ReadFailedResponse{Reply: &linkv1alpha1.ReadFailedResponse_Noted{Noted: &linkv1alpha1.ReadFailureNoted{}}}, nil
}
