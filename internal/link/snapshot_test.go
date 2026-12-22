package link

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/proto"

	"github.com/minosfleet/minosd/internal/faults/faultstore"
	"github.com/minosfleet/minosd/internal/link/content"
	"github.com/minosfleet/minosd/internal/link/linkv1alpha1"
	"github.com/minosfleet/minosd/internal/link/linkv1alpha1/linkv1alpha1connect"
	"github.com/minosfleet/minosd/internal/pki"
	"github.com/minosfleet/minosd/internal/store"
)

// The tests of H2 ask the server's SnapshotChunk directly, as an identity
// that the certificate check has verified, like the tests of H1. Each
// names the traces of the protocol's model it holds
// (docs/design/link-protocol-mutants/mutants.tsv).

func clear(s string) *linkv1alpha1.ObservedValue {
	return &linkv1alpha1.ObservedValue{Form: &linkv1alpha1.ObservedValue_Clear{Clear: s}}
}

func digest(b byte) *linkv1alpha1.ObservedValue {
	return &linkv1alpha1.ObservedValue{Form: &linkv1alpha1.ObservedValue_Digest{Digest: []byte(strings.Repeat(string(rune(b)), 32))}}
}

func field(path string, v *linkv1alpha1.ObservedValue) *linkv1alpha1.ObservedField {
	return &linkv1alpha1.ObservedField{Path: path, Value: v}
}

// member is a machine as the member list shows it.
func member(machine string, controlPlane bool) *linkv1alpha1.ObservedObject {
	return &linkv1alpha1.ObservedObject{Machine: machine, Kind: content.KindMember, Fields: []*linkv1alpha1.ObservedField{
		field("addresses[0]", clear(machine)), field("controlPlane", clear(fmt.Sprint(controlPlane))), field("hostname", digest('h')),
	}}
}

// chunkOf is chunk i of n of the snapshot snap of the stream at asOf, with
// the key generation "k1".
func chunkOf(epoch uint64, stream, snap string, asOf uint64, i, n uint32, objects ...*linkv1alpha1.ObservedObject) *linkv1alpha1.SnapshotChunkRequest {
	return &linkv1alpha1.SnapshotChunkRequest{Epoch: epoch, Stream: stream, Snapshot: snap, AsOf: asOf, KeyGeneration: "k1",
		Index: i, Count: n, Objects: objects}
}

// chunk sends a chunk. It returns the answer, or the reason of a refusal
// and its text.
func (s *stand) chunk(id pki.AgentIdentity, req *linkv1alpha1.SnapshotChunkRequest) (*linkv1alpha1.SnapshotChunkResponse, Refusal, string) {
	s.t.Helper()
	resp, err := s.server.snapshotChunk(context.Background(), id, req, "test")
	if err == nil {
		return resp, "", ""
	}
	var cerr *connect.Error
	if !errors.As(err, &cerr) || cerr.Meta().Get(RefusedHeader) == "" || resp != nil {
		s.t.Fatalf("a chunk failed without a reason: %v (answer %v)", err, resp)
	}
	return nil, Refusal(cerr.Meta().Get(RefusedHeader)), cerr.Message()
}

func (s *stand) acked(what string, id pki.AgentIdentity, req *linkv1alpha1.SnapshotChunkRequest) {
	s.t.Helper()
	resp, reason, text := s.chunk(id, req)
	if reason != "" || resp.GetChunkAck() == nil || resp.GetChunkAck().GetIndex() != req.GetIndex() {
		s.t.Fatalf("%s: %v, refused %q %q; want ChunkAck(%d)", what, resp, reason, text, req.GetIndex())
	}
}

func (s *stand) fenced(what string, id pki.AgentIdentity, req *linkv1alpha1.SnapshotChunkRequest) {
	s.t.Helper()
	if resp, reason, _ := s.chunk(id, req); reason != "" || resp.GetFenced() == nil {
		s.t.Errorf("%s: %v, refused %q; want Fenced", what, resp, reason)
	}
}

func (s *stand) need(what string, id pki.AgentIdentity, req *linkv1alpha1.SnapshotChunkRequest, why linkv1alpha1.NeedSnapshotReason) *linkv1alpha1.NeedSnapshot {
	s.t.Helper()
	resp, reason, _ := s.chunk(id, req)
	if reason != "" || resp.GetNeedSnapshot() == nil || resp.GetNeedSnapshot().GetWhy() != why {
		s.t.Errorf("%s: %v, refused %q; want NeedSnapshot(%s)", what, resp, reason, why)
		return &linkv1alpha1.NeedSnapshot{}
	}
	return resp.GetNeedSnapshot()
}

// viewState is everything the store holds of the view of a cluster under
// the binding: the position, the snapshot published last and when, the
// marks of the streams named, the gap markers and the machines.
func (s *stand) viewState(id pki.AgentIdentity, streams ...string) string {
	s.t.Helper()
	ctx := context.Background()
	var out []string
	if err := s.store.Read(ctx, func(q store.Queries) error {
		v, err := q.GetLinkView(ctx, id.ClusterID)
		switch {
		case errors.Is(err, store.ErrNotFound):
			out = append(out, "no view")
		case err != nil:
			return err
		default:
			out = append(out, fmt.Sprintf("view %s@%d key %s, last %s (%d chunks) at %d", v.Stream, v.Position, v.KeyGeneration, v.Snapshot, v.SnapshotChunks, v.PublishedAt))
		}
		for _, stream := range streams {
			mark, err := q.GetLinkStreamMark(ctx, string(id.Binding), stream)
			switch {
			case errors.Is(err, store.ErrNotFound):
				out = append(out, "mark "+stream+": none")
			case err != nil:
				return err
			default:
				out = append(out, fmt.Sprintf("mark %s: %d", stream, mark))
			}
		}
		gaps, err := q.ListLinkGaps(ctx, id.ClusterID)
		if err != nil {
			return err
		}
		for _, g := range gaps {
			from := "nothing"
			if g.FromStream.Valid {
				from = fmt.Sprintf("%s@%d", g.FromStream.String, g.FromPosition.Int64)
			}
			out = append(out, fmt.Sprintf("gap %s -> %s@%d %s", from, g.Stream, g.Position, g.Reason))
		}
		rows, err := q.ListLinkViewObjects(ctx, id.ClusterID)
		if err != nil {
			return err
		}
		for _, r := range rows {
			out = append(out, "machine "+r.Machine)
		}
		return nil
	}); err != nil {
		s.t.Fatal(err)
	}
	return strings.Join(out, "; ")
}

// still runs fn and holds that it changed nothing the hub keeps of the
// cluster: not the view, the marks, the gaps and the objects, and not the
// session and its timer (S16).
func (s *stand) still(what string, id pki.AgentIdentity, fn func()) {
	s.t.Helper()
	before := s.viewState(id, "s1", "s2")
	s.unchanged(what, id.ClusterID, fn)
	if after := s.viewState(id, "s1", "s2"); after != before {
		s.t.Errorf("%s changed the view:\n now    %s\n before %s", what, after, before)
	}
}

// onPublish makes fn what the server calls for a snapshot whose last chunk
// has come: fn runs where the view is derived, outside any transaction, and
// what it returns is announced after the commit.
func (s *stand) onPublish(fn func(p Publication) (announce func(), err error)) {
	s.server.publish = func(_ context.Context, p Publication) (func(context.Context, store.Queries) (func(), error), error) {
		announce, err := fn(p)
		if err != nil {
			return nil, err
		}
		return func(context.Context, store.Queries) (func(), error) { return announce, nil }, nil
	}
}

// joined returns an agent of a new cluster with a session of the stream.
func (s *stand) joined(clusterID, stream string) (agent, uint64) {
	s.t.Helper()
	a := s.attach(clusterID)
	s.join(a)
	return a, s.granted("the first Hello", a.id, stream)
}

// A snapshot in two chunks becomes the view when its last chunk has come,
// in one transaction and not before: the position, the mark of the stream,
// a gap marker for the first view, and the objects.
//
// Model traces: H2-mark (S13, H2.6), and the first half of S5 (H2.7,
// NoPreviousView).
func TestTheLastChunkPublishesTheSnapshot(t *testing.T) {
	s := newStand(t)
	a, e := s.joined("cl-1", "s1")
	var published []Publication
	s.onPublish(func(p Publication) (func(), error) {
		// The view is derived outside the store's one write transaction:
		// another write goes through while it is.
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		if err := s.store.Write(ctx, func(store.Queries) error { return nil }); err != nil {
			t.Errorf("a write of the store while a view is derived: %v", err)
		}
		return func() { published = append(published, p) }, nil
	})
	s.advance(time.Second)
	s.acked("the first chunk", a.id, chunkOf(e, "s1", "snap-a", 4, 1, 2, member("10.0.0.1", true)))
	if got := s.viewState(a.id, "s1"); got != "no view; mark s1: none" {
		t.Errorf("after a chunk that is not the last the store holds: %s", got)
	}
	if len(published) != 0 {
		t.Error("a snapshot was announced before its last chunk")
	}
	if !s.heardAt("cl-1").Equal(s.now()) {
		t.Error("the session timer did not hear of an accepted chunk (H4.2)")
	}
	s.acked("the last chunk", a.id, chunkOf(e, "s1", "snap-a", 4, 2, 2, member("10.0.0.2", false)))
	want := fmt.Sprintf("view s1@4 key k1, last snap-a (2 chunks) at %d; mark s1: 4; gap nothing -> s1@4 NoPreviousView; machine 10.0.0.1; machine 10.0.0.2", store.Micros(s.now()))
	if got := s.viewState(a.id, "s1"); got != want {
		t.Errorf("after the last chunk the store holds:\n %s\nwant\n %s", got, want)
	}
	if len(published) != 1 || len(published[0].Objects) != 2 || published[0].Compared || published[0].Previous != nil {
		t.Errorf("announced: %+v; want one publication of two objects, held against nothing", published)
	}
	if s.server.assemblies.get("cl-1") != nil || s.server.assemblies.bytes != 0 {
		t.Error("the assembly was kept after its publication")
	}
}

