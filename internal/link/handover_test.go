package link

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"connectrpc.com/connect"

	"github.com/minosfleet/minosd/internal/link/linkclient"
	"github.com/minosfleet/minosd/internal/link/linkv1alpha1"
	"github.com/minosfleet/minosd/internal/pki"
	"github.com/minosfleet/minosd/internal/store"
)

// The tests of the hand-over ask the server's HandOver directly, as an
// identity the certificate check has verified, as the tests of Leave do;
// one goes through the agent's client and the network.

func (s *stand) handOver(id pki.AgentIdentity, epoch uint64, stream string) (*linkv1alpha1.HandOverResponse, Refusal) {
	s.t.Helper()
	resp, err := s.server.handOver(context.Background(), id, &linkv1alpha1.HandOverRequest{Epoch: epoch, Stream: stream}, "test")
	if err == nil {
		return resp, ""
	}
	var cerr *connect.Error
	if !errors.As(err, &cerr) || cerr.Meta().Get(RefusedHeader) == "" || resp != nil {
		s.t.Fatalf("HandOver failed without a reason: %v (answer %v)", err, resp)
	}
	return nil, Refusal(cerr.Meta().Get(RefusedHeader))
}

// goodbyes counts the goodbyes the server records (the hook that writes
// the notification of a goodbye).
func (s *stand) goodbyes() *int {
	n := new(int)
	s.server.goodbye = func(context.Context, store.Queries, string, int64, time.Time) (func(), error) {
		s.mu.Lock()
		defer s.mu.Unlock()
		*n++
		return nil, nil
	}
	return n
}

// A hand-over of the active session ends it at once, as its timeout would:
// the next pod's Hello, on another stream, is granted at once and not
// answered Busy. It is not a goodbye: the attachment stays as it was, no
// goodbye is recorded or announced, and the view, the epoch and the record
// of the session stay as they are.
func TestAHandOverOfTheActiveSessionEndsIt(t *testing.T) {
	s := newStand(t)
	a, e := s.joined("cl-1", "s1")
	s.acked("a snapshot", a.id, chunkOf(e, "s1", "snap-a", 0, 1, 1, member("10.0.0.1", true)))
	s.setAttachment("cl-1", "connected")
	view := s.viewState(a.id, "s1")
	told, goodbyes := s.left(), s.goodbyes()
	// Without the hand-over the next pod waits for the timeout.
	s.busy("another stream while the session is live", a.id, "s2")

	resp, reason := s.handOver(a.id, e, "s1")
	if reason != "" || resp.GetHandedOver() == nil {
		t.Fatalf("the hand-over of the active session: %v, refused %q; want HandedOver", resp, reason)
	}
	if got := s.sessionState("cl-1"); got != "epoch 1, stream s1; heard nothing" {
		t.Errorf("the session after the hand-over: %s; want its record kept and the timer ended", got)
	}
	if got := s.attachment("cl-1"); got != "connected" {
		t.Errorf("the attachment after the hand-over is %q, want connected: a hand-over is not a goodbye", got)
	}
	if len(*told) != 0 || *goodbyes != 0 {
		t.Errorf("the hand-over was announced %d times and recorded %d goodbyes; want neither", len(*told), *goodbyes)
	}
	if got := s.viewState(a.id, "s1"); got != view {
		t.Errorf("the hand-over changed the view:\n now    %s\n before %s", got, view)
	}
	if epoch := s.granted("another stream, at once after the hand-over", a.id, "s2"); epoch != e+1 {
		t.Errorf("the session after the hand-over has epoch %d, want %d", epoch, e+1)
	}
	if got := s.attachment("cl-1"); got != "connected" || len(*told) != 0 {
		t.Errorf("the next Hello left the attachment %q with %d announcements", got, len(*told))
	}
	// The hand-over of the session that ended now changes nothing.
	s.still("the same hand-over again, after a new session", a.id, func() {
		if resp, reason := s.handOver(a.id, e, "s1"); reason != "" || resp.GetFenced() == nil {
			t.Errorf("an old session's hand-over: %v, refused %q; want Fenced", resp, reason)
		}
	})
	s.busy("a third stream while the new session is live", a.id, "s3")
}

