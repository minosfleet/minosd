package link

import (
	"context"
	"math"
	"net"
	"testing"
	"time"

	"connectrpc.com/connect"

	"github.com/minosfleet/minosd/internal/link/linkv1alpha1"
	"github.com/minosfleet/minosd/internal/pki"
)

// The waits are asked of the server directly, as the other apply calls
// are; a wait is held in a goroutine of the test.

func (s *stand) wait(id pki.AgentIdentity, epoch uint64, stream string, mark uint64) (*linkv1alpha1.ApplyWaitResponse, error) {
	s.t.Helper()
	return s.server.applyWait(context.Background(), id, &linkv1alpha1.ApplyWaitRequest{Epoch: epoch, Stream: stream, Mark: mark}, "test")
}

// waiting holds a wait and returns where its answer comes.
func (s *stand) waiting(id pki.AgentIdentity, epoch uint64, stream string, mark uint64) <-chan *linkv1alpha1.ApplyWaitResponse {
	out := make(chan *linkv1alpha1.ApplyWaitResponse, 1)
	go func() {
		resp, err := s.server.applyWait(context.Background(), id, &linkv1alpha1.ApplyWaitRequest{Epoch: epoch, Stream: stream, Mark: mark}, "test")
		if err != nil {
			resp = nil
		}
		out <- resp
	}()
	return out
}

// heldWait waits until the server holds a wait of the cluster.
func (s *stand) heldWait(clusterID string) {
	s.t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		s.server.words.mu.Lock()
		held := s.server.words.waits[clusterID] != nil
		s.server.words.mu.Unlock()
		if held {
			return
		}
		if time.Now().After(deadline) {
			s.t.Fatal("the server holds no wait of " + clusterID)
		}
		time.Sleep(time.Millisecond)
	}
}

// markOf takes the mark a first wait is answered with.
func (s *stand) markOf(id pki.AgentIdentity, epoch uint64, stream string) uint64 {
	s.t.Helper()
	resp, err := s.wait(id, epoch, stream, 0)
	if err != nil || resp.GetQuiet() == nil || resp.GetQuiet().GetMark() == 0 {
		s.t.Fatalf("the first wait: %v, %v; want quiet with a mark", resp, err)
	}
	return resp.GetQuiet().GetMark()
}

