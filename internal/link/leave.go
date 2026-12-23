package link

import (
	"context"
	"errors"
	"math"

	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/link/linkv1alpha1"
	"github.com/minosfleet/minosd/internal/pki"
	"github.com/minosfleet/minosd/internal/store"
)

// Leave is the agent's goodbye (docs/design/README-link-protocol.md, "Leave"):
// the agent saw its own Deployment being deleted and ends its session before
// it goes. It is a courtesy: nothing waits for it, and a goodbye that is lost
// leaves the session to end by its timeout, as it always could. One thing
// reads it: a cluster whose agent said goodbye may get an attach link
// (jointoken.AgentBound); after a lost one it is attached with a join token.
//
// It is held against the record as a chunk is (H2.0 to H2.2): only the
// active session of the active binding may end itself, and any other is
// Fenced and changes nothing (S1, S16). A goodbye of a session this process
// took the hand-over of is Fenced too and changes nothing (S17). Taken, it
// ends the session as its timeout would, at once: the timer forgets the
// session, so a Hello of any
// stream is granted without waiting; and in one transaction the cluster's
// attachment is recorded as detached. Nothing else changes: not the epoch,
// not the binding, not the view, and nothing in any cluster. A later
// enrolment, a granted Hello or a published snapshot sets the attachment
// connected again.

// leave answers a Leave of the verified identity.
func (s *Server) leave(ctx context.Context, id pki.AgentIdentity, req *linkv1alpha1.LeaveRequest, remote string) (*linkv1alpha1.LeaveResponse, error) {
	// A request that is not in the form of a Leave changes nothing.
	if req.GetEpoch() == 0 || req.GetEpoch() > math.MaxInt64 || !nameRE.MatchString(req.GetStream()) {
		return nil, s.refusedError(ctx, RefusedRequest, id.ClusterID, remote)
	}
	unlock, err := s.sessions.lock(ctx, id.ClusterID)
	if err != nil {
		return nil, s.unavailable(ctx, "a goodbye gave up waiting for another request of its cluster", id.ClusterID, remote, err)
	}
	defer unlock()

	var (
		refusal  Refusal
		fenced   bool
		over     bool
		changed  bool
		announce func()
	)
	now := s.now()
	err = s.store.Write(ctx, func(q store.Queries) error {
		refusal, fenced, over, changed, announce = "", false, false, false, nil
		// H0.
		var err error
		if refusal, err = bindingRefusal(ctx, q, id); err != nil || refusal != "" {
			return err
		}
		// As H2.1 and H2.2: the epoch, the stream and the binding of the
		// active session, all three.
		sess, err := q.GetLinkSession(ctx, id.ClusterID)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return err
		}
		if err != nil || uint64(sess.Epoch) != req.GetEpoch() || !sess.Stream.Valid || sess.Stream.String != req.GetStream() ||
			!sess.Binding.Valid || sess.Binding.String != string(id.Binding) {
			fenced = true
			return nil
		}
		// S17: a goodbye of a session this process took the hand-over
		// of is a late call of that session like any other.
		if s.sessions.handedOver(id.ClusterID, sess.Epoch) {
			fenced, over = true, true
			return nil
		}
		c, err := q.GetCluster(ctx, id.ClusterID)
		if err != nil {
			// The binding is active, so the cluster is there; a record that
			// says otherwise decides nothing.
			return err
		}
		if c.AttachmentState == string(server.AttachmentStateDetached) {
			return nil
		}
		c.AttachmentState = string(server.AttachmentStateDetached)
		if ok, err := q.UpdateClusterAttachment(ctx, c); err != nil {
			return err
		} else if !ok {
			return errors.New("the cluster's record was not updated")
		}
		changed = true
		if s.goodbye != nil {
			announce, err = s.goodbye(ctx, q, id.ClusterID, sess.Epoch, now)
			return err
		}
		return nil
	})
	switch {
	case err != nil:
		return nil, s.unavailable(ctx, "a goodbye could not be recorded", id.ClusterID, remote, err)
	case refusal != "":
		// S16: a refusal changes nothing, the session timer included.
		return nil, s.refusedError(ctx, refusal, id.ClusterID, remote)
	case fenced:
		// S16: Fenced ends no session and keeps none alive.
		s.refused(RefusedFenced)
		s.log.InfoContext(ctx, "link: a goodbye was answered Fenced: "+fencedWhy(over), "reason", string(RefusedFenced), "cluster", id.ClusterID, "remote", remote)
		return &linkv1alpha1.LeaveResponse{Reply: &linkv1alpha1.LeaveResponse_Fenced{Fenced: &linkv1alpha1.Fenced{}}}, nil
	}
	// Committed. The session ends now, as when its timeout passes: the
	// timer forgets it, and an assembly of it is of no use any more.
	s.sessions.forget(id.ClusterID)
	s.assemblies.drop(id.ClusterID)
	s.log.InfoContext(ctx, "link: the agent said goodbye: its session ended and its cluster is shown as detached", "cluster", id.ClusterID, "epoch", req.GetEpoch(), "remote", remote)
	// A second goodbye of the same session is answered Left again and
	// announces nothing: the state did not change.
	if changed && s.attachment != nil {
		s.attachment(id.ClusterID)
	}
	if announce != nil {
		announce()
	}
	return &linkv1alpha1.LeaveResponse{Reply: &linkv1alpha1.LeaveResponse_Left{Left: &linkv1alpha1.Left{}}}, nil
}

