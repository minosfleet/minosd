package link

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math"
	"slices"
	"sync"
	"time"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/proto"

	"github.com/minosfleet/minosd/internal/link/content"
	"github.com/minosfleet/minosd/internal/link/linkv1alpha1"
	"github.com/minosfleet/minosd/internal/pki"
	"github.com/minosfleet/minosd/internal/store"
)

// SnapshotChunk is H2 of the protocol (docs/design/README-link-protocol.md):
// it takes the chunks of a full snapshot and publishes the snapshot as the
// view of its cluster when the last one has come.
//
// What is in the store, written in the one transaction of a publication and
// synced before the last chunk is acknowledged: the view's position and the
// snapshot published last, the mark of the stream, the gap marker, the
// objects of the snapshot, and whatever Options.Publish writes of them.
// What is in this process's memory: the snapshot being assembled
// (docs/adr/0039-snapshot-commits.md). A chunk that is not the last is
// acknowledged without a commit: its ChunkAck says "taken", and a hub that
// starts again has no assembly.
//
// The rules are held in the order of the protocol, and the first that
// applies answers. A chunk is held against the record twice when it is the
// last: once on a read, like every chunk, and again in the transaction that
// publishes, which is the one that counts. Between the two, outside any
// transaction, Options.Publish derives what the hub shows of the cluster:
// that work is the snapshot's size, and the store has one writer. The lock
// of the cluster's session is held across all three, so the view that was
// read is the view that is replaced; the transaction holds that again.

// DefaultMaxAssemblyBytes is how much all snapshots being assembled may
// hold together, in bytes of memory as content.HeldBytes counts a decoded
// chunk: several times its size on the wire.
const DefaultMaxAssemblyBytes = 40 << 20

// DefaultAssemblyTimeout is how long a snapshot may take from its first
// chunk to its last. An assembly older than that is dropped.
const DefaultAssemblyTimeout = 10 * time.Minute

// Publication is a snapshot at the moment it becomes the view of its
// cluster.
type Publication struct {
	ClusterID string
	// Objects and Problems are the snapshot's, in the order of its chunks.
	// Every value passed content.Check.
	Objects  []*linkv1alpha1.ObservedObject
	Problems []*linkv1alpha1.Problem
	// Compared says that the view the snapshot replaces was published
	// under the same binding and carries digests of the same key
	// generation, and Previous is then what that view held. When the
	// binding or the generation differs, or there was no view, Previous is
	// nil: nothing is ever held against digests of another key (S6).
	Compared bool
	Previous []*linkv1alpha1.ObservedObject
	At       time.Time
	// AgentVersion is what the Hello of the snapshot's session said of the
	// agent's version, which has the form of a version or is "" when it
	// said none. AgentVersionKnown is false when this process did not
	// grant the session (it started again since): the version is then not
	// known, and what was shown before stays.
	AgentVersion      string
	AgentVersionKnown bool
	// Epoch is the epoch of the session that sent the snapshot.
	Epoch int64
}

// assembly is the snapshot of one cluster that is being assembled.
type assembly struct {
	epoch  int64
	id     snapshotID
	got    uint32
	opened time.Time
	// bytes is the memory counted for the chunks held (content.HeldBytes),
	// wire their size on the wire.
	bytes    int64
	wire     int64
	objects  []*linkv1alpha1.ObservedObject
	problems []*linkv1alpha1.Problem
}

// snapshotID is what makes two chunks chunks of one snapshot.
type snapshotID struct {
	stream, snapshot, keyGeneration string
	asOf                            uint64
	count                           uint32
	reason                          linkv1alpha1.DeclaredReason
}

// assemblies holds the snapshots being assembled, one per cluster at most.
// The assembly of a cluster is read and changed only under the lock of
// that cluster's session; mu guards the map and the total.
type assemblies struct {
	mu    sync.Mutex
	of    map[string]*assembly
	bytes int64
	max   int64
	// published holds, per cluster, the snapshots published in its
	// current epoch, the latest last, at most publishedKept of them.
	published map[string]publishedIn
}

// publishedKept is how many snapshots of an epoch the hub remembers having
// published. A copy of an older one would have to arrive after that many
// publications of its session.
const publishedKept = 8

// publishedIn is what the hub remembers of the snapshots published in one
// epoch of a cluster.
type publishedIn struct {
	epoch int64
	ids   []snapshotID
}

