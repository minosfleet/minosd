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
// it goes. It is a courtesy and never a mechanism: nothing waits for it, and
// a goodbye that is lost leaves the session to end by its timeout, as it
// always could.
//
// It is held against the record as a chunk is (H2.0 to H2.2): only the
// active session of the active binding may end itself, and any other is
// Fenced and changes nothing (S1, S16). Taken, it ends the session as its
// timeout would, at once: the timer forgets the session, so a Hello of any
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
		changed  bool
		announce func()
	)
	now := s.now()
	err = s.store.Write(ctx, func(q store.Queries) error {
		refusal, fenced, changed, announce = "", false, false, nil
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
		s.log.InfoContext(ctx, "link: a goodbye was answered Fenced: it is not of the active session", "reason", string(RefusedFenced), "cluster", id.ClusterID, "remote", remote)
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