// clearGoodbye records a cluster that its agent said goodbye to as
// connected again, inside the caller's transaction, and reports whether it
// did: the agent of its binding is back. Connected is the state of a joined
// cluster; whether it still reports is computed from its last report.
func clearGoodbye(ctx context.Context, q store.Queries, clusterID string) (bool, error) {
	c, err := q.GetCluster(ctx, clusterID)
	if err != nil || c.AttachmentState != string(server.AttachmentStateDetached) {
		return false, err
	}
	c.AttachmentState = string(server.AttachmentStateConnected)
	if ok, err := q.UpdateClusterAttachment(ctx, c); err != nil {
		return false, err
	} else if !ok {
		return false, errors.New("the cluster's record was not updated")
	}
	return true, nil
}

// forget ends the session timer of a cluster: the hub has heard of no
// session of it, as after the timeout.
func (ss *sessions) forget(clusterID string) {
	ss.mu.Lock()
	defer ss.mu.Unlock()
	delete(ss.last, clusterID)
}

// handOver ends the session timer of a cluster only when what the timer
// holds is of the given epoch (the timer of another session is left as it
// is), and remembers that the epoch was handed over, both at once.
func (ss *sessions) handOver(clusterID string, epoch int64) {
	ss.mu.Lock()
	defer ss.mu.Unlock()
	if h, ok := ss.last[clusterID]; ok && h.epoch == epoch {
		delete(ss.last, clusterID)
	}
	ss.over[clusterID] = epoch
}

// handedOver reports whether this process took a HandOver of the epoch of
// the cluster since it last granted a Hello of the cluster.
func (ss *sessions) handedOver(clusterID string, epoch int64) bool {
	ss.mu.Lock()
	defer ss.mu.Unlock()
	e, ok := ss.over[clusterID]
	return ok && e == epoch
}

// granted forgets the epoch handed over of a cluster: a Hello granted it
// a new one.
func (ss *sessions) granted(clusterID string) {
	ss.mu.Lock()
	defer ss.mu.Unlock()
	delete(ss.over, clusterID)
}

// callSession holds a call of a session against the record, as
// activeSession does, and then against the hand-over: a call of an epoch
// this process took a HandOver for is Fenced although the store still
// names that epoch, so that a call of the pod that handed over, in flight
// or late, neither changes anything nor makes the session timer hear of
// the session again (S17). The caller holds the lock of the cluster's
// session, which handOver holds too, so the hand-over is either wholly
// before the call or wholly after it. HandOver itself is held by
// activeSession alone: the same hand-over again is answered HandedOver.
// over says that the call was Fenced for the hand-over, and is only for
// the log.
func (s *Server) callSession(ctx context.Context, q store.Queries, id pki.AgentIdentity, epoch uint64, stream string) (refusal Refusal, fenced, over bool, err error) {
	refusal, fenced, err = activeSession(ctx, q, id, epoch, stream)
	if err != nil || refusal != "" || fenced {
		return refusal, fenced, false, err
	}
	over = s.sessions.handedOver(id.ClusterID, int64(epoch))
	return "", over, over, nil
}

