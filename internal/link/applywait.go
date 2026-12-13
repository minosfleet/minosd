package link

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"math"
	"sync"
	"time"

	"github.com/minosfleet/minosd/internal/link/linkv1alpha1"
	"github.com/minosfleet/minosd/internal/link/linkv1alpha1/linkv1alpha1connect"
	"github.com/minosfleet/minosd/internal/pki"
	"github.com/minosfleet/minosd/internal/store"
)

// ApplyWait (docs/design/README-link-protocol.md, "Apply requests"): the
// hub holds an agent's call for a few seconds and answers it with a word
// when the API changed what the agent's poll would be given (an apply
// request made or canceled, an agent update asked, an upgrade request made,
// canceled or resumed), so that the agent asks for it at once instead of at
// its next poll.
//
// A word is a mark and nothing else: it carries no request, no id and no
// state, and asks the agent to do nothing but make the calls it makes
// anyway, with their checks. A word that is lost (no wait was held, the hub
// restarted, the answer was dropped) costs the wait for the agent's poll.
//
// Words live in the memory of one process: the API of another process
// (the hub split by roles) tells this one nothing, and its agents are
// served by their poll alone. A wait reads the session's record and writes
// nothing: it is not heard by the session timer, and the protocol's model
// knows nothing of it.

// ApplyWaitPath is the path of the call.
const ApplyWaitPath = linkv1alpha1connect.AgentLinkApplyWaitProcedure

// DefaultApplyHold is how long the hub holds a wait without a word: under
// the link's own bound of a call (callTimeout), so that the deadline the
// link puts on every call never ends a wait first.
const DefaultApplyHold = 10 * time.Second

// applyWordKept is how long the hub remembers a cluster's last word for a
// wait that comes after it. An agent waits again within moments of an
// answer; one that comes later polls anyway.
const applyWordKept = 2 * time.Minute

// applyWords holds the waits of the clusters, at most one per cluster, and
// the last word of each cluster within applyWordKept.
//
// A mark is the process's random high half and a sequence number in the
// low half: a mark of another process (the hub restarted) is never taken
// for one of this. The sequence is 32 bits and wraps; two of them are
// ordered as serial numbers (RFC 1982), which holds while fewer than 2^31
// words are told within the two minutes a word is kept.
type applyWords struct {
	mu      sync.Mutex
	process uint64
	seq     uint32
	last    map[string]applyWordAt
	waits   map[string]*applyWaiter
	closed  bool
	// told counts the words told in this process.
	told uint64
}

type applyWordAt struct {
	seq uint32
	at  time.Time
}

// applyWaiter is a wait being held. word is closed by a word for its
// cluster or the end of the process's waits; worded says which.
type applyWaiter struct {
	word   chan struct{}
	worded bool
}

func newApplyWords() applyWords {
	var b [4]byte
	if _, err := rand.Read(b[:]); err != nil {
		// The system's random source does not fail on a supported
		// platform.
		panic("link: no random bytes from the system")
	}
	// Never 0: 0 is a wait that has no mark.
	high := uint64(binary.BigEndian.Uint32(b[:])) | 1
	return applyWords{process: high << 32, last: map[string]applyWordAt{}, waits: map[string]*applyWaiter{}}
}

// mark is the mark of the sequence number seq.
func (w *applyWords) mark(seq uint32) uint64 { return w.process | uint64(seq) }

// current returns the mark to answer with now. The caller holds mu.
func (w *applyWords) current() uint64 { return w.mark(w.seq) }

// missed says whether a word came for the cluster after the answer that
// gave mark. The caller holds mu.
func (w *applyWords) missed(clusterID string, mark uint64, now time.Time) bool {
	l, ok := w.last[clusterID]
	if !ok || now.Sub(l.at) >= applyWordKept {
		return false
	}
	if mark&^math.MaxUint32 != w.process {
		// A mark of another process: a word of this one came since it
		// started, which that wait cannot have heard.
		return true
	}
	// l.seq is after the mark's sequence, as serial numbers.
	return int32(l.seq-uint32(mark&math.MaxUint32)) > 0
}

// ApplyWord tells the agent of the cluster, when it waits on this process,
// that what its poll would be given changed: an apply request, an agent
// update or an upgrade request of its cluster. It is called after the
// change was committed. Repeated words before the agent asks
// again are one word.
func (s *Server) ApplyWord(clusterID string) {
	now := s.now()
	w := &s.words
	w.mu.Lock()
	defer w.mu.Unlock()
	w.seq++
	w.told++
	w.last[clusterID] = applyWordAt{seq: w.seq, at: now}
	// The memory of words is bounded by what was said within its time.
	for id, l := range w.last {
		if now.Sub(l.at) >= applyWordKept {
			delete(w.last, id)
		}
	}
	if waiter := w.waits[clusterID]; waiter != nil {
		delete(w.waits, clusterID)
		waiter.worded = true
		close(waiter.word)
	}
}

