package link

import (
	"fmt"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/hub/apiserver"
	"github.com/minosfleet/minosd/internal/intent"
	"github.com/minosfleet/minosd/internal/link/linkv1alpha1"
	"github.com/minosfleet/minosd/internal/pki"
)

// A call of the pod that handed its session over, in flight when the
// hand-over was taken or sent late, still names the store's active
// session: the hub fences it by the epoch it took the hand-over for (S17).

// helloAll asks for a session in the manage mode that takes apply
// requests, agent updates and upgrade requests.
func (s *stand) helloAll(id pki.AgentIdentity, stream string) uint64 {
	s.t.Helper()
	req := helloOf(stream)
	req.Mode, req.AgentImage, req.AgentUpdates, req.UpgradeRequests = linkv1alpha1.AgentMode_AGENT_MODE_MANAGE, updOld, true, true
	req.IntentSettings, req.ChosenMachines = true, true
	resp, reason := helloTo(s.t, s.server, id, req)
	if reason != "" || resp.GetSession() == nil {
		s.t.Fatalf("no session: %v, refused %q", resp, reason)
	}
	return resp.GetSession().GetEpoch()
}

// lateCall is one kind of call of the session: prepare makes the state in
// which the call would act, call sends it and says whether it was Fenced,
// and state reads what the call would write.
type lateCall struct {
	name    string
	prepare func(s *stand, a agent, e uint64)
	call    func(s *stand, a agent, e uint64) (fenced bool, answer string)
	state   func(s *stand, a agent) string
}

