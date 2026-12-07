package link

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	"github.com/minosfleet/minosd/internal/link/linkv1alpha1"
	"github.com/minosfleet/minosd/internal/pki"
	"github.com/minosfleet/minosd/internal/store"
	"github.com/minosfleet/minosd/internal/store/sqlite"
)

// FuzzTheLink is a stateful test of the hub's side of the link: its input
// is decoded into a list of operations on one cluster with one binding and
// two agent pods, A and B, that take the session from each other as on a
// handover of the agent's Lease. After every request the hub answers, the
// test holds the protocol's properties against the store, the answer and
// what the test itself predicts (docs/design/README-link-protocol.md).
//
// The input is read two bytes at a time, an operation and its argument;
// a missing byte is 0, and at most maxFuzzOps operations are read. The
// operation is the first byte modulo 8, except that a first byte of
// opLeaveFrom (0xf8) or above is Leave; no saved input of the repository
// uses one, so every input saved before Leave keeps its operations:
//
//	0 Hello       the pod (arg bit 0: A or B) asks for a session on its
//	              stream; a Session makes its epoch the pod's.
//	1 New         the pod makes a new snapshot of its stream, which it
//	              sends from then on: 1 to 3 chunks (arg bits 1-2), its
//	              position the last one's -1, +0, +1 or +2 (bits 3-4),
//	              the declared reason none, overflow or out of order
//	              (bits 5-6). With bit 7, or once the pod numbered a
//	              snapshot of its stream, it is numbered as an agent does
//	              for a hub that takes numbered snapshots: the last
//	              position +1, declared a whole re-read; bits 3-6 are
//	              not read. An agent that numbered a stream never stops
//	              numbering it.
//	2 Chunk       the pod sends chunk 1 + (bits 1-2) of its snapshot, in
//	              its epoch, or with bit 3 in the other pod's epoch: a
//	              chunk of the active epoch on another stream than the
//	              session's.
//	3 Whole       the pod sends every chunk of its snapshot in order, in its
//	              epoch, and stops at the first answer that is not ChunkAck.
//	4 Replay      a copy of a chunk sent before comes late: the one bits
//	              0-6 count back from the latest. With bit 7, every chunk
//	              of that snapshot comes again in order, in that chunk's
//	              epoch: a whole snapshot repeated.
//	5 Restart     the hub process starts again on the same database file:
//	              a new store and a new server, its memory lost.
//	6 Time        the clock moves 10 s, 60 s, 100 s (past the session
//	              timeout) or 11 min (past the deadline of an assembly)
//	              (bits 0-1).
//	7 Pod restart the pod starts again with a new stream and no session.
//	Leave         (first byte 0xf8 to 0xff) the pod says goodbye in its
//	              session, or with arg bit 3 in the other pod's epoch. With
//	              arg bit 4 it hands its session over instead (it gives up
//	              the Lease; not a goodbye); the pod keeps its epoch, so
//	              what it sends next is a late call of the session handed
//	              over. No saved input uses Leave, so the bit changed the
//	              meaning of none.
//
// A pod sends only its newest snapshot, as the agent does after a lost
// answer or in a new session; an older one reaches the hub only as a late
// copy (Replay).
//
// What is held after every request:
//
//   - S16: a refusal, Fenced and Busy change nothing the store holds and do
//     not touch the session timer. A chunk changes the store only when it
//     is acknowledged as the last of its snapshot, a Hello only when it
//     grants a session.
//   - S1, S2, S12, S17: Fenced comes exactly to a chunk that is not of the
//     epoch and the stream of the session in the store, or of the epoch
//     whose hand-over this hub process took since its last granted Hello
//     (a restart forgets it); no epoch is granted twice, and a
//     publication's epoch never goes below the one before. A goodbye of the
//     epoch handed over is Fenced too.
//   - S14: Busy or Session is predicted from the test's own record of when
//     the hub last heard of the session (a grant, or an answer to a chunk
//     that is not a refusal or Fenced) and the session timeout.
//   - S13: Stale is predicted from the mark of the chunk's stream, and
//     comes with that mark; the view stands at its mark and no mark goes
//     down. A refusal of a chunk's form is predicted: epoch 0, or a last
//     chunk that would move the view within its stream without a declared
//     reason.
//   - S3, S4: a publication is exactly the objects of one snapshot, every
//     chunk before the last was acknowledged in the epoch of the last and
//     since the last new session or restart, and its first chunk within
//     the deadline of an assembly.
//   - S9: a ChunkAck of a last chunk means the snapshot is the view, or was
//     acknowledged so before in that epoch by that hub process; a restart
//     keeps everything the store held.
//   - S5: a publication that changes the stream or the position has
//     exactly one new gap marker, and no other has one, except that a
//     whole re-read that moves the view forward on its stream has none
//     (the written deviation).
//   - The view does not go back: on a stream, a snapshot the agent made
//     earlier is not published after one it made later, except in the
//     three cases of the known limit of snapshots that are not numbered
//     (fuzzKnownGoingBack). A numbered snapshot never goes back.
func FuzzTheLink(f *testing.F) {
	// The seeds go into the corpus only when fuzzing: a plain go test runs
	// each of them already, with the same checks and more, in
	// TestTheLinkFuzzSeedsDoWhatTheySay, and the saved inputs under
	// testdata/fuzz run here either way.
	if fuzzing() {
		for _, seed := range fuzzSeeds() {
			f.Add(seed.input)
		}
	}
	ca, err := pki.NewCA()
	if err != nil {
		f.Fatal(err)
	}
	f.Fuzz(func(t *testing.T, input []byte) {
		h := runFuzzInput(t, ca, input)
		if testing.Verbose() {
			t.Logf("what was done:\n%s", strings.Join(h.trace, "\n"))
		}
	})
}

// fuzzing says the test binary was asked to fuzz (-test.fuzz).
func fuzzing() bool {
	fl := flag.Lookup("test.fuzz")
	return fl != nil && fl.Value.String() != ""
}

// TestTheLinkFuzzSeedsDoWhatTheySay holds that each seed of FuzzTheLink
// still reaches the answers it was written for, so that a seed cannot
// become vacuous when the decoder or the hub changes.
func TestTheLinkFuzzSeedsDoWhatTheySay(t *testing.T) {
	ca, err := pki.NewCA()
	if err != nil {
		t.Fatal(err)
	}
	for _, seed := range fuzzSeeds() {
		t.Run(seed.name, func(t *testing.T) {
			h := runFuzzInput(t, ca, seed.input)
			trace := strings.Join(h.trace, "\n")
			for _, want := range seed.want {
				if !strings.Contains(trace, want) {
					t.Errorf("the seed did not reach %q; what was done:\n%s", want, trace)
				}
			}
		})
	}
}

// fuzzOp is the operation of an input's first byte.
func fuzzOp(b byte) byte {
	if b >= opLeaveFrom {
		return opLeave
	}
	return b % 8
}