// A chunk of a binding that is not the active one is refused before
// anything else, and changes nothing.
//
// Model traces: H2-binding (S7, H2.0), S16-refusal (S16).
func TestAChunkOfABindingThatIsNotActiveIsRefused(t *testing.T) {
	s := newStand(t)
	a, e := s.joined("cl-1", "s1")
	s.acked("a chunk", a.id, chunkOf(e, "s1", "snap-a", 4, 1, 2))
	s.revokeBinding("cl-1")
	s.still("a chunk of a revoked binding", a.id, func() {
		if resp, reason, _ := s.chunk(a.id, chunkOf(e, "s1", "snap-a", 4, 2, 2)); reason != RefusedRevoked || resp != nil {
			t.Errorf("%v, refused %q; want %q", resp, reason, RefusedRevoked)
		}
	})
	stranger := pki.AgentIdentity{ClusterID: "cl-1", Binding: pki.NewBinding()}
	s.still("a chunk of a binding the hub never made", a.id, func() {
		if resp, reason, _ := s.chunk(stranger, chunkOf(e, "s1", "snap-b", 4, 1, 1)); reason != RefusedUnknown || resp != nil {
			t.Errorf("%v, refused %q; want %q", resp, reason, RefusedUnknown)
		}
	})
}

// Only the active session writes: a chunk of an older epoch, of an epoch
// that was never granted, or of another stream than the session's is
// answered Fenced and changes nothing; and a snapshot whose first chunk
// came in an older epoch is not published by its last chunk in the new one.
//
// Model traces: H2-epoch (S2, H2.1), H2-stream (S12, H2.2), S16-refusal
// (S16), H1-assembly (H1.5).
func TestOnlyTheActiveSessionsChunksAreTaken(t *testing.T) {
	s := newStand(t)
	a, e1 := s.joined("cl-1", "s1")
	s.acked("the first chunk in the first session", a.id, chunkOf(e1, "s1", "snap-a", 4, 1, 2, member("10.0.0.1", true)))
	e2 := s.granted("the stream's second Hello", a.id, "s1")
	s.still("a chunk of the older epoch", a.id, func() {
		s.fenced("the last chunk, of the older epoch", a.id, chunkOf(e1, "s1", "snap-a", 4, 2, 2))
	})
	s.still("a chunk of an epoch nobody was given", a.id, func() {
		s.fenced("a chunk of a later epoch", a.id, chunkOf(e2+1, "s1", "snap-a", 4, 1, 1))
	})
	s.still("a chunk of another stream", a.id, func() {
		s.fenced("a chunk of another stream than the session's", a.id, chunkOf(e2, "s2", "snap-b", 1, 1, 1))
	})
	// S2: the snapshot begun in the older epoch is not completed in the
	// new one.
	s.need("the last chunk of a snapshot begun in the older epoch", a.id, chunkOf(e2, "s1", "snap-a", 4, 2, 2), linkv1alpha1.NeedSnapshotReason_NEED_SNAPSHOT_REASON_CHUNK_ORDER)
	if got := s.viewState(a.id); got != "no view" {
		t.Errorf("a snapshot with a chunk of a stale epoch was published: %s", got)
	}
	// The same when the assembly of the older epoch is still in memory: the
	// rule is the chunk path's own, and does not rest on what Hello drops.
	stale := &assembly{epoch: int64(e1), got: 1, objects: []*linkv1alpha1.ObservedObject{member("10.0.0.1", true)},
		id: snapshotID{stream: "s1", snapshot: "snap-a", keyGeneration: "k1", asOf: 4, count: 2}}
	stale.opened = s.now()
	if !s.server.assemblies.open("cl-1", stale, func(string, *assembly) bool { return false }) {
		t.Fatal("no room for the assembly of the test")
	}
	s.need("the last chunk, with the older epoch's assembly in memory", a.id, chunkOf(e2, "s1", "snap-a", 4, 2, 2), linkv1alpha1.NeedSnapshotReason_NEED_SNAPSHOT_REASON_CHUNK_ORDER)
	if got := s.viewState(a.id); got != "no view" {
		t.Errorf("a snapshot with a chunk of a stale epoch was published: %s", got)
	}
}

// Every chunk of the snapshot published last is acknowledged again, also in
// a later session, and nothing is assembled or written for it.
//
// Model trace: H2-last-snap (S15, H2.3).
func TestTheSnapshotPublishedLastIsAcknowledgedAgain(t *testing.T) {
	s := newStand(t)
	a, e := s.joined("cl-1", "s1")
	s.acked("chunk 1", a.id, chunkOf(e, "s1", "snap-a", 4, 1, 2, member("10.0.0.1", true)))
	s.acked("chunk 2", a.id, chunkOf(e, "s1", "snap-a", 4, 2, 2))
	s.advance(time.Minute)
	before := s.viewState(a.id, "s1")
	for _, i := range []uint32{2, 1, 2} {
		s.acked(fmt.Sprintf("chunk %d again", i), a.id, chunkOf(e, "s1", "snap-a", 4, i, 2, member("10.9.9.9", false)))
	}
	e2 := s.granted("a Hello after a lost answer", a.id, "s1")
	s.acked("the last chunk again in the next session", a.id, chunkOf(e2, "s1", "snap-a", 4, 2, 2))
	if after := s.viewState(a.id, "s1"); after != before {
		t.Errorf("a repeated chunk of the published snapshot changed the view:\n now    %s\n before %s", after, before)
	}
	if s.server.assemblies.get("cl-1") != nil {
		t.Error("an assembly was opened for the snapshot published last")
	}
}

// A late copy of a snapshot that was published in the session before the
// one published last does not take the view back, also at the view's own
// position, where the rule of the mark does not apply: the agent numbers no
// observation, so all its snapshots stand at one position. The copy is
// acknowledged again and changes nothing, and a late copy of a first chunk
// does not cost the snapshot being assembled its place. A new snapshot at
// the same position is still published.
//
// This is the content form of "a request delivered twice within a session,
// and the view goes back".
//
// Model: S15.
func TestASnapshotPublishedBeforeTheLastIsNotPublishedAgain(t *testing.T) {
	s := newStand(t)
	a, e := s.joined("cl-1", "s1")
	oldOne := chunkOf(e, "s1", "snap-a", 0, 1, 1, member("10.0.0.1", true))
	s.acked("A", a.id, oldOne)
	oldFirst := chunkOf(e, "s1", "snap-d", 0, 1, 2, member("10.0.4.1", true))
	s.acked("D1", a.id, oldFirst)
	s.acked("D2", a.id, chunkOf(e, "s1", "snap-d", 0, 2, 2, member("10.0.4.2", false)))
	s.acked("B", a.id, chunkOf(e, "s1", "snap-b", 0, 1, 1, member("10.0.0.2", true)))
	s.still("a late copy of A, published before the last", a.id, func() {
		s.acked("A again", a.id, oldOne)
	})
	s.still("a late copy of D1, published before the last", a.id, func() {
		s.acked("D1 again", a.id, oldFirst)
	})
	// S15: the copy of a first chunk does not replace the assembly of the
	// snapshot the agent is sending now.
	s.acked("C1", a.id, chunkOf(e, "s1", "snap-c", 0, 1, 2, member("10.0.3.1", true)))
	s.acked("D1 again, while C is assembled", a.id, oldFirst)
	s.acked("C2", a.id, chunkOf(e, "s1", "snap-c", 0, 2, 2, member("10.0.3.2", false)))
	if got := s.viewState(a.id); !strings.Contains(got, "last snap-c") || !strings.HasSuffix(got, "machine 10.0.3.1; machine 10.0.3.2") {
		t.Errorf("after C: %s", got)
	}
	// A new snapshot at the same position is published.
	s.acked("E", a.id, chunkOf(e, "s1", "snap-e", 0, 1, 1, member("10.0.5.1", true)))
	if got := s.viewState(a.id); !strings.Contains(got, "last snap-e") || !strings.HasSuffix(got, "machine 10.0.5.1") {
		t.Errorf("a new snapshot at the view's position was not published: %s", got)
	}
}

// A snapshot does not take its stream back: one below the mark is answered
// Stale with the mark, whether the chunk is a late copy of an older
// snapshot or a new one.
//
// Model traces: H2-asof (S13, H2.4, N1), S13-not-durable's rule seen from
// the code (the view never below the mark).
func TestASnapshotBelowTheMarkIsStale(t *testing.T) {
	s := newStand(t)
	a, e := s.joined("cl-1", "s1")
	old := chunkOf(e, "s1", "snap-a", 4, 1, 1, member("10.0.0.1", true))
	s.acked("the snapshot at 4", a.id, old)
	next := chunkOf(e, "s1", "snap-b", 7, 1, 1, member("10.0.0.2", true))
	next.Reason = linkv1alpha1.DeclaredReason_DECLARED_REASON_OVERFLOW
	s.acked("the snapshot at 7", a.id, next)
	before := s.viewState(a.id, "s1")
	// N1: the network hands the older snapshot over once more.
	for what, req := range map[string]*linkv1alpha1.SnapshotChunkRequest{
		"the older snapshot, delivered again": old,
		"a new snapshot below the mark":       chunkOf(e, "s1", "snap-c", 6, 1, 3),
	} {
		n := s.need(what, a.id, req, linkv1alpha1.NeedSnapshotReason_NEED_SNAPSHOT_REASON_STALE)
		if n.Position == nil || n.GetPosition() != 7 {
			t.Errorf("%s: Stale tells %v, want the mark 7", what, n.Position)
		}
	}
	if after := s.viewState(a.id, "s1"); after != before {
		t.Errorf("a stale snapshot changed the view:\n now    %s\n before %s", after, before)
	}
}