// Only the active session may hand itself over: one of an older epoch, of
// an epoch nobody was given, of another stream, of a binding that is not
// the active one, or not in the form of one, is refused and changes
// nothing: not the session, its timer, the view, or the attachment (S1,
// S16). The session lives on: another stream is still answered Busy.
func TestAHandOverOfAnotherSessionChangesNothing(t *testing.T) {
	s := newStand(t)
	a, e1 := s.joined("cl-1", "s1")
	e2 := s.granted("the stream's second Hello", a.id, "s1")
	s.acked("a snapshot", a.id, chunkOf(e2, "s1", "snap-a", 0, 1, 1, member("10.0.0.1", true)))
	s.setAttachment("cl-1", "connected")
	told, goodbyes := s.left(), s.goodbyes()
	fenced := func(what string, id pki.AgentIdentity, epoch uint64, stream string) {
		t.Helper()
		s.still(what, a.id, func() {
			if resp, reason := s.handOver(id, epoch, stream); reason != "" || resp.GetFenced() == nil {
				t.Errorf("%s: %v, refused %q; want Fenced", what, resp, reason)
			}
		})
	}
	refused := func(what string, id pki.AgentIdentity, epoch uint64, stream string, want Refusal) {
		t.Helper()
		s.still(what, a.id, func() {
			if resp, reason := s.handOver(id, epoch, stream); reason != want || resp != nil {
				t.Errorf("%s: %v, refused %q; want %q", what, resp, reason, want)
			}
		})
	}
	fenced("a hand-over of the older epoch", a.id, e1, "s1")
	fenced("a hand-over of an epoch nobody was given", a.id, e2+1, "s1")
	fenced("a hand-over of another stream", a.id, e2, "s2")
	refused("a hand-over without an epoch", a.id, 0, "s1", RefusedRequest)
	refused("a hand-over with a stream that is not one", a.id, e2, "s 1", RefusedRequest)
	refused("a hand-over of a binding the hub never made", pki.AgentIdentity{ClusterID: "cl-1", Binding: pki.NewBinding()}, e2, "s1", RefusedUnknown)
	if s.count(RefusedFenced) != 3 {
		t.Errorf("%d Fenced were counted, want 3", s.count(RefusedFenced))
	}
	s.busy("another stream after the refused hand-overs", a.id, "s2")
	// A session that holds the record but under another binding: the
	// cluster attached again, and the old agent hands over.
	b := s.attach("cl-1")
	s.join(b)
	e3 := s.granted("the new binding's Hello", b.id, "s1")
	s.still("a hand-over of the revoked binding", b.id, func() {
		if resp, reason := s.handOver(a.id, e3, "s1"); reason != RefusedRevoked || resp != nil {
			t.Errorf("a hand-over of the revoked binding: %v, refused %q; want %q", resp, reason, RefusedRevoked)
		}
	})
	s.busy("another stream of the new binding after the refused hand-over", b.id, "s2")
	if len(*told) != 0 || *goodbyes != 0 {
		t.Errorf("refused hand-overs were announced %d times and recorded %d goodbyes", len(*told), *goodbyes)
	}
}

// A hand-over that comes late, after the next pod was granted a session,
// never ends that newer session: the pod that left lost its session to a
// timeout (a pod frozen and woken again), or the same stream said Hello
// again and was given a new epoch.
func TestALateHandOverNeverEndsANewerSession(t *testing.T) {
	s := newStand(t)
	a, e1 := s.joined("cl-1", "s1")
	// The pod of s1 is silent past the timeout; the pod of s2 takes the
	// session.
	s.advance(DefaultSessionTimeout + time.Second)
	e2 := s.granted("the next pod, after the timeout", a.id, "s2")
	s.still("the frozen pod's late hand-over", a.id, func() {
		if resp, reason := s.handOver(a.id, e1, "s1"); reason != "" || resp.GetFenced() == nil {
			t.Errorf("a late hand-over of an older session: %v, refused %q; want Fenced", resp, reason)
		}
	})
	s.busy("the frozen pod's Hello after its late hand-over", a.id, "s1")

	// The same stream said Hello again (a new epoch, H1.3); a hand-over of
	// its earlier epoch comes after.
	e3 := s.granted("the stream of the session again", a.id, "s2")
	if e3 <= e2 {
		t.Fatalf("epoch %d after %d", e3, e2)
	}
	s.still("a hand-over of the stream's earlier epoch", a.id, func() {
		if resp, reason := s.handOver(a.id, e2, "s2"); reason != "" || resp.GetFenced() == nil {
			t.Errorf("a hand-over of the stream's earlier epoch: %v, refused %q; want Fenced", resp, reason)
		}
	})
	s.busy("another stream while the newer session is live", a.id, "s3")
}

// The session timer forgets only the epoch it is told: a timer that holds
// another session is left as it is, whatever called it.
func TestTheTimerEndsOnlyTheEpochItIsTold(t *testing.T) {
	s := newStand(t)
	a, e := s.joined("cl-1", "s1")
	before := s.sessionState("cl-1")
	s.server.sessions.handOver("cl-1", int64(e)-1)
	s.server.sessions.handOver("cl-1", int64(e)+1)
	s.server.sessions.handOver("cl-2", int64(e))
	if got := s.sessionState("cl-1"); got != before {
		t.Errorf("ending other epochs changed the timer: %s, before %s", got, before)
	}
	s.busy("another stream", a.id, "s2")
	s.server.sessions.handOver("cl-1", int64(e))
	if got := s.sessionState("cl-1"); got != "epoch 1, stream s1; heard nothing" {
		t.Errorf("ending the epoch left the timer at %s", got)
	}
}