// wasPublished reports whether the snapshot was published in the epoch.
func (as *assemblies) wasPublished(clusterID string, epoch int64, id snapshotID) bool {
	as.mu.Lock()
	defer as.mu.Unlock()
	p := as.published[clusterID]
	if p.epoch != epoch {
		return false
	}
	for _, got := range p.ids {
		if got == id {
			return true
		}
	}
	return false
}

// remember records a snapshot published in the epoch; the record of an
// older epoch is dropped.
func (as *assemblies) remember(clusterID string, epoch int64, id snapshotID) {
	as.mu.Lock()
	defer as.mu.Unlock()
	p := as.published[clusterID]
	if p.epoch != epoch {
		p = publishedIn{epoch: epoch}
	}
	// A snapshot acknowledged again (H2.3) is remembered once: repeats
	// must not crowd out what the session published before it.
	if slices.Contains(p.ids, id) {
		return
	}
	p.ids = append(p.ids, id)
	if as.published == nil {
		as.published = map[string]publishedIn{}
	}
	if len(p.ids) > publishedKept {
		p.ids = append([]snapshotID(nil), p.ids[len(p.ids)-publishedKept:]...)
	}
	as.published[clusterID] = p
}

func (as *assemblies) get(clusterID string) *assembly {
	as.mu.Lock()
	defer as.mu.Unlock()
	return as.of[clusterID]
}

func (as *assemblies) drop(clusterID string) {
	as.mu.Lock()
	defer as.mu.Unlock()
	if a, ok := as.of[clusterID]; ok {
		as.bytes -= a.bytes
		delete(as.of, clusterID)
	}
}

// open replaces the assembly of the cluster by a, and reports false when
// all assemblies together would then hold more than the hub keeps. stale
// says, of another cluster's assembly, that no live session stands behind
// it or that it is past its deadline; such an assembly is dropped before
// room is refused.
func (as *assemblies) open(clusterID string, a *assembly, stale func(clusterID string, other *assembly) bool) bool {
	as.mu.Lock()
	defer as.mu.Unlock()
	if old, ok := as.of[clusterID]; ok {
		as.bytes -= old.bytes
		delete(as.of, clusterID)
	}
	if as.bytes+a.bytes > as.max {
		for id, other := range as.of {
			if stale(id, other) {
				as.bytes -= other.bytes
				delete(as.of, id)
			}
		}
		if as.bytes+a.bytes > as.max {
			return false
		}
	}
	as.of[clusterID] = a
	as.bytes += a.bytes
	return true
}

// grow adds n bytes to the assembly a of the cluster (takes them off when n
// is negative), and reports false when the total would go over what the hub
// keeps, or when a is no longer the assembly of the cluster: room was made
// of it for another cluster's snapshot.
func (as *assemblies) grow(clusterID string, a *assembly, n int64) bool {
	as.mu.Lock()
	defer as.mu.Unlock()
	if as.of[clusterID] != a || as.bytes+n > as.max {
		return false
	}
	a.bytes += n
	as.bytes += n
	return true
}

// chunkAnswer is what the rules of H2 say of a chunk before its content is
// looked at.
type chunkAnswer struct {
	refusal Refusal // H0
	fenced  bool    // H2.1, H2.2
	over    bool    // fenced because this process took the session's hand-over (S17)
	last    bool    // H2.3: a chunk of the snapshot published last
	stale   bool    // H2.4
	mark    int64
	epoch   int64
	// view is the view of the cluster, under whichever binding it was
	// published; own says that it was published under this one.
	view *store.LinkView
	own  bool
}

// comparable says whether a snapshot of the key generation may be held
// against the view: the view is of the same binding and its digests are of
// the same key generation. A binding has a digest key of its own agent, so
// a view of another binding is never compared with, whatever its key
// generation is called (S6).
func (a chunkAnswer) comparable(keyGeneration string) bool {
	return a.view != nil && a.own && a.view.KeyGeneration == keyGeneration
}

// decided says whether a rule has answered.
func (a chunkAnswer) decided() bool { return a.refusal != "" || a.fenced || a.last || a.stale }

