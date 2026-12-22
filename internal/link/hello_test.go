package link

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"slices"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect"

	"github.com/minosfleet/minosd/internal/faults/faultstore"
	"github.com/minosfleet/minosd/internal/link/linkv1alpha1"
	"github.com/minosfleet/minosd/internal/pki"
	"github.com/minosfleet/minosd/internal/store"
)

// The tests of H1 ask the server's Hello directly, as an identity that the
// certificate check has verified: the rules below are Hello's own, and each
// must hold without the check in front of it. The tests of the enrolment
// (enrol_test.go) reach Hello through the listener and the agent's client.
//
// Each test names the traces of the protocol's model it holds
// (docs/design/link-protocol-mutants/mutants.tsv).

func helloOf(stream string) *linkv1alpha1.HelloRequest {
	return &linkv1alpha1.HelloRequest{Stream: stream, KeyGeneration: "k1", BufferedLow: 1}
}

// helloTo asks srv for a session of the stream. It returns the answer, or
// the reason of a refusal.
func helloTo(t *testing.T, srv *Server, id pki.AgentIdentity, req *linkv1alpha1.HelloRequest) (*linkv1alpha1.HelloResponse, Refusal) {
	t.Helper()
	resp, err := srv.hello(context.Background(), id, req, "test")
	if err == nil {
		return resp, ""
	}
	var cerr *connect.Error
	if !errors.As(err, &cerr) || cerr.Meta().Get(RefusedHeader) == "" || resp != nil {
		t.Fatalf("Hello failed without a reason: %v (answer %v)", err, resp)
	}
	return nil, Refusal(cerr.Meta().Get(RefusedHeader))
}

func (s *stand) hello(id pki.AgentIdentity, stream string) (*linkv1alpha1.HelloResponse, Refusal) {
	s.t.Helper()
	return helloTo(s.t, s.server, id, helloOf(stream))
}

// granted returns the epoch of a session that must have been granted.
func (s *stand) granted(what string, id pki.AgentIdentity, stream string) uint64 {
	s.t.Helper()
	resp, reason := s.hello(id, stream)
	if reason != "" || resp.GetSession() == nil {
		s.t.Fatalf("%s: no session: %v, refused %q", what, resp, reason)
	}
	return resp.GetSession().GetEpoch()
}

// busy holds that a Hello is answered Busy.
func (s *stand) busy(what string, id pki.AgentIdentity, stream string) {
	s.t.Helper()
	resp, reason := s.hello(id, stream)
	if reason != "" || resp.GetBusy() == nil || resp.GetSession() != nil {
		s.t.Errorf("%s: %v, refused %q; want Busy", what, resp, reason)
	}
}

// sessionState is everything the hub holds of the session of a cluster,
// but the time: the record in the store and what the session timer heard.
func (s *stand) sessionState(clusterID string) string {
	s.t.Helper()
	record := "no record"
	if err := s.store.Read(context.Background(), func(q store.Queries) error {
		row, err := q.GetLinkSession(context.Background(), clusterID)
		switch {
		case errors.Is(err, store.ErrNotFound):
			return nil
		case err != nil:
			return err
		case !row.Stream.Valid && !row.Binding.Valid:
			record = fmt.Sprintf("epoch %d, nobody's", row.Epoch)
		default:
			record = fmt.Sprintf("epoch %d, stream %s", row.Epoch, row.Stream.String)
		}
		return nil
	}); err != nil {
		s.t.Fatal(err)
	}
	s.server.sessions.mu.Lock()
	defer s.server.sessions.mu.Unlock()
	h, ok := s.server.sessions.last[clusterID]
	if !ok {
		return record + "; heard nothing"
	}
	return fmt.Sprintf("%s; heard epoch %d", record, h.epoch)
}

func (s *stand) heardAt(clusterID string) time.Time {
	s.server.sessions.mu.Lock()
	defer s.server.sessions.mu.Unlock()
	return s.server.sessions.last[clusterID].at
}

// unchanged runs fn and holds that it changed nothing of the session of
// the cluster: not the record, and not the session timer (S16).
func (s *stand) unchanged(what, clusterID string, fn func()) {
	s.t.Helper()
	state, at := s.sessionState(clusterID), s.heardAt(clusterID)
	fn()
	if got, gotAt := s.sessionState(clusterID), s.heardAt(clusterID); got != state || !gotAt.Equal(at) {
		s.t.Errorf("%s changed the session: %s (heard at %s), before it %s (heard at %s)", what, got, gotAt, state, at)
	}
}