// A session whose timer ran out and that nobody took since is still the
// store's active session: its hand-over is taken and changes nothing more.
func TestAHandOverAfterTheSessionTimedOutIsTaken(t *testing.T) {
	s := newStand(t)
	a, e := s.joined("cl-1", "s1")
	s.setAttachment("cl-1", "connected")
	s.advance(DefaultSessionTimeout + time.Second)
	if resp, reason := s.handOver(a.id, e, "s1"); reason != "" || resp.GetHandedOver() == nil {
		t.Fatalf("a hand-over after the timeout: %v, refused %q; want HandedOver", resp, reason)
	}
	if got := s.attachment("cl-1"); got != "connected" {
		t.Errorf("the attachment is %q, want connected", got)
	}
	if got := s.sessionState("cl-1"); got != "epoch 1, stream s1; heard nothing" {
		t.Errorf("the session: %s", got)
	}
}

// Through the agent's client and the network: the pod that holds the
// session hands it over, and the next pod of the cluster is granted a
// session at once; the old pod's hand-over again is Fenced.
func TestTheAgentsClientHandsTheSessionOver(t *testing.T) {
	s := newStand(t)
	s.cluster("cl-1")
	c, _ := s.enrolledAgent("cl-1")
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	first, err := c.Hello(ctx, linkclient.Hello{Stream: "s1", KeyGeneration: "k1", BufferedLow: 1})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Hello(ctx, linkclient.Hello{Stream: "s2", KeyGeneration: "k1", BufferedLow: 1}); !errors.Is(err, linkclient.ErrBusy) {
		t.Fatalf("the next pod before the hand-over: %v, want Busy", err)
	}
	if err := c.HandOver(ctx, first.Epoch, "s1", ""); err != nil {
		t.Fatalf("the hand-over: %v", err)
	}
	next, err := c.Hello(ctx, linkclient.Hello{Stream: "s2", KeyGeneration: "k1", BufferedLow: 1})
	if err != nil {
		t.Fatalf("the next pod after the hand-over: %v, want a session", err)
	}
	if next.Epoch != first.Epoch+1 {
		t.Errorf("the next pod's epoch is %d, want %d", next.Epoch, first.Epoch+1)
	}
	if err := c.HandOver(ctx, first.Epoch, "s1", ""); !errors.Is(err, linkclient.ErrFenced) {
		t.Errorf("the old pod's hand-over again: %v, want Fenced", err)
	}
}

// handedHooks records the HandedOver calls; the rest of UpgradeHooks is
// not reached by a hand-over.
type handedHooks struct {
	UpgradeHooks
	calls []string
}

func (h *handedHooks) HandedOver(_ context.Context, _ store.Queries, clusterID, request string, epoch int64, _ time.Time) error {
	h.calls = append(h.calls, fmt.Sprintf("%s %s %d", clusterID, request, epoch))
	return nil
}

// A hand-over that names an upgrade request marks it, in the active
// session only: one of a stream that is not the session's is answered
// Fenced and marks nothing, one in a wrong form is refused and marks
// nothing, and one that names none marks nothing.
func TestAHandOverNamingARequestMarksIt(t *testing.T) {
	s := newStand(t)
	h := &handedHooks{}
	s.server.upgrade = h
	a, e := s.joined("cl-1", "s1")
	const up = "up-0123456789abcdef01234567"
	ask := func(stream, request string) (*linkv1alpha1.HandOverResponse, Refusal) {
		t.Helper()
		resp, err := s.server.handOver(context.Background(), a.id, &linkv1alpha1.HandOverRequest{Epoch: e, Stream: stream, UpgradeRequest: request}, "test")
		if err == nil {
			return resp, ""
		}
		var cerr *connect.Error
		if !errors.As(err, &cerr) || cerr.Meta().Get(RefusedHeader) == "" {
			t.Fatalf("HandOver failed without a reason: %v", err)
		}
		return nil, Refusal(cerr.Meta().Get(RefusedHeader))
	}
	if _, reason := ask("s1", "up-NOT-AN-ID"); reason == "" {
		t.Error("a request id in a wrong form was not refused")
	}
	if resp, reason := ask("s9", up); reason == "" && resp.GetFenced() == nil {
		t.Errorf("a hand-over of another stream: %v; want Fenced or refused", resp)
	}
	if len(h.calls) != 0 {
		t.Fatalf("marked %v before the active session's hand-over", h.calls)
	}
	if resp, reason := ask("s1", up); reason != "" || resp.GetHandedOver() == nil {
		t.Fatalf("the active session's hand-over: %v, refused %q", resp, reason)
	}
	if want := fmt.Sprintf("cl-1 %s %d", up, e); len(h.calls) != 1 || h.calls[0] != want {
		t.Errorf("marked %v, want [%s]", h.calls, want)
	}
}