// The rule against snapshots that go back reads the mark of the chunk's own
// stream, not the view: a stream the view has left is not taken back
// either, and its Stale tells that stream's mark.
//
// Model traces: H2-left-stream (S8, H2.4), H2-mark-history and H2-mark-left
// (S8, H2.4: the mark is read, and the hub keeps no history to read
// instead), H2-stale-position (L1, H2.4: the hub's half).
func TestAStreamTheViewHasLeftIsNotTakenBack(t *testing.T) {
	s := newStand(t)
	a, e := s.joined("cl-1", "s1")
	s.acked("s1 at 5", a.id, chunkOf(e, "s1", "snap-a", 5, 1, 1))
	s.advance(2 * DefaultSessionTimeout)
	e2 := s.granted("the Hello of a new stream", a.id, "s2")
	s.acked("s2 at 1", a.id, chunkOf(e2, "s2", "snap-b", 1, 1, 1))
	s.advance(2 * DefaultSessionTimeout)
	// A holder of the key that was given s1 returns to it, below its mark.
	e3 := s.granted("a Hello of the stream the view has left", a.id, "s1")
	before := s.viewState(a.id, "s1", "s2")
	n := s.need("a snapshot of s1 at 3", a.id, chunkOf(e3, "s1", "snap-c", 3, 1, 1), linkv1alpha1.NeedSnapshotReason_NEED_SNAPSHOT_REASON_STALE)
	if n.Position == nil || n.GetPosition() != 5 {
		t.Errorf("Stale tells %v, want the mark of s1, 5", n.Position)
	}
	if after := s.viewState(a.id, "s1", "s2"); after != before {
		t.Errorf("the stream was taken back:\n now    %s\n before %s", after, before)
	}
	// At its mark the stream is taken again, and the marker names both ends.
	s.acked("s1 at 5 again", a.id, chunkOf(e3, "s1", "snap-d", 5, 1, 1))
	if got := s.viewState(a.id, "s1", "s2"); !strings.Contains(got, "view s1@5") || !strings.Contains(got, "gap s2@1 -> s1@5 NewStream") || !strings.Contains(got, "mark s2: 1") {
		t.Errorf("after the return to s1: %s", got)
	}
}

// Chunks are taken in order only, for the snapshot being assembled only,
// and with the chunk count it was opened with; the first chunk opens the
// assembly anew. Nothing out of order is published, and what is published
// holds the chunks of one snapshot.
//
// Model traces: H2-chunk-order (S4, H2.5), H2-snap (S3, H2.5), S3-assembly
// (S3, three chunks).
func TestChunksAreTakenInOrderAndOfOneSnapshot(t *testing.T) {
	s := newStand(t)
	a, e := s.joined("cl-1", "s1")
	order := linkv1alpha1.NeedSnapshotReason_NEED_SNAPSHOT_REASON_CHUNK_ORDER
	s.need("chunk 2 with no assembly", a.id, chunkOf(e, "s1", "snap-a", 4, 2, 3), order)
	other := chunkOf(e, "s1", "snap-a", 4, 2, 3, member("10.7.7.10", false))
	other.KeyGeneration = "k2"
	for name, wrong := range map[string]*linkv1alpha1.SnapshotChunkRequest{
		"A3 before A2":                                chunkOf(e, "s1", "snap-a", 4, 3, 3, member("10.6.6.6", false)),
		"chunk 2 of another snapshot":                 chunkOf(e, "s1", "snap-b", 4, 2, 3, member("10.7.7.7", false)),
		"chunk 2 of the snapshot at another position": chunkOf(e, "s1", "snap-a", 5, 2, 3, member("10.7.7.8", false)),
		"chunk 2 with another chunk count":            chunkOf(e, "s1", "snap-a", 4, 2, 2, member("10.7.7.9", false)),
		"chunk 2 with another key generation":         other,
	} {
		s.acked("A1", a.id, chunkOf(e, "s1", "snap-a", 4, 1, 3, member("10.0.0.1", true)))
		s.need(name, a.id, wrong, order)
		// The agent starts its snapshot again after that answer: the
		// assembly is dropped, and holds nothing of the hub's memory.
		if s.server.assemblies.get("cl-1") != nil || s.server.assemblies.bytes != 0 {
			t.Errorf("%s: the assembly was kept (%d bytes counted)", name, s.server.assemblies.bytes)
		}
		s.need("A2 after "+name, a.id, chunkOf(e, "s1", "snap-a", 4, 2, 3, member("10.0.0.2", false)), order)
	}
	if got := s.viewState(a.id); got != "no view" {
		t.Fatalf("chunks out of order published: %s", got)
	}
	s.acked("A1", a.id, chunkOf(e, "s1", "snap-a", 4, 1, 3, member("10.0.0.1", true)))
	s.acked("A2", a.id, chunkOf(e, "s1", "snap-a", 4, 2, 3, member("10.0.0.2", false)))
	s.need("A2 again", a.id, chunkOf(e, "s1", "snap-a", 4, 2, 3, member("10.0.0.2", false)), order)
	s.need("A3 after a chunk out of order", a.id, chunkOf(e, "s1", "snap-a", 4, 3, 3, member("10.0.0.3", false)), order)
	for i, addr := range []string{"10.0.0.1", "10.0.0.2", "10.0.0.3"} {
		s.acked(fmt.Sprintf("A%d", i+1), a.id, chunkOf(e, "s1", "snap-a", 4, uint32(i+1), 3, member(addr, i == 0)))
	}
	if got := s.viewState(a.id); !strings.HasSuffix(got, "; machine 10.0.0.1; machine 10.0.0.2; machine 10.0.0.3") {
		t.Errorf("the view holds other machines than those of the one snapshot: %s", got)
	}
	// The first chunk of another snapshot replaces the assembly there was.
	s.acked("B1", a.id, chunkOf(e, "s1", "snap-b", 4, 1, 2, member("10.1.0.1", true)))
	s.acked("C1", a.id, chunkOf(e, "s1", "snap-c", 4, 1, 2, member("10.2.0.1", true)))
	s.acked("C2", a.id, chunkOf(e, "s1", "snap-c", 4, 2, 2, member("10.2.0.2", false)))
	if got := s.viewState(a.id); !strings.HasSuffix(got, "NoPreviousView; machine 10.2.0.1; machine 10.2.0.2") {
		t.Errorf("the view mixes snapshots, or wrote a marker for a snapshot at the view's own position: %s", got)
	}
}

// Every publication that is a break writes a gap marker that names both
// ends and one reason, and one that is none writes no marker: a jump within
// the stream as the agent declared it, a new stream, a key change also at
// the same position. A jump that declares no reason is refused: its marker
// would have none.
//
// Model traces: H2-marker-jump (S5, H2.7), H2-marker-key (S5, H2.7),
// S5-history's rule for snapshots.
func TestEveryBreakHasAMarkerWithItsReason(t *testing.T) {
	s := newStand(t)
	a, e := s.joined("cl-1", "s1")
	s.acked("the first view", a.id, chunkOf(e, "s1", "snap-a", 4, 1, 1))
	s.acked("the same position again", a.id, chunkOf(e, "s1", "snap-b", 4, 1, 1))
	s.still("a jump that declares no reason", a.id, func() {
		if resp, reason, _ := s.chunk(a.id, chunkOf(e, "s1", "snap-c", 6, 1, 1)); reason != RefusedRequest || resp != nil {
			t.Errorf("%v, refused %q; want %q", resp, reason, RefusedRequest)
		}
	})
	jump := chunkOf(e, "s1", "snap-d", 6, 1, 1)
	jump.Reason = linkv1alpha1.DeclaredReason_DECLARED_REASON_OVERFLOW
	s.acked("a jump after an overflow", a.id, jump)
	jump = chunkOf(e, "s1", "snap-e", 9, 1, 1)
	jump.Reason = linkv1alpha1.DeclaredReason_DECLARED_REASON_OUT_OF_ORDER
	s.acked("a jump after reports out of order", a.id, jump)
	key := chunkOf(e, "s1", "snap-f", 9, 1, 1)
	key.KeyGeneration = "k2"
	s.acked("a key change at the same position", a.id, key)
	s.advance(2 * DefaultSessionTimeout)
	e2 := s.granted("a new stream", a.id, "s2")
	next := chunkOf(e2, "s2", "snap-g", 0, 1, 1)
	next.KeyGeneration = "k2"
	s.acked("the snapshot of the new stream", a.id, next)
	want := "view s2@0 key k2, last snap-g (1 chunks) at " + fmt.Sprint(store.Micros(s.now())) + "; mark s1: 9; mark s2: 0" +
		"; gap nothing -> s1@4 NoPreviousView; gap s1@4 -> s1@6 Overflow; gap s1@6 -> s1@9 OutOfOrder; gap s1@9 -> s1@9 KeyChanged; gap s1@9 -> s2@0 NewStream"
	if got := s.viewState(a.id, "s1", "s2"); got != want {
		t.Errorf("the markers:\n %s\nwant\n %s", got, want)
	}
}