// Hello holds the binding against the record itself, in the transaction
// that grants: a binding that is not the active binding of its cluster
// gets no session, is told "revoked" only when the hub ended it, and
// changes nothing.
//
// Model traces: H1-binding (S7, H1.1), S11-revoked (S11, H0), S16-refusal
// (S16, H0).
func TestHelloHoldsTheBindingAgainstTheRecordItself(t *testing.T) {
	s := newStand(t)
	a := s.attach("cl-1")
	other := s.attach("cl-2")
	s.join(other)
	refused := func(what string, id pki.AgentIdentity, want Refusal) {
		t.Helper()
		s.unchanged(what, "cl-1", func() {
			if resp, reason := s.hello(id, "s1"); reason != want || resp != nil {
				t.Errorf("%s: %v, refused %q; want %q", what, resp, reason, want)
			}
		})
	}
	// Pending: the attach was made, no join issued a certificate of it.
	refused("a pending binding", a.id, RefusedUnknown)
	s.join(a)
	if epoch := s.granted("the active binding", a.id, "s1"); epoch != 1 {
		t.Errorf("the first session has epoch %d", epoch)
	}
	refused("a binding the hub never made", pki.AgentIdentity{ClusterID: "cl-1", Binding: pki.NewBinding()}, RefusedUnknown)
	refused("the active binding of another cluster", pki.AgentIdentity{ClusterID: "cl-1", Binding: other.id.Binding}, RefusedUnknown)
	refused("the binding under another cluster's name", pki.AgentIdentity{ClusterID: "cl-2", Binding: a.id.Binding}, RefusedUnknown)
	refused("a cluster the hub does not know", pki.AgentIdentity{ClusterID: "cl-none", Binding: a.id.Binding}, RefusedUnknown)
	refused("no binding", pki.AgentIdentity{ClusterID: "cl-1"}, RefusedUnknown)
	if got := s.sessionState("cl-2"); got != "no record; heard nothing" {
		t.Errorf("a refused Hello that named cl-2 changed its session: %s", got)
	}
	// Its binding revoked, as a new enrolment does: revoked, and final. The
	// revocation itself ended the epoch.
	s.revokeBinding("cl-1")
	if got := s.sessionState("cl-1"); got != "epoch 2, nobody's; heard epoch 1" {
		t.Errorf("the session after the binding was revoked: %s", got)
	}
	refused("a revoked binding", a.id, RefusedRevoked)
	refused("a revoked binding, on the stream that held the session", a.id, RefusedRevoked)
	// Attached again: the old binding stays revoked, whatever the new one
	// does.
	b := s.attach("cl-1")
	s.join(b)
	refused("a revoked binding after a new attach", a.id, RefusedRevoked)
	if epoch := s.granted("the new binding", b.id, "s9"); epoch != 3 {
		t.Errorf("the new binding's first session has epoch %d, want 3", epoch)
	}
	refused("a revoked binding while the new one holds a session", a.id, RefusedRevoked)
}

// Only a binding the hub ended for its own cluster is called revoked: a
// revoked binding named under another cluster is a binding the hub does
// not know there, on Hello and on a chunk alike, and the refusal changes
// nothing of that cluster's session.
//
// Model: S11.
// Model: S16.
func TestARevokedBindingIsRevokedOnlyForItsOwnCluster(t *testing.T) {
	s := newStand(t)
	a := s.attach("cl-1")
	s.join(a)
	other := s.attach("cl-2")
	s.join(other)
	e := s.granted("the other cluster's agent", other.id, "s1")
	s.revokeBinding("cl-1")
	if _, reason := s.hello(a.id, "s1"); reason != RefusedRevoked {
		t.Fatalf("the revoked binding under its own cluster: refused %q, want %q", reason, RefusedRevoked)
	}
	misnamed := pki.AgentIdentity{ClusterID: "cl-2", Binding: a.id.Binding}
	s.unchanged("a Hello of a revoked binding under another cluster", "cl-2", func() {
		if resp, reason := s.hello(misnamed, "s1"); reason != RefusedUnknown || resp != nil {
			t.Errorf("Hello: %v, refused %q; want %q", resp, reason, RefusedUnknown)
		}
	})
	s.still("a chunk of a revoked binding under another cluster", other.id, func() {
		if resp, reason, _ := s.chunk(misnamed, chunkOf(e, "s1", "snap-a", 0, 1, 1)); reason != RefusedUnknown || resp != nil {
			t.Errorf("chunk: %v, refused %q; want %q", resp, reason, RefusedUnknown)
		}
	})
}