func lateCalls() []lateCall {
	none := func(*stand, agent, uint64) {}
	nothing := func(*stand, agent) string { return "" }
	return []lateCall{
		{
			name:    "a snapshot chunk",
			prepare: none,
			call: func(s *stand, a agent, e uint64) (bool, string) {
				resp, reason, _ := s.chunk(a.id, chunkOf(e, "s1", "snap-late", 0, 1, 1, member("10.0.0.1", true)))
				return reason == "" && resp.GetFenced() != nil, fmt.Sprintf("%v %q", resp, reason)
			},
			state: func(s *stand, a agent) string { return s.viewState(a.id, "s1") },
		},
		{
			name: "the last chunk of a snapshot begun before the hand-over",
			prepare: func(s *stand, a agent, e uint64) {
				s.acked("the first chunk", a.id, chunkOf(e, "s1", "snap-two", 0, 1, 2, member("10.0.0.1", true)))
			},
			call: func(s *stand, a agent, e uint64) (bool, string) {
				resp, reason, _ := s.chunk(a.id, chunkOf(e, "s1", "snap-two", 0, 2, 2, member("10.0.0.2", true)))
				return reason == "" && resp.GetFenced() != nil, fmt.Sprintf("%v %q", resp, reason)
			},
			state: func(s *stand, a agent) string { return s.viewState(a.id, "s1") },
		},
		{
			name: "a late copy of the snapshot published last",
			prepare: func(s *stand, a agent, e uint64) {
				s.acked("a snapshot", a.id, chunkOf(e, "s1", "snap-pub", 0, 1, 1, member("10.0.0.1", true)))
			},
			call: func(s *stand, a agent, e uint64) (bool, string) {
				resp, reason, _ := s.chunk(a.id, chunkOf(e, "s1", "snap-pub", 0, 1, 1, member("10.0.0.1", true)))
				return reason == "" && resp.GetFenced() != nil, fmt.Sprintf("%v %q", resp, reason)
			},
			state: func(s *stand, a agent) string { return s.viewState(a.id, "s1") },
		},
		{
			name:    "an apply poll",
			prepare: func(s *stand, a agent, e uint64) { s.request("cl-1", reqA) },
			call: func(s *stand, a agent, e uint64) (bool, string) {
				resp, reason, err := s.poll(a.id, e, "s1")
				return err == nil && resp.GetFenced() != nil, fmt.Sprintf("%v %q %v", resp, reason, err)
			},
			state: func(s *stand, a agent) string { r := s.applyRow(reqA); return r.State + " " + r.Machines },
		},
		{
			name: "an apply report",
			prepare: func(s *stand, a agent, e uint64) {
				s.request("cl-1", reqA)
				if resp, _, err := s.poll(a.id, e, "s1"); err != nil || resp.GetChosen().GetRequest() != reqA {
					s.t.Fatalf("not offered: %v, %v", resp, err)
				}
			},
			call: func(s *stand, a agent, e uint64) (bool, string) {
				resp, reason, err := s.progress(a.id, progressOf(e, "s1", reqA, false, machineStep("10.0.0.1", true, "applying", "")))
				return err == nil && resp.GetFenced() != nil, fmt.Sprintf("%v %q %v", resp, reason, err)
			},
			state: func(s *stand, a agent) string { r := s.applyRow(reqA); return r.State + " " + r.Machines },
		},
		{
			name:    "a wait for apply words",
			prepare: none,
			call: func(s *stand, a agent, e uint64) (bool, string) {
				resp, err := s.wait(a.id, e, "s1", 0)
				return err == nil && resp.GetFenced() != nil, fmt.Sprintf("%v %v", resp, err)
			},
			state: nothing,
		},
		{
			name:    "a read of the intent",
			prepare: func(s *stand, a agent, e uint64) { s.saveIntent("cl-1", intentText, 1) },
			call: func(s *stand, a agent, e uint64) (bool, string) {
				resp, reason, err := s.readIntent(a.id, e, "s1")
				return err == nil && resp.GetFenced() != nil, fmt.Sprintf("%v %q %v", resp, reason, err)
			},
			state: nothing,
		},
		{
			name: "an intent report",
			prepare: func(s *stand, a agent, e uint64) {
				s.saveIntent("cl-1", intentText, 1)
				s.machine("cl-1", "10.0.0.1")
			},
			call: func(s *stand, a agent, e uint64) (bool, string) {
				resp, reason, err := s.report(a.id, reportOf(e, "s1", "10.0.0.1", 1, intent.Digest(intentText)))
				return err == nil && resp.GetFenced() != nil, fmt.Sprintf("%v %q %v", resp, reason, err)
			},
			state: func(s *stand, a agent) string {
				r, ok := s.keptReport(apiserver.MachineID("cl-1", "10.0.0.1"))
				return fmt.Sprintf("%v %+v", ok, r)
			},
		},
		{
			name: "an agent update report",
			prepare: func(s *stand, a agent, e uint64) {
				s.updateRequest("cl-1", updA)
				if resp, _, err := s.poll(a.id, e, "s1"); err != nil || resp.GetUpdate().GetRequest() != updA {
					s.t.Fatalf("not given: %v, %v", resp, err)
				}
			},
			call: func(s *stand, a agent, e uint64) (bool, string) {
				resp, reason, err := s.updateReport(a.id, &linkv1alpha1.AgentUpdateReportRequest{Epoch: e, Stream: "s1", Request: updA, Refused: "noRight"})
				return err == nil && resp.GetFenced() != nil, fmt.Sprintf("%v %q %v", resp, reason, err)
			},
			state: func(s *stand, a agent) string { r := s.updateRow(updA); return r.State + " " + r.Reason.String },
		},
		{
			name: "an upgrade report",
			prepare: func(s *stand, a agent, e uint64) {
				s.upgradeCluster("cl-1")
				s.upgradeRequest("cl-1", upA, 0, nil)
				if resp, _, err := s.poll(a.id, e, "s1"); err != nil || resp.GetUpgrade().GetRequest() != upA {
					s.t.Fatalf("not given: %v, %v", resp, err)
				}
			},
			call: func(s *stand, a agent, e uint64) (bool, string) {
				resp, reason, err := s.upgradeReport(a.id, upgradeOf(e, "s1", upA, upRunning, "", upStep(upCP, true, "installing")))
				return err == nil && resp.GetFenced() != nil, fmt.Sprintf("%v %q %v", resp, reason, err)
			},
			state: func(s *stand, a agent) string { r := s.upgradeRow(upA); return r.State + " " + r.Machines },
		},
		{
			name:    "a word that the cluster cannot be read",
			prepare: func(s *stand, a agent, e uint64) { s.server.readFailure = apiserver.ReadFailure(nil) },
			call: func(s *stand, a agent, e uint64) (bool, string) {
				resp, err := s.readFailed(a.id, e, "s1", linkv1alpha1.ReadFailure_READ_FAILURE_NO_MACHINES_LISTED)
				return err == nil && resp.GetFenced() != nil, fmt.Sprintf("%v %v", resp, err)
			},
			state: func(s *stand, a agent) string { return s.readFailureRow("cl-1") },
		},
	}
}

