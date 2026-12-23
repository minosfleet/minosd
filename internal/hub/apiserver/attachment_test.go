package apiserver

import (
	"context"
	"database/sql"
	"encoding/json"
	"log/slog"
	"math"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/auth"
	"github.com/minosfleet/minosd/internal/hub/events"
	"github.com/minosfleet/minosd/internal/store"
	"github.com/minosfleet/minosd/internal/store/sqlite"
)

func TestAttachmentStateIsReadFromTheLastReport(t *testing.T) {
	at := time.Date(2026, 11, 23, 12, 0, 0, 0, time.UTC)
	seen := sql.NullInt64{Int64: store.Micros(at), Valid: true}
	const stale, silence = 2 * time.Minute, 3 * time.Minute
	for _, c := range []struct {
		name     string
		stored   string
		lastSeen sql.NullInt64
		now      time.Time
		want     server.AttachmentState
	}{
		{"pending stays pending", "pending", sql.NullInt64{}, at.Add(time.Hour), server.AttachmentStatePending},
		{"a report just now", "connected", seen, at, server.AttachmentStateConnected},
		{"just inside the stale time", "connected", seen, at.Add(stale - time.Microsecond), server.AttachmentStateConnected},
		{"the stale time reached", "connected", seen, at.Add(stale), server.AttachmentStateStale},
		{"just inside the silence", "connected", seen, at.Add(silence - time.Microsecond), server.AttachmentStateStale},
		{"the silence reached", "connected", seen, at.Add(silence), server.AttachmentStateDisconnected},
		{"long gone", "connected", seen, at.Add(24 * time.Hour), server.AttachmentStateDisconnected},
		{"joined, never a report time", "connected", sql.NullInt64{}, at, server.AttachmentStateDisconnected},
		{"the clock went back a little", "connected", seen, at.Add(-stale + time.Microsecond), server.AttachmentStateConnected},
		{"the clock went back by the stale time", "connected", seen, at.Add(-stale), server.AttachmentStateStale},
		{"the clock went back by the silence", "connected", seen, at.Add(-silence), server.AttachmentStateDisconnected},
		{"the clock went back a day", "connected", seen, at.Add(-24 * time.Hour), server.AttachmentStateDisconnected},
		{"a report time centuries ahead", "connected", sql.NullInt64{Int64: math.MaxInt64, Valid: true}, at, server.AttachmentStateDisconnected},
		{"a stored disconnected that reports again", "disconnected", seen, at, server.AttachmentStateConnected},
		{"a stored stale is judged by the time too", "stale", seen, at, server.AttachmentStateConnected},
		// A goodbye is recorded, not computed: it stays whatever the time
		// of the last report, until a report records connected again.
		{"a goodbye just after a report", "detached", seen, at, server.AttachmentStateDetached},
		{"a goodbye, long after", "detached", seen, at.Add(24 * time.Hour), server.AttachmentStateDetached},
		{"a goodbye, the clock gone back", "detached", seen, at.Add(-24 * time.Hour), server.AttachmentStateDetached},
		{"a goodbye, no report time", "detached", sql.NullInt64{}, at, server.AttachmentStateDetached},
	} {
		if got := AttachmentState(c.stored, c.lastSeen, c.now, stale, silence); got != c.want {
			t.Errorf("%s: got %s, want %s", c.name, got, c.want)
		}
	}
}