// A live session is not given to another stream; it is given once the hub
// has heard nothing of it for the session timeout, and not a moment before.
//
// Model trace: H1-busy (S14, H1.2).
func TestALiveSessionIsNotGivenToAnotherStream(t *testing.T) {
	s := newStand(t)
	a := s.attach("cl-1")
	s.join(a)
	if epoch := s.granted("the first stream", a.id, "s1"); epoch != 1 {
		t.Fatalf("epoch %d", epoch)
	}
	s.busy("another stream at once", a.id, "s2")
	s.advance(DefaultSessionTimeout - time.Nanosecond)
	s.busy("another stream a moment before the timeout", a.id, "s2")
	if got := s.sessionState("cl-1"); got != "epoch 1, stream s1; heard epoch 1" {
		t.Errorf("the session after two Busy: %s", got)
	}
	s.advance(time.Nanosecond)
	if epoch := s.granted("another stream at the timeout", a.id, "s2"); epoch != 2 {
		t.Errorf("the session taken at the timeout has epoch %d, want 2", epoch)
	}
	// And now the session is the second stream's, against the first.
	s.busy("the first stream, after it lost the session", a.id, "s1")
	if n := s.count(RefusedBusy); n != 3 {
		t.Errorf("%d Busy were counted, want 3", n)
	}
}

// Busy is no sign of life of the session it protects: a stream that asks
// more often than the session timeout is not shut out by its own asking.
// Busy changes nothing at all.
//
// Model traces: S16-busy (S16, H1.2), H1-busy-refresh (L1, H1.2: a
// restarted pod that asks more often than the session timeout is shut out
// for good).
func TestBusyIsNoSignOfLife(t *testing.T) {
	s := newStand(t)
	a := s.attach("cl-1")
	s.join(a)
	s.granted("the pod before its restart", a.id, "s1")
	// The pod restarts: a new stream, asking three times per timeout.
	for i := 1; i <= 2; i++ {
		s.advance(DefaultSessionTimeout / 3)
		s.unchanged(fmt.Sprintf("Busy number %d", i), "cl-1", func() { s.busy("the restarted pod", a.id, "s2") })
	}
	s.advance(DefaultSessionTimeout / 3)
	if epoch := s.granted("the restarted pod, a session timeout after the old stream was last heard", a.id, "s2"); epoch != 2 {
		t.Errorf("epoch %d, want 2", epoch)
	}
}

// The stream that holds the session takes it over at once, with a new
// epoch, and that is a sign of life of it.
//
// Model trace: H1-own-stream (L1, H1.3: the stream that holds the session
// gets Busy as well and waits for a timer that never fires).
func TestTheSessionsOwnStreamTakesItOverAtOnce(t *testing.T) {
	s := newStand(t)
	a := s.attach("cl-1")
	s.join(a)
	if epoch := s.granted("the stream", a.id, "s1"); epoch != 1 {
		t.Fatalf("epoch %d", epoch)
	}
	if epoch := s.granted("the same stream again, at once", a.id, "s1"); epoch != 2 {
		t.Errorf("the stream's second Hello has epoch %d, want 2", epoch)
	}
	s.advance(DefaultSessionTimeout * 2 / 3)
	if epoch := s.granted("the same stream after a while", a.id, "s1"); epoch != 3 {
		t.Errorf("epoch %d, want 3", epoch)
	}
	// The takeover was heard by the timer: the session is live for a whole
	// timeout from it, not from the first Hello.
	s.advance(DefaultSessionTimeout * 2 / 3)
	s.busy("another stream, within a timeout of the takeover", a.id, "s2")
}