// The old view is held against a snapshot only when both carry digests of
// one key generation: after a key change the publication is given nothing
// to compare with.
//
// Model traces: H2-compare (S6, H2.8), A7-key-change (S6, A7: the hub's
// half).
func TestNothingIsComparedAcrossKeyGenerations(t *testing.T) {
	s := newStand(t)
	a, e := s.joined("cl-1", "s1")
	var got []Publication
	s.onPublish(func(p Publication) (func(), error) {
		got = append(got, p)
		return nil, nil
	})
	s.acked("the first view", a.id, chunkOf(e, "s1", "snap-a", 4, 1, 1, member("10.0.0.1", true)))
	s.acked("a snapshot of the same key", a.id, chunkOf(e, "s1", "snap-b", 4, 1, 1, member("10.0.0.2", true)))
	key := chunkOf(e, "s1", "snap-c", 4, 1, 1, member("10.0.0.3", true))
	key.KeyGeneration = "k2"
	s.acked("a snapshot of another key", a.id, key)
	if len(got) != 3 {
		t.Fatalf("%d publications, want 3", len(got))
	}
	if got[0].Compared || got[0].Previous != nil {
		t.Error("the first view was held against something")
	}
	if !got[1].Compared || len(got[1].Previous) != 1 || got[1].Previous[0].GetMachine() != "10.0.0.1" {
		t.Errorf("a snapshot of the view's key generation was held against %v (compared: %v); want the view before it", got[1].Previous, got[1].Compared)
	}
	if got[2].Compared || got[2].Previous != nil {
		t.Errorf("a snapshot of another key generation was held against the view: %v", got[2].Previous)
	}
}

// A publication that is not committed publishes nothing, acknowledges
// nothing and announces nothing; the agent sends the last chunk again. And
// a chunk that is not the last writes nothing: a hub that starts again has
// no assembly, asks for the snapshot from its first chunk, and has
// published nothing of it.
//
// Model traces: S4-not-durable and S13-not-durable (the view and the mark
// move only by a commit), the crash between a ChunkAck and the publication
// (docs/adr/0039-snapshot-commits.md).
func TestOnlyACommittedPublicationCounts(t *testing.T) {
	var fs *faultstore.Store
	s := newStandOn(t, nil, func(st store.Store) store.Store { fs = faultstore.Wrap(st); return fs })
	a, e := s.joined("cl-1", "s1")
	announced := 0
	s.onPublish(func(Publication) (func(), error) { return func() { announced++ }, nil })
	s.acked("chunk 1", a.id, chunkOf(e, "s1", "snap-a", 4, 1, 2, member("10.0.0.1", true)))
	last := chunkOf(e, "s1", "snap-a", 4, 2, 2, member("10.0.0.2", false))
	for name, at := range map[string]faultstore.Point{"a transaction that fails": faultstore.BeginWrite, "a transaction that is rolled back": faultstore.Commit} {
		if err := fs.ArmNext(at, faultstore.IO); err != nil {
			t.Fatal(err)
		}
		s.still(name, a.id, func() {
			if resp, reason, _ := s.chunk(a.id, last); reason != RefusedUnavailable || resp != nil {
				t.Errorf("%s: %v, refused %q; want %q", name, resp, reason, RefusedUnavailable)
			}
		})
		if _, fired := fs.Fired(); !fired {
			t.Errorf("%s: the fault did not fire", name)
		}
		fs.Disarm()
	}
	if announced != 0 {
		t.Error("a publication that was not committed was announced")
	}
	s.acked("the last chunk, sent again", a.id, last)
	if announced != 1 || !strings.Contains(s.viewState(a.id), "view s1@4") {
		t.Errorf("announced %d times; the store holds %s", announced, s.viewState(a.id))
	}

	// The hub starts again in the middle of the next snapshot.
	next := chunkOf(e, "s1", "snap-b", 4, 1, 2, member("10.0.0.9", true))
	s.acked("chunk 1 of the next snapshot", a.id, next)
	before := s.viewState(a.id, "s1")
	restarted, err := New(Options{CA: s.ca, Store: s.store, DNSNames: []string{"hub.example.test"}, Log: s.server.log, Now: s.now})
	if err != nil {
		t.Fatal(err)
	}
	resp, err := restarted.snapshotChunk(context.Background(), a.id, chunkOf(e, "s1", "snap-b", 4, 2, 2), "test")
	if err != nil || resp.GetNeedSnapshot().GetWhy() != linkv1alpha1.NeedSnapshotReason_NEED_SNAPSHOT_REASON_CHUNK_ORDER {
		t.Errorf("the last chunk after a restart: %v, %v; want NeedSnapshot(ChunkOrder)", resp, err)
	}
	if after := s.viewState(a.id, "s1"); after != before {
		t.Errorf("a snapshot whose first chunk was lost with the process was published:\n now    %s\n before %s", after, before)
	}
}

// heldWrites is a store whose writes wait for the test before they run.
// The test sends nil to let a write commit, or an error to have it run
// and then roll back with that error; it then hears what Write returns,
// before Write returns it.
type heldWrites struct {
	store.Store
	entered  chan struct{}
	release  chan error
	returned chan error
}

func (h heldWrites) Write(ctx context.Context, fn func(store.Queries) error) error {
	h.entered <- struct{}{}
	fail := <-h.release
	err := h.Store.Write(ctx, func(q store.Queries) error {
		if err := fn(q); err != nil {
			return err
		}
		return fail
	})
	h.returned <- err
	return err
}

