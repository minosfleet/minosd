//go:build unix

package link

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/link/linkv1alpha1"
	"github.com/minosfleet/minosd/internal/pki"
	"github.com/minosfleet/minosd/internal/store"
	"github.com/minosfleet/minosd/internal/store/sqlite"
)

// The hub's crash points on the publication of a snapshot: the process is
// killed, not asked to stop, at a point of the last chunk's path, and a new
// process opens the same database file. The killing is done by the test
// binary run again as a child (TestAHubProcessThatIsKilled), because only a
// process that dies takes its open transaction and its memory with it the
// way a real crash does. The file is unix-only for the signal it checks.

// The places in the path of the last chunk where the child dies.
const (
	// diesDeriving: the view of the snapshot is being derived, before any
	// transaction.
	diesDeriving = "deriving"
	// diesInTheTransaction: every statement of the publication has run in
	// its transaction (the view, the mark, the gap marker, the objects),
	// and it is not committed.
	diesInTheTransaction = "in-the-transaction"
	// diesCommitted: the transaction is committed and the answer to the
	// chunk is not yet given.
	diesCommitted = "committed"
)

// The child reads its orders from the environment; none of them is a
// secret: a file path, a crash point and the names of a session.
const (
	crashPointEnv   = "MINOSD_TEST_LINK_CRASH_POINT"
	crashDBEnv      = "MINOSD_TEST_LINK_CRASH_DB"
	crashClusterEnv = "MINOSD_TEST_LINK_CRASH_CLUSTER"
	crashBindingEnv = "MINOSD_TEST_LINK_CRASH_BINDING"
	crashEpochEnv   = "MINOSD_TEST_LINK_CRASH_EPOCH"
)

// crashingSnapshot is the snapshot that is being published when the hub
// dies: two chunks, at position 9 of the stream s1, after an overflow.
func crashingSnapshot(epoch uint64) []*linkv1alpha1.SnapshotChunkRequest {
	first := chunkOf(epoch, "s1", "snap-b", 9, 1, 2, member("10.0.0.1", true))
	last := chunkOf(epoch, "s1", "snap-b", 9, 2, 2, member("10.0.0.2", false))
	for _, c := range []*linkv1alpha1.SnapshotChunkRequest{first, last} {
		c.Reason = linkv1alpha1.DeclaredReason_DECLARED_REASON_OVERFLOW
	}
	return []*linkv1alpha1.SnapshotChunkRequest{first, last}
}