// clock is a time a test moves by hand.
type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) now() time.Time { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *clock) add(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

// quietCluster is a hub with one cluster whose agent joined and reported at
// the clock's start, and nothing after.
func quietCluster(t *testing.T, stale, silence time.Duration) (*Server, *clock) {
	t.Helper()
	ctx := context.Background()
	st, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "minosd.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	c := &clock{t: time.Date(2026, 11, 23, 12, 0, 0, 0, time.UTC)}
	err = st.Write(ctx, func(q store.Queries) error {
		if err := q.InsertCluster(ctx, store.Cluster{ID: "cl-1", Name: "one", Etag: "e", CreatedAt: store.Micros(c.t),
			AttachmentState: string(server.AttachmentStateConnected), AttachedAt: sql.NullInt64{Int64: store.Micros(c.t), Valid: true}}); err != nil {
			return err
		}
		return q.UpsertClusterObserved(ctx, store.ClusterObserved{ClusterID: "cl-1", LastSeenAt: sql.NullInt64{Int64: store.Micros(c.t), Valid: true}})
	})
	if err != nil {
		t.Fatal(err)
	}
	// Built as the hub builds it, so that a setting that is not passed on
	// goes red.
	s, err := New(Options{PatchesStart: true, Store: st, Events: events.NewLog(100), Auth: noRevalidate{}, Log: slog.New(slog.DiscardHandler), AgentStale: stale, AgentSilence: silence, GroupsMaxAge: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	s.now = c.now
	return s, c
}

func shownState(t *testing.T, s *Server) server.AttachmentState {
	t.Helper()
	resp, err := s.GetCluster(context.Background(), server.GetClusterRequestObject{Id: "cl-1"})
	if err != nil {
		t.Fatal(err)
	}
	ok, isOK := resp.(server.GetCluster200JSONResponse)
	if !isOK {
		t.Fatalf("got %T", resp)
	}
	return ok.Body.Attachment.State
}

// A cluster whose agent stopped reporting is shown stale once the stale
// time has passed, and disconnected once the silence has, though the store
// still says its agent joined; until then it is connected. This was the
// fault: nothing ever showed it, and later it took five minutes.
func TestAClusterWhoseAgentWentQuietIsShownStaleThenDisconnected(t *testing.T) {
	s, c := quietCluster(t, 70*time.Second, 2*time.Minute)
	c.add(70*time.Second - time.Second)
	if got := shownState(t, s); got != server.AttachmentStateConnected {
		t.Fatalf("within the stale time: %s", got)
	}
	c.add(time.Second)
	if got := shownState(t, s); got != server.AttachmentStateStale {
		t.Fatalf("after the stale time: %s", got)
	}
	c.add(50*time.Second - time.Second)
	if got := shownState(t, s); got != server.AttachmentStateStale {
		t.Fatalf("within the silence: %s", got)
	}
	c.add(time.Second)
	if got := shownState(t, s); got != server.AttachmentStateDisconnected {
		t.Fatalf("after the silence: %s", got)
	}
}

// A server is built with the defaults when nothing is set, with two thirds
// of the silence when only the silence is, and refuses a stale time that is
// not below the silence: a cluster would go from connected straight to
// disconnected, or flicker between the two.
func TestTheServerTakesItsTimesOrRefusesThem(t *testing.T) {
	st, err := sqlite.Open(context.Background(), filepath.Join(t.TempDir(), "minosd.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	build := func(stale, silence time.Duration) (*Server, error) {
		return New(Options{PatchesStart: true, Store: st, Events: events.NewLog(10), Auth: noRevalidate{}, Log: slog.New(slog.DiscardHandler), AgentStale: stale, AgentSilence: silence, GroupsMaxAge: time.Hour})
	}
	for _, c := range []struct {
		name                   string
		stale, silence         time.Duration
		wantStale, wantSilence time.Duration
	}{
		{"nothing set", 0, 0, DefaultAgentStale, DefaultAgentSilence},
		{"only the silence", 0, 90 * time.Second, time.Minute, 90 * time.Second},
		{"only the stale time", time.Minute, 0, time.Minute, DefaultAgentSilence},
		{"both", 30 * time.Second, time.Minute, 30 * time.Second, time.Minute},
	} {
		s, err := build(c.stale, c.silence)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if s.stale != c.wantStale || s.silence != c.wantSilence {
			t.Errorf("%s: stale %s and silence %s, want %s and %s", c.name, s.stale, s.silence, c.wantStale, c.wantSilence)
		}
	}
	for _, c := range []struct {
		name           string
		stale, silence time.Duration
	}{
		{"stale equal to the silence", time.Minute, time.Minute},
		{"stale above the silence", 2 * time.Minute, time.Minute},
		{"only a stale time above the default silence", 4 * time.Minute, 0},
	} {
		if _, err := build(c.stale, c.silence); err == nil {
			t.Errorf("%s is accepted", c.name)
		}
	}
}

// The event streams hear of a cluster that went quiet, though nothing was
// written: once when it went stale, once when it went disconnected, and
// not before or in between.
func TestTheStreamsHearOfAClusterThatWentQuiet(t *testing.T) {
	s, c := quietCluster(t, time.Minute, 2*time.Minute)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { s.WatchAttachments(ctx, 5*time.Millisecond); close(done) }()
	defer func() { cancel(); <-done }()

	waitFor := func(n uint64, what string) {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for s.events.Current() < n {
			if time.Now().After(deadline) {
				t.Fatalf("no event after the cluster %s", what)
			}
			time.Sleep(5 * time.Millisecond)
		}
		time.Sleep(50 * time.Millisecond)
		if got := s.events.Current(); got != n {
			t.Fatalf("%d events after the cluster %s, want %d", got, what, n)
		}
	}

	time.Sleep(50 * time.Millisecond)
	if n := s.events.Current(); n != 0 {
		t.Fatalf("%d events while nothing changed", n)
	}
	c.add(time.Minute)
	waitFor(1, "went stale")
	c.add(30 * time.Second)
	time.Sleep(50 * time.Millisecond)
	if n := s.events.Current(); n != 1 {
		t.Fatalf("%d events while it stayed stale", n)
	}
	c.add(30 * time.Second)
	// The cluster's event, and the bell's notification of it.
	waitFor(3, "went disconnected")

	evs, _, _ := s.events.After(0)
	if len(evs) != 3 {
		t.Fatalf("%d events, want three", len(evs))
	}
	clusters := 0
	for _, ev := range evs {
		var e server.ResourceEvent
		if err := json.Unmarshal(ev.Data, &e); err != nil {
			t.Fatal(err)
		}
		switch {
		case e.Kind == server.ResourceKindCluster && e.Id == "cl-1" && e.Action == server.Updated:
			clusters++
		case e.Kind == server.ResourceKindNotification && e.ClusterId != nil && *e.ClusterId == "cl-1" && e.Action == server.Created:
		default:
			t.Fatalf("event %s", ev.Data)
		}
	}
	if clusters != 2 {
		t.Fatalf("%d events of the cluster, want two", clusters)
	}
}

type noRevalidate struct{}

func (noRevalidate) Revalidate(_ context.Context, p *auth.Principal) (*auth.Principal, error) {
	return p, nil
}