func runFuzzInput(t *testing.T, ca *pki.CA, input []byte) *fuzzHub {
	t.Helper()
	h := newFuzzHub(t, ca)
	for n := 0; n < maxFuzzOps && 2*n < len(input); n++ {
		op, arg := input[2*n], byte(0)
		if 2*n+1 < len(input) {
			arg = input[2*n+1]
		}
		h.step(fuzzOp(op), arg)
		if t.Failed() {
			t.Fatalf("after operation %d; what was done:\n%s", n, strings.Join(h.trace, "\n"))
		}
	}
	return h
}

const (
	maxFuzzOps     = 48
	maxPodStreams  = 4  // streams a pod may start
	maxFuzzSends   = 96 // chunks sent in one input, copies included
	fuzzCluster    = "cl-fz"
	fuzzKeyGen     = "k1"
	opHello        = 0
	opNew          = 1
	opChunk        = 2
	opWhole        = 3
	opReplay       = 4
	opRestart      = 5
	opTime         = 6
	opPodRestart   = 7
	opLeave        = 8    // the operation, as step takes it
	opLeaveFrom    = 0xf8 // the first byte of an input from which it is Leave
	replayWholeBit = 0x80
	otherEpochBit  = 0x08
	handOverBit    = 0x10 // of Leave
	numberedBit    = 0x80 // of New

	// The protocol's numbers, written here by value so that a change of
	// the hub's own constants shows up as a failure of this test.
	fuzzSessionTimeout   = 90 * time.Second
	fuzzAssemblyDeadline = 10 * time.Minute
	fuzzRemembered       = 8 // snapshots a session's hub process remembers
)

// fuzzSnap is a snapshot one pod made: chunk j carries the one machine
// machines[j-1].
type fuzzSnap struct {
	name     string
	seq      int // the order in which the pods made their snapshots
	stream   string
	asOf     uint64
	n        uint32
	reason   linkv1alpha1.DeclaredReason
	machines []string
}

func (d *fuzzSnap) chunk(epoch uint64, i uint32) *linkv1alpha1.SnapshotChunkRequest {
	req := chunkOf(epoch, d.stream, d.name, d.asOf, i, d.n, member(d.machines[i-1], i == 1))
	req.KeyGeneration, req.Reason = fuzzKeyGen, d.reason
	return req
}

type fuzzPod struct {
	name    string
	streams int // streams started, the current one included
	stream  string
	asOf    uint64
	epoch   uint64
	snap    *fuzzSnap
	// numbers says that the pod numbered a snapshot of its stream.
	numbers bool
}

// fuzzSent is a chunk that was sent, with the snapshot it is of, whether it
// was acknowledged, the session era it was sent in and when.
type fuzzSent struct {
	req   *linkv1alpha1.SnapshotChunkRequest
	snap  *fuzzSnap
	acked bool
	era   int
	at    time.Time
}

// fuzzSession names one epoch as one hub process saw it.
type fuzzSession struct {
	process int
	epoch   uint64
}

type fuzzHub struct {
	*stand
	id    pki.AgentIdentity
	pods  [2]*fuzzPod
	snaps map[string]*fuzzSnap
	seq   int
	sent  []fuzzSent
	trace []string

	// What the test has seen, held against what comes next.
	process   int // the hub process: one more at every restart
	era       int // one more at every granted session and every restart
	grants    []uint64
	lastPub   uint64         // the epoch of the publication before
	streamSeq map[string]int // per stream, the seq of the snapshot published last
	// done is, per session and hub process, the snapshots whose last chunk
	// was acknowledged there, in the order of their first acknowledgement;
	// doneEver is every session a snapshot was so acknowledged in.
	done     map[fuzzSession][]string
	doneEver map[string][]fuzzSession
	// heard is when the hub last heard of a session, by the test's own
	// account: a grant, or an answer to one of its chunks that is not a
	// refusal or Fenced. A new hub process has heard of none.
	heard   fuzzSession
	heardAt time.Time
	heardOK bool
	// over is the epoch whose hand-over this hub process took, until it
	// grants a Hello; overOK says there is one. A new process has none.
	over   uint64
	overOK bool
}

// handedOver says whether the hub process took the hand-over of the epoch
// and granted no Hello since (S17).
func (h *fuzzHub) handedOver(epoch uint64) bool {
	return h.overOK && h.over == epoch
}