// TestAHubProcessThatIsKilled is the child: it is skipped unless the test
// of the crash points runs it. It opens the database file, sends the
// crashing snapshot to a new server and prints every answer, and kills its
// own process at the crash point it was given.
func TestAHubProcessThatIsKilled(t *testing.T) {
	point := os.Getenv(crashPointEnv)
	if point == "" {
		t.Skip("the child of TestAHubThatDiesWhilePublishingLosesNothingAcknowledged")
	}
	ctx := context.Background()
	epoch, err := strconv.ParseUint(os.Getenv(crashEpochEnv), 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	st, err := sqlite.Open(ctx, os.Getenv(crashDBEnv))
	if err != nil {
		t.Fatal(err)
	}
	ca, err := pki.NewCA()
	if err != nil {
		t.Fatal(err)
	}
	die := func(at string) {
		if at != point {
			return
		}
		fmt.Printf("dies %s\n", at)
		self, err := os.FindProcess(os.Getpid())
		if err == nil {
			err = self.Kill()
		}
		// SIGKILL to itself ends the process before Kill returns; a child
		// that is still here says so.
		fmt.Printf("could not die: %v\n", err)
		time.Sleep(time.Minute)
	}
	server, err := New(Options{CA: ca, Store: st, DNSNames: []string{"hub.example.test"}, Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Publish: func(context.Context, Publication) (func(context.Context, store.Queries) (func(), error), error) {
			die(diesDeriving)
			return func(context.Context, store.Queries) (func(), error) {
				die(diesInTheTransaction)
				return func() { die(diesCommitted) }, nil
			}, nil
		}})
	if err != nil {
		t.Fatal(err)
	}
	id := pki.AgentIdentity{ClusterID: os.Getenv(crashClusterEnv), Binding: pki.Binding(os.Getenv(crashBindingEnv))}
	for _, req := range crashingSnapshot(epoch) {
		resp, err := server.snapshotChunk(ctx, id, req, "test")
		switch {
		case err != nil:
			fmt.Printf("chunk %d: refused\n", req.GetIndex())
		case resp.GetChunkAck() != nil:
			fmt.Printf("chunk %d: ack %d\n", req.GetIndex(), resp.GetChunkAck().GetIndex())
		default:
			fmt.Printf("chunk %d: %v\n", req.GetIndex(), resp)
		}
	}
	fmt.Println("lived")
}

// killHub closes the stand's store, runs the child against its database
// file and returns what the child printed. The child must have been killed
// at the point: a child that ended any other way fails the test.
func (s *stand) killHub(point string, id pki.AgentIdentity, epoch uint64) string {
	s.t.Helper()
	if err := s.store.Close(); err != nil {
		s.t.Fatal(err)
	}
	// The child must reach its point well within a minute; one that hangs
	// is killed, and the test fails as "not killed at the point".
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestAHubProcessThatIsKilled$", "-test.count=1")
	cmd.Env = append(os.Environ(), crashPointEnv+"="+point, crashDBEnv+"="+s.path, crashClusterEnv+"="+id.ClusterID,
		crashBindingEnv+"="+string(id.Binding), crashEpochEnv+"="+strconv.FormatUint(epoch, 10))
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	err := cmd.Run()
	if err == nil || ctx.Err() != nil || cmd.ProcessState == nil || cmd.ProcessState.Exited() || !strings.Contains(out.String(), "dies "+point+"\n") {
		s.t.Fatalf("the hub was not killed %s: %v; it printed:\n%s", point, err, out.String())
	}
	return out.String()
}

// reopen starts the hub again on the database file: a new store and a new
// server, with nothing of the memory of the one before. The listener of
// the stand still serves the server before; the tests ask the new one
// directly.
func (s *stand) reopen() {
	s.t.Helper()
	st, err := sqlite.Open(context.Background(), s.path)
	if err != nil {
		s.t.Fatal(err)
	}
	s.store = st
	s.server = s.newServer()
}

// gapsOf is the gap markers of a viewState.
func gapsOf(state string) string {
	var gaps []string
	for _, part := range strings.Split(state, "; ") {
		if strings.HasPrefix(part, "gap ") {
			gaps = append(gaps, part)
		}
	}
	return strings.Join(gaps, "; ")
}

// A hub that dies while it publishes a snapshot loses nothing it
// acknowledged, shows nothing it did not commit, and is brought to the
// snapshot by the agent's own rules after it starts again:
//
//   - Killed before the commit (while the view is derived, or in the
//     transaction with every statement of the publication run): the last
//     chunk got no answer; the new process shows the view before, with its
//     gap markers as they were. The last chunk sent again is answered
//     NeedSnapshot(ChunkOrder), because the assembly died with the process;
//     the snapshot sent from its first chunk is published once, with one
//     gap marker.
//   - Killed after the commit, before the answer: the last chunk got no
//     answer, and the new process shows the snapshot, with one gap marker.
//     The last chunk sent again, the whole snapshot sent again, and the
//     snapshot sent again in a new session are all acknowledged and change
//     nothing: no second publication, no second marker, no view going
//     back. A chunk of the session before is Fenced.
//
// Model: S4, S5, S9, S13, S15 (a hub crash between the last chunk and its
// commit, and between the commit and the answer).
func TestAHubThatDiesWhilePublishingLosesNothingAcknowledged(t *testing.T) {
	if testing.Short() {
		t.Skip("runs the test binary again as a child")
	}
	const (
		viewBefore = "view s1@4 key k1, last snap-a (1 chunks)"
		viewAfter  = "view s1@9 key k1, last snap-b (2 chunks)"
		gapsBefore = "gap nothing -> s1@4 NoPreviousView"
		gapsAfter  = gapsBefore + "; gap s1@4 -> s1@9 Overflow"
	)
	for _, point := range []string{diesDeriving, diesInTheTransaction, diesCommitted} {
		t.Run(point, func(t *testing.T) {
			s := newStand(t)
			a, e := s.joined("cl-1", "s1")
			s.acked("the snapshot before", a.id, chunkOf(e, "s1", "snap-a", 4, 1, 1, member("10.0.0.1", true)))
			before := s.viewState(a.id, "s1")
			if !strings.Contains(before, viewBefore) || gapsOf(before) != gapsBefore {
				t.Fatalf("the view before: %s", before)
			}

			out := s.killHub(point, a.id, e)
			if !strings.Contains(out, "chunk 1: ack 1\n") || strings.Contains(out, "chunk 2:") || strings.Contains(out, "lived") {
				t.Fatalf("the killed hub answered the last chunk, or did not take the first; it printed:\n%s", out)
			}
			s.reopen()
			announced := 0
			s.onPublish(func(Publication) (func(), error) { return func() { announced++ }, nil })
			chunks := crashingSnapshot(e)
			last := chunks[1]

			if point != diesCommitted {
				if now := s.viewState(a.id, "s1"); !strings.Contains(now, viewBefore) || gapsOf(now) != gapsBefore || !strings.Contains(now, "mark s1: 4") {
					t.Fatalf("a snapshot whose commit died with the hub is seen after it started again:\n now    %s\n before %s", now, before)
				}
				s.need("the last chunk sent again to the new process", a.id, last, linkv1alpha1.NeedSnapshotReason_NEED_SNAPSHOT_REASON_CHUNK_ORDER)
				if now := s.viewState(a.id, "s1"); !strings.Contains(now, viewBefore) || gapsOf(now) != gapsBefore {
					t.Errorf("the last chunk alone published something: %s", now)
				}
				s.acked("the first chunk, sent again", a.id, chunks[0])
				s.acked("the last chunk, after the first", a.id, last)
				if announced != 1 {
					t.Errorf("the snapshot sent again was announced %d times, want once", announced)
				}
			}
			after := s.viewState(a.id, "s1")
			if !strings.Contains(after, viewAfter) || gapsOf(after) != gapsAfter || !strings.Contains(after, "mark s1: 9") {
				t.Fatalf("the snapshot is not published once: %s", after)
			}

			// The agent had no answer to its last chunk, or had one only
			// from the new process: whatever it sends again of the snapshot
			// is acknowledged and changes nothing.
			s.acked("the last chunk sent again", a.id, last)
			s.acked("the first chunk sent again", a.id, chunks[0])
			s.acked("the last chunk after it", a.id, last)
			e2 := s.granted("a Hello to the new process", a.id, "s1")
			s.fenced("the last chunk of the session before", a.id, last)
			for _, c := range crashingSnapshot(e2) {
				s.acked(fmt.Sprintf("chunk %d in the new session", c.GetIndex()), a.id, c)
			}
			if now := s.viewState(a.id, "s1"); now != after {
				t.Errorf("a snapshot sent again after the hub started again changed the view:\n now    %s\n before %s", now, after)
			}
			wantAnnounced := 1
			if point == diesCommitted {
				wantAnnounced = 0
			}
			if announced != wantAnnounced {
				t.Errorf("announced %d times, want %d", announced, wantAnnounced)
			}
			if s.server.assemblies.get("cl-1") != nil {
				t.Error("an assembly was opened for the snapshot published last")
			}

			// And the next snapshot, at the same position, is published
			// with no gap marker of its own.
			s.acked("the next snapshot", a.id, chunkOf(e2, "s1", "snap-c", 9, 1, 1, member("10.0.0.3", true)))
			if now := s.viewState(a.id, "s1"); !strings.Contains(now, "last snap-c") || gapsOf(now) != gapsAfter {
				t.Errorf("the next snapshot: %s", now)
			}
		})
	}
}