// Every kind of call of the session that handed itself over, taken after
// the hand-over, is Fenced: it writes nothing, the session timer does not
// hear of the session again, and the next pod's Hello is granted at once
// instead of being answered Busy until the session timeout. The next
// session's own calls are taken.
func TestACallAfterTheHandOverIsFenced(t *testing.T) {
	for _, c := range lateCalls() {
		t.Run(c.name, func(t *testing.T) {
			s := newStand(t)
			s.withUpgrades()
			a, _ := s.joined("cl-1", "s1")
			e := s.helloAll(a.id, "s1")
			c.prepare(s, a, e)
			if resp, reason := s.handOver(a.id, e, "s1"); reason != "" || resp.GetHandedOver() == nil {
				t.Fatalf("the hand-over: %v, refused %q", resp, reason)
			}
			// A later clock, so that a call the timer heard would move it.
			s.advance(time.Second)
			before, fenced := c.state(s, a), s.count(RefusedFenced)
			s.still(c.name+" after the hand-over", a.id, func() {
				if ok, answer := c.call(s, a, e); !ok {
					t.Errorf("%s after the hand-over: %s; want Fenced", c.name, answer)
				}
			})
			if after := c.state(s, a); after != before {
				t.Errorf("%s after the hand-over wrote:\n now    %s\n before %s", c.name, after, before)
			}
			if got := s.count(RefusedFenced); got != fenced+1 {
				t.Errorf("%d Fenced were counted, want %d", got, fenced+1)
			}
			// The same hand-over again is still taken: it changes nothing
			// more.
			if resp, reason := s.handOver(a.id, e, "s1"); reason != "" || resp.GetHandedOver() == nil {
				t.Errorf("the same hand-over again: %v, refused %q; want HandedOver", resp, reason)
			}
			next := s.granted("the next pod, after the late call", a.id, "s2")
			if next != e+1 {
				t.Errorf("the next pod's epoch is %d, want %d", next, e+1)
			}
			s.acked("the next session's snapshot", a.id, chunkOf(next, "s2", "snap-next", 0, 1, 1, member("10.0.0.9", true)))
			if ok, _ := c.call(s, a, e); !ok {
				t.Errorf("%s of the session handed over, after the next session began: not Fenced", c.name)
			}
		})
	}
}

// A Hello granted after a hand-over forgets it: the pod that handed over
// and takes the Lease again says Hello on its own stream, is given a new
// epoch and its calls are taken; the hub holds no hand-over of the cluster
// any more.
func TestAHelloAfterTheHandOverForgetsIt(t *testing.T) {
	s := newStand(t)
	a, e := s.joined("cl-1", "s1")
	if resp, reason := s.handOver(a.id, e, "s1"); reason != "" || resp.GetHandedOver() == nil {
		t.Fatalf("the hand-over: %v, refused %q", resp, reason)
	}
	again := s.granted("the same pod, with the Lease again", a.id, "s1")
	if again == e {
		t.Fatalf("the same epoch %d was granted again", e)
	}
	s.server.sessions.mu.Lock()
	held, ok := s.server.sessions.over["cl-1"]
	s.server.sessions.mu.Unlock()
	if ok {
		t.Errorf("after a granted Hello the hub still holds the hand-over of epoch %d", held)
	}
	s.acked("a snapshot of the new session", a.id, chunkOf(again, "s1", "snap-a", 0, 1, 1, member("10.0.0.1", true)))
	if got := s.sessionState("cl-1"); got != fmt.Sprintf("epoch %d, stream s1; heard epoch %d", again, again) {
		t.Errorf("the session: %s", got)
	}
	s.busy("another stream while the new session is live", a.id, "s2")
	// The old epoch is still not the active one.
	s.fenced("a chunk of the epoch handed over", a.id, chunkOf(e, "s1", "snap-b", 1, 1, 1, member("10.0.0.1", true)))
}

// Only a taken hand-over marks its epoch: one Fenced (of an older epoch,
// or of the active epoch on another stream) marks nothing, and the active
// session's calls are still taken after it. A taken one fences that epoch
// and the next pod is granted at once.
func TestOnlyATakenHandOverMarks(t *testing.T) {
	s := newStand(t)
	a, e := s.joined("cl-1", "s1")
	e2 := s.granted("the stream's second Hello", a.id, "s1")
	if resp, reason := s.handOver(a.id, e, "s1"); reason != "" || resp.GetFenced() == nil {
		t.Fatalf("a hand-over of the older epoch: %v, refused %q; want Fenced", resp, reason)
	}
	if resp, reason := s.handOver(a.id, e2, "s2"); reason != "" || resp.GetFenced() == nil {
		t.Fatalf("a hand-over of the active epoch on another stream: %v, refused %q; want Fenced", resp, reason)
	}
	s.acked("a chunk of the active session after the refused hand-overs", a.id, chunkOf(e2, "s1", "snap-a", 0, 1, 1, member("10.0.0.1", true)))
	s.busy("another stream", a.id, "s2")
	if resp, reason := s.handOver(a.id, e2, "s1"); reason != "" || resp.GetHandedOver() == nil {
		t.Fatalf("the hand-over: %v, refused %q", resp, reason)
	}
	s.fenced("a chunk of the epoch handed over", a.id, chunkOf(e2, "s1", "snap-b", 1, 1, 1, member("10.0.0.1", true)))
	s.granted("the next pod", a.id, "s2")
}