// Every session has an epoch the cluster never had: across a takeover by
// the same stream, a takeover after the timeout, a hub that starts again,
// a revoked binding and a new attach. A hub that starts again has no live
// session.
//
// Model traces: H1-epoch (S1, H1.4), H5-epoch-restart (S1, H5.4); and the
// part of S14 that says "or restarted".
func TestEverySessionHasANewEpoch(t *testing.T) {
	s := newStand(t)
	a := s.attach("cl-1")
	s.join(a)
	var epochs []uint64
	epochs = append(epochs, s.granted("the first Hello", a.id, "s1"))
	epochs = append(epochs, s.granted("the same stream again", a.id, "s1"))
	s.advance(DefaultSessionTimeout)
	epochs = append(epochs, s.granted("another stream after the timeout", a.id, "s2"))

	// The hub starts again on the same store: the epoch is in the store,
	// the session timer is not, so a third stream is served at once and
	// goes on from the epoch.
	again, err := New(Options{CA: s.ca, Store: s.store, IPs: []net.IP{net.ParseIP("127.0.0.1")}, Log: slog.New(slog.DiscardHandler), Now: s.now})
	if err != nil {
		t.Fatal(err)
	}
	resp, reason := helloTo(t, again, a.id, helloOf("s3"))
	if reason != "" || resp.GetSession() == nil {
		t.Fatalf("a Hello to the hub that started again: %v, refused %q", resp, reason)
	}
	epochs = append(epochs, resp.GetSession().GetEpoch())

	// A revoked binding ends an epoch; the new attach goes on from there.
	s.revokeBinding("cl-1")
	b := s.attach("cl-1")
	s.join(b)
	epochs = append(epochs, s.granted("the new binding, on the old hub process", b.id, "s1"))
	if want := []uint64{1, 2, 3, 4, 6}; !slices.Equal(epochs, want) {
		t.Errorf("the epochs granted: %v, want %v", epochs, want)
	}
	if !slices.IsSorted(epochs) || len(slices.Compact(slices.Clone(epochs))) != len(epochs) {
		t.Errorf("an epoch was granted twice or went back: %v", epochs)
	}
}

// A Hello is told nothing of the hub's stream or position: the hub holds
// no view yet, so every session starts with a snapshot.
//
// Model trace: H1-disclose (S12, H1.6), as far as it goes without deltas:
// the rule for a Hello of the committed stream comes with them.
func TestHelloTellsNoPosition(t *testing.T) {
	s := newStand(t)
	a := s.attach("cl-1")
	s.join(a)
	for _, stream := range []string{"s1", "s1", "s2"} {
		s.advance(DefaultSessionTimeout)
		resp, reason := s.hello(a.id, stream)
		sess := resp.GetSession()
		if reason != "" || sess == nil || sess.Position != nil || sess.GetResume() != linkv1alpha1.Resume_RESUME_SNAPSHOT {
			t.Errorf("Hello of %s: %v, refused %q; want a session that starts with a snapshot and tells no position", stream, resp, reason)
		}
	}
}

// The session says what this hub takes in a snapshot, so that an agent
// sends nothing a hub of its own version would refuse and leaves nothing
// out that it takes.
func TestHelloSaysWhatTheHubTakes(t *testing.T) {
	s := newStand(t)
	a := s.attach("cl-1")
	s.join(a)
	resp, reason := s.hello(a.id, "s1")
	sess := resp.GetSession()
	if reason != "" || sess == nil || !sess.GetDrainHolds() || !sess.GetPinnedPods() || !sess.GetKernelAndBoot() || !sess.GetComponents() || !sess.GetConfigNames() || !sess.GetApiServerAddressesProblem() || !sess.GetMembersPartialProblem() {
		t.Fatalf("Hello: %v, refused %q", resp, reason)
	}
}