// The last chunk is answered only after the transaction that publishes its
// snapshot has returned, and acknowledged only when it returned nil: no
// answer comes while the commit is held, a commit that is rolled back is
// answered Unavailable, and a commit that succeeded is answered ChunkAck.
//
// Model: S9 (no reply before durable: the ChunkAck of a last chunk says
// "committed").
func TestNoAnswerBeforeTheCommit(t *testing.T) {
	s := newStand(t)
	a, e := s.joined("cl-1", "s1")
	s.acked("chunk 1", a.id, chunkOf(e, "s1", "snap-a", 4, 1, 2, member("10.0.0.1", true)))
	last := chunkOf(e, "s1", "snap-a", 4, 2, 2, member("10.0.0.2", false))
	held := heldWrites{Store: s.server.store, entered: make(chan struct{}), release: make(chan error), returned: make(chan error)}
	s.server.store = held
	type answer struct {
		resp *linkv1alpha1.SnapshotChunkResponse
		err  error
	}
	send := func() chan answer {
		answers := make(chan answer, 1)
		go func() {
			resp, err := s.server.snapshotChunk(context.Background(), a.id, last, "test")
			answers <- answer{resp, err}
		}()
		return answers
	}
	for _, commit := range []error{errRecord, nil} {
		answers := send()
		select {
		case <-held.entered:
		case got := <-answers:
			t.Fatalf("the last chunk was answered without a commit: %v, %v", got.resp, got.err)
		case <-time.After(10 * time.Second):
			t.Fatal("the last chunk did not reach its commit")
		}
		// The commit is held: no answer may come now. A wrong answer would
		// come at once; the wait only gives it the time to.
		select {
		case got := <-answers:
			t.Fatalf("the last chunk was answered while its commit was held: %v, %v", got.resp, got.err)
		case <-time.After(200 * time.Millisecond):
		}
		held.release <- commit
		// One transaction publishes. A second one on this path would wait
		// at entered for ever: it is named, and every wait has a deadline,
		// so the test fails with a reason instead of hanging.
		var got answer
		select {
		case err := <-held.returned:
			if (err == nil) != (commit == nil) {
				t.Fatalf("the commit returned %v, want it to fail as %v", err, commit)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("the held commit did not return")
		}
		select {
		case got = <-answers:
		case <-held.entered:
			t.Fatal("a second transaction on the last chunk's path: its publication is not one commit")
		case <-time.After(10 * time.Second):
			t.Fatal("the last chunk was not answered after its commit returned")
		}
		switch {
		case commit != nil && (got.err == nil || got.resp != nil):
			t.Errorf("a publication that was rolled back was answered %v, %v; want Unavailable", got.resp, got.err)
		case commit == nil && (got.err != nil || got.resp.GetChunkAck().GetIndex() != 2):
			t.Errorf("a committed publication was answered %v, %v; want ChunkAck(2)", got.resp, got.err)
		}
		if published := strings.Contains(s.viewState(a.id), "view s1@4"); published != (commit == nil) {
			t.Errorf("after a commit that returned %v, the store holds %s", commit, s.viewState(a.id))
		}
	}
}

// A chunk that carries what a snapshot may not is refused whole, with the
// rule and the place and never the value; nothing of it or of its snapshot
// is kept.
func TestAChunkThatCarriesWhatItMayNotIsRefused(t *testing.T) {
	s := newStand(t)
	a, e := s.joined("cl-1", "s1")
	s.acked("chunk 1", a.id, chunkOf(e, "s1", "snap-a", 4, 1, 3, member("10.0.0.1", true)))
	const secret = "MarkerOfAnOwnersSecretQzX"
	bad := member("10.0.0.2", false)
	bad.Fields[2] = field("hostname", clear(secret))
	s.still("a chunk with a host name in clear", a.id, func() {
		resp, reason, text := s.chunk(a.id, chunkOf(e, "s1", "snap-a", 4, 2, 3, bad))
		want := "report: the chunk carries what a snapshot may not: object 0, field 2: a value in clear where no list allows one, or not in the form the list names there"
		if reason != RefusedReport || resp != nil || text != want {
			t.Errorf("%v, refused %q with %q; want %q with %q", resp, reason, text, RefusedReport, want)
		}
	})
	if strings.Contains(s.logs.String(), secret) {
		t.Error("the log holds the value of the refused chunk")
	}
	if s.server.assemblies.get("cl-1") != nil || s.server.assemblies.bytes != 0 {
		t.Error("the assembly of a snapshot with a refused chunk was kept")
	}
	s.need("the next chunk of the refused snapshot", a.id, chunkOf(e, "s1", "snap-a", 4, 3, 3), linkv1alpha1.NeedSnapshotReason_NEED_SNAPSHOT_REASON_CHUNK_ORDER)

	// What Options.Publish refuses for its content is refused the same way,
	// and undoes the publication.
	for want, cause := range map[Refusal]error{RefusedReport: content.ErrRefused, RefusedSize: content.ErrTooLarge} {
		s.onPublish(func(Publication) (func(), error) { return nil, fmt.Errorf("%w: the rule and the place", cause) })
		s.still("a snapshot the view refuses", a.id, func() {
			if resp, reason, _ := s.chunk(a.id, chunkOf(e, "s1", "snap-b", 4, 1, 1, member("10.0.0.1", true))); reason != want || resp != nil {
				t.Errorf("%v, refused %q; want %q", resp, reason, want)
			}
		})
		if s.server.assemblies.bytes != 0 {
			t.Errorf("after a snapshot refused as %q, %d bytes are still counted", want, s.server.assemblies.bytes)
		}
	}
}

// A request that is not in the form of a chunk changes nothing.
func TestAChunkThatIsNotOneChangesNothing(t *testing.T) {
	s := newStand(t)
	a, e := s.joined("cl-1", "s1")
	for name, change := range map[string]func(*linkv1alpha1.SnapshotChunkRequest){
		"no epoch":                      func(r *linkv1alpha1.SnapshotChunkRequest) { r.Epoch = 0 },
		"a stream that is not a name":   func(r *linkv1alpha1.SnapshotChunkRequest) { r.Stream = "s 1" },
		"a snapshot that is not a name": func(r *linkv1alpha1.SnapshotChunkRequest) { r.Snapshot = "" },
		"a key that is not a name":      func(r *linkv1alpha1.SnapshotChunkRequest) { r.KeyGeneration = strings.Repeat("k", 65) },
		"chunk 0":                       func(r *linkv1alpha1.SnapshotChunkRequest) { r.Index = 0 },
		"chunk 3 of 2":                  func(r *linkv1alpha1.SnapshotChunkRequest) { r.Index = 3 },
		"no chunk count":                func(r *linkv1alpha1.SnapshotChunkRequest) { r.Index, r.Count = 0, 0 },
		"more chunks than a snapshot":   func(r *linkv1alpha1.SnapshotChunkRequest) { r.Count = content.MaxChunks + 1 },
		"a position beyond the store's": func(r *linkv1alpha1.SnapshotChunkRequest) { r.AsOf = 1 << 63 },
		"a reason that is none":         func(r *linkv1alpha1.SnapshotChunkRequest) { r.Reason = 7 },
	} {
		req := chunkOf(e, "s1", "snap-a", 4, 1, 2)
		change(req)
		s.still(name, a.id, func() {
			if resp, reason, _ := s.chunk(a.id, req); reason != RefusedRequest || resp != nil {
				t.Errorf("%s: %v, refused %q; want %q", name, resp, reason, RefusedRequest)
			}
		})
		if s.server.assemblies.get("cl-1") != nil {
			t.Errorf("%s opened an assembly", name)
		}
	}
}

// What the snapshots being assembled hold together is bounded, in the
// memory their decoded chunks take and not in their bytes on the wire: a
// snapshot that would go over it is not begun or not continued, an
// assembly whose session is no longer live makes room, and a Hello drops
// the assembly of the epoch before it. The last chunk is counted while its
// snapshot is being published, and nothing is counted after.
func TestTheSnapshotsBeingAssembledAreBounded(t *testing.T) {
	s := newStand(t)
	a, ea := s.joined("cl-1", "s1")
	b, eb := s.joined("cl-2", "s1")
	big := func(e uint64, snap string, i uint32) *linkv1alpha1.SnapshotChunkRequest {
		req := chunkOf(e, "s1", snap, 4, i, 3)
		for m := range 40 {
			req.Objects = append(req.Objects, member(fmt.Sprintf("10.%d.%d.1", i, m), false))
		}
		return req
	}
	one := content.HeldBytes(big(ea, "snap-a", 1))
	if wire := int64(proto.Size(big(ea, "snap-a", 1))); one < 3*wire {
		t.Fatalf("a chunk of %d bytes on the wire is counted as %d: the hub counts what it holds, which is several times that", wire, one)
	}
	s.server.assemblies.max = one + one/2
	s.acked("the first snapshot begins", a.id, big(ea, "snap-a", 1))
	if s.server.assemblies.bytes != one {
		t.Fatalf("one chunk is held and %d bytes are counted, want %d", s.server.assemblies.bytes, one)
	}
	s.still("a snapshot there is no room for", b.id, func() {
		if resp, reason, _ := s.chunk(b.id, big(eb, "snap-b", 1)); reason != RefusedOverload || resp != nil {
			t.Errorf("%v, refused %q; want %q", resp, reason, RefusedOverload)
		}
	})
	s.acked("the first snapshot begins again, in the room of its own assembly", a.id, big(ea, "snap-c", 1))
	// The first cluster's session ends; its assembly makes room.
	s.advance(2 * DefaultSessionTimeout)
	eb = s.granted("the second cluster's Hello", b.id, "s1")
	s.acked("the second snapshot begins", b.id, big(eb, "snap-b", 1))
	if s.server.assemblies.get("cl-1") != nil {
		t.Error("an assembly without a live session was kept when room was needed")
	}
	// The bound holds for a chunk in the middle too, and what it refuses is
	// not counted. The first cluster is back and holds one chunk; the
	// second cluster's snapshot would fit the room by itself.
	s.server.assemblies.max = 2*one + one/2
	ea = s.granted("the first cluster's next Hello", a.id, "s1")
	s.acked("the first cluster's snapshot begins", a.id, big(ea, "snap-e", 1))
	if resp, reason, _ := s.chunk(b.id, big(eb, "snap-b", 2)); reason != RefusedOverload || resp != nil {
		t.Errorf("a second chunk there is no room for: %v, refused %q; want %q", resp, reason, RefusedOverload)
	}
	if s.server.assemblies.get("cl-2") != nil || s.server.assemblies.bytes != one {
		t.Errorf("after a chunk there was no room for, %d bytes are counted, want the first cluster's %d", s.server.assemblies.bytes, one)
	}
	// The last chunk is counted like the others while it is held.
	s.server.assemblies.max = 3*one + one/2
	s.acked("chunk 1", b.id, big(eb, "snap-b", 1))
	s.acked("chunk 2", b.id, big(eb, "snap-b", 2))
	if resp, reason, _ := s.chunk(b.id, big(eb, "snap-b", 3)); reason != RefusedOverload || resp != nil {
		t.Errorf("a last chunk there is no room for: %v, refused %q; want %q", resp, reason, RefusedOverload)
	}
	s.server.assemblies.max = 5 * one
	s.acked("chunk 1", b.id, big(eb, "snap-b", 1))
	s.acked("chunk 2", b.id, big(eb, "snap-b", 2))
	whole := s.server.store
	s.server.store = writeFails{whole}
	if _, reason, _ := s.chunk(b.id, big(eb, "snap-b", 3)); reason != RefusedUnavailable {
		t.Errorf("a publication that fails: refused %q; want %q", reason, RefusedUnavailable)
	}
	s.server.store = whole
	if s.server.assemblies.bytes != 3*one {
		t.Errorf("after a publication that failed %d bytes are counted, want the two chunks of the assembly and the first cluster's, %d", s.server.assemblies.bytes, 3*one)
	}
	s.acked("chunk 3, sent again", b.id, big(eb, "snap-b", 3))
	if s.server.assemblies.bytes != one {
		t.Errorf("after a publication %d bytes are counted, want the first cluster's %d", s.server.assemblies.bytes, one)
	}
	s.acked("the next snapshot begins", b.id, big(eb, "snap-d", 1))
	// An assembly that room was made of while a chunk of it was on its way
	// is not counted again.
	as := assemblies{of: map[string]*assembly{}, max: 100}
	gone := &assembly{bytes: 10}
	as.open("cl-9", gone, func(string, *assembly) bool { return false })
	as.drop("cl-9")
	if as.grow("cl-9", gone, 5) || as.bytes != 0 {
		t.Errorf("an assembly the hub no longer keeps grew; %d bytes are counted", as.bytes)
	}
	s.granted("a Hello of the second cluster", b.id, "s1")
	if s.server.assemblies.get("cl-2") != nil || s.server.assemblies.bytes != one {
		t.Errorf("a Hello left the assembly of the epoch before it (%d bytes held)", s.server.assemblies.bytes)
	}
}

// A snapshot has a deadline from its first chunk to its last: an assembly
// older than that is dropped when its next chunk comes, and makes room for
// another cluster's snapshot although its session is live.
func TestAnAssemblyHasADeadline(t *testing.T) {
	s := newStand(t)
	a, ea := s.joined("cl-1", "s1")
	b, eb := s.joined("cl-2", "s1")
	first := chunkOf(ea, "s1", "snap-a", 4, 1, 3, member("10.0.0.1", true))
	s.acked("chunk 1", a.id, first)
	// The session is kept alive all the while, as a slow agent would.
	for range int(DefaultAssemblyTimeout/(DefaultSessionTimeout/2)) + 1 {
		s.advance(DefaultSessionTimeout / 2)
		if !s.server.live("cl-1", int64(ea), s.now()) {
			t.Fatal("the session of the test ended")
		}
		s.server.sessions.hear("cl-1", heard{epoch: int64(ea), at: s.now()})
	}
	s.server.assemblies.max = content.HeldBytes(first) + 1
	s.acked("another cluster's snapshot, in the room of the one past its deadline", b.id, chunkOf(eb, "s1", "snap-b", 4, 1, 3, member("10.0.0.1", true)))
	if s.server.assemblies.get("cl-1") != nil {
		t.Error("an assembly past its deadline was kept when room was needed")
	}
	// The same by its own next chunk.
	s.server.assemblies.max = DefaultMaxAssemblyBytes
	s.acked("chunk 1 again", a.id, first)
	s.advance(DefaultAssemblyTimeout)
	s.server.sessions.hear("cl-1", heard{epoch: int64(ea), at: s.now()})
	s.need("chunk 2 after the deadline", a.id, chunkOf(ea, "s1", "snap-a", 4, 2, 3), linkv1alpha1.NeedSnapshotReason_NEED_SNAPSHOT_REASON_CHUNK_ORDER)
	if got := s.viewState(a.id); got != "no view" || s.server.assemblies.get("cl-1") != nil {
		t.Errorf("an assembly past its deadline was continued: %s", got)
	}
}

// The view belongs to the binding whose agent published it. Under a new
// binding a chunk that names the old view's snapshot is not answered as
// published, and the first snapshot of the new binding is held against
// nothing: the new agent has a digest key of its own, whatever it calls its
// generation.
//
// Model traces: H2-last-snap's rule and H2-compare (S6, H2.8) across a new
// attach, which the model does not reach: there a view is its stream's.
func TestTheViewBelongsToItsBinding(t *testing.T) {
	s := newStand(t)
	a, e := s.joined("cl-1", "s1")
	var got []Publication
	s.onPublish(func(p Publication) (func(), error) {
		got = append(got, p)
		return nil, nil
	})
	s.acked("the view of the first binding", a.id, chunkOf(e, "s1", "snap-a", 4, 1, 1, member("10.0.0.1", true)))
	// The cluster is attached again: a new binding, a new agent, and by
	// chance or by design the same names.
	b := s.attach("cl-1")
	s.join(b)
	e2 := s.granted("the Hello of the new binding", b.id, "s1")
	s.acked("a chunk that names the old view's snapshot", b.id, chunkOf(e2, "s1", "snap-a", 4, 1, 1, member("10.0.0.2", true)))
	if len(got) != 2 {
		t.Fatalf("%d publications, want 2: the chunk of the new binding was answered as published and nothing was", len(got))
	}
	if got[1].Compared || got[1].Previous != nil {
		t.Errorf("the first snapshot of a new binding was held against the view of the old one: %v", got[1].Previous)
	}
	want := "view s1@4 key k1, last snap-a (1 chunks) at " + fmt.Sprint(store.Micros(s.now())) + "; mark s1: 4" +
		"; gap nothing -> s1@4 NoPreviousView; gap s1@4 -> s1@4 NewStream; machine 10.0.0.2"
	if state := s.viewState(b.id, "s1"); state != want {
		t.Errorf("under the new binding the store holds:\n %s\nwant\n %s", state, want)
	}
	// Under its own binding the snapshot is the one published last again.
	s.onPublish(func(Publication) (func(), error) {
		t.Error("a chunk of the snapshot published last was published again")
		return nil, nil
	})
	s.acked("the same chunk again", b.id, chunkOf(e2, "s1", "snap-a", 4, 1, 1))
}

// One chunk of a cluster is read and handled at a time: a second one at the
// same moment is refused before its body is read, and does not wait.
func TestOneChunkOfAClusterAtATime(t *testing.T) {
	s := newStand(t)
	a, e := s.joined("cl-1", "s1")
	c := s.client(a.cert)
	body, err := proto.Marshal(chunkOf(e, "s1", "snap-a", 4, 1, 2, member("10.0.0.1", true)))
	if err != nil {
		t.Fatal(err)
	}
	// A chunk of the cluster is on its way through the hub.
	s.server.chunksMu.Lock()
	s.server.chunks[busyKey("cl-1", SnapshotChunkPath)] = true
	s.server.chunksMu.Unlock()
	if status, refused, _ := s.post(c, http.MethodPost, SnapshotChunkPath, body, nil); status != http.StatusServiceUnavailable || refused != string(RefusedOverload) {
		t.Errorf("a second chunk at the same moment: %d, refused %q; want 503 %q", status, refused, RefusedOverload)
	}
	if s.server.assemblies.get("cl-1") != nil {
		t.Error("the second chunk was taken")
	}
	// A Hello of the cluster is not held up by it.
	if status, refused, _ := s.post(c, http.MethodPost, linkv1alpha1connect.AgentLinkHelloProcedure, helloBody(t, "s1"), nil); status != http.StatusOK || refused != "" {
		t.Errorf("a Hello while a chunk is on its way: %d, refused %q", status, refused)
	}
	s.server.chunksMu.Lock()
	delete(s.server.chunks, busyKey("cl-1", SnapshotChunkPath))
	s.server.chunksMu.Unlock()
	body, err = proto.Marshal(chunkOf(e+1, "s1", "snap-a", 4, 1, 2, member("10.0.0.1", true)))
	if err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if status, refused, text := s.post(c, http.MethodPost, SnapshotChunkPath, body, nil); status != http.StatusOK || refused != "" {
			t.Errorf("a chunk when no other is on its way: %d, refused %q: %s", status, refused, text)
		}
	}
	s.server.chunksMu.Lock()
	defer s.server.chunksMu.Unlock()
	if len(s.server.chunks) != 0 {
		t.Errorf("after the calls the hub still counts a chunk on its way: %v", s.server.chunks)
	}
}

