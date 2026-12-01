package link

import (
	"fmt"
	"strings"
	"testing"

	"github.com/minosfleet/minosd/internal/link/linkv1alpha1"
)

// reRead is chunk 1 of 1 of a snapshot as an agent that numbers its reads
// sends it: at the position it gave the read, declared a whole re-read.
func reRead(epoch uint64, stream, snap string, asOf uint64, machine string) *linkv1alpha1.SnapshotChunkRequest {
	req := chunkOf(epoch, stream, snap, asOf, 1, 1, member(machine, true))
	req.Reason = linkv1alpha1.DeclaredReason_DECLARED_REASON_RE_READ
	return req
}

// Every session says that the hub takes numbered snapshots: an agent
// numbers its reads only when told so, because a hub that does not take
// them refuses the reason.
func TestEverySessionSaysTheHubTakesNumberedSnapshots(t *testing.T) {
	s := newStand(t)
	a := s.attach("cl-1")
	s.join(a)
	for _, stream := range []string{"s1", "s1", "s2"} {
		s.advance(2 * DefaultSessionTimeout)
		resp, reason := s.hello(a.id, stream)
		if reason != "" || !resp.GetSession().GetNumberedSnapshots() {
			t.Errorf("a Hello of %s: %v, refused %q; want a session that takes numbered snapshots", stream, resp, reason)
		}
	}
}

// A whole re-read moves the view forward on its stream, also by more than
// one position (a read whose snapshot was never published lies between),
// and writes no gap marker: nothing lies between two whole snapshots that
// could be missing. Everything else that is a break still has its marker:
// the first view, a key change, a new stream. A jump that declares no
// reason is still refused.
func TestAWholeReReadMovesTheViewWithoutAMarker(t *testing.T) {
	s := newStand(t)
	a, e := s.joined("cl-1", "s1")
	s.acked("the first read", a.id, reRead(e, "s1", "snap-1", 1, "10.0.0.1"))
	s.acked("the second read", a.id, reRead(e, "s1", "snap-2", 2, "10.0.0.2"))
	s.acked("the fourth read, the third never published", a.id, reRead(e, "s1", "snap-4", 4, "10.0.0.4"))
	s.still("a jump that declares no reason", a.id, func() {
		if resp, reason, _ := s.chunk(a.id, chunkOf(e, "s1", "snap-x", 6, 1, 1)); reason != RefusedRequest || resp != nil {
			t.Errorf("%v, refused %q; want %q", resp, reason, RefusedRequest)
		}
	})
	key := reRead(e, "s1", "snap-5", 5, "10.0.0.5")
	key.KeyGeneration = "k2"
	s.acked("a read with a new digest key", a.id, key)
	s.advance(2 * DefaultSessionTimeout)
	e2 := s.granted("a new stream", a.id, "s2")
	next := reRead(e2, "s2", "snap-6", 1, "10.0.0.6")
	next.KeyGeneration = "k2"
	s.acked("the first read of the new stream", a.id, next)
	got := gapsOf(s.viewState(a.id, "s1", "s2"))
	want := "gap nothing -> s1@1 NoPreviousView; gap s1@4 -> s1@5 KeyChanged; gap s1@5 -> s2@1 NewStream"
	if got != want {
		t.Errorf("the markers:\n %s\nwant\n %s", got, want)
	}
	if v := s.viewState(a.id, "s1", "s2"); !strings.HasPrefix(v, "view s2@1 key k2, last snap-6") || !strings.Contains(v, "mark s1: 5") {
		t.Errorf("the view: %s", v)
	}
}

// A late copy of a numbered snapshot does not take the view back in any
// of the cases where a copy of a snapshot that is not numbered does (the
// known limit of an agent that numbers nothing): it is below the mark of
// its stream, which the hub keeps in its store, and is answered Stale with
// that mark.
func TestALateCopyOfANumberedSnapshotIsStale(t *testing.T) {
	cases := map[string]func(s *stand, a agent, e uint64) (copyOf *linkv1alpha1.SnapshotChunkRequest, mark uint64){
		// The agent gave the read up (the answer to its chunk did not come
		// within a period) and read the cluster again.
		"never published in its session": func(s *stand, a agent, e uint64) (*linkv1alpha1.SnapshotChunkRequest, uint64) {
			s.acked("read 1", a.id, reRead(e, "s1", "snap-1", 1, "10.0.0.1"))
			lost := reRead(e, "s1", "snap-2", 2, "10.0.0.2")
			s.acked("read 3", a.id, reRead(e, "s1", "snap-3", 3, "10.0.0.3"))
			return lost, 3
		},
		// The hub's memory of what it published went with its process.
		"after the hub started again": func(s *stand, a agent, e uint64) (*linkv1alpha1.SnapshotChunkRequest, uint64) {
			first := reRead(e, "s1", "snap-1", 1, "10.0.0.1")
			s.acked("read 1", a.id, first)
			s.acked("read 2", a.id, reRead(e, "s1", "snap-2", 2, "10.0.0.2"))
			s.reopen()
			return first, 2
		},
		// The hub remembers the last eight publications of a session.
		"older than eight publications": func(s *stand, a agent, e uint64) (*linkv1alpha1.SnapshotChunkRequest, uint64) {
			first := reRead(e, "s1", "snap-1", 1, "10.0.0.1")
			s.acked("read 1", a.id, first)
			n := uint64(publishedKept + 2)
			for i := uint64(2); i <= n; i++ {
				s.acked(fmt.Sprintf("read %d", i), a.id, reRead(e, "s1", fmt.Sprintf("snap-%d", i), i, fmt.Sprintf("10.0.0.%d", i)))
			}
			return first, n
		},
	}
	for name, setUp := range cases {
		t.Run(name, func(t *testing.T) {
			s := newStand(t)
			a, e := s.joined("cl-1", "s1")
			late, mark := setUp(s, a, e)
			before := s.viewState(a.id, "s1")
			n := s.need("the late copy", a.id, late, linkv1alpha1.NeedSnapshotReason_NEED_SNAPSHOT_REASON_STALE)
			if n.Position == nil || n.GetPosition() != mark {
				t.Errorf("Stale tells %v, want the mark %d", n.Position, mark)
			}
			if after := s.viewState(a.id, "s1"); after != before {
				t.Errorf("the late copy changed the view:\n now    %s\n before %s", after, before)
			}
		})
	}
}

// An agent that numbers nothing is served as before: its snapshots stand
// at one position, a new one there is published, and a late copy of one
// the session published among the last eight is acknowledged again and
// changes nothing. That the hub takes numbered snapshots asks nothing of
// it.
func TestAnAgentThatNumbersNothingIsServedAsBefore(t *testing.T) {
	s := newStand(t)
	a, e := s.joined("cl-1", "s1")
	first := chunkOf(e, "s1", "snap-a", 0, 1, 1, member("10.0.0.1", true))
	s.acked("A", a.id, first)
	s.acked("B, at the same position", a.id, chunkOf(e, "s1", "snap-b", 0, 1, 1, member("10.0.0.2", true)))
	s.still("a late copy of A", a.id, func() {
		s.acked("A's copy", a.id, first)
	})
	if got := s.viewState(a.id, "s1"); !strings.Contains(got, "view s1@0") || !strings.Contains(got, "last snap-b") ||
		gapsOf(got) != "gap nothing -> s1@0 NoPreviousView" {
		t.Errorf("the view: %s", got)
	}
}