// holdChunkRecord holds a chunk against the record, on the view of the store
// that q gives: H2.0 to H2.4.
func holdChunkRecord(ctx context.Context, q store.Queries, id pki.AgentIdentity, req *linkv1alpha1.SnapshotChunkRequest) (chunkAnswer, error) {
	var a chunkAnswer
	var err error
	// H2.0 (H0).
	if a.refusal, err = bindingRefusal(ctx, q, id); err != nil || a.refusal != "" {
		return a, err
	}
	sess, err := q.GetLinkSession(ctx, id.ClusterID)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return a, err
	}
	// H2.1: another epoch than the active one. H2.2: another stream than
	// the session's. A session of another binding is no session of this
	// one either.
	if err != nil || uint64(sess.Epoch) != req.GetEpoch() || !sess.Stream.Valid || sess.Stream.String != req.GetStream() ||
		!sess.Binding.Valid || sess.Binding.String != string(id.Binding) {
		a.fenced = true
		return a, nil
	}
	a.epoch = sess.Epoch
	view, err := q.GetLinkView(ctx, id.ClusterID)
	switch {
	case errors.Is(err, store.ErrNotFound):
	case err != nil:
		return a, err
	default:
		a.view, a.own = &view, view.Binding == string(id.Binding)
		// H2.3: every chunk of the snapshot published last is acknowledged
		// again, and no assembly is opened for it. Published last under
		// this binding: what another binding published is not this
		// agent's snapshot, whatever it is called.
		if a.own && view.Stream == req.GetStream() && view.Snapshot == req.GetSnapshot() && uint64(view.SnapshotAsOf) == req.GetAsOf() &&
			view.KeyGeneration == req.GetKeyGeneration() && uint32(view.SnapshotChunks) == req.GetCount() {
			a.last = true
			return a, nil
		}
	}
	// H2.4: a snapshot does not take a stream back. The mark is read, never
	// the history; the sender named the stream, so it is told the mark.
	mark, err := q.GetLinkStreamMark(ctx, string(id.Binding), req.GetStream())
	switch {
	case errors.Is(err, store.ErrNotFound):
	case err != nil:
		return a, err
	case req.GetAsOf() < uint64(mark):
		a.stale, a.mark = true, mark
		return a, nil
	}
	return a, nil
}

// holdChunk holds a chunk against the record (holdChunkRecord), and then
// against the hand-over: a chunk of an epoch this
// process took a HandOver for is Fenced although the store still names
// that epoch (S17, callSession). Every other answer of the rules, the
// acknowledgement of a late copy and Stale included, is a sign of life of
// the session, which a session handed over no longer gives.
func (s *Server) holdChunk(ctx context.Context, q store.Queries, id pki.AgentIdentity, req *linkv1alpha1.SnapshotChunkRequest) (chunkAnswer, error) {
	a, err := holdChunkRecord(ctx, q, id, req)
	if err != nil || a.refusal != "" || a.fenced {
		return a, err
	}
	if s.sessions.handedOver(id.ClusterID, int64(req.GetEpoch())) {
		return chunkAnswer{fenced: true, over: true}, nil
	}
	return a, nil
}

// keptObjects reads what the view of the cluster holds.
func (s *Server) keptObjects(ctx context.Context, clusterID string) (out []*linkv1alpha1.ObservedObject, err error) {
	var rows []store.LinkViewObjects
	if err := s.store.Read(ctx, func(q store.Queries) (err error) {
		rows, err = q.ListLinkViewObjects(ctx, clusterID)
		return err
	}); err != nil {
		return nil, err
	}
	for _, row := range rows {
		var kept linkv1alpha1.StoredObjects
		if err := proto.Unmarshal(row.Objects, &kept); err != nil {
			return nil, err
		}
		out = append(out, kept.GetObjects()...)
	}
	return out, nil
}

// errUndeclaredJump: a snapshot that moves the view within its stream and
// does not say why. The gap marker would have no reason.
var errUndeclaredJump = errors.New("a snapshot that jumps within its stream declares why")