// On the wire a chunk may be as large as a chunk and no larger, the other
// calls stay as small as they were, and a chunk with more objects than a
// chunk holds is refused before it is decoded.
func TestAChunkOnTheWire(t *testing.T) {
	s := newStand(t)
	a, e := s.joined("cl-1", "s1")
	c := s.client(a.cert)
	body := func(req *linkv1alpha1.SnapshotChunkRequest) []byte {
		b, err := proto.Marshal(req)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	large := chunkOf(e, "s1", "snap-a", 4, 1, 2)
	for i := range 600 {
		large.Objects = append(large.Objects, member(fmt.Sprintf("10.%d.%d.1", i/250, i%250), false))
	}
	if len(body(large)) <= 2*MaxCallBytes {
		t.Fatalf("the chunk of the test has %d bytes, no more than the other calls take", len(body(large)))
	}
	if status, refused, text := s.post(c, http.MethodPost, SnapshotChunkPath, body(large), nil); status != http.StatusOK || refused != "" {
		t.Errorf("a chunk of %d bytes: %d, refused %q: %s", len(body(large)), status, refused, text)
	}
	if asm := s.server.assemblies.get("cl-1"); asm == nil || len(asm.objects) != 600 {
		t.Error("the chunk sent over the wire was not taken into the assembly")
	}
	// A Hello that would be read as one, were it not for its size: a field
	// no build knows fills it up.
	padded := append(helloBody(t, "s1"), 0xfa, 0x01, 0x80, 0x80, 0x04)
	padded = append(padded, make([]byte, 1<<16)...)
	var hello linkv1alpha1.HelloRequest
	if err := proto.Unmarshal(padded, &hello); err != nil || hello.GetStream() != "s1" {
		t.Fatalf("the padded Hello of the test is not a Hello: %v", err)
	}
	if status, refused, _ := s.post(c, http.MethodPost, linkv1alpha1connect.AgentLinkHelloProcedure, padded, nil); status != http.StatusBadRequest || refused != string(RefusedRequest) {
		t.Errorf("a Hello of the size of a chunk: %d, refused %q; want 400 %q", status, refused, RefusedRequest)
	}
	if status, refused, _ := s.post(c, http.MethodPost, SnapshotChunkPath, make([]byte, content.MaxChunkBytes+1), nil); status != http.StatusBadRequest || refused != string(RefusedRequest) {
		t.Errorf("a chunk above the cap: %d, refused %q; want 400 %q", status, refused, RefusedRequest)
	}
	many := chunkOf(e, "s1", "snap-b", 4, 1, 1)
	for range content.MaxChunkObjects + 1 {
		many.Objects = append(many.Objects, &linkv1alpha1.ObservedObject{})
	}
	s.still("a chunk with more objects than a chunk holds", a.id, func() {
		if status, _, text := s.post(c, http.MethodPost, SnapshotChunkPath, body(many), nil); status != http.StatusBadRequest || !strings.Contains(text, "a chunk that is not in the form of one") {
			t.Errorf("%d: %s; want 400 and the codec's refusal", status, text)
		}
	})
	if asm := s.server.assemblies.get("cl-1"); asm == nil || asm.id.snapshot != "snap-a" {
		t.Error("a chunk that was not decoded replaced the assembly")
	}
}

// What is derived for a publication is derived against the view that was
// read. A view that is another one when the transaction begins is not
// written over: nothing is published, and the chunk comes again.
func TestAViewThatMovedIsNotWrittenOver(t *testing.T) {
	s := newStand(t)
	a, e := s.joined("cl-1", "s1")
	s.acked("the first view", a.id, chunkOf(e, "s1", "snap-a", 4, 1, 1, member("10.0.0.1", true)))
	moved := false
	s.onPublish(func(Publication) (func(), error) {
		if moved {
			return nil, nil
		}
		moved = true
		// Something else publishes between the read and the write. The
		// lock of the cluster's session does not let that happen; the
		// transaction does not rest on it.
		s.write(func(ctx context.Context, q store.Queries) error {
			if err := q.RaiseLinkStreamMark(ctx, string(a.id.Binding), "s1", 6); err != nil {
				return err
			}
			return q.PutLinkView(ctx, store.LinkView{ClusterID: "cl-1", Binding: string(a.id.Binding), Stream: "s1", Position: 6,
				KeyGeneration: "k1", Snapshot: "snap-x", SnapshotAsOf: 6, SnapshotChunks: 1, PublishedAt: 1})
		})
		return func() { t.Error("a publication over a view that moved was announced") }, nil
	})
	req := chunkOf(e, "s1", "snap-b", 6, 1, 1, member("10.0.0.2", true))
	req.Reason = linkv1alpha1.DeclaredReason_DECLARED_REASON_OVERFLOW
	if resp, reason, _ := s.chunk(a.id, req); reason != RefusedUnavailable || resp != nil {
		t.Errorf("a publication over a view that moved: %v, refused %q; want %q", resp, reason, RefusedUnavailable)
	}
	if got := s.viewState(a.id); !strings.Contains(got, "last snap-x") || strings.Contains(got, "Overflow") || !strings.HasSuffix(got, "machine 10.0.0.1") {
		t.Errorf("the view that moved was written over: %s", got)
	}
}

// A binding revoked while the view of its snapshot is being derived
// publishes nothing: the transaction that publishes holds the binding
// against the record again, and the commit carries the binding that is
// active when it is made, not the one that was active when the chunk came.
// The answer is the refusal, and the session timer hears nothing.
//
// Model: S1.
// Model: S7.
// Model: S11.
func TestABindingRevokedWhileItsViewIsDerivedPublishesNothing(t *testing.T) {
	s := newStand(t)
	a, e := s.joined("cl-1", "s1")
	s.acked("chunk 1", a.id, chunkOf(e, "s1", "snap-a", 4, 1, 2, member("10.0.0.1", true)))
	heard := s.heardAt("cl-1")
	s.advance(time.Second)
	s.onPublish(func(Publication) (func(), error) {
		// The owner attaches again between the read and the write: the
		// binding is revoked and its epoch ended. Revocation does not take
		// the lock of the cluster's session.
		s.revokeBinding("cl-1")
		return func() { t.Error("a snapshot of a revoked binding was announced") }, nil
	})
	if resp, reason, _ := s.chunk(a.id, chunkOf(e, "s1", "snap-a", 4, 2, 2, member("10.0.0.2", false))); reason != RefusedRevoked || resp != nil {
		t.Errorf("the last chunk of a binding revoked while its view was derived: %v, refused %q; want %q", resp, reason, RefusedRevoked)
	}
	if got := s.viewState(a.id, "s1"); got != "no view; mark s1: none" {
		t.Errorf("a binding revoked while its view was derived published: %s", got)
	}
	if !s.heardAt("cl-1").Equal(heard) {
		t.Error("the refused publication was heard by the session timer")
	}
}

// A snapshot is taken as a whole only: an object that stands in it twice,
// in one chunk or in two, refuses it, and nothing of it is kept.
func TestAnObjectTwiceRefusesTheSnapshot(t *testing.T) {
	s := newStand(t)
	a, e := s.joined("cl-1", "s1")
	const want = "report: the chunk carries what a snapshot may not: object 1 of the snapshot: the same object of the same machine stands in the snapshot twice"
	s.still("an object twice in one chunk", a.id, func() {
		if resp, reason, text := s.chunk(a.id, chunkOf(e, "s1", "snap-a", 4, 1, 1, member("10.0.0.1", true), member("10.0.0.1", false))); reason != RefusedReport || resp != nil || text != want {
			t.Errorf("%v, refused %q %q; want %q %q", resp, reason, text, RefusedReport, want)
		}
	})
	s.acked("chunk 1", a.id, chunkOf(e, "s1", "snap-b", 4, 1, 2, member("10.0.0.1", true)))
	s.still("an object twice across two chunks", a.id, func() {
		if resp, reason, text := s.chunk(a.id, chunkOf(e, "s1", "snap-b", 4, 2, 2, member("10.0.0.1", false))); reason != RefusedReport || resp != nil || text != want {
			t.Errorf("%v, refused %q %q; want %q %q", resp, reason, text, RefusedReport, want)
		}
	})
	if s.server.assemblies.get("cl-1") != nil || s.server.assemblies.bytes != 0 {
		t.Errorf("the assembly of the refused snapshot was kept (%d bytes counted)", s.server.assemblies.bytes)
	}
}

// A snapshot that takes more memory than the hub keeps for all snapshots
// together can never fit: it is refused for its size, which is final, and
// not told to come again later.
func TestASnapshotThatCanNeverFitIsRefusedForItsSize(t *testing.T) {
	s := newStand(t)
	a, e := s.joined("cl-1", "s1")
	first := chunkOf(e, "s1", "snap-a", 4, 1, 3, member("10.0.0.1", true))
	one := content.HeldBytes(first)
	s.server.assemblies.max = one - 1
	if resp, reason, _ := s.chunk(a.id, first); reason != RefusedSize || resp != nil {
		t.Errorf("a first chunk larger than all the room: %v, refused %q; want %q", resp, reason, RefusedSize)
	}
	s.server.assemblies.max = one + one/2
	s.acked("chunk 1", a.id, first)
	if resp, reason, _ := s.chunk(a.id, chunkOf(e, "s1", "snap-a", 4, 2, 3, member("10.0.0.2", true))); reason != RefusedSize || resp != nil {
		t.Errorf("a snapshot that outgrows all the room: %v, refused %q; want %q", resp, reason, RefusedSize)
	}
	if s.server.assemblies.get("cl-1") != nil || s.server.assemblies.bytes != 0 {
		t.Errorf("the assembly of a snapshot that can never fit was kept (%d bytes counted)", s.server.assemblies.bytes)
	}
}

// The last chunk is counted while its snapshot is being published, and is
// taken off again however that ends: also when deriving the view panics.
// And one view is derived at a time in the whole hub: a publication waits
// for another's, no longer than its request lasts.
func TestAPublicationThatFailsOrWaitsHoldsNothing(t *testing.T) {
	s := newStand(t)
	a, e := s.joined("cl-1", "s1")
	first := chunkOf(e, "s1", "snap-a", 4, 1, 2, member("10.0.0.1", true))
	s.acked("chunk 1", a.id, first)
	held := s.server.assemblies.bytes
	s.onPublish(func(Publication) (func(), error) { panic("the derivation of a view panicked") })
	func() {
		defer func() {
			if recover() == nil {
				t.Error("the panic of the test did not come through")
			}
		}()
		s.chunk(a.id, chunkOf(e, "s1", "snap-a", 4, 2, 2, member("10.0.0.2", false)))
	}()
	if s.server.assemblies.bytes != held {
		t.Errorf("after a publication that panicked %d bytes are counted, want those of the first chunk, %d", s.server.assemblies.bytes, held)
	}
	if len(s.server.deriving) != 0 {
		t.Error("after a publication that panicked the hub still holds the place of the one derivation")
	}
	// Another cluster's view is being derived.
	s.onPublish(func(Publication) (func(), error) { return nil, nil })
	s.server.deriving <- struct{}{}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	resp, err := s.server.snapshotChunk(ctx, a.id, chunkOf(e, "s1", "snap-a", 4, 2, 2, member("10.0.0.2", false)), "test")
	var cerr *connect.Error
	if resp != nil || !errors.As(err, &cerr) || cerr.Meta().Get(RefusedHeader) != string(RefusedUnavailable) {
		t.Errorf("a publication while another view is derived, past its deadline: %v, %v; want %q", resp, err, RefusedUnavailable)
	}
	if got := s.viewState(a.id); got != "no view" || s.server.assemblies.bytes != held {
		t.Errorf("a publication that gave up waiting published or kept its last chunk: %s, %d bytes counted", got, s.server.assemblies.bytes)
	}
	<-s.server.deriving
	s.acked("the last chunk, sent again", a.id, chunkOf(e, "s1", "snap-a", 4, 2, 2, member("10.0.0.2", false)))
	if s.server.assemblies.bytes != 0 || len(s.server.deriving) != 0 {
		t.Errorf("after the publication %d bytes are counted and %d derivations held", s.server.assemblies.bytes, len(s.server.deriving))
	}
}

// writeFails is a store whose writes fail, though it reads.
type writeFails struct{ store.Store }

func (writeFails) Write(context.Context, func(store.Queries) error) error { return errRecord }

// The snapshot published last, sent again in a new session and acknowledged
// there (H2.3), is a snapshot that session published: a late copy of it
// that comes after the session published another does not take the view
// back. This is the ordinary path of an agent that lost the answer to its
// last chunk and said Hello again.
//
// Model: S15.
func TestASnapshotAcknowledgedAgainInANewSessionIsNotPublishedAgain(t *testing.T) {
	s := newStand(t)
	a, e1 := s.joined("cl-1", "s1")
	s.acked("A in the first session", a.id, chunkOf(e1, "s1", "snap-a", 0, 1, 1, member("10.0.0.1", true)))
	e2 := s.granted("a Hello after a lost answer", a.id, "s1")
	again := chunkOf(e2, "s1", "snap-a", 0, 1, 1, member("10.0.0.1", true))
	s.acked("A again in the new session", a.id, again)
	s.acked("B in the new session", a.id, chunkOf(e2, "s1", "snap-b", 0, 1, 1, member("10.0.0.2", true)))
	s.still("a late copy of A of the new session", a.id, func() {
		s.acked("A's copy", a.id, again)
	})
	if got := s.viewState(a.id); !strings.Contains(got, "last snap-b") {
		t.Errorf("the view went back: %s", got)
	}
}

// Acknowledging the same snapshot again does not make the hub forget the
// snapshots its session published before it.
//
// Model: S15.
func TestRepeatedAcknowledgementsDoNotCrowdOutWhatWasPublished(t *testing.T) {
	s := newStand(t)
	a, e := s.joined("cl-1", "s1")
	first := chunkOf(e, "s1", "snap-a", 0, 1, 1, member("10.0.0.1", true))
	s.acked("A", a.id, first)
	last := chunkOf(e, "s1", "snap-b", 0, 1, 1, member("10.0.0.2", true))
	s.acked("B", a.id, last)
	for i := 0; i < 2*publishedKept; i++ {
		s.acked("B again", a.id, last)
	}
	s.still("a late copy of A", a.id, func() {
		s.acked("A's copy", a.id, first)
	})
}

// gateClock is a clock for the publication gate that moves only when told,
// so that the gate's times are exact whatever the load of the machine.
type gateClock struct {
	mu    sync.Mutex
	at    time.Time
	reads int
}

func (c *gateClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.reads++
	return c.at
}

func (c *gateClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.at = c.at.Add(d)
}

// waitReads waits until the clock has been read n times in all.
func (c *gateClock) waitReads(t *testing.T, n int) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		c.mu.Lock()
		reads := c.reads
		c.mu.Unlock()
		if reads == n {
			return
		}
		if reads > n || time.Now().After(deadline) {
			t.Fatalf("the gate's clock was read %d times, want %d", reads, n)
		}
		time.Sleep(time.Millisecond)
	}
}

