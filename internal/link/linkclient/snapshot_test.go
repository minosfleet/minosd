package linkclient

import (
	"errors"
	"testing"

	"github.com/minosfleet/minosd/internal/link/linkv1alpha1"
)

// What the agent does with each answer to a chunk of a snapshot.
//
// Model traces: A4-stale (S9, A4: the position of a refused snapshot is
// held against what the agent sent), H2-stale-position (L1, H2.4: the
// agent's half, a Stale that tells no position ends the stream too), A2
// (Fenced).
func TestTheAnswerToAChunk(t *testing.T) {
	ack := func(i uint32) *linkv1alpha1.SnapshotChunkResponse {
		return &linkv1alpha1.SnapshotChunkResponse{Reply: &linkv1alpha1.SnapshotChunkResponse_ChunkAck{ChunkAck: &linkv1alpha1.ChunkAck{Index: i}}}
	}
	need := func(why linkv1alpha1.NeedSnapshotReason, position *uint64) *linkv1alpha1.SnapshotChunkResponse {
		return &linkv1alpha1.SnapshotChunkResponse{Reply: &linkv1alpha1.SnapshotChunkResponse_NeedSnapshot{NeedSnapshot: &linkv1alpha1.NeedSnapshot{Why: why, Position: position}}}
	}
	at := func(p uint64) *uint64 { return &p }
	const stale, order = linkv1alpha1.NeedSnapshotReason_NEED_SNAPSHOT_REASON_STALE, linkv1alpha1.NeedSnapshotReason_NEED_SNAPSHOT_REASON_CHUNK_ORDER
	// The agent sent up to position 7 on its stream, and this is chunk 2.
	for name, c := range map[string]struct {
		resp *linkv1alpha1.SnapshotChunkResponse
		want error
	}{
		"the chunk was taken":          {ack(2), nil},
		"the receipt of another chunk": {ack(1), ErrBadAnswer},
		"fenced":                       {&linkv1alpha1.SnapshotChunkResponse{Reply: &linkv1alpha1.SnapshotChunkResponse_Fenced{Fenced: &linkv1alpha1.Fenced{}}}, ErrFenced},
		"out of order":                 {need(order, nil), ErrSnapshotAgain},
		"stale, the mark beyond what the agent sent": {need(stale, at(8)), ErrStreamTaken},
		"stale, and no mark told":                    {need(stale, nil), ErrStreamTaken},
		"a reason this build does not know":          {need(9, at(3)), ErrBadAnswer},
		"no reason":                                  {need(0, nil), ErrBadAnswer},
		"no answer":                                  {&linkv1alpha1.SnapshotChunkResponse{}, ErrBadAnswer},
	} {
		if got := chunkAnswer(c.resp, 2, 7); !errors.Is(got, c.want) || (c.want == nil && got != nil) {
			t.Errorf("%s: %v, want %v", name, got, c.want)
		}
	}
	for _, mark := range []uint64{0, 7} {
		var se *StaleError
		if got := chunkAnswer(need(stale, at(mark)), 2, 7); !errors.As(got, &se) || se.Position != mark {
			t.Errorf("stale with the mark %d, within what the agent sent: %v; want a stale snapshot that names the mark", mark, got)
		}
	}
}