// endApplyWaits answers every wait held, quiet, and every later one at
// once: the process stops serving.
func (s *Server) endApplyWaits() {
	w := &s.words
	w.mu.Lock()
	defer w.mu.Unlock()
	w.closed = true
	for id, waiter := range w.waits {
		delete(w.waits, id)
		close(waiter.word)
	}
}

// applyWait answers an ApplyWait of the verified identity: a word of its
// own cluster, and of no other.
func (s *Server) applyWait(ctx context.Context, id pki.AgentIdentity, req *linkv1alpha1.ApplyWaitRequest, remote string) (*linkv1alpha1.ApplyWaitResponse, error) {
	if s.apply == nil || !s.applyWords {
		// No word comes in this process: the agent polls.
		return nil, s.unimplemented()
	}
	if req.GetEpoch() == 0 || req.GetEpoch() > math.MaxInt64 || !nameRE.MatchString(req.GetStream()) {
		return nil, s.refusedError(ctx, RefusedRequest, id.ClusterID, remote)
	}
	unlock, err := s.sessions.lock(ctx, id.ClusterID)
	if err != nil {
		return nil, s.unavailable(ctx, "a wait for apply words gave up waiting for another request of its cluster", id.ClusterID, remote, err)
	}
	var (
		refusal Refusal
		fenced  bool
		over    bool
	)
	err = s.store.Read(ctx, func(q store.Queries) error {
		var err error
		refusal, fenced, over, err = s.callSession(ctx, q, id, req.GetEpoch(), req.GetStream())
		return err
	})
	// The lock is not held while the call waits: every other call of the
	// cluster goes on.
	unlock()
	switch {
	case err != nil:
		return nil, s.unavailable(ctx, "the session of a wait for apply words could not be read", id.ClusterID, remote, err)
	case refusal != "":
		return nil, s.refusedError(ctx, refusal, id.ClusterID, remote)
	case fenced:
		s.fencedIntent(ctx, "a wait for apply words", id.ClusterID, remote, over)
		return &linkv1alpha1.ApplyWaitResponse{Reply: &linkv1alpha1.ApplyWaitResponse_Fenced{Fenced: &linkv1alpha1.Fenced{}}}, nil
	}

	word := func(mark uint64) *linkv1alpha1.ApplyWaitResponse {
		return &linkv1alpha1.ApplyWaitResponse{Reply: &linkv1alpha1.ApplyWaitResponse_Word{Word: &linkv1alpha1.ApplyWord{Mark: mark}}}
	}
	quiet := func(mark uint64) *linkv1alpha1.ApplyWaitResponse {
		return &linkv1alpha1.ApplyWaitResponse{Reply: &linkv1alpha1.ApplyWaitResponse_Quiet{Quiet: &linkv1alpha1.ApplyQuiet{Mark: mark}}}
	}
	w := &s.words
	w.mu.Lock()
	switch {
	case w.closed || req.GetMark() == 0:
		// No mark yet: the agent takes one and waits with it. A process
		// that stops holds nothing.
		m := w.current()
		w.mu.Unlock()
		return quiet(m), nil
	case w.missed(id.ClusterID, req.GetMark(), s.now()):
		m := w.current()
		w.mu.Unlock()
		return word(m), nil
	}
	// One wait per cluster: a newer one (the agent's next, or that of a
	// newer session) takes the place, and the older is answered quiet.
	if old := w.waits[id.ClusterID]; old != nil {
		close(old.word)
	}
	waiter := &applyWaiter{word: make(chan struct{})}
	w.waits[id.ClusterID] = waiter
	w.mu.Unlock()

	t := time.NewTimer(s.applyHold)
	defer t.Stop()
	select {
	case <-waiter.word:
	case <-t.C:
	case <-ctx.Done():
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.waits[id.ClusterID] == waiter {
		delete(w.waits, id.ClusterID)
	}
	if waiter.worded {
		return word(w.current()), nil
	}
	// Quiet also when the caller went away: that answer is not read.
	return quiet(w.current()), nil
}

// WordsTold is how many words of apply requests this process told the
// server (ApplyWord), for any cluster.
func (s *Server) WordsTold() uint64 {
	s.words.mu.Lock()
	defer s.words.mu.Unlock()
	return s.words.told
}