// keptReads counts the reads of what the views hold.
type keptReads struct {
	store.Store
	n atomic.Int32
}

type keptQueries struct {
	store.Queries
	c *keptReads
}

func (s *keptReads) Read(ctx context.Context, fn func(store.Queries) error) error {
	return s.Store.Read(ctx, func(q store.Queries) error { return fn(keptQueries{q, s}) })
}

func (q keptQueries) ListLinkViewObjects(ctx context.Context, clusterID string) ([]store.LinkViewObjects, error) {
	q.c.n.Add(1)
	return q.Queries.ListLinkViewObjects(ctx, clusterID)
}

// A snapshot that waits for its turn to be derived holds nothing of the old
// view: that is read when its turn has come, so that the memory of many
// snapshots at the same moment is not that of as many old views.
func TestAWaitingSnapshotDoesNotHoldTheOldView(t *testing.T) {
	var reads *keptReads
	s := newStandOn(t, nil, func(st store.Store) store.Store { reads = &keptReads{Store: st}; return reads })
	clock := &gateClock{at: time.Unix(1_000_000, 0)}
	s.server.gateNow = clock.now
	a, e := s.joined("cl-1", "s1")
	s.acked("the first view", a.id, chunkOf(e, "s1", "snap-1", 4, 1, 1, member("10.0.0.1", true)))
	var old []*linkv1alpha1.ObservedObject
	s.onPublish(func(p Publication) (func(), error) { old = p.Previous; return nil, nil })
	before := reads.n.Load()

	s.server.deriving <- struct{}{}
	answered := make(chan error, 1)
	go func() {
		resp, err := s.server.snapshotChunk(context.Background(), a.id, chunkOf(e, "s1", "snap-2", 4, 1, 1, member("10.0.0.1", true)), "test")
		if err == nil && resp.GetChunkAck() == nil {
			err = fmt.Errorf("answered %v, want ChunkAck", resp)
		}
		answered <- err
	}()
	clock.waitReads(t, 4) // three of the first, then this one asks for the place
	if n := reads.n.Load() - before; n != 0 {
		t.Errorf("the old view was read %d times by a snapshot that waits", n)
	}
	<-s.server.deriving
	if err := <-answered; err != nil {
		t.Fatal(err)
	}
	if n := reads.n.Load() - before; n != 1 || len(old) != 1 {
		t.Errorf("the old view was read %d times and gave %d objects; want once and 1", n, len(old))
	}
}