// HandOver ends a session because its pod gives up the agent's Lease
// (docs/design/README-link-protocol.md, "HandOver"): the pod is stopping
// and its Deployment stays, or another pod took the Lease. Without it the
// next pod's Hello is answered Busy until the session timeout. It is not a
// goodbye: the attachment stays as it is and nothing is announced; the one
// thing written is the mark of an upgrade request it hands over. It is a courtesy and never a mechanism: one that is lost
// leaves the session to end by its timeout, as it always could.
//
// It is held against the record as a goodbye is: only the active session
// of the active binding may end itself, and any other is Fenced and
// changes nothing (S1, S16), so a late hand-over of an older session never
// ends a newer one. Taken, the session timer forgets the session (only
// that epoch) and its assembly is dropped, as a goodbye does; and this
// process remembers the epoch, so that any later call of it but the same
// hand-over is Fenced (S17, callSession) until a Hello of the cluster is
// granted.

// handOver answers a HandOver of the verified identity.
func (s *Server) handOver(ctx context.Context, id pki.AgentIdentity, req *linkv1alpha1.HandOverRequest, remote string) (*linkv1alpha1.HandOverResponse, error) {
	// A request that is not in the form of a hand-over changes nothing.
	if req.GetEpoch() == 0 || req.GetEpoch() > math.MaxInt64 || !nameRE.MatchString(req.GetStream()) ||
		(req.GetUpgradeRequest() != "" && !UpgradeRequestIDRE.MatchString(req.GetUpgradeRequest())) {
		return nil, s.refusedError(ctx, RefusedRequest, id.ClusterID, remote)
	}
	unlock, err := s.sessions.lock(ctx, id.ClusterID)
	if err != nil {
		return nil, s.unavailable(ctx, "a hand-over gave up waiting for another request of its cluster", id.ClusterID, remote, err)
	}
	// The lock is held from the read of the record to the end of the
	// timer: no Hello of the cluster can grant a newer session between
	// them.
	defer unlock()
	var (
		refusal Refusal
		fenced  bool
	)
	check := func(q store.Queries) error {
		var err error
		// H0, then the epoch, the stream and the binding of the active
		// session, all three (as H2.1 and H2.2).
		refusal, fenced, err = activeSession(ctx, q, id, req.GetEpoch(), req.GetStream())
		return err
	}
	if req.GetUpgradeRequest() == "" || s.upgrade == nil {
		err = s.store.Read(ctx, check)
	} else {
		// The pod hands an upgrade request over at a step's boundary: in
		// the same transaction as the check, the request is marked, so
		// that the next session is given it at once (UpgradeHooks).
		err = s.store.Write(ctx, func(q store.Queries) error {
			if err := check(q); err != nil || refusal != "" || fenced {
				return err
			}
			return s.upgrade.HandedOver(ctx, q, id.ClusterID, req.GetUpgradeRequest(), int64(req.GetEpoch()), s.now())
		})
	}
	switch {
	case err != nil:
		return nil, s.unavailable(ctx, "the session of a hand-over could not be read", id.ClusterID, remote, err)
	case refusal != "":
		// S16: a refusal changes nothing, the session timer included.
		return nil, s.refusedError(ctx, refusal, id.ClusterID, remote)
	case fenced:
		// S16: Fenced ends no session and keeps none alive.
		s.refused(RefusedFenced)
		s.log.InfoContext(ctx, "link: a hand-over was answered Fenced: it is not of the active session", "reason", string(RefusedFenced), "cluster", id.ClusterID, "remote", remote)
		return &linkv1alpha1.HandOverResponse{Reply: &linkv1alpha1.HandOverResponse_Fenced{Fenced: &linkv1alpha1.Fenced{}}}, nil
	}
	// The session ends now, as a goodbye ends it. The attachment, the
	// epoch, the binding, the marks and the view stay as they are.
	s.sessions.handOver(id.ClusterID, int64(req.GetEpoch()))
	s.assemblies.drop(id.ClusterID)
	s.log.InfoContext(ctx, "link: the agent's pod gave up the Lease and ended its session; the next pod may take it at once", "cluster", id.ClusterID, "epoch", req.GetEpoch(), "remote", remote)
	return &linkv1alpha1.HandOverResponse{Reply: &linkv1alpha1.HandOverResponse_HandedOver{HandedOver: &linkv1alpha1.HandedOver{}}}, nil
}
