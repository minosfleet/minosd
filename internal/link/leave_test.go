package link

import (
	"context"
	"errors"
	"testing"
	"time"

	"connectrpc.com/connect"

	"github.com/minosfleet/minosd/internal/link/linkv1alpha1"
	"github.com/minosfleet/minosd/internal/pki"
	"github.com/minosfleet/minosd/internal/store"
)

// The tests of the goodbye ask the server's Leave directly, as an identity
// the certificate check has verified, as the tests of Hello do. The
// conformance tests of the API reach it through the agent's client and
// read what the API shows.

func (s *stand) leave(id pki.AgentIdentity, epoch uint64, stream string) (*linkv1alpha1.LeaveResponse, Refusal) {
	s.t.Helper()
	resp, err := s.server.leave(context.Background(), id, &linkv1alpha1.LeaveRequest{Epoch: epoch, Stream: stream}, "test")
	if err == nil {
		return resp, ""
	}
	var cerr *connect.Error
	if !errors.As(err, &cerr) || cerr.Meta().Get(RefusedHeader) == "" || resp != nil {
		s.t.Fatalf("Leave failed without a reason: %v (answer %v)", err, resp)
	}
	return nil, Refusal(cerr.Meta().Get(RefusedHeader))
}

// attachment is the attachment state the store holds of the cluster.
func (s *stand) attachment(clusterID string) string {
	s.t.Helper()
	var state string
	if err := s.store.Read(context.Background(), func(q store.Queries) error {
		c, err := q.GetCluster(context.Background(), clusterID)
		state = c.AttachmentState
		return err
	}); err != nil {
		s.t.Fatal(err)
	}
	return state
}

// left records the clusters the server says said goodbye.
func (s *stand) left() *[]string {
	var got []string
	s.server.attachment = func(clusterID string) {
		s.mu.Lock()
		defer s.mu.Unlock()
		got = append(got, clusterID)
	}
	return &got
}

// A goodbye of the active session ends the session at once, as its timeout
// would, and records the cluster as detached; nothing else changes. A
// Hello of another stream is then granted at once, not answered Busy for a
// session timeout; the epoch goes on.
func TestAGoodbyeOfTheActiveSessionEndsIt(t *testing.T) {
	s := newStand(t)
	a, e := s.joined("cl-1", "s1")
	s.acked("a snapshot", a.id, chunkOf(e, "s1", "snap-a", 0, 1, 1, member("10.0.0.1", true)))
	s.write(func(ctx context.Context, q store.Queries) error {
		c, err := q.GetCluster(ctx, "cl-1")
		if err != nil {
			return err
		}
		c.AttachmentState = "connected"
		_, err = q.UpdateClusterAttachment(ctx, c)
		return err
	})
	view := s.viewState(a.id, "s1")
	told := s.left()

	resp, reason := s.leave(a.id, e, "s1")
	if reason != "" || resp.GetLeft() == nil {
		t.Fatalf("the goodbye of the active session: %v, refused %q; want Left", resp, reason)
	}
	if got := s.attachment("cl-1"); got != "detached" {
		t.Errorf("the attachment after the goodbye is %q, want detached", got)
	}
	if got := s.sessionState("cl-1"); got != "epoch 1, stream s1; heard nothing" {
		t.Errorf("the session after the goodbye: %s; want its record kept and the timer ended", got)
	}
	if got := s.viewState(a.id, "s1"); got != view {
		t.Errorf("the goodbye changed the view:\n now    %s\n before %s", got, view)
	}
	if len(*told) != 1 || (*told)[0] != "cl-1" {
		t.Errorf("the server told of goodbyes of %v, want cl-1 once", *told)
	}
	// No Busy for a session timeout: the session is over.
	if epoch := s.granted("another stream, at once after the goodbye", a.id, "s2"); epoch != e+1 {
		t.Errorf("the session after the goodbye has epoch %d, want %d", epoch, e+1)
	}
	// The goodbye of the session that ended now changes nothing.
	s.still("the same goodbye again, after a new session", a.id, func() {
		if resp, reason := s.leave(a.id, e, "s1"); reason != "" || resp.GetFenced() == nil {
			t.Errorf("an old session's goodbye: %v, refused %q; want Fenced", resp, reason)
		}
	})
}