// The one place where views are derived and written is timed: how long a
// publication waited for it, and how long it held it. Every last chunk
// that reaches the place is told once in each, whatever its publication
// comes to: published, refused for what it carries, failed in deriving or
// in the store, or panicked. One that gives up waiting is told in the wait
// only, with the time it waited.
//
// The gate is timed by a clock that moves only when the test moves it:
// inside the place (as a derivation that takes time) and while a
// publication waits for it. The times told are then exact, and the time
// spent in the store's real commit, which is part of holding the place
// and grows with the load of the machine, counts as nothing.
func TestThePublicationGateIsTimed(t *testing.T) {
	s := newStand(t)
	clock := &gateClock{at: time.Unix(1_000_000, 0)}
	s.server.gateNow = clock.now
	a, e := s.joined("cl-1", "s1")
	snap := 0
	last := func() *linkv1alpha1.SnapshotChunkRequest {
		snap++
		return chunkOf(e, "s1", fmt.Sprintf("snap-%d", snap), 4, 1, 1, member("10.0.0.1", true))
	}
	told := func(what string, waits, helds int) ([]time.Duration, []time.Duration) {
		t.Helper()
		w, h := s.gateTimes()
		if len(w) != waits || len(h) != helds {
			t.Fatalf("%s: %d waits and %d held times told, want %d and %d", what, len(w), len(h), waits, helds)
		}
		return w, h
	}

	// Alone, a publication does not wait; it holds the place as long as
	// its view takes to derive. The clock is read when the place is asked
	// for, when it is taken, and when it is given back.
	const derive = 30 * time.Millisecond
	s.onPublish(func(Publication) (func(), error) { clock.advance(derive); return nil, nil })
	s.acked("a publication alone", a.id, last())
	w, h := told("a publication alone", 1, 1)
	if w[0] != 0 || h[0] != derive {
		t.Errorf("a publication alone waited %v and held the place %v; want 0 and %v", w[0], h[0], derive)
	}

	// Another view is being derived: the publication waits for it. The
	// time passes after the publication has asked for the place and before
	// the place is given to it.
	const inPlace = 10 * time.Millisecond
	s.onPublish(func(Publication) (func(), error) { clock.advance(inPlace); return nil, nil })
	const contended = 200 * time.Millisecond
	s.server.deriving <- struct{}{}
	answered := make(chan error, 1)
	go func() {
		resp, err := s.server.snapshotChunk(context.Background(), a.id, last(), "test")
		if err == nil && resp.GetChunkAck() == nil {
			err = fmt.Errorf("answered %v, want ChunkAck", resp)
		}
		answered <- err
	}()
	clock.waitReads(t, 4)
	clock.advance(contended)
	<-s.server.deriving
	if err := <-answered; err != nil {
		t.Fatalf("a publication that waited: %v", err)
	}
	w, h = told("a publication that waited", 2, 2)
	if w[1] != contended {
		t.Errorf("a publication that waited %v for the place was told %v", contended, w[1])
	}
	// The time held does not count the wait.
	if h[1] != inPlace {
		t.Errorf("a publication that waited %v and held the place %v was told it held it %v; the wait is not part of it", contended, inPlace, h[1])
	}
	// Nobody held the place when it was told: it is told after the place
	// is given back.
	if busy := s.gateBusyTimes(); !slices.Equal(busy, []int{0, 0, 0, 0}) {
		t.Errorf("the gate was held by %v when its times were told; want by none", busy)
	}

	// One that gives up waiting is told in the wait, not in the held time.
	// Its request is ended by hand, after it asked for the place.
	const gaveUp = 150 * time.Millisecond
	s.server.deriving <- struct{}{}
	ctx, cancel := context.WithCancel(context.Background())
	type answer struct {
		resp *linkv1alpha1.SnapshotChunkResponse
		err  error
	}
	gaveUpAnswer := make(chan answer, 1)
	go func() {
		resp, err := s.server.snapshotChunk(ctx, a.id, last(), "test")
		gaveUpAnswer <- answer{resp, err}
	}()
	clock.waitReads(t, 7)
	clock.advance(gaveUp)
	cancel()
	got := <-gaveUpAnswer
	<-s.server.deriving
	var cerr *connect.Error
	if got.resp != nil || !errors.As(got.err, &cerr) || cerr.Meta().Get(RefusedHeader) != string(RefusedUnavailable) {
		t.Errorf("a publication that gave up waiting: %v, %v; want %q", got.resp, got.err, RefusedUnavailable)
	}
	w, _ = told("a publication that gave up waiting", 3, 2)
	if w[2] != gaveUp {
		t.Errorf("a publication that gave up after %v was told it waited %v", gaveUp, w[2])
	}

	// Publications that fail hold the place too, and are told once each.
	failures := []struct {
		name    string
		publish func(Publication) (func(), error)
		store   store.Store
		want    Refusal
	}{
		{"refused for what it carries", func(Publication) (func(), error) { return nil, content.ErrRefused }, nil, RefusedReport},
		{"failed in deriving", func(Publication) (func(), error) { return nil, errRecord }, nil, RefusedUnavailable},
		{"failed in the store", func(Publication) (func(), error) { return nil, nil }, writeFails{s.store}, RefusedUnavailable},
	}
	for i, f := range failures {
		s.onPublish(f.publish)
		if f.store != nil {
			s.server.store = f.store
		}
		if resp, reason, _ := s.chunk(a.id, last()); resp != nil || reason != f.want {
			t.Errorf("a publication %s: %v, refused %q; want %q", f.name, resp, reason, f.want)
		}
		s.server.store = s.store
		told("a publication "+f.name, 4+i, 3+i)
	}
	s.onPublish(func(Publication) (func(), error) { panic("the derivation of a view panicked") })
	func() {
		defer func() { _ = recover() }()
		s.chunk(a.id, last())
	}()
	told("a publication that panicked", 7, 6)
	// The place was given back: the next publication takes it.
	s.onPublish(func(Publication) (func(), error) { return nil, nil })
	s.acked("a publication after one that panicked", a.id, last())
	told("a publication after one that panicked", 8, 7)
}