// A held wait is answered with a word when a request of its own cluster is
// told, within moments, and a word of another cluster leaves it waiting.
// The word carries a mark and nothing of the request.
func TestAWaitIsAnsweredByAWordOfItsOwnCluster(t *testing.T) {
	s := newStand(t)
	s.withApply(0)
	s.server.applyHold = time.Minute
	a, _ := s.joined("cl-1", "s1")
	e := s.helloMode(a.id, "s1", linkv1alpha1.AgentMode_AGENT_MODE_MANAGE).GetEpoch()
	mark := s.markOf(a.id, e, "s1")
	got := s.waiting(a.id, e, "s1", mark)
	s.heldWait("cl-1")
	s.server.ApplyWord("cl-2")
	select {
	case resp := <-got:
		t.Fatalf("a word of another cluster answered the wait: %v", resp)
	case <-time.After(100 * time.Millisecond):
	}
	told := time.Now()
	s.server.ApplyWord("cl-1")
	select {
	case resp := <-got:
		if resp.GetWord() == nil || resp.GetWord().GetMark() == mark {
			t.Fatalf("the answer: %v; want a word with a new mark", resp)
		}
		if d := time.Since(told); d > time.Second {
			t.Errorf("the word took %s", d)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the word did not answer the wait")
	}
}

// A word that comes while no wait is held is not lost: the next wait with
// the mark from before it is answered at once. Words told together are one
// word: the wait after that one is held.
func TestAWordBetweenWaitsIsKeptAndRepeatedWordsAreOne(t *testing.T) {
	s := newStand(t)
	s.withApply(0)
	s.server.applyHold = 50 * time.Millisecond
	a, _ := s.joined("cl-1", "s1")
	e := s.helloMode(a.id, "s1", linkv1alpha1.AgentMode_AGENT_MODE_MANAGE).GetEpoch()
	mark := s.markOf(a.id, e, "s1")
	for range 3 {
		s.server.ApplyWord("cl-1")
	}
	resp, err := s.wait(a.id, e, "s1", mark)
	if err != nil || resp.GetWord() == nil {
		t.Fatalf("a wait after a word it did not hear: %v, %v; want a word", resp, err)
	}
	began := time.Now()
	resp, err = s.wait(a.id, e, "s1", resp.GetWord().GetMark())
	if err != nil || resp.GetQuiet() == nil {
		t.Fatalf("the wait after the word: %v, %v; want quiet", resp, err)
	}
	if time.Since(began) < 40*time.Millisecond {
		t.Errorf("a quiet wait was not held: %s", time.Since(began))
	}
	// Without a word, a wait is held and answered quiet.
	resp, err = s.wait(a.id, e, "s1", resp.GetQuiet().GetMark())
	if err != nil || resp.GetQuiet() == nil {
		t.Errorf("a wait without a word: %v, %v", resp, err)
	}
}

// A mark of another process of the hub (the hub started again) is not
// taken for one of this process: a word of this process since then answers
// at once, and without one the wait is held.
func TestAMarkOfAnotherProcessIsNotTrusted(t *testing.T) {
	s := newStand(t)
	s.withApply(0)
	s.server.applyHold = 50 * time.Millisecond
	a, _ := s.joined("cl-1", "s1")
	e := s.helloMode(a.id, "s1", linkv1alpha1.AgentMode_AGENT_MODE_MANAGE).GetEpoch()
	other := s.server.words.process ^ (1 << 40)
	if resp, err := s.wait(a.id, e, "s1", other|7); err != nil || resp.GetQuiet() == nil {
		t.Fatalf("a mark of another process without a word here: %v, %v; want quiet", resp, err)
	}
	s.server.ApplyWord("cl-1")
	if resp, err := s.wait(a.id, e, "s1", other|1<<20); err != nil || resp.GetWord() == nil {
		t.Errorf("a mark of another process after a word here: %v, %v; want a word", resp, err)
	}
}

// A wait of another epoch, of another stream, or under a binding that is
// not the active one changes nothing and hears nothing: Fenced, or the
// binding's refusal. A wait is not heard by the session timer.
func TestAWaitOfAnotherSessionIsFenced(t *testing.T) {
	s := newStand(t)
	s.withApply(0)
	s.server.applyHold = 20 * time.Millisecond
	a, _ := s.joined("cl-1", "s1")
	e1 := s.helloMode(a.id, "s1", linkv1alpha1.AgentMode_AGENT_MODE_MANAGE).GetEpoch()
	e2 := s.helloMode(a.id, "s1", linkv1alpha1.AgentMode_AGENT_MODE_MANAGE).GetEpoch()
	if resp, err := s.wait(a.id, e1, "s1", 0); err != nil || resp.GetFenced() == nil {
		t.Errorf("a wait of an earlier epoch: %v, %v; want fenced", resp, err)
	}
	if resp, err := s.wait(a.id, e2, "s2", 0); err != nil || resp.GetFenced() == nil {
		t.Errorf("a wait of another stream: %v, %v; want fenced", resp, err)
	}
	before := s.heardAt("cl-1")
	// A later clock, so that a wait the timer heard would move the time.
	s.advance(time.Second)
	mark := s.markOf(a.id, e2, "s1")
	if resp, err := s.wait(a.id, e2, "s1", mark); err != nil || resp.GetQuiet() == nil {
		t.Errorf("a wait of the active session: %v, %v", resp, err)
	}
	if after := s.heardAt("cl-1"); !after.Equal(before) {
		t.Errorf("a wait was heard by the session timer: %v, then %v", before, after)
	}
	// Another cluster's word reaches nobody here; a refused form is a
	// refusal.
	if _, err := s.wait(a.id, 0, "s1", 0); refusalOf(err) != RefusedRequest {
		t.Errorf("a wait without an epoch: %v", err)
	}
	other := pki.AgentIdentity{ClusterID: "cl-1", Binding: "bd-not-the-active-one"}
	if _, err := s.wait(other, e2, "s1", 0); refusalOf(err) == "" {
		t.Errorf("a wait under a binding that is not the active one: %v; want a refusal", err)
	}
}

// One wait is held per cluster: a newer one takes its place and the older
// is answered quiet. The end of the server's serving answers a held wait
// and every later one at once.
func TestOneWaitPerClusterAndNoneAfterTheEnd(t *testing.T) {
	s := newStand(t)
	s.withApply(0)
	s.server.applyHold = time.Minute
	a, _ := s.joined("cl-1", "s1")
	e := s.helloMode(a.id, "s1", linkv1alpha1.AgentMode_AGENT_MODE_MANAGE).GetEpoch()
	mark := s.markOf(a.id, e, "s1")
	first := s.waiting(a.id, e, "s1", mark)
	s.heldWait("cl-1")
	second := s.waiting(a.id, e, "s1", mark)
	select {
	case resp := <-first:
		if resp.GetQuiet() == nil {
			t.Errorf("the older wait: %v; want quiet", resp)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the older wait is still held")
	}
	s.heldWait("cl-1")
	// The newer wait is still the one held: a word answers it.
	s.server.ApplyWord("cl-1")
	select {
	case resp := <-second:
		if resp.GetWord() == nil {
			t.Fatalf("the newer wait after a word: %v; want a word", resp)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("a word did not answer the newer wait")
	}
	s.server.words.mu.Lock()
	now := s.server.words.current()
	s.server.words.mu.Unlock()
	third := s.waiting(a.id, e, "s1", now)
	s.heldWait("cl-1")
	s.server.endApplyWaits()
	select {
	case resp := <-third:
		if resp.GetQuiet() == nil {
			t.Errorf("a wait at the end: %v; want quiet", resp)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the end did not answer the held wait")
	}
	began := time.Now()
	if resp, err := s.wait(a.id, e, "s1", mark); err != nil || resp.GetQuiet() == nil || time.Since(began) > time.Second {
		t.Errorf("a wait after the end: %v, %v, after %s", resp, err, time.Since(began))
	}
}

// A hub without the apply hooks answers a wait "unimplemented", as a hub of
// a version without the call, and its session does not say that it takes
// one; a hub with them says so.
func TestAWaitOfAHubWithoutApply(t *testing.T) {
	t.Run("a link alone in its process", func(t *testing.T) {
		s := newStand(t)
		s.withApply(0)
		s.server.applyWords = false
		a, _ := s.joined("cl-1", "s1")
		sess := s.helloMode(a.id, "s1", linkv1alpha1.AgentMode_AGENT_MODE_MANAGE)
		if sess.GetApplyWait() || !sess.GetApplyRequests() {
			t.Errorf("a link that hears no words: %v; want apply requests without waits", sess)
		}
		if _, err := s.wait(a.id, sess.GetEpoch(), "s1", 0); connect.CodeOf(err) != connect.CodeUnimplemented {
			t.Errorf("a wait at a link that hears no words: %v; want unimplemented", err)
		}
	})
	s := newStand(t)
	a, _ := s.joined("cl-1", "s1")
	sess := s.helloMode(a.id, "s1", linkv1alpha1.AgentMode_AGENT_MODE_MANAGE)
	if sess.GetApplyWait() {
		t.Error("a hub without apply requests says it takes waits")
	}
	if _, err := s.wait(a.id, sess.GetEpoch(), "s1", 0); connect.CodeOf(err) != connect.CodeUnimplemented {
		t.Errorf("a wait: %v; want unimplemented", err)
	}
	s.withApply(0)
	if sess := s.helloMode(a.id, "s1", linkv1alpha1.AgentMode_AGENT_MODE_MANAGE); !sess.GetApplyWait() || !sess.GetApplyRequests() {
		t.Errorf("a hub with apply requests: %v", sess)
	}
}

// A wait whose caller went away ends at once, and the hub holds it no more.
func TestAWaitWhoseCallerWentAwayEnds(t *testing.T) {
	s := newStand(t)
	s.withApply(0)
	s.server.applyHold = time.Minute
	a, _ := s.joined("cl-1", "s1")
	e := s.helloMode(a.id, "s1", linkv1alpha1.AgentMode_AGENT_MODE_MANAGE).GetEpoch()
	mark := s.markOf(a.id, e, "s1")
	ctx, cancel := context.WithCancel(context.Background())
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		_, _ = s.server.applyWait(ctx, a.id, &linkv1alpha1.ApplyWaitRequest{Epoch: e, Stream: "s1", Mark: mark}, "test")
	}()
	s.heldWait("cl-1")
	cancel()
	select {
	case <-ended:
	case <-time.After(5 * time.Second):
		t.Fatal("a wait whose caller went away is still held")
	}
	s.server.words.mu.Lock()
	held := len(s.server.words.waits)
	s.server.words.mu.Unlock()
	if held != 0 {
		t.Errorf("%d waits held after their caller went away", held)
	}
}

// When the server stops serving, a held wait is answered at once and the
// shutdown does not wait out its hold.
func TestTheEndOfServingAnswersAHeldWait(t *testing.T) {
	s := newStand(t)
	s.withApply(0)
	s.server.applyHold = time.Minute
	a, _ := s.joined("cl-1", "s1")
	e := s.helloMode(a.id, "s1", linkv1alpha1.AgentMode_AGENT_MODE_MANAGE).GetEpoch()
	mark := s.markOf(a.id, e, "s1")
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithCancel(context.Background())
	served := make(chan error, 1)
	go func() { served <- s.server.Serve(ctx, ln, 30*time.Second) }()
	got := s.waiting(a.id, e, "s1", mark)
	s.heldWait("cl-1")
	stop()
	select {
	case resp := <-got:
		if resp.GetQuiet() == nil {
			t.Errorf("a wait at the end of serving: %v; want quiet", resp)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the end of serving did not answer the held wait")
	}
	select {
	case <-served:
	case <-time.After(10 * time.Second):
		t.Fatal("Serve did not end")
	}
}

// The hold ends well before the link's bound of a call, which would
// otherwise end a quiet wait with an error first.
func TestTheHoldEndsBeforeTheCallsBound(t *testing.T) {
	if DefaultApplyHold+2*time.Second > callTimeout {
		t.Errorf("a wait is held %s and a call is bounded at %s", DefaultApplyHold, callTimeout)
	}
}

// The sequence of the marks wraps at 32 bits, and a word told after the
// wrap still answers a wait with a mark from before it.
func TestMarksWrap(t *testing.T) {
	s := newStand(t)
	s.withApply(0)
	s.server.applyHold = 50 * time.Millisecond
	a, _ := s.joined("cl-1", "s1")
	e := s.helloMode(a.id, "s1", linkv1alpha1.AgentMode_AGENT_MODE_MANAGE).GetEpoch()
	s.server.words.mu.Lock()
	s.server.words.seq = math.MaxUint32
	s.server.words.mu.Unlock()
	mark := s.markOf(a.id, e, "s1")
	s.server.ApplyWord("cl-1")
	resp, err := s.wait(a.id, e, "s1", mark)
	if err != nil || resp.GetWord() == nil {
		t.Fatalf("a wait after a word past the wrap: %v, %v; want a word", resp, err)
	}
	if resp, err = s.wait(a.id, e, "s1", resp.GetWord().GetMark()); err != nil || resp.GetQuiet() == nil {
		t.Errorf("the wait after it: %v, %v; want quiet", resp, err)
	}
}