// Only the active session may end itself: a goodbye of an older epoch, of
// an epoch nobody was given, of another stream, of a binding that is not
// the active one, or not in the form of one, is refused and changes
// nothing: not the session, its timer, the view, or the attachment (S1,
// S16).
func TestAGoodbyeOfAnotherSessionChangesNothing(t *testing.T) {
	s := newStand(t)
	a, e1 := s.joined("cl-1", "s1")
	e2 := s.granted("the stream's second Hello", a.id, "s1")
	s.acked("a snapshot", a.id, chunkOf(e2, "s1", "snap-a", 0, 1, 1, member("10.0.0.1", true)))
	told := s.left()
	before := s.attachment("cl-1")
	fenced := func(what string, id pki.AgentIdentity, epoch uint64, stream string) {
		t.Helper()
		s.still(what, a.id, func() {
			if resp, reason := s.leave(id, epoch, stream); reason != "" || resp.GetFenced() == nil {
				t.Errorf("%s: %v, refused %q; want Fenced", what, resp, reason)
			}
		})
	}
	refused := func(what string, id pki.AgentIdentity, epoch uint64, stream string, want Refusal) {
		t.Helper()
		s.still(what, a.id, func() {
			if resp, reason := s.leave(id, epoch, stream); reason != want || resp != nil {
				t.Errorf("%s: %v, refused %q; want %q", what, resp, reason, want)
			}
		})
	}
	fenced("a goodbye of the older epoch", a.id, e1, "s1")
	fenced("a goodbye of an epoch nobody was given", a.id, e2+1, "s1")
	fenced("a goodbye of another stream", a.id, e2, "s2")
	refused("a goodbye without an epoch", a.id, 0, "s1", RefusedRequest)
	refused("a goodbye with a stream that is not one", a.id, e2, "s 1", RefusedRequest)
	refused("a goodbye of a binding the hub never made", pki.AgentIdentity{ClusterID: "cl-1", Binding: pki.NewBinding()}, e2, "s1", RefusedUnknown)
	if s.count(RefusedFenced) != 3 {
		t.Errorf("%d Fenced were counted, want 3", s.count(RefusedFenced))
	}
	// A session that holds the record but under another binding: the
	// cluster attached again, and the old agent says goodbye.
	b := s.attach("cl-1")
	s.join(b)
	e3 := s.granted("the new binding's Hello", b.id, "s1")
	s.still("a goodbye of the revoked binding", b.id, func() {
		if resp, reason := s.leave(a.id, e3, "s1"); reason != RefusedRevoked || resp != nil {
			t.Errorf("a goodbye of the revoked binding: %v, refused %q; want %q", resp, reason, RefusedRevoked)
		}
	})
	if got := s.attachment("cl-1"); got != before {
		t.Errorf("refused goodbyes changed the attachment from %q to %q", before, got)
	}
	if len(*told) != 0 {
		t.Errorf("the server told of goodbyes of %v after refusing them all", *told)
	}
}

// setAttachment records the attachment state of a cluster, as an
// enrolment or a publication does.
func (s *stand) setAttachment(clusterID, state string) {
	s.t.Helper()
	s.write(func(ctx context.Context, q store.Queries) error {
		c, err := q.GetCluster(ctx, clusterID)
		if err != nil {
			return err
		}
		c.AttachmentState = state
		_, err = q.UpdateClusterAttachment(ctx, c)
		return err
	})
}