// A request that is not in the form of a Hello is refused and changes
// nothing.
func TestAHelloThatIsNotOneChangesNothing(t *testing.T) {
	s := newStand(t)
	a := s.attach("cl-1")
	s.join(a)
	s.granted("a Hello", a.id, "s1")
	for name, req := range map[string]*linkv1alpha1.HelloRequest{
		"no stream":                        {KeyGeneration: "k1", BufferedLow: 1},
		"a stream of 65 characters":        {Stream: strings.Repeat("s", 65), KeyGeneration: "k1", BufferedLow: 1},
		"a stream with a space":            {Stream: "s 1", KeyGeneration: "k1", BufferedLow: 1},
		"a stream with a NUL":              {Stream: "s1\x00", KeyGeneration: "k1", BufferedLow: 1},
		"a stream with a line break":       {Stream: "s1\n", KeyGeneration: "k1", BufferedLow: 1},
		"no key generation":                {Stream: "s1", BufferedLow: 1},
		"a key generation with a quote":    {Stream: "s1", KeyGeneration: `k"1`, BufferedLow: 1},
		"a buffer that starts at 0":        {Stream: "s1", KeyGeneration: "k1"},
		"a buffer that ends before itself": {Stream: "s1", KeyGeneration: "k1", BufferedLow: 5, BufferedHigh: 3},
	} {
		s.unchanged(name, "cl-1", func() {
			if resp, reason := helloTo(t, s.server, a.id, req); reason != RefusedRequest || resp != nil {
				t.Errorf("%s: %v, refused %q; want %q", name, resp, reason, RefusedRequest)
			}
		})
	}
	// The forms at the edge are taken: 64 characters, an empty buffer
	// (low = high + 1), a full one.
	for name, req := range map[string]*linkv1alpha1.HelloRequest{
		"64 characters":   {Stream: "s1", KeyGeneration: strings.Repeat("k", 64), BufferedLow: 1},
		"an empty buffer": {Stream: "s1", KeyGeneration: "k1", BufferedLow: 8, BufferedHigh: 7},
		"a buffer":        {Stream: "s1", KeyGeneration: "k1", BufferedLow: 3, BufferedHigh: 9},
		"a version":       {Stream: "s1", KeyGeneration: "k1", BufferedLow: 1, AgentVersion: "v0.2.0"},
		"a build between": {Stream: "s1", KeyGeneration: "k1", BufferedLow: 1, AgentVersion: "v0.2.0-3-gabc1234-dirty"},
	} {
		if resp, reason := helloTo(t, s.server, a.id, req); reason != "" || resp.GetSession() == nil {
			t.Errorf("%s: %v, refused %q; want a session", name, resp, reason)
		}
	}
}

// A Hello that could not be committed grants nothing: the agent is told to
// try again, and the session timer heard of no session.
func TestAHelloThatIsNotCommittedGrantsNothing(t *testing.T) {
	var fs *faultstore.Store
	s := newStandOn(t, nil, func(st store.Store) store.Store { fs = faultstore.Wrap(st); return fs })
	a := s.attach("cl-1")
	s.join(a)
	s.granted("a Hello", a.id, "s1")
	if err := fs.ArmNext(faultstore.BeginWrite, faultstore.Busy); err != nil {
		t.Fatal(err)
	}
	s.unchanged("a Hello whose transaction failed", "cl-1", func() {
		if resp, reason := s.hello(a.id, "s1"); reason != RefusedUnavailable || resp != nil {
			t.Errorf("%v, refused %q; want %q", resp, reason, RefusedUnavailable)
		}
	})
	if _, fired := fs.Fired(); !fired {
		t.Fatal("the write did not fail")
	}
	if epoch := s.granted("a Hello after the store is back", a.id, "s1"); epoch != 2 {
		t.Errorf("epoch %d, want 2: the failed Hello took an epoch", epoch)
	}
}

// Streams that ask at the same moment get one session between them (S1):
// one is granted the epoch, the others are answered Busy.
func TestOneSessionAmongStreamsThatAskAtOnce(t *testing.T) {
	s := newStand(t)
	a := s.attach("cl-1")
	s.join(a)
	const streams = 8
	type answer struct {
		epoch uint64
		busy  bool
	}
	answers := make(chan answer, streams)
	start := make(chan struct{})
	for i := range streams {
		go func() {
			<-start
			resp, err := s.server.hello(context.Background(), a.id, helloOf(fmt.Sprintf("s%d", i)), "test")
			if err != nil {
				t.Errorf("stream %d: %v", i, err)
			}
			answers <- answer{epoch: resp.GetSession().GetEpoch(), busy: resp.GetBusy() != nil}
		}()
	}
	close(start)
	granted, busy := 0, 0
	for range streams {
		switch got := <-answers; {
		case got.busy:
			busy++
		case got.epoch == 1:
			granted++
		default:
			t.Errorf("an answer that is neither Busy nor the first session: %+v", got)
		}
	}
	if granted != 1 || busy != streams-1 {
		t.Errorf("%d sessions and %d Busy among %d streams, want 1 and %d", granted, busy, streams, streams-1)
	}
}

