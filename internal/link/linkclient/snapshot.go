package linkclient

import (
	"context"
	"errors"
	"fmt"

	"connectrpc.com/connect"

	"github.com/minosfleet/minosd/internal/link/linkv1alpha1"
)

// What the hub answers a chunk of a snapshot with, as errors, and what the
// agent does then (the agent's rules of docs/design/README-link-protocol.md).
var (
	// ErrFenced: the call (a chunk, or any other call of a session) is not
	// of the active session: another epoch is active, the session belongs
	// to another stream, or the hub took the session's hand-over. The agent
	// disconnects, backs off and says Hello again (A2).
	ErrFenced = errors.New("linkclient: the request is not of the active session")
	// ErrSnapshotAgain: the hub does not go on with this snapshot: a chunk
	// was out of order for it, which a lost answer or a hub that started
	// again is enough for. The agent sends a snapshot from its first chunk.
	ErrSnapshotAgain = errors.New("linkclient: the hub asks for the snapshot from its first chunk")
	// ErrStreamTaken: the hub holds the agent's stream at a position beyond
	// everything the agent sent on it, or at one it does not tell. Someone
	// else wrote on the stream: the agent raises an alert and starts a new
	// stream with a snapshot (A4).
	ErrStreamTaken = errors.New("linkclient: the hub holds this stream beyond what this agent sent on it")
	// ErrReportRefused: the hub does not take what the chunk carries.
	// Sending the same again does not help: the agent's list and the hub's
	// disagree, and the owner looks at both versions.
	ErrReportRefused = errors.New("linkclient: the hub refused what the snapshot carries")
	// ErrSnapshotTooLarge: the snapshot holds more than the hub takes of
	// one: bytes, machines, fields or paths. Sending the same again does
	// not help.
	ErrSnapshotTooLarge = errors.New("linkclient: the snapshot is larger than the hub takes")
)

// StaleError says that the hub's mark of the stream is above the snapshot,
// and within what this agent sent: the agent sends a snapshot of where it
// is now.
type StaleError struct {
	// Position is the hub's mark of the agent's stream.
	Position uint64
}

func (e *StaleError) Error() string {
	return fmt.Sprintf("linkclient: the snapshot is below the hub's mark of its stream, %d", e.Position)
}

// Why a snapshot jumps within its stream.
type Reason int

const (
	// ReasonNone: the snapshot follows what the agent sent before it.
	ReasonNone Reason = iota
	// ReasonOverflow: the agent's buffer was full and was emptied.
	ReasonOverflow
	// ReasonOutOfOrder: the agent was told its reports came out of order.
	ReasonOutOfOrder
	// ReasonReRead: the snapshot is a whole new read, numbered with the
	// next sequence number of the stream. Only for a hub whose Session
	// said Numbered.
	ReasonReRead
)

// SnapshotChunk is the content of one chunk.
type SnapshotChunk struct {
	Objects  []*linkv1alpha1.ObservedObject
	Problems []*linkv1alpha1.Problem
}

// Snapshot is a full snapshot to send.
type Snapshot struct {
	// Stream is the stream of the session's Hello.
	Stream string
	// ID is chosen at random for this snapshot and names it in every
	// chunk, also when a chunk is sent again.
	ID string
	// AsOf is the sequence number the snapshot reflects.
	AsOf          uint64
	KeyGeneration string
	Reason        Reason
	// Chunks is at least one chunk; a snapshot of nothing is one empty
	// chunk.
	Chunks []SnapshotChunk
	// HighestSent is the highest position this agent ever sent on Stream,
	// a sequence number or the AsOf of a snapshot, this one included. What
	// the hub tells of the stream is held against it.
	HighestSent uint64
}

// SendSnapshot sends the chunks of s in the session of epoch, one after the
// other, each after the answer to the one before (A1), starting with chunk
// number from (1 for a snapshot that was not begun). It returns the number
// of the first chunk that was not acknowledged: len(s.Chunks)+1 and nil
// when the hub published the snapshot.
//
// After an error that is not one of this package's refusals (the hub could
// not answer, the network failed), the caller sends again from the number
// returned: the answer to that chunk did not come (A3). The hub answers a
// repeated last chunk of a published snapshot as before; a repeated chunk
// in the middle can cost ErrSnapshotAgain.
func (c *Client) SendSnapshot(ctx context.Context, epoch uint64, s Snapshot, from int) (next int, err error) {
	if _, err := c.ready(); err != nil {
		return from, err
	}
	if from < 1 || from > len(s.Chunks) || s.HighestSent < s.AsOf {
		return from, errors.New("linkclient: not a chunk of this snapshot, or a snapshot beyond what the agent says it sent")
	}
	reason := linkv1alpha1.DeclaredReason_DECLARED_REASON_UNSPECIFIED
	switch s.Reason {
	case ReasonOverflow:
		reason = linkv1alpha1.DeclaredReason_DECLARED_REASON_OVERFLOW
	case ReasonOutOfOrder:
		reason = linkv1alpha1.DeclaredReason_DECLARED_REASON_OUT_OF_ORDER
	case ReasonReRead:
		reason = linkv1alpha1.DeclaredReason_DECLARED_REASON_RE_READ
	}
	for i := from; i <= len(s.Chunks); i++ {
		callCtx, try := newAttempt(ctx)
		resp, err := c.link.SnapshotChunk(callCtx, connect.NewRequest(&linkv1alpha1.SnapshotChunkRequest{
			Epoch: epoch, Stream: s.Stream, Snapshot: s.ID, AsOf: s.AsOf, KeyGeneration: s.KeyGeneration,
			Index: uint32(i), Count: uint32(len(s.Chunks)), Reason: reason,
			Objects: s.Chunks[i-1].Objects, Problems: s.Chunks[i-1].Problems,
		}))
		if err != nil {
			return i, try.failed("snapshot chunk", true, err)
		}
		if err := chunkAnswer(resp.Msg, uint32(i), s.HighestSent); err != nil {
			return i, err
		}
	}
	return len(s.Chunks) + 1, nil
}

// chunkAnswer reads the hub's answer to chunk number i: nil when the chunk
// was taken, and otherwise what the agent does next. highestSent is the
// highest position the agent ever sent on the chunk's stream.
func chunkAnswer(resp *linkv1alpha1.SnapshotChunkResponse, i uint32, highestSent uint64) error {
	switch r := resp.GetReply().(type) {
	case *linkv1alpha1.SnapshotChunkResponse_ChunkAck:
		// An answer applies to its own request and to no other.
		if r.ChunkAck.GetIndex() != i {
			return ErrBadAnswer
		}
		return nil
	case *linkv1alpha1.SnapshotChunkResponse_Fenced:
		return ErrFenced
	case *linkv1alpha1.SnapshotChunkResponse_NeedSnapshot:
		switch r.NeedSnapshot.GetWhy() {
		case linkv1alpha1.NeedSnapshotReason_NEED_SNAPSHOT_REASON_CHUNK_ORDER:
			return ErrSnapshotAgain
		case linkv1alpha1.NeedSnapshotReason_NEED_SNAPSHOT_REASON_STALE:
			// A4: the position the hub tells is held against what this
			// agent sent, before anything else is done with the answer. A
			// Stale that tells none is treated as one beyond it.
			if r.NeedSnapshot.Position == nil || r.NeedSnapshot.GetPosition() > highestSent {
				return ErrStreamTaken
			}
			return &StaleError{Position: r.NeedSnapshot.GetPosition()}
		}
	}
	return ErrBadAnswer
}