// gapReason is H2.7: why the publication of a snapshot is a break, or ""
// when it is none: the snapshot is of the stream, the key generation and
// the position of the view it replaces, or it is a whole re-read that
// moves the view forward on its stream.
//
// A whole re-read writes no marker: it is a full snapshot numbered with
// the next sequence number the agent gave a read, so nothing lies between
// it and the view it replaces that could be missing. Its position is never
// below the view's here: H2.4 answered such a snapshot Stale before, since
// the view of a stream stands at that stream's mark. This is the one
// place where the code writes no marker for a jump within a stream
// (docs/design/README-link-protocol.md, "Numbered snapshots").
func gapReason(prev *store.LinkView, own bool, req *linkv1alpha1.SnapshotChunkRequest) (string, error) {
	switch {
	case prev == nil:
		// A first attach and the first snapshot after the hub lost its
		// database cannot be told apart.
		return store.LinkGapNoPreviousView, nil
	case !own || prev.Stream != req.GetStream():
		// A stream belongs to one binding: under another binding the same
		// name is another stream.
		return store.LinkGapNewStream, nil
	case prev.KeyGeneration != req.GetKeyGeneration():
		// Also at the same position.
		return store.LinkGapKeyChanged, nil
	case uint64(prev.Position) != req.GetAsOf():
		switch req.GetReason() {
		case linkv1alpha1.DeclaredReason_DECLARED_REASON_OVERFLOW:
			return store.LinkGapOverflow, nil
		case linkv1alpha1.DeclaredReason_DECLARED_REASON_OUT_OF_ORDER:
			return store.LinkGapOutOfOrder, nil
		case linkv1alpha1.DeclaredReason_DECLARED_REASON_RE_READ:
			return "", nil
		}
		return "", errUndeclaredJump
	}
	return "", nil
}

func ack(i uint32) *linkv1alpha1.SnapshotChunkResponse {
	return &linkv1alpha1.SnapshotChunkResponse{Reply: &linkv1alpha1.SnapshotChunkResponse_ChunkAck{ChunkAck: &linkv1alpha1.ChunkAck{Index: i}}}
}

func needSnapshot(why linkv1alpha1.NeedSnapshotReason, position *uint64) *linkv1alpha1.SnapshotChunkResponse {
	return &linkv1alpha1.SnapshotChunkResponse{Reply: &linkv1alpha1.SnapshotChunkResponse_NeedSnapshot{
		NeedSnapshot: &linkv1alpha1.NeedSnapshot{Why: why, Position: position}}}
}

// unavailable answers a call that could not be decided or committed.
func (s *Server) unavailable(ctx context.Context, what, clusterID, remote string, cause error) error {
	s.refused(RefusedUnavailable)
	s.log.ErrorContext(ctx, "link: "+what, "reason", string(RefusedUnavailable), "cluster", clusterID, "remote", remote, "error", cause.Error())
	cerr := connect.NewError(connect.CodeUnavailable, errors.New(string(RefusedUnavailable)))
	cerr.Meta().Set(RefusedHeader, string(RefusedUnavailable))
	return cerr
}

// reportRefused answers a chunk whose content the hub does not take, or
// whose snapshot is larger than the hub takes: "report" or "size". The
// answer and the log name the rule and the place, which hold no value of
// the chunk.
func (s *Server) reportRefused(ctx context.Context, clusterID, remote string, cause error) error {
	reason := RefusedReport
	if errors.Is(cause, content.ErrTooLarge) {
		reason = RefusedSize
	}
	s.refused(reason)
	s.log.WarnContext(ctx, "link: a chunk of a snapshot was refused for what it carries or for its size", "reason", string(reason), "cluster", clusterID, "remote", remote, "rule", cause.Error())
	cerr := connect.NewError(connect.CodeInvalidArgument, fmt.Errorf("%s: %w", reason, cause))
	cerr.Meta().Set(RefusedHeader, string(reason))
	return cerr
}

// overloaded answers a chunk there is no room for.
func (s *Server) overloaded(ctx context.Context, what, clusterID, remote string) error {
	s.refused(RefusedOverload)
	s.log.WarnContext(ctx, "link: "+what+": the snapshots being assembled hold all the hub keeps", "reason", string(RefusedOverload), "cluster", clusterID, "remote", remote)
	cerr := connect.NewError(connect.CodeUnavailable, errors.New(string(RefusedOverload)))
	cerr.Meta().Set(RefusedHeader, string(RefusedOverload))
	return cerr
}

