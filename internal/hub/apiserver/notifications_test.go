package apiserver

import (
	"context"
	"database/sql"
	"log/slog"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/hub/events"
	"github.com/minosfleet/minosd/internal/store"
)

// Two hub processes on one store both watch a cluster go quiet and come
// back: each sees both transitions, and the store keeps one notification of
// each, announced by the one process that wrote it.
func TestTwoHubsThatSeeOneTransitionWriteOneNotification(t *testing.T) {
	ctx := context.Background()
	first, c := quietCluster(t, time.Minute, 2*time.Minute)
	second, err := New(Options{PatchesStart: true, Store: first.store, Events: events.NewLog(100), Auth: noRevalidate{}, Log: slog.New(slog.DiscardHandler),
		AgentStale: time.Minute, AgentSilence: 2 * time.Minute, GroupsMaxAge: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	second.now = c.now
	watch, cancel := context.WithCancel(ctx)
	done := make(chan struct{}, 2)
	for _, s := range []*Server{first, second} {
		go func() { s.WatchAttachments(watch, 3*time.Millisecond); done <- struct{}{} }()
	}
	defer func() { cancel(); <-done; <-done }()

	stored := func() []store.Notification {
		t.Helper()
		var got []store.Notification
		if err := first.store.Read(ctx, func(q store.Queries) (err error) { got, err = q.ListNotifications(ctx); return err }); err != nil {
			t.Fatal(err)
		}
		return got
	}
	// Both processes have shown the cluster in state (each publishes the
	// cluster's event when it sees the change).
	bothSaw := func(n int) {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for {
			ok := true
			for _, s := range []*Server{first, second} {
				evs, _, _ := s.events.After(0)
				seen := 0
				for _, e := range evs {
					if e.Kind == server.ResourceKindCluster {
						seen++
					}
				}
				ok = ok && seen >= n
			}
			if ok {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("the two processes did not both see transition %d", n)
			}
			time.Sleep(3 * time.Millisecond)
		}
		time.Sleep(30 * time.Millisecond)
	}
	announced := func() int {
		n := 0
		for _, s := range []*Server{first, second} {
			evs, _, _ := s.events.After(0)
			for _, e := range evs {
				if e.Kind == server.ResourceKindNotification {
					n++
				}
			}
		}
		return n
	}

	time.Sleep(30 * time.Millisecond)
	c.add(2 * time.Minute)
	bothSaw(1)
	got := stored()
	if len(got) != 1 || got[0].Kind != store.NotificationDisconnected || got[0].ClusterID != "cl-1" {
		t.Fatalf("after both processes saw the cluster disconnected the store keeps %+v", got)
	}
	if n := announced(); n != 1 {
		t.Fatalf("the notification was announced %d times", n)
	}

	// The agent reports again.
	if err := first.store.Write(ctx, func(q store.Queries) error {
		return q.UpsertClusterObserved(ctx, store.ClusterObserved{ClusterID: "cl-1", LastSeenAt: sql.NullInt64{Int64: store.Micros(c.now()), Valid: true}})
	}); err != nil {
		t.Fatal(err)
	}
	bothSaw(2)
	got = stored()
	if len(got) != 2 || got[0].Kind != store.NotificationReconnected || got[1].Kind != store.NotificationDisconnected {
		t.Fatalf("after both processes saw the cluster back the store keeps %+v", got)
	}
	if n := announced(); n != 2 {
		t.Fatalf("two notifications were announced %d times", n)
	}
}

// The word of the bell for each end of an apply request: every reason of
// the contract has one, and one this code does not know is failed.
func TestEveryEndOfAnApplyHasItsWord(t *testing.T) {
	refused := map[server.ApplyRequestReason]bool{}
	for _, r := range []server.ApplyRequestReason{server.ApplyReasonUnreachable, server.ApplyReasonMembersUnknown, server.ApplyReasonTooManyMachines,
		server.ApplyReasonBusy, server.ApplyReasonIntentChanged, server.ApplyReasonIntentRefused, server.ApplyReasonAgentObserves,
		server.ApplyReasonNotTaken, server.ApplyReasonChosenMachineGone, server.ApplyReasonAgentCannotChoose, server.ApplyReasonAgentCannotLayer,
		server.ApplyReasonAgentCannotRemove, server.ApplyReasonMachineLayerUnresolved, server.ApplyReasonAgentCannotBatch} {
		refused[r] = true
	}
	for _, c := range []struct {
		state  server.ApplyRequestState
		reason string
		want   server.NotificationOutcome
	}{
		{server.ApplyDone, "", server.NotificationSucceeded},
		{server.ApplyCanceled, string(server.ApplyReasonCanceled), server.NotificationCanceled},
		{server.ApplyFailed, string(server.ApplyReasonMachineNotConfirmed), server.NotificationFailed},
		{server.ApplyFailed, string(server.ApplyReasonUnexpected), server.NotificationFailed},
		{server.ApplyFailed, string(server.ApplyReasonIntentUnreadable), server.NotificationFailed},
		{server.ApplyFailed, string(server.ApplyReasonAgentLost), server.NotificationStopped},
		{server.ApplyFailed, "aReasonOfALaterHub", server.NotificationFailed},
	} {
		if got := applyOutcome(string(c.state), c.reason, true); got != c.want {
			t.Errorf("%s %s: %s, want %s", c.state, c.reason, got, c.want)
		}
	}
	// Refused only when the run never began: a run that began (an agent
	// switched to observe in the middle of a rollout) changed machines, and
	// is failed.
	for r := range refused {
		if got := applyOutcome(string(server.ApplyFailed), string(r), false); got != server.NotificationRefused {
			t.Errorf("failed %s before the run: %s, want refused", r, got)
		}
		if got := applyOutcome(string(server.ApplyFailed), string(r), true); got != server.NotificationFailed {
			t.Errorf("failed %s during the run: %s, want failed", r, got)
		}
	}
}

// The notification of an ended request reads whether the agent took it from
// the request itself: the same reason is refused before and failed after.
func TestTheNotificationOfAnEndReadsWhetherTheAgentTookIt(t *testing.T) {
	r := store.ApplyRequest{ID: "ar-1", ClusterID: "cl-1", State: string(server.ApplyFailed),
		Reason: sql.NullString{String: string(server.ApplyReasonAgentObserves), Valid: true}}
	if got := applyEndedNotification(r, time.Now()).Outcome.String; got != string(server.NotificationRefused) {
		t.Errorf("a request the agent never took: %s, want refused", got)
	}
	r.StartedAt = sql.NullInt64{Int64: 1, Valid: true}
	if got := applyEndedNotification(r, time.Now()).Outcome.String; got != string(server.NotificationFailed) {
		t.Errorf("a request the agent took: %s, want failed", got)
	}
}