// A goodbye of the session handed over is a late call of it like any
// other: Fenced, no goodbye recorded or announced, the attachment as it
// was. It does not end the hand-over either: a later chunk of that epoch
// is still Fenced, and the next pod is granted at once.
func TestAGoodbyeAfterTheHandOverIsFenced(t *testing.T) {
	s := newStand(t)
	a, e := s.joined("cl-1", "s1")
	s.acked("a snapshot", a.id, chunkOf(e, "s1", "snap-a", 0, 1, 1, member("10.0.0.1", true)))
	s.setAttachment("cl-1", "connected")
	told, goodbyes := s.left(), s.goodbyes()
	if resp, reason := s.handOver(a.id, e, "s1"); reason != "" || resp.GetHandedOver() == nil {
		t.Fatalf("the hand-over: %v, refused %q", resp, reason)
	}
	s.advance(time.Second)
	s.still("a goodbye after the hand-over", a.id, func() {
		if resp, reason := s.leave(a.id, e, "s1"); reason != "" || resp.GetFenced() == nil {
			t.Errorf("a goodbye of the epoch handed over: %v, refused %q; want Fenced", resp, reason)
		}
	})
	if got := s.attachment("cl-1"); got != "connected" || len(*told) != 0 || *goodbyes != 0 {
		t.Errorf("after the goodbye: attachment %q, %d announcements, %d goodbyes; want connected, none, none", got, len(*told), *goodbyes)
	}
	s.still("a chunk after the goodbye", a.id, func() {
		s.fenced("a chunk of the epoch handed over, after the goodbye", a.id, chunkOf(e, "s1", "snap-b", 1, 1, 1, member("10.0.0.1", true)))
	})
	s.granted("the next pod", a.id, "s2")
}

// A chunk of the session handed over that is below the mark of its
// stream is Fenced, not answered Stale: Stale would be a sign of life.
func TestAStaleChunkAfterTheHandOverIsFenced(t *testing.T) {
	s := newStand(t)
	a, e := s.joined("cl-1", "s1")
	s.acked("a snapshot at 5", a.id, chunkOf(e, "s1", "snap-a", 5, 1, 1, member("10.0.0.1", true)))
	if resp, reason := s.handOver(a.id, e, "s1"); reason != "" || resp.GetHandedOver() == nil {
		t.Fatalf("the hand-over: %v, refused %q", resp, reason)
	}
	s.advance(time.Second)
	s.still("a chunk below the mark after the hand-over", a.id, func() {
		s.fenced("a chunk below the mark, of the epoch handed over", a.id, chunkOf(e, "s1", "snap-old", 3, 1, 1, member("10.0.0.1", true)))
	})
	s.granted("the next pod", a.id, "s2")
}

// The binding is held first (H0): a binding revoked after the hand-over is
// told Revoked, not Fenced, by a chunk, a poll and a goodbye.
func TestARevokedBindingAfterTheHandOverIsRevoked(t *testing.T) {
	s := newStand(t)
	s.withUpgrades()
	a, _ := s.joined("cl-1", "s1")
	e := s.helloAll(a.id, "s1")
	if resp, reason := s.handOver(a.id, e, "s1"); reason != "" || resp.GetHandedOver() == nil {
		t.Fatalf("the hand-over: %v, refused %q", resp, reason)
	}
	s.revokeBinding("cl-1")
	if resp, reason, _ := s.chunk(a.id, chunkOf(e, "s1", "snap-b", 1, 1, 1, member("10.0.0.1", true))); reason != RefusedRevoked {
		t.Errorf("a chunk: %v, refused %q; want %q", resp, reason, RefusedRevoked)
	}
	if resp, reason, err := s.poll(a.id, e, "s1"); reason != RefusedRevoked {
		t.Errorf("a poll: %v, refused %q, %v; want %q", resp, reason, err, RefusedRevoked)
	}
	if resp, reason := s.leave(a.id, e, "s1"); reason != RefusedRevoked {
		t.Errorf("a goodbye: %v, refused %q; want %q", resp, reason, RefusedRevoked)
	}
}