// The session timer hears of a session only after its epoch is committed:
// a Hello whose transaction ran to its end and was then rolled back leaves
// the timer as it was, and takes no epoch.
func TestTheSessionTimerHearsOnlyOfACommittedHello(t *testing.T) {
	var fs *faultstore.Store
	s := newStandOn(t, nil, func(st store.Store) store.Store { fs = faultstore.Wrap(st); return fs })
	a := s.attach("cl-1")
	s.join(a)
	s.granted("a Hello", a.id, "s1")
	s.advance(time.Second)
	// The commit fails after the transaction ran to its end: SQLite rolls
	// it back and tells the caller.
	if err := fs.ArmNext(faultstore.Commit, faultstore.IO); err != nil {
		t.Fatal(err)
	}
	s.unchanged("a Hello whose transaction was rolled back", "cl-1", func() {
		if resp, reason := s.hello(a.id, "s1"); reason != RefusedUnavailable || resp != nil {
			t.Errorf("%v, refused %q; want %q", resp, reason, RefusedUnavailable)
		}
	})
	if step, fired := fs.Fired(); !fired || step.Point != faultstore.Commit {
		t.Fatalf("the commit did not fail: %v", step)
	}
	if epoch := s.granted("a Hello after it", a.id, "s1"); epoch != 2 {
		t.Errorf("epoch %d, want 2: the Hello that was rolled back took an epoch", epoch)
	}
}

// A Hello waits for another Hello of its own cluster only, and not past
// the deadline of its request.
func TestAHelloWaitsOnlyForItsOwnClusterAndNotPastItsDeadline(t *testing.T) {
	s := newStand(t)
	a, b := s.attach("cl-1"), s.attach("cl-2")
	s.join(a)
	s.join(b)
	s.granted("a Hello of cl-1", a.id, "s1")
	// A Hello of cl-1 is in its transaction.
	unlock, err := s.server.sessions.lock(context.Background(), "cl-1")
	if err != nil {
		t.Fatal(err)
	}
	type answer struct {
		resp *linkv1alpha1.HelloResponse
		err  error
	}
	ask := func(ctx context.Context, id pki.AgentIdentity) answer {
		done := make(chan answer, 1)
		go func() {
			resp, err := s.server.hello(ctx, id, helloOf("s1"), "test")
			done <- answer{resp, err}
		}()
		select {
		case got := <-done:
			return got
		case <-time.After(5 * time.Second):
			return answer{err: errors.New("the Hello did not return in five seconds")}
		}
	}
	if got := ask(context.Background(), b.id); got.err != nil || got.resp.GetSession().GetEpoch() != 1 {
		t.Errorf("a Hello of another cluster meanwhile: %v, %v; want a session", got.resp, got.err)
	}
	short, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	s.unchanged("a Hello that gave up waiting", "cl-1", func() {
		got := ask(short, a.id)
		var cerr *connect.Error
		if !errors.As(got.err, &cerr) || cerr.Meta().Get(RefusedHeader) != string(RefusedUnavailable) || got.resp != nil {
			t.Errorf("a Hello of the same cluster with a deadline of 100 ms: %v, %v; want %q", got.resp, got.err, RefusedUnavailable)
		}
	})
	unlock()
	if epoch := s.granted("a Hello of cl-1 once the other is done", a.id, "s1"); epoch != 2 {
		t.Errorf("epoch %d, want 2", epoch)
	}
}

// The agent's version is only shown: a Hello whose version has another
// form is granted as one that says none, and nothing of the version is
// kept or logged. One of the form is what the session says.
func TestAVersionOfAnotherFormIsTakenAsNone(t *testing.T) {
	s := newStand(t)
	a := s.attach("cl-1")
	s.join(a)
	for v, want := range map[string]string{
		"Bearer abc-secret-version": "", "v0.2.0\nforged": "", "(devel)": "", "v0.0.0-20261126120000-abcdef123456": "",
		"v0.2.0": "v0.2.0", "v0.2.0-3-gabc1234-dirty": "v0.2.0-3-gabc1234-dirty",
	} {
		resp, reason := helloTo(t, s.server, a.id, &linkv1alpha1.HelloRequest{Stream: "s1", KeyGeneration: "k1", BufferedLow: 1, AgentVersion: v})
		if reason != "" || resp.GetSession() == nil {
			t.Fatalf("a Hello with the version %q: %v, refused %q; want a session", v, resp, reason)
		}
		got, known := s.server.sessions.versionOf("cl-1", int64(resp.GetSession().GetEpoch()))
		if !known || got != want {
			t.Errorf("a Hello with the version %q: the session says %q (known %v), want %q", v, got, known, want)
		}
	}
	for _, part := range []string{"Bearer", "abc-secret-version", "forged", "devel", "20261126120000"} {
		if strings.Contains(s.logs.String(), part) {
			t.Errorf("the log holds %q of a version that was taken as none", part)
		}
	}
}