func newFuzzHub(t *testing.T, ca *pki.CA) *fuzzHub {
	t.Helper()
	path := filepath.Join(t.TempDir(), "minosd.db")
	st, err := sqlite.Open(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	s := &stand{t: t, ca: ca, store: st, path: path, logs: &lockedBuffer{}, refused: map[Refusal]int{},
		clock: time.Date(2026, 11, 23, 12, 0, 0, 0, time.UTC)}
	s.server = s.newServer()
	t.Cleanup(func() { _ = s.store.Close() })
	h := &fuzzHub{stand: s, snaps: map[string]*fuzzSnap{}, streamSeq: map[string]int{},
		done: map[fuzzSession][]string{}, doneEver: map[string][]fuzzSession{}}
	h.id = s.attach(fuzzCluster).id
	s.join(agent{id: h.id})
	for i, name := range []string{"a", "b"} {
		h.pods[i] = &fuzzPod{name: name, streams: 1, stream: name + "0"}
	}
	return h
}

func (h *fuzzHub) now() time.Time {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.clock
}

// fuzzState is what the store holds of the cluster, read in one
// transaction.
type fuzzState struct {
	view     *store.LinkView
	marks    map[string]int64
	gaps     []store.LinkGap
	machines []string
	session  store.LinkSession
	hasSess  bool
}

func (s fuzzState) String() string {
	return fmt.Sprintf("view %+v marks %v gaps %d machines %v session %v %+v", s.view, s.marks, len(s.gaps), s.machines, s.hasSess, s.session)
}

// active says whether a chunk is of the session in the store.
func (s fuzzState) active(req *linkv1alpha1.SnapshotChunkRequest) bool {
	return s.hasSess && uint64(s.session.Epoch) == req.GetEpoch() && s.session.Stream.Valid && s.session.Stream.String == req.GetStream()
}

// isView says whether a chunk is of the snapshot the view was published
// from (H2.3).
func (s fuzzState) isView(req *linkv1alpha1.SnapshotChunkRequest) bool {
	v := s.view
	return v != nil && v.Stream == req.GetStream() && v.Snapshot == req.GetSnapshot() && uint64(v.SnapshotAsOf) == req.GetAsOf() &&
		v.KeyGeneration == req.GetKeyGeneration() && uint32(v.SnapshotChunks) == req.GetCount()
}

func (h *fuzzHub) state() fuzzState {
	h.t.Helper()
	ctx := context.Background()
	st := fuzzState{marks: map[string]int64{}}
	if err := h.store.Read(ctx, func(q store.Queries) error {
		v, err := q.GetLinkView(ctx, fuzzCluster)
		switch {
		case errors.Is(err, store.ErrNotFound):
		case err != nil:
			return err
		default:
			st.view = &v
		}
		for _, p := range h.pods {
			for i := 0; i < p.streams; i++ {
				stream := fmt.Sprintf("%s%d", p.name, i)
				m, err := q.GetLinkStreamMark(ctx, string(h.id.Binding), stream)
				switch {
				case errors.Is(err, store.ErrNotFound):
				case err != nil:
					return err
				default:
					st.marks[stream] = m
				}
			}
		}
		if st.gaps, err = q.ListLinkGaps(ctx, fuzzCluster); err != nil {
			return err
		}
		rows, err := q.ListLinkViewObjects(ctx, fuzzCluster)
		if err != nil {
			return err
		}
		for _, r := range rows {
			st.machines = append(st.machines, r.Machine)
		}
		st.session, err = q.GetLinkSession(ctx, fuzzCluster)
		switch {
		case errors.Is(err, store.ErrNotFound):
			return nil
		case err != nil:
			return err
		}
		st.hasSess = true
		return nil
	}); err != nil {
		h.t.Fatal(err)
	}
	return st
}

// timer is what the hub's session timer holds of the cluster: compared
// before and after a refusal only, never used to predict an answer.
func (h *fuzzHub) timer() string {
	h.server.sessions.mu.Lock()
	defer h.server.sessions.mu.Unlock()
	hd, ok := h.server.sessions.last[fuzzCluster]
	return fmt.Sprintf("%v %d %d", ok, hd.epoch, hd.at.UnixNano())
}

func (h *fuzzHub) log(format string, args ...any) {
	h.trace = append(h.trace, fmt.Sprintf(format, args...))
}

func (h *fuzzHub) hear(epoch uint64) {
	h.heard, h.heardAt, h.heardOK = fuzzSession{process: h.process, epoch: epoch}, h.now(), true
}

func (h *fuzzHub) step(op, arg byte) {
	pod := h.pods[arg&1]
	switch op {
	case opHello:
		h.hello(pod)
	case opNew:
		h.newSnap(pod, arg)
	case opChunk:
		if pod.snap == nil {
			h.newSnap(pod, 0)
		}
		epoch, how := pod.epoch, ""
		if arg&otherEpochBit != 0 {
			epoch, how = h.pods[1-arg&1].epoch, "other pod's epoch: "
		}
		h.send(pod.snap.chunk(epoch, 1+uint32(arg>>1&3)%pod.snap.n), pod.snap, how)
	case opWhole:
		if pod.snap == nil {
			h.newSnap(pod, 0)
		}
		for i := uint32(1); i <= pod.snap.n; i++ {
			if !h.send(pod.snap.chunk(pod.epoch, i), pod.snap, "") {
				break
			}
		}
	case opReplay:
		if len(h.sent) == 0 {
			return
		}
		orig := h.sent[len(h.sent)-1-int(arg&^replayWholeBit)%len(h.sent)]
		if arg&replayWholeBit == 0 {
			h.send(proto.Clone(orig.req).(*linkv1alpha1.SnapshotChunkRequest), orig.snap, "copy ")
			return
		}
		for i := uint32(1); i <= orig.snap.n; i++ {
			if !h.send(orig.snap.chunk(orig.req.GetEpoch(), i), orig.snap, "copy ") {
				break
			}
		}
	case opRestart:
		h.restart()
	case opTime:
		d := []time.Duration{10 * time.Second, time.Minute, 100 * time.Second, 11 * time.Minute}[arg&3]
		h.advance(d)
		h.log("time +%s", d)
	case opLeave:
		epoch, how := pod.epoch, ""
		if arg&otherEpochBit != 0 {
			epoch, how = h.pods[1-arg&1].epoch, "other pod's epoch: "
		}
		if arg&handOverBit != 0 {
			h.handOver(pod, epoch, how)
			return
		}
		h.leave(pod, epoch, how)
	case opPodRestart:
		if pod.streams == maxPodStreams {
			return
		}
		pod.stream, pod.streams, pod.asOf, pod.epoch, pod.snap, pod.numbers = fmt.Sprintf("%s%d", pod.name, pod.streams), pod.streams+1, 0, 0, nil, false
		h.log("pod %s starts again on stream %s", pod.name, pod.stream)
	}
}

func (h *fuzzHub) newSnap(pod *fuzzPod, arg byte) {
	h.seq++
	reason := []linkv1alpha1.DeclaredReason{linkv1alpha1.DeclaredReason_DECLARED_REASON_UNSPECIFIED,
		linkv1alpha1.DeclaredReason_DECLARED_REASON_OVERFLOW, linkv1alpha1.DeclaredReason_DECLARED_REASON_OUT_OF_ORDER}[(arg>>5&3)%3]
	if arg&numberedBit != 0 || pod.numbers {
		pod.numbers, pod.asOf, reason = true, pod.asOf+1, linkv1alpha1.DeclaredReason_DECLARED_REASON_RE_READ
	} else {
		asOf := int64(pod.asOf) + int64(arg>>3&3) - 1
		if asOf < 0 {
			asOf = 0
		}
		pod.asOf = uint64(asOf)
	}
	d := &fuzzSnap{name: fmt.Sprintf("snap-%d", h.seq), seq: h.seq, stream: pod.stream, asOf: pod.asOf, n: 1 + uint32(arg>>1&3)%3, reason: reason}
	for j := uint32(1); j <= d.n; j++ {
		d.machines = append(d.machines, fmt.Sprintf("10.%d.%d.%d", h.seq/250, h.seq%250, j))
	}
	h.snaps[d.name], pod.snap = d, d
	h.log("pod %s makes %s of %s at %d in %d chunks, reason %d", pod.name, d.name, d.stream, d.asOf, d.n, d.reason)
}

func (h *fuzzHub) restart() {
	before := h.state()
	if err := h.store.Close(); err != nil {
		h.t.Fatal(err)
	}
	h.reopen()
	h.process++
	h.era++
	h.heardOK = false
	// The hand-over is remembered in the memory of the process only.
	h.overOK = false
	h.log("the hub starts again")
	// S9: what was committed is there after a restart.
	if after := h.state(); after.String() != before.String() {
		h.t.Errorf("a restart changed the store:\n now    %s\n before %s", after, before)
	}
}

// hello asks for a session for the pod and holds S1, S14 and S16.
func (h *fuzzHub) hello(pod *fuzzPod) {
	before, timer := h.state(), h.timer()
	// S14, H1.2: the session of the store's epoch is live while the hub
	// heard of it within the session timeout; a live session of another
	// stream is not given away.
	live := before.hasSess && h.heardOK && h.heard == (fuzzSession{process: h.process, epoch: uint64(before.session.Epoch)}) &&
		h.now().Sub(h.heardAt) < fuzzSessionTimeout
	wantBusy := live && !(before.session.Stream.Valid && before.session.Stream.String == pod.stream)

	resp, reason := h.stand.hello(h.id, pod.stream)
	after := h.state()
	switch {
	case reason != "":
		h.log("pod %s Hello on %s: refused %s", pod.name, pod.stream, reason)
		h.t.Errorf("a Hello of the active binding was refused: %s", reason)
	case resp.GetBusy() != nil:
		h.log("pod %s Hello on %s: Busy", pod.name, pod.stream)
		if !wantBusy {
			h.t.Errorf("S14: Busy while no live session of another stream stood (live %v)", live)
		}
		if after.String() != before.String() || h.timer() != timer {
			h.t.Errorf("S16: Busy changed the hub:\n now    %s %s\n before %s %s", after, h.timer(), before, timer)
		}
	case resp.GetSession() != nil:
		e := resp.GetSession().GetEpoch()
		h.log("pod %s Hello on %s: Session %d", pod.name, pod.stream, e)
		if wantBusy {
			h.t.Errorf("S14: a live session of another stream was given to %s", pod.stream)
		}
		if len(h.grants) > 0 && e <= h.grants[len(h.grants)-1] {
			h.t.Errorf("S1: epoch %d granted after %v", e, h.grants)
		}
		if !after.hasSess || uint64(after.session.Epoch) != e || after.session.Stream.String != pod.stream {
			h.t.Errorf("S1: the session granted (%d, %s) is not the store's: %s", e, pod.stream, after)
		}
		h.grants = append(h.grants, e)
		pod.epoch = e
		h.era++
		h.hear(e)
		h.overOK = false
	default:
		h.t.Errorf("a Hello was answered %v", resp)
	}
}

// leave sends a goodbye of the pod's stream in the epoch and holds what a
// goodbye may do: taken only from the store's active session, and then it
// changes nothing of the store but the attachment, which is detached, and
// ends the session timer; refused, it changes nothing at all (S16).
func (h *fuzzHub) leave(pod *fuzzPod, epoch uint64, how string) {
	before, timer, attachment := h.state(), h.timer(), h.attachment(fuzzCluster)
	// S17: a goodbye of the session handed over is a late call of it.
	active := before.hasSess && epoch != 0 && uint64(before.session.Epoch) == epoch &&
		before.session.Stream.Valid && before.session.Stream.String == pod.stream && !h.handedOver(epoch)
	var (
		resp   *linkv1alpha1.LeaveResponse
		reason Refusal
	)
	if epoch == 0 {
		// Not in the form of a goodbye: refused before anything is read.
		reason = h.leaveRefused(pod.stream)
	} else {
		resp, reason = h.stand.leave(h.id, epoch, pod.stream)
	}
	after := h.state()
	switch {
	case resp.GetLeft() != nil:
		h.log("pod %s Leave on %s, %sepoch %d: Left", pod.name, pod.stream, how, epoch)
		if !active {
			h.t.Errorf("S1: a goodbye of epoch %d on %s was taken while the store's session is %s", epoch, pod.stream, before)
		}
		if after.String() != before.String() {
			h.t.Errorf("a goodbye changed the store:\n now    %s\n before %s", after, before)
		}
		if got := h.attachment(fuzzCluster); got != "detached" {
			h.t.Errorf("a goodbye was taken and the attachment is %q", got)
		}
		if got := h.timer(); !strings.HasPrefix(got, "false ") {
			h.t.Errorf("a goodbye was taken and the session timer still holds %s", got)
		}
		h.heardOK = false
	case resp.GetFenced() != nil || reason != "":
		h.log("pod %s Leave on %s, %sepoch %d: Fenced or refused %q", pod.name, pod.stream, how, epoch, reason)
		if active {
			h.t.Errorf("the goodbye of the store's active session was refused: %q", reason)
		}
		if after.String() != before.String() || h.timer() != timer || h.attachment(fuzzCluster) != attachment {
			h.t.Errorf("S16: a refused goodbye changed the hub:\n now    %s %s %s\n before %s %s %s", after, h.timer(), h.attachment(fuzzCluster), before, timer, attachment)
		}
	default:
		h.t.Errorf("a goodbye was answered %v", resp)
	}
}

// handOver sends a hand-over of the pod's stream in the epoch and holds
// what a hand-over may do: taken only from the store's active session, and
// then it changes nothing of the store and not the attachment, and ends
// the session timer; refused, it changes nothing at all (S16).
func (h *fuzzHub) handOver(pod *fuzzPod, epoch uint64, how string) {
	before, timer, attachment := h.state(), h.timer(), h.attachment(fuzzCluster)
	active := before.hasSess && epoch != 0 && uint64(before.session.Epoch) == epoch &&
		before.session.Stream.Valid && before.session.Stream.String == pod.stream
	resp, reason := h.stand.handOver(h.id, epoch, pod.stream)
	if epoch == 0 && reason != RefusedRequest {
		h.t.Errorf("a hand-over without an epoch was answered %v, %q; want %q", resp, reason, RefusedRequest)
	}
	after := h.state()
	switch {
	case resp.GetHandedOver() != nil:
		h.log("pod %s HandOver on %s, %sepoch %d: HandedOver", pod.name, pod.stream, how, epoch)
		if !active {
			h.t.Errorf("S1: a hand-over of epoch %d on %s was taken while the store's session is %s", epoch, pod.stream, before)
		}
		if after.String() != before.String() || h.attachment(fuzzCluster) != attachment {
			h.t.Errorf("a hand-over changed the store:\n now    %s %s\n before %s %s", after, h.attachment(fuzzCluster), before, attachment)
		}
		if got := h.timer(); !strings.HasPrefix(got, "false ") {
			h.t.Errorf("a hand-over was taken and the session timer still holds %s", got)
		}
		h.heardOK = false
		h.over, h.overOK = epoch, true
	case resp.GetFenced() != nil || reason != "":
		h.log("pod %s HandOver on %s, %sepoch %d: Fenced or refused %q", pod.name, pod.stream, how, epoch, reason)
		if active {
			h.t.Errorf("the hand-over of the store's active session was refused: %q", reason)
		}
		if after.String() != before.String() || h.timer() != timer || h.attachment(fuzzCluster) != attachment {
			h.t.Errorf("S16: a refused hand-over changed the hub:\n now    %s %s %s\n before %s %s %s", after, h.timer(), h.attachment(fuzzCluster), before, timer, attachment)
		}
	default:
		h.t.Errorf("a hand-over was answered %v", resp)
	}
}

// leaveRefused sends a goodbye without an epoch and returns its refusal.
func (h *fuzzHub) leaveRefused(stream string) Refusal {
	_, reason := h.stand.leave(h.id, 0, stream)
	if reason != RefusedRequest {
		h.t.Errorf("a goodbye without an epoch was answered %q, want %q", reason, RefusedRequest)
	}
	return reason
}

// send sends a chunk of the snapshot d and holds the properties on its
// answer. It reports whether the answer was ChunkAck.
func (h *fuzzHub) send(req *linkv1alpha1.SnapshotChunkRequest, d *fuzzSnap, how string) bool {
	if len(h.sent) >= maxFuzzSends {
		return false
	}
	before, timer := h.state(), h.timer()
	resp, reason, _ := h.chunk(h.id, req)
	after := h.state()
	acked := reason == "" && resp.GetChunkAck() != nil
	h.sent = append(h.sent, fuzzSent{req: req, snap: d, acked: acked, era: h.era, at: h.now()})
	what := fmt.Sprintf("%schunk %d/%d of %s (%s@%d) in epoch %d", how, req.GetIndex(), req.GetCount(), d.name, d.stream, d.asOf, req.GetEpoch())
	changed := after.String() != before.String()

	// What the rules of H2 say before the content is looked at, in their
	// order: the form, Fenced (H2.1, H2.2), the snapshot of the view
	// (H2.3), Stale (H2.4).
	// S17: a chunk of the session whose hand-over this process took.
	wantFenced := req.GetEpoch() != 0 && (!before.active(req) || h.handedOver(req.GetEpoch()))
	mark, marked := before.marks[req.GetStream()]
	wantStale := req.GetEpoch() != 0 && !wantFenced && !before.isView(req) && marked && req.GetAsOf() < uint64(mark)
	gotStale := resp.GetNeedSnapshot().GetWhy() == linkv1alpha1.NeedSnapshotReason_NEED_SNAPSHOT_REASON_STALE

	switch {
	case reason != "":
		h.log("%s: refused %s", what, reason)
		// H2.7: the only refusals the test can provoke are a request the
		// hub does not take for its form: an epoch 0, or a last chunk that
		// would move the view within its stream and declares no reason.
		v := before.view
		jump := req.GetIndex() == req.GetCount() && !wantFenced && !before.isView(req) && !wantStale && v != nil &&
			v.Stream == req.GetStream() && uint64(v.Position) != req.GetAsOf() &&
			req.GetReason() == linkv1alpha1.DeclaredReason_DECLARED_REASON_UNSPECIFIED
		if reason != RefusedRequest || !(req.GetEpoch() == 0 || jump) {
			h.t.Errorf("%s was refused %s, and the test sees no reason for it", what, reason)
		}
	case resp.GetFenced() != nil:
		h.log("%s: Fenced", what)
	case acked:
		h.log("%s: ChunkAck %d", what, resp.GetChunkAck().GetIndex())
		if resp.GetChunkAck().GetIndex() != req.GetIndex() {
			h.t.Errorf("%s was acknowledged as %d", what, resp.GetChunkAck().GetIndex())
		}
	case resp.GetNeedSnapshot() != nil:
		h.log("%s: NeedSnapshot %s", what, resp.GetNeedSnapshot().GetWhy())
	default:
		h.t.Errorf("%s was answered %v", what, resp)
	}
	// S1, S2, S12, S17: Fenced exactly when the chunk is not of the
	// session, or of a session handed over.
	if (resp.GetFenced() != nil) != wantFenced && reason == "" {
		h.t.Errorf("S1: %s was answered %v; the session is %s", what, resp, before)
	}
	// S13, H2.4: Stale exactly below the mark, and with the mark.
	if reason == "" && gotStale != wantStale {
		h.t.Errorf("S13: %s was answered %v; Stale predicted %v (mark %d, %v)", what, resp, wantStale, mark, marked)
	}
	if gotStale && resp.GetNeedSnapshot().GetPosition() != uint64(mark) {
		h.t.Errorf("S13: %s was Stale with position %d; the mark is %d", what, resp.GetNeedSnapshot().GetPosition(), mark)
	}
	if reason != "" || resp.GetFenced() != nil {
		// S16.
		if changed || h.timer() != timer {
			h.t.Errorf("S16: %s, refused or Fenced, changed the hub:\n now    %s %s\n before %s %s", what, after, h.timer(), before, timer)
		}
		return false
	}
	h.hear(req.GetEpoch())
	if before.hasSess != after.hasSess || before.session != after.session {
		h.t.Errorf("a chunk changed the session: %s, before %s", after, before)
	}
	last := acked && req.GetIndex() == req.GetCount()
	if changed && !last {
		h.t.Errorf("S4: %s changed the store and was not acknowledged as the last chunk:\n now    %s\n before %s", what, after, before)
	}
	if last {
		h.lastAcked(req, d, before, after)
	} else if acked && before.isView(req) {
		// H2.3: any chunk of the view's snapshot is acknowledged as one of
		// a published snapshot, and the session has had it so.
		h.acknowledged(req, d)
	}
	return acked
}

// lastAcked holds what a ChunkAck of a last chunk says: the snapshot is in
// the store.
func (h *fuzzHub) lastAcked(req *linkv1alpha1.SnapshotChunkRequest, d *fuzzSnap, before, after fuzzState) {
	what := fmt.Sprintf("the last chunk of %s in epoch %d", d.name, req.GetEpoch())
	session := fuzzSession{process: h.process, epoch: req.GetEpoch()}
	switch {
	case after.view == nil || after.view.Snapshot != d.name:
		// S9, replied means stored: an acknowledged snapshot that is not the
		// view was acknowledged so before, in that session, by this hub
		// process: the only one that can remember it.
		if !slices.Contains(h.done[session], d.name) {
			h.t.Errorf("S9: %s was acknowledged and is not in the store: %s", what, after)
		}
		if after.String() != before.String() {
			h.t.Errorf("S4: %s, acknowledged as published before, changed the store:\n now    %s\n before %s", what, after, before)
		}
	case after.String() != before.String():
		h.publication(req, d, before, after)
	}
	// The view's snapshot (H2.3), or one published now: either way the
	// session has had it acknowledged.
	h.acknowledged(req, d)
}

// acknowledged records that the session had the snapshot acknowledged as
// published. The list is kept as the protocol lets the hub keep it: a name
// stays where it is while fewer than fuzzRemembered others came after it;
// one that is acknowledged again after that is put at the end again, and
// the list holds the last fuzzRemembered names.
func (h *fuzzHub) acknowledged(req *linkv1alpha1.SnapshotChunkRequest, d *fuzzSnap) {
	session := fuzzSession{process: h.process, epoch: req.GetEpoch()}
	list := h.done[session]
	if i := slices.Index(list, d.name); i >= 0 && len(list)-1-i < fuzzRemembered {
		return
	}
	list = append(slices.DeleteFunc(list, func(n string) bool { return n == d.name }), d.name)
	if len(list) > fuzzRemembered {
		list = list[len(list)-fuzzRemembered:]
	}
	h.done[session] = list
	if !slices.Contains(h.doneEver[d.name], session) {
		h.doneEver[d.name] = append(h.doneEver[d.name], session)
	}
}

// publication holds the properties of a snapshot that has just become the
// view.
func (h *fuzzHub) publication(req *linkv1alpha1.SnapshotChunkRequest, d *fuzzSnap, before, after fuzzState) {
	v := after.view
	what := fmt.Sprintf("the publication of %s in epoch %d", d.name, req.GetEpoch())
	// S3, S4: exactly the objects of one snapshot, as it was made.
	want := slices.Sorted(slices.Values(d.machines))
	if v.Stream != d.stream || uint64(v.Position) != d.asOf || uint64(v.SnapshotAsOf) != d.asOf || uint32(v.SnapshotChunks) != d.n ||
		v.KeyGeneration != fuzzKeyGen || v.Binding != string(h.id.Binding) || !slices.Equal(after.machines, want) {
		h.t.Errorf("S3: %s is not that snapshot: %s; want machines %v", what, after, want)
	}
	// S3, S2: every chunk before the last was acknowledged in this epoch,
	// since the last new session or restart; the first within the deadline
	// of an assembly.
	ofThis := func(s fuzzSent, j uint32) bool {
		return s.snap == d && s.acked && s.era == h.era && s.req.GetEpoch() == req.GetEpoch() && s.req.GetIndex() == j
	}
	for j := uint32(1); j < d.n; j++ {
		if !slices.ContainsFunc(h.sent, func(s fuzzSent) bool { return ofThis(s, j) }) {
			h.t.Errorf("S3: %s took chunk %d, which was not acknowledged in this epoch since its session began", what, j)
		}
	}
	// The assembly opened with the latest first chunk taken: within the
	// deadline of an assembly.
	if d.n > 1 {
		for i := len(h.sent) - 1; i >= 0; i-- {
			if ofThis(h.sent[i], 1) {
				if h.now().Sub(h.sent[i].at) >= fuzzAssemblyDeadline {
					h.t.Errorf("S3: %s took a first chunk older than the deadline of an assembly", what)
				}
				break
			}
		}
	}
	// S2: a publication's epoch never goes back.
	if req.GetEpoch() < h.lastPub {
		h.t.Errorf("S2: %s after a publication in epoch %d", what, h.lastPub)
	}
	h.lastPub = req.GetEpoch()
	// S13: the view stands at its mark; no mark goes down.
	if m, ok := after.marks[v.Stream]; !ok || m != v.Position {
		h.t.Errorf("S13: %s stands at %d and its mark is %d (%v)", what, v.Position, m, ok)
	}
	for stream, m := range before.marks {
		if after.marks[stream] < m {
			h.t.Errorf("S13: the mark of %s went down from %d to %d", stream, m, after.marks[stream])
		}
	}
	// S5: one gap marker for a break, none otherwise; a jump within the
	// stream declares why. A whole re-read forward on its stream is no
	// break: nothing lies between two whole snapshots (the deviation the
	// README of the protocol states).
	reRead := d.reason == linkv1alpha1.DeclaredReason_DECLARED_REASON_RE_READ
	brk := before.view == nil || before.view.Stream != v.Stream || (before.view.Position != v.Position && !reRead)
	switch added := len(after.gaps) - len(before.gaps); {
	case brk && (added != 1 || after.gaps[len(after.gaps)-1].Stream != v.Stream || after.gaps[len(after.gaps)-1].Position != v.Position):
		h.t.Errorf("S5: %s is a break and has %d new gap markers: %+v", what, added, after.gaps)
	case !brk && added != 0:
		h.t.Errorf("S5: %s is no break and has %d new gap markers", what, added)
	}
	if before.view != nil && before.view.Stream == v.Stream && before.view.Position != v.Position &&
		d.reason == linkv1alpha1.DeclaredReason_DECLARED_REASON_UNSPECIFIED {
		h.t.Errorf("S5: %s moved the view within its stream without a declared reason", what)
	}
	if before.view != nil && before.view.Stream == v.Stream && reRead && v.Position < before.view.Position {
		h.t.Errorf("S13: %s, a whole re-read, moved the view back from %d to %d", what, before.view.Position, v.Position)
	}
	// The view does not go back on its stream. A numbered snapshot never
	// does: one made later stands higher, and its mark refuses the older.
	if prev, ok := h.streamSeq[d.stream]; ok && d.seq < prev {
		if why := h.knownGoingBack(d, req.GetEpoch()); why == "" || reRead {
			h.t.Errorf("%s takes the view of %s back: a snapshot made after it was published before", what, d.stream)
		} else {
			h.log("known limit: %s goes back: %s", what, why)
		}
	}
	h.streamSeq[d.stream] = d.seq
}

// knownGoingBack names the case of the known limit of the hub (README of
// the link protocol, "Known limits") that a publication taking the view
// back is, or returns "" when it is none of them. It applies to snapshots
// that are not numbered, of an agent that numbers nothing: all of them
// stand at one position, and the hub tells a late copy of one from a new
// one only by remembering, in its process's memory, the last eight
// snapshots each session had acknowledged as published. The three cases,
// from what the test saw:
//
//   - no chunk of it was acknowledged in this session as one of a
//     published snapshot (its last chunk, or any chunk while it was the
//     view);
//   - it was, but by a hub process before the last restart;
//   - it was, by this process, and eight or more other snapshots were
//     acknowledged in this session after it.
//
// An agent that numbers its snapshots closes all three: the caller holds
// a numbered snapshot that goes back as a failure whatever this says.
func (h *fuzzHub) knownGoingBack(d *fuzzSnap, epoch uint64) string {
	list := h.done[fuzzSession{process: h.process, epoch: epoch}]
	i := slices.Index(list, d.name)
	switch {
	case i >= 0:
		return ""
	case slices.Contains(h.doneEver[d.name], fuzzSession{process: h.process, epoch: epoch}):
		return fmt.Sprintf("%d snapshots were published in its session after it", fuzzRemembered)
	case slices.ContainsFunc(h.doneEver[d.name], func(s fuzzSession) bool { return s.epoch == epoch }):
		return "the hub started again since it published it"
	default:
		return "it was never published in its session"
	}
}

// fuzzOps encodes operations for the seeds: pairs of operation and
// argument.
func fuzzOps(ops ...[2]byte) []byte {
	var b []byte
	for _, o := range ops {
		b = append(b, o[0], o[1])
	}
	return b
}

const (
	podA = 0
	podB = 1
)

// fuzzNew is the argument of New: the pod, n chunks, the step of the
// position from -1 to +2, the reason 0 to 2.
func fuzzNew(pod byte, n byte, step int, reason byte) byte {
	return pod | (n-1)<<1 | byte(step+1)<<3 | reason<<5
}

// fuzzSeed is a scenario of the tests named in the table of properties,
// written as operations, with answers it must reach.
type fuzzSeed struct {
	name  string
	input []byte
	want  []string
}

func fuzzSeeds() []fuzzSeed {
	hello := func(pod byte) [2]byte { return [2]byte{opHello, pod} }
	newSnap := func(pod, n byte, step int, reason byte) [2]byte {
		return [2]byte{opNew, fuzzNew(pod, n, step, reason)}
	}
	whole := func(pod byte) [2]byte { return [2]byte{opWhole, pod} }
	numbered := func(pod, n byte) [2]byte { return [2]byte{opNew, pod | (n-1)<<1 | numberedBit} }
	chunk := func(pod, i byte) [2]byte { return [2]byte{opChunk, pod | (i-1)<<1} }
	replay := func(back byte, all bool) [2]byte {
		if all {
			back |= replayWholeBit
		}
		return [2]byte{opReplay, back}
	}
	restart := [2]byte{opRestart, 0}
	minute := [2]byte{opTime, 1}
	past := [2]byte{opTime, 2} // past the session timeout
	var eight, eightNumbered [][2]byte
	for range fuzzRemembered {
		eight = append(eight, newSnap(podA, 1, 0, 0), whole(podA))
		eightNumbered = append(eightNumbered, numbered(podA, 1), whole(podA))
	}
	return []fuzzSeed{
		// A goodbye ends the session at once: the other pod is granted one
		// without waiting; the old session's goodbye is then Fenced.
		{"AGoodbyeEndsTheSession", fuzzOps(hello(podA), newSnap(podA, 1, 0, 0), whole(podA), [2]byte{opLeaveFrom, podA}, hello(podB),
			[2]byte{opLeaveFrom, podA}, [2]byte{opLeaveFrom, podB | otherEpochBit}),
			[]string{"pod a Leave on a0, epoch 1: Left", "pod b Hello on b0: Session 2", "pod a Leave on a0, epoch 1: Fenced or refused \"\"",
				"pod b Leave on b0, other pod's epoch: epoch 1: Fenced or refused \"\""}},
		// A hand-over ends the session at once and is no goodbye: the
		// other pod is granted one without waiting; the old session's
		// hand-over is then Fenced, and the new session stays live.
		{"AHandOverEndsTheSession", fuzzOps(hello(podA), newSnap(podA, 1, 0, 0), whole(podA), hello(podB),
			[2]byte{opLeaveFrom, podA | handOverBit}, hello(podB), [2]byte{opLeaveFrom, podA | handOverBit},
			[2]byte{opLeaveFrom, podB | otherEpochBit | handOverBit}, [2]byte{opPodRestart, podA}, hello(podA)),
			[]string{"pod b Hello on b0: Busy", "pod a HandOver on a0, epoch 1: HandedOver", "pod b Hello on b0: Session 2",
				"pod a HandOver on a0, epoch 1: Fenced or refused \"\"", "pod b HandOver on b0, other pod's epoch: epoch 1: Fenced or refused \"\"",
				"pod a Hello on a1: Busy"}},
		// A chunk of the session handed over, sent after the hand-over, is
		// Fenced and keeps nothing alive; so is a goodbye of it; the other
		// pod is granted a session at once (S17).
		{"AChunkAfterAHandOverIsFenced", fuzzOps(hello(podA), newSnap(podA, 1, 0, 0), [2]byte{opLeaveFrom, podA | handOverBit}, whole(podA),
			[2]byte{opLeaveFrom, podA}, hello(podB)),
			[]string{"pod a HandOver on a0, epoch 1: HandedOver", "chunk 1/1 of snap-1 (a0@0) in epoch 1: Fenced",
				"pod a Leave on a0, epoch 1: Fenced or refused \"\"", "pod b Hello on b0: Session 2"}},
		// The hand-over is remembered by the process that took it only: after
		// a restart the late chunk is taken and keeps the session alive, and
		// the other pod waits (the stated limit).
		{"ARestartForgetsTheHandOver", fuzzOps(hello(podA), newSnap(podA, 1, 0, 0), [2]byte{opLeaveFrom, podA | handOverBit}, restart, whole(podA),
			hello(podB)),
			[]string{"pod a HandOver on a0, epoch 1: HandedOver", "the hub starts again", "chunk 1/1 of snap-1 (a0@0) in epoch 1: ChunkAck 1",
				"pod b Hello on b0: Busy"}},
		{"BusyIsNoSignOfLife", fuzzOps(hello(podA), minute, hello(podB), minute, hello(podB)),
			[]string{"pod b Hello on b0: Busy", "pod b Hello on b0: Session 2"}},
		{"LeaseHandover", fuzzOps(hello(podA), newSnap(podA, 2, 0, 0), whole(podA), hello(podB), past, hello(podB),
			newSnap(podB, 1, 0, 0), whole(podB), chunk(podA, 1), [2]byte{opChunk, podA | otherEpochBit}, whole(podA),
			hello(podA), past, hello(podA), whole(podA)),
			[]string{"pod b Hello on b0: Busy", "pod b Hello on b0: Session 2", "chunk 1/2 of snap-1 (a0@0) in epoch 1: Fenced",
				"other pod's epoch: chunk 1/2 of snap-1 (a0@0) in epoch 2: Fenced", "pod a Hello on a0: Session 3",
				"chunk 2/2 of snap-1 (a0@0) in epoch 3: ChunkAck 2"}},
		{"LateChunkOfAnOldEpoch", fuzzOps(hello(podA), newSnap(podA, 2, 0, 0), chunk(podA, 1), hello(podA), replay(0, false),
			chunk(podA, 2), whole(podA), replay(2, false), replay(0, true)),
			[]string{"copy chunk 1/2 of snap-1 (a0@0) in epoch 1: Fenced", "chunk 2/2 of snap-1 (a0@0) in epoch 2: NeedSnapshot NEED_SNAPSHOT_REASON_CHUNK_ORDER",
				"chunk 2/2 of snap-1 (a0@0) in epoch 2: ChunkAck 2"}},
		{"RepeatedAndOlderSnapshots", fuzzOps(hello(podA), newSnap(podA, 2, 0, 0), whole(podA), replay(0, true), newSnap(podA, 1, 0, 0), whole(podA),
			replay(2, true), replay(3, false), newSnap(podA, 2, 2, 1), whole(podA), replay(5, true), hello(podA), whole(podA)),
			[]string{"copy chunk 2/2 of snap-1 (a0@0) in epoch 1: ChunkAck 2", "copy chunk 1/1 of snap-2 (a0@0) in epoch 1: NeedSnapshot NEED_SNAPSHOT_REASON_STALE",
				"chunk 2/2 of snap-3 (a0@2) in epoch 2: ChunkAck 2"}},
		{"RestartAfterTheCommit", fuzzOps(hello(podA), newSnap(podA, 2, 1, 1), whole(podA), restart, replay(0, false), replay(0, true),
			hello(podA), whole(podA), replay(3, false)),
			[]string{"the hub starts again", "copy chunk 2/2 of snap-1 (a0@1) in epoch 1: ChunkAck 2", "copy chunk 1/2 of snap-1 (a0@1) in epoch 1: Fenced"}},
		{"KnownLimitAfterARestart", fuzzOps(hello(podA), newSnap(podA, 1, 0, 0), whole(podA), newSnap(podA, 1, 0, 0), whole(podA), restart, replay(1, false)),
			[]string{"known limit: the publication of snap-1 in epoch 1 goes back: the hub started again since it published it"}},
		{"KnownLimitNeverPublished", fuzzOps(hello(podA), newSnap(podA, 2, 0, 0), chunk(podA, 1), newSnap(podA, 1, 0, 0), whole(podA), replay(1, true)),
			[]string{"known limit: the publication of snap-1 in epoch 1 goes back: it was never published in its session"}},
		{"KnownLimitAfterEightMore", fuzzOps(append(append([][2]byte{hello(podA)}, eight...), newSnap(podA, 1, 0, 0), whole(podA), replay(byte(fuzzRemembered), false))...),
			[]string{"known limit: the publication of snap-1 in epoch 1 goes back: 8 snapshots were published in its session after it"}},
		{"NotAfterSevenMore", fuzzOps(append(append([][2]byte{hello(podA)}, eight...), replay(byte(fuzzRemembered-1), false))...),
			[]string{"copy chunk 1/1 of snap-1 (a0@0) in epoch 1: ChunkAck 1"}},
		{"RepeatsDoNotCrowdOut", fuzzOps(append([][2]byte{hello(podA), newSnap(podA, 1, 0, 0), whole(podA), newSnap(podA, 1, 0, 0), whole(podA)},
			append(slices.Repeat([][2]byte{replay(0, false)}, fuzzRemembered), replay(byte(fuzzRemembered+1), false))...)...),
			[]string{"copy chunk 1/1 of snap-1 (a0@0) in epoch 1: ChunkAck 1"}},
		// The three cases of the known limit, with numbered snapshots: each
		// late copy is below the mark of its stream.
		{"NumberedNeverPublishedIsStale", fuzzOps(hello(podA), numbered(podA, 2), chunk(podA, 1), numbered(podA, 1), whole(podA), replay(1, true)),
			[]string{"chunk 1/1 of snap-2 (a0@2) in epoch 1: ChunkAck 1",
				"copy chunk 1/2 of snap-1 (a0@1) in epoch 1: NeedSnapshot NEED_SNAPSHOT_REASON_STALE"}},
		{"NumberedAfterARestartIsStale", fuzzOps(hello(podA), numbered(podA, 1), whole(podA), numbered(podA, 1), whole(podA), restart, replay(1, false)),
			[]string{"the hub starts again", "copy chunk 1/1 of snap-1 (a0@1) in epoch 1: NeedSnapshot NEED_SNAPSHOT_REASON_STALE"}},
		{"NumberedAfterEightMoreIsStale", fuzzOps(append(append([][2]byte{hello(podA)}, eightNumbered...), numbered(podA, 1), whole(podA), replay(byte(fuzzRemembered), false))...),
			[]string{"chunk 1/1 of snap-9 (a0@9) in epoch 1: ChunkAck 1", "copy chunk 1/1 of snap-1 (a0@1) in epoch 1: NeedSnapshot NEED_SNAPSHOT_REASON_STALE"}},
		// An agent that numbers from a stream's position 0 on (a hub that
		// took numbered snapshots from then on): the whole re-reads move
		// the view without a marker, past a read never published, and
		// the snapshot at 0 does not come back.
		{"NumberingFromPositionZero", fuzzOps(hello(podA), newSnap(podA, 1, 0, 0), whole(podA), numbered(podA, 1), whole(podA), numbered(podA, 2),
			chunk(podA, 1), numbered(podA, 1), whole(podA), replay(3, false)),
			[]string{"pod a makes snap-2 of a0 at 1 in 1 chunks, reason 3", "chunk 1/1 of snap-2 (a0@1) in epoch 1: ChunkAck 1",
				"chunk 1/1 of snap-4 (a0@3) in epoch 1: ChunkAck 1", "copy chunk 1/1 of snap-1 (a0@0) in epoch 1: NeedSnapshot NEED_SNAPSHOT_REASON_STALE"}},
		{"AssemblyPastItsDeadline", fuzzOps(hello(podA), newSnap(podA, 2, 0, 0), chunk(podA, 1), [2]byte{opTime, 3}, chunk(podA, 2)),
			[]string{"chunk 2/2 of snap-1 (a0@0) in epoch 1: NeedSnapshot NEED_SNAPSHOT_REASON_CHUNK_ORDER"}},
		// snap-1 to snap-9 published; a late snap-1, which the hub no longer
		// remembers, is published again and put at the end of its memory;
		// snap-10; a late snap-3 then has eight after it.
		{"ReappendedAfterEviction", fuzzOps(append(append([][2]byte{hello(podA)}, slices.Repeat([][2]byte{newSnap(podA, 1, 0, 0), whole(podA)}, 9)...),
			replay(8, false), newSnap(podA, 1, 0, 0), whole(podA), replay(8, false))...),
			[]string{"known limit: the publication of snap-1 in epoch 1 goes back: 8 snapshots were published in its session after it",
				"chunk 1/1 of snap-10 (a0@0) in epoch 1: ChunkAck 1",
				"known limit: the publication of snap-3 in epoch 1 goes back: 8 snapshots were published in its session after it"}},
		// The ordinary reconnect: the snapshot published last, sent again in
		// a new session and acknowledged there, then a late copy of it
		// after the session published another.
		{"AcknowledgedAgainInANewSession", []byte{0x00, 0x00, 0x01, 0x08, 0x03, 0x00, 0x00, 0x00, 0x03, 0x00, 0x01, 0x08, 0x03, 0x00, 0x04, 0x01},
			[]string{"chunk 1/1 of snap-1 (a0@0) in epoch 2: ChunkAck 1", "chunk 1/1 of snap-2 (a0@0) in epoch 2: ChunkAck 1",
				"copy chunk 1/1 of snap-1 (a0@0) in epoch 2: ChunkAck 1"}},
		{"NewStreamJumpAndDeadline", fuzzOps(hello(podA), newSnap(podA, 1, 2, 0), whole(podA), newSnap(podA, 3, 1, 0), whole(podA), newSnap(podA, 3, 1, 1),
			chunk(podA, 1), [2]byte{opTime, 3}, chunk(podA, 2), whole(podA), [2]byte{opPodRestart, podA}, hello(podA), past, hello(podA),
			newSnap(podA, 1, 0, 0), whole(podA), replay(4, true)),
			[]string{"chunk 3/3 of snap-2 (a0@3) in epoch 1: refused request", "chunk 2/3 of snap-3 (a0@4) in epoch 1: NeedSnapshot NEED_SNAPSHOT_REASON_CHUNK_ORDER",
				"pod a Hello on a1: Busy", "pod a Hello on a1: Session 2", "chunk 1/1 of snap-4 (a1@0) in epoch 2: ChunkAck 1"}},
	}
}

// The inputs saved under testdata keep the operations they were saved
// with: each is decoded and listed, and the one saved for a restart of the
// hub replays that restart.
func TestTheSavedFuzzInputsKeepTheirOperations(t *testing.T) {
	files, err := filepath.Glob(filepath.Join("testdata", "fuzz", "FuzzTheLink", "*"))
	if err != nil || len(files) == 0 {
		t.Fatalf("no saved inputs: %v", err)
	}
	names := []string{"Hello", "New", "Chunk", "Whole", "Replay", "Restart", "Time", "PodRestart", "Leave"}
	for _, file := range files {
		raw, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		lines := strings.Split(strings.TrimSpace(string(raw)), "\n")
		if len(lines) != 2 || !strings.HasPrefix(lines[1], "[]byte(") {
			t.Fatalf("%s is not one saved []byte", file)
		}
		text, err := strconv.Unquote(strings.TrimSuffix(strings.TrimPrefix(lines[1], "[]byte("), ")"))
		if err != nil {
			t.Fatalf("%s: %v", file, err)
		}
		var ops []string
		for i := 0; i < len(text); i += 2 {
			if b := text[i]; b >= opLeaveFrom || b%8 != fuzzOp(b) {
				ops = append(ops, fmt.Sprintf("%s(0x%02x)", names[fuzzOp(b)], b))
			} else {
				ops = append(ops, names[fuzzOp(b)])
			}
			if text[i] >= opLeaveFrom {
				t.Errorf("%s: operation %d is %#x, which meant %s before Leave and is Leave now", file, i/2, text[i], names[text[i]%8])
			}
		}
		t.Logf("%s: %s", filepath.Base(file), strings.Join(ops, " "))
		if filepath.Base(file) == "243b15f7cfe060c9" && !slices.Contains(ops, "Restart") {
			t.Errorf("%s no longer replays the restart of the hub it was saved for", file)
		}
	}
}