// snapshotChunk answers a chunk of the verified identity.
func (s *Server) snapshotChunk(ctx context.Context, id pki.AgentIdentity, req *linkv1alpha1.SnapshotChunkRequest, remote string) (*linkv1alpha1.SnapshotChunkResponse, error) {
	// A request that is not in the form of a chunk changes nothing.
	if req.GetEpoch() == 0 || req.GetEpoch() > math.MaxInt64 || req.GetAsOf() > math.MaxInt64 ||
		!nameRE.MatchString(req.GetStream()) || !nameRE.MatchString(req.GetSnapshot()) || !nameRE.MatchString(req.GetKeyGeneration()) ||
		req.GetCount() == 0 || req.GetCount() > content.MaxChunks || req.GetIndex() == 0 || req.GetIndex() > req.GetCount() ||
		(req.GetReason() != linkv1alpha1.DeclaredReason_DECLARED_REASON_UNSPECIFIED &&
			req.GetReason() != linkv1alpha1.DeclaredReason_DECLARED_REASON_OVERFLOW &&
			req.GetReason() != linkv1alpha1.DeclaredReason_DECLARED_REASON_OUT_OF_ORDER &&
			req.GetReason() != linkv1alpha1.DeclaredReason_DECLARED_REASON_RE_READ) {
		return nil, s.refusedError(ctx, RefusedRequest, id.ClusterID, remote)
	}
	unlock, err := s.sessions.lock(ctx, id.ClusterID)
	if err != nil {
		return nil, s.unavailable(ctx, "a chunk gave up waiting for another request of its cluster", id.ClusterID, remote, err)
	}
	defer unlock()
	now := s.now()

	var held chunkAnswer
	if err := s.store.Read(ctx, func(q store.Queries) (err error) {
		held, err = s.holdChunk(ctx, q, id, req)
		return err
	}); err != nil {
		return nil, s.unavailable(ctx, "a chunk could not be held against the record", id.ClusterID, remote, err)
	}
	if resp, err, done := s.answerHeld(ctx, held, id, req, remote, now); done {
		return resp, err
	}

	sid := snapshotID{stream: req.GetStream(), snapshot: req.GetSnapshot(), keyGeneration: req.GetKeyGeneration(),
		asOf: req.GetAsOf(), count: req.GetCount(), reason: req.GetReason()}
	// H2.3, widened: a chunk of a snapshot this session published before
	// the last is a copy that came late. Every snapshot of an agent that
	// numbers no snapshot stands at one position, so the mark (H2.4) does
	// not stop it, and as a first chunk it would replace the assembly of
	// the snapshot being sent now. A copy of a numbered snapshot older
	// than the view was answered Stale by H2.4 already. It is acknowledged again,
	// like a chunk of the snapshot published last, and changes nothing.
	// A copy of an older session's chunk is Fenced (H2.1).
	if s.assemblies.wasPublished(id.ClusterID, held.epoch, sid) {
		s.sessions.hear(id.ClusterID, heard{epoch: held.epoch, at: now})
		return ack(req.GetIndex()), nil
	}
	// H2.5: the first chunk opens an assembly and replaces the one there
	// was. The others are taken only in order, only for the snapshot being
	// assembled, and only with the chunk count it was opened with.
	asm := s.assemblies.get(id.ClusterID)
	if asm != nil && (asm.epoch != held.epoch || now.Sub(asm.opened) >= s.assemblyTimeout) {
		// H1.5: an assembly of an older epoch is dropped. So is one that
		// took longer than a snapshot may.
		s.assemblies.drop(id.ClusterID)
		asm = nil
	}
	got := uint32(0)
	if asm != nil && asm.id == sid {
		got = asm.got
	}
	if req.GetIndex() != 1 && req.GetIndex() != got+1 {
		// The agent starts its snapshot again after this answer, so the
		// assembly is of no use to it: it is dropped, and a chunk that is
		// out of order keeps nothing in the hub's memory.
		s.assemblies.drop(id.ClusterID)
		s.sessions.hear(id.ClusterID, heard{epoch: held.epoch, at: now})
		s.log.InfoContext(ctx, "link: a chunk was out of order", "cluster", id.ClusterID, "epoch", held.epoch, "remote", remote)
		return needSnapshot(linkv1alpha1.NeedSnapshotReason_NEED_SNAPSHOT_REASON_CHUNK_ORDER, nil), nil
	}

	// What the chunk carries, before any of it is kept.
	if err := content.Check(req.GetObjects(), req.GetProblems()); err != nil {
		s.assemblies.drop(id.ClusterID)
		return nil, s.reportRefused(ctx, id.ClusterID, remote, err)
	}
	// Every chunk is counted while it is held, the last one too: by the
	// memory it takes decoded, and by its size on the wire for the bound
	// of one snapshot.
	size, wire := content.HeldBytes(req), int64(proto.Size(req))
	held1 := size
	if req.GetIndex() != 1 {
		held1 += asm.bytes
	}
	if held1 > s.assemblies.max {
		// More than the hub keeps for all snapshots together: it can never
		// fit, and "come again later" would be untrue.
		s.assemblies.drop(id.ClusterID)
		return nil, s.reportRefused(ctx, id.ClusterID, remote, fmt.Errorf("%w: a snapshot that takes more memory than the hub keeps for the snapshots being assembled", content.ErrTooLarge))
	}
	if req.GetIndex() == 1 {
		asm = &assembly{epoch: held.epoch, id: sid, bytes: size, wire: wire, opened: now}
		stale := func(clusterID string, other *assembly) bool {
			return !s.live(clusterID, other.epoch, now) || now.Sub(other.opened) >= s.assemblyTimeout
		}
		if !s.assemblies.open(id.ClusterID, asm, stale) {
			return nil, s.overloaded(ctx, "a snapshot was not begun", id.ClusterID, remote)
		}
	} else {
		if asm.wire+wire > content.MaxSnapshotBytes {
			s.assemblies.drop(id.ClusterID)
			return nil, s.reportRefused(ctx, id.ClusterID, remote, fmt.Errorf("%w: a snapshot of more than %d bytes", content.ErrTooLarge, content.MaxSnapshotBytes))
		}
		if !s.assemblies.grow(id.ClusterID, asm, size) {
			s.assemblies.drop(id.ClusterID)
			return nil, s.overloaded(ctx, "a snapshot was not continued", id.ClusterID, remote)
		}
		asm.wire += wire
	}
	if req.GetIndex() < req.GetCount() {
		asm.objects = append(asm.objects, req.GetObjects()...)
		asm.problems = append(asm.problems, req.GetProblems()...)
		asm.got = req.GetIndex()
		s.sessions.hear(id.ClusterID, heard{epoch: held.epoch, at: now})
		return ack(req.GetIndex()), nil
	}

	// H2.6: the last chunk publishes. Until it is committed, the last chunk
	// is counted with the assembly and not a part of it: a publication
	// that fails leaves the assembly as it was, for the chunk to come
	// again.
	// It is taken off again however this call ends, a panic included,
	// unless the snapshot was published and its assembly dropped.
	published := false
	defer func() {
		switch {
		case published:
		case req.GetIndex() == 1:
			s.assemblies.drop(id.ClusterID)
		default:
			if s.assemblies.grow(id.ClusterID, asm, -size) {
				asm.wire -= wire
			}
		}
	}()
	// The snapshot as a whole: no object twice.
	if err := content.CheckWhole(append(append([]*linkv1alpha1.ObservedObject(nil), asm.objects...), req.GetObjects()...)); err != nil {
		s.assemblies.drop(id.ClusterID)
		return nil, s.reportRefused(ctx, id.ClusterID, remote, err)
	}
	// H2.7.
	reason, err := gapReason(held.view, held.own, req)
	if err != nil {
		s.assemblies.drop(id.ClusterID)
		return nil, s.refusedError(ctx, RefusedRequest, id.ClusterID, remote)
	}
	pub := Publication{ClusterID: id.ClusterID, At: now,
		Objects:  append(append([]*linkv1alpha1.ObservedObject(nil), asm.objects...), req.GetObjects()...),
		Problems: append(append([]*linkv1alpha1.Problem(nil), asm.problems...), req.GetProblems()...)}
	pub.AgentVersion, pub.AgentVersionKnown = s.sessions.versionOf(id.ClusterID, held.epoch)
	pub.Epoch = int64(held.epoch)
	// What the hub shows of the cluster is derived here, outside any
	// transaction: the store has one writer, and this work is as large as
	// the snapshot.
	// One view is derived at a time in the whole hub: the memory that takes,
	// the old view it is held against included, is then one snapshot's,
	// whatever the number of clusters that publish at the same moment. What
	// waits is only the snapshots themselves, which are counted (assemblies).
	// The wait for that place and the time it is held are told after the
	// place is given back (or the wait given up), so that the one who
	// is told adds nothing to the time another publication waits.
	asked := s.gateNow()
	select {
	case s.deriving <- struct{}{}:
		took := s.gateNow()
		defer func() {
			heldFor := s.gateNow().Sub(took)
			<-s.deriving
			s.gateWaited(took.Sub(asked))
			s.gateHeld(heldFor)
		}()
	case <-ctx.Done():
		s.gateWaited(s.gateNow().Sub(asked))
		return nil, s.unavailable(ctx, "a snapshot gave up waiting for the view of another to be derived", id.ClusterID, remote, ctx.Err())
	}
	// H2.8, S6: the objects of the old view are held against the snapshot
	// only when both were published under one binding and carry digests of
	// one key generation. They are read apart from the view: should it move
	// in between, the write below does not take what is derived here.
	if held.comparable(req.GetKeyGeneration()) {
		if pub.Previous, err = s.keptObjects(ctx, id.ClusterID); err != nil {
			return nil, s.unavailable(ctx, "the objects kept of the view cannot be read", id.ClusterID, remote, err)
		}
		pub.Compared = true
	}
	var write func(context.Context, store.Queries) (func(), error)
	if s.publish != nil {
		if write, err = s.publish(ctx, pub); err != nil {
			if errors.Is(err, content.ErrRefused) || errors.Is(err, content.ErrTooLarge) {
				s.assemblies.drop(id.ClusterID)
				return nil, s.reportRefused(ctx, id.ClusterID, remote, err)
			}
			return nil, s.unavailable(ctx, "the view of a snapshot could not be derived", id.ClusterID, remote, err)
		}
	}
	rows, err := storedObjects(id.ClusterID, pub.Objects, pub.Problems)
	if err != nil {
		return nil, s.unavailable(ctx, "the objects of a snapshot could not be encoded", id.ClusterID, remote, err)
	}
	var (
		again    chunkAnswer
		announce func()
	)
	err = s.store.Write(ctx, func(q store.Queries) error {
		announce = nil
		var err error
		// The same rules once more, in the transaction that publishes.
		if again, err = s.holdChunk(ctx, q, id, req); err != nil || again.decided() {
			return err
		}
		// What was derived was derived against the view that was read. The
		// lock of the cluster's session makes it the view that is here
		// now; a view that moved all the same is not written over.
		if again.epoch != held.epoch || (again.view == nil) != (held.view == nil) || (again.view != nil && *again.view != *held.view) {
			return errViewMoved
		}
		// H2.6: the mark of the stream is raised to the position, then the
		// view becomes the snapshot. The store refuses a view that does not
		// stand at its mark under the active binding.
		asOf := int64(req.GetAsOf())
		if err := q.RaiseLinkStreamMark(ctx, string(id.Binding), req.GetStream(), asOf); err != nil {
			return err
		}
		if err := q.PutLinkView(ctx, store.LinkView{ClusterID: id.ClusterID, Binding: string(id.Binding), Stream: req.GetStream(), Position: asOf,
			KeyGeneration: req.GetKeyGeneration(), Snapshot: req.GetSnapshot(), SnapshotAsOf: asOf,
			SnapshotChunks: int64(req.GetCount()), PublishedAt: store.Micros(now)}); err != nil {
			return err
		}
		if err := q.ReplaceLinkViewObjects(ctx, id.ClusterID, rows); err != nil {
			return err
		}
		if reason != "" {
			gap := store.LinkGap{ClusterID: id.ClusterID, Binding: string(id.Binding), Stream: req.GetStream(), Position: asOf,
				Reason: reason, At: store.Micros(now)}
			if held.view != nil {
				gap.FromStream = sql.NullString{String: held.view.Stream, Valid: true}
				gap.FromPosition = sql.NullInt64{Int64: held.view.Position, Valid: true}
			}
			if err := q.InsertLinkGap(ctx, gap); err != nil {
				return err
			}
		}
		if write != nil {
			if announce, err = write(ctx, q); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		// Nothing was published and nothing is acknowledged. The assembly
		// stays: the agent sends the last chunk again.
		return nil, s.unavailable(ctx, "a snapshot could not be published", id.ClusterID, remote, err)
	}
	if resp, err, done := s.answerHeld(ctx, again, id, req, remote, now); done {
		return resp, err
	}
	// The snapshot is committed. Only now is it acknowledged, heard of and
	// announced.
	published = true
	s.assemblies.drop(id.ClusterID)
	s.assemblies.remember(id.ClusterID, held.epoch, sid)
	s.sessions.hear(id.ClusterID, heard{epoch: held.epoch, at: now})
	if announce != nil {
		announce()
	}
	s.log.InfoContext(ctx, "link: a snapshot was published", "cluster", id.ClusterID, "epoch", held.epoch, "stream", req.GetStream(),
		"position", req.GetAsOf(), "chunks", req.GetCount(), "objects", len(pub.Objects), "gap", reason, "compared", pub.Compared, "remote", remote)
	return ack(req.GetIndex()), nil
}

// errViewMoved: the view of the cluster is not the one a publication was
// derived against.
var errViewMoved = errors.New("the view of the cluster changed while a snapshot was being published")

// answerHeld gives the answer of the rule that applied in held, if one
// did. A refusal and Fenced change nothing, the session timer included
// (S16); the other answers are those of a live session, and the timer
// hears of it (H4.2).
func (s *Server) answerHeld(ctx context.Context, held chunkAnswer, id pki.AgentIdentity, req *linkv1alpha1.SnapshotChunkRequest, remote string, now time.Time) (*linkv1alpha1.SnapshotChunkResponse, error, bool) {
	switch {
	case held.refusal != "":
		return nil, s.refusedError(ctx, held.refusal, id.ClusterID, remote), true
	case held.fenced:
		s.refused(RefusedFenced)
		s.log.InfoContext(ctx, "link: a chunk was answered Fenced: "+fencedWhy(held.over), "reason", string(RefusedFenced), "cluster", id.ClusterID, "remote", remote)
		return &linkv1alpha1.SnapshotChunkResponse{Reply: &linkv1alpha1.SnapshotChunkResponse_Fenced{Fenced: &linkv1alpha1.Fenced{}}}, nil, true
	case held.last:
		// The snapshot published last is this session's too once it is
		// acknowledged in it, also when an earlier session published it: a
		// late copy that comes after the session published another must
		// find it remembered (H2.3, widened).
		s.assemblies.remember(id.ClusterID, held.epoch, snapshotID{stream: req.GetStream(), snapshot: req.GetSnapshot(),
			keyGeneration: req.GetKeyGeneration(), asOf: req.GetAsOf(), count: req.GetCount(), reason: req.GetReason()})
		s.sessions.hear(id.ClusterID, heard{epoch: held.epoch, at: now})
		return ack(req.GetIndex()), nil, true
	case held.stale:
		s.sessions.hear(id.ClusterID, heard{epoch: held.epoch, at: now})
		s.log.InfoContext(ctx, "link: a snapshot below the mark of its stream was not taken", "cluster", id.ClusterID, "epoch", held.epoch, "remote", remote)
		mark := uint64(held.mark)
		return needSnapshot(linkv1alpha1.NeedSnapshotReason_NEED_SNAPSHOT_REASON_STALE, &mark), nil, true
	}
	return nil, nil, false
}

// storedObjects puts the objects and problems of a snapshot into the rows
// the store keeps: one per machine, and one with the empty name for what is
// of the cluster as a whole.
func storedObjects(clusterID string, objects []*linkv1alpha1.ObservedObject, problems []*linkv1alpha1.Problem) ([]store.LinkViewObjects, error) {
	per := map[string]*linkv1alpha1.StoredObjects{}
	var order []string
	of := func(machine string) *linkv1alpha1.StoredObjects {
		if per[machine] == nil {
			per[machine] = &linkv1alpha1.StoredObjects{}
			order = append(order, machine)
		}
		return per[machine]
	}
	for _, o := range objects {
		m := of(o.GetMachine())
		m.Objects = append(m.Objects, o)
	}
	for _, p := range problems {
		m := of(p.GetMachine())
		m.Problems = append(m.Problems, p)
	}
	rows := make([]store.LinkViewObjects, 0, len(order))
	for _, machine := range order {
		b, err := proto.MarshalOptions{Deterministic: true}.Marshal(per[machine])
		if err != nil {
			return nil, err
		}
		rows = append(rows, store.LinkViewObjects{ClusterID: clusterID, Machine: machine, Objects: b})
	}
	return rows, nil
}