// A goodbye loses to a later Hello: the agent of the binding is back, and
// the cluster is shown as joined again (connected, which the silence rule
// then reads against the last report), announced once. A Hello does not
// touch any other state.
func TestAHelloAfterAGoodbyeShowsTheClusterJoinedAgain(t *testing.T) {
	s := newStand(t)
	a, e := s.joined("cl-1", "s1")
	s.setAttachment("cl-1", "connected")
	told := s.left()
	if resp, reason := s.leave(a.id, e, "s1"); reason != "" || resp.GetLeft() == nil {
		t.Fatalf("the goodbye: %v, refused %q", resp, reason)
	}
	s.granted("the Deployment made again: a new pod's Hello", a.id, "s2")
	if got := s.attachment("cl-1"); got != "connected" {
		t.Errorf("after a Hello that followed the goodbye the attachment is %q, want connected", got)
	}
	if len(*told) != 2 {
		t.Errorf("the server told of %d changes of the attachment, want 2 (the goodbye and the Hello)", len(*told))
	}
	// A Hello of a cluster that is not detached announces nothing.
	s.granted("the same stream again", a.id, "s2")
	if len(*told) != 2 {
		t.Errorf("a Hello of a connected cluster was announced: %d changes", len(*told))
	}
	s.setAttachment("cl-1", "pending")
	s.granted("a Hello of a pending cluster", a.id, "s2")
	if got := s.attachment("cl-1"); got != "pending" {
		t.Errorf("a Hello changed a pending attachment to %q", got)
	}
}

// An enrolled agent that never said Hello has no session to end: Fenced,
// and nothing changes.
func TestAGoodbyeWithoutASessionIsFenced(t *testing.T) {
	s := newStand(t)
	a := s.attach("cl-1")
	s.join(a)
	s.setAttachment("cl-1", "connected")
	told := s.left()
	if resp, reason := s.leave(a.id, 1, "s1"); reason != "" || resp.GetFenced() == nil {
		t.Errorf("a goodbye without a session: %v, refused %q; want Fenced", resp, reason)
	}
	if got := s.sessionState("cl-1"); got != "no record; heard nothing" {
		t.Errorf("the session after a goodbye without one: %s", got)
	}
	if got := s.attachment("cl-1"); got != "connected" || len(*told) != 0 {
		t.Errorf("a goodbye without a session left the attachment %q and %d announcements", got, len(*told))
	}
}

// The same goodbye twice in its session is answered Left both times and
// announced once: the second changes nothing.
func TestAGoodbyeRepeatedInItsSessionIsAnnouncedOnce(t *testing.T) {
	s := newStand(t)
	a, e := s.joined("cl-1", "s1")
	s.setAttachment("cl-1", "connected")
	told := s.left()
	for i := 1; i <= 2; i++ {
		if resp, reason := s.leave(a.id, e, "s1"); reason != "" || resp.GetLeft() == nil {
			t.Errorf("goodbye number %d: %v, refused %q; want Left", i, resp, reason)
		}
	}
	if got := s.attachment("cl-1"); got != "detached" || len(*told) != 1 {
		t.Errorf("after two goodbyes the attachment is %q with %d announcements, want detached and one", got, len(*told))
	}
}

// A session whose timer ran out and that nobody took since is still the
// store's active session: its goodbye is taken, as its chunk would be.
func TestAGoodbyeAfterTheSessionTimedOutIsTaken(t *testing.T) {
	s := newStand(t)
	a, e := s.joined("cl-1", "s1")
	s.setAttachment("cl-1", "connected")
	s.advance(DefaultSessionTimeout + time.Second)
	if resp, reason := s.leave(a.id, e, "s1"); reason != "" || resp.GetLeft() == nil {
		t.Fatalf("a goodbye after the timeout: %v, refused %q; want Left", resp, reason)
	}
	if got := s.attachment("cl-1"); got != "detached" {
		t.Errorf("the attachment is %q, want detached", got)
	}
	if got := s.sessionState("cl-1"); got != "epoch 1, stream s1; heard nothing" {
		t.Errorf("the session: %s", got)
	}
}
