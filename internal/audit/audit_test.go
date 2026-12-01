package audit

import (
	"context"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/store"
	"github.com/minosfleet/minosd/internal/store/sqlite"
)

type published struct{ ids []string }

func (p *published) Publish(kind server.ResourceKind, id string, action server.ResourceAction, clusterID string) {
	if kind == server.ResourceKindAuditEvent && action == server.Created && clusterID == "" {
		p.ids = append(p.ids, id)
	}
}

func newRecorder(t *testing.T) (*Recorder, store.Store, *published) {
	t.Helper()
	s, err := sqlite.Open(context.Background(), filepath.Join(t.TempDir(), "minosd.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	p := &published{}
	return NewRecorder(s, p, slog.New(slog.DiscardHandler)), s, p
}

func entries(t *testing.T, s store.Store) []store.AuditEvent {
	t.Helper()
	var out []store.AuditEvent
	if err := s.Read(context.Background(), func(q store.Queries) (err error) {
		out, err = q.ListAuditEvents(context.Background(), store.AuditFromStart(false, 1000))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestRecord(t *testing.T) {
	r, s, p := newRecorder(t)
	ctx := context.Background()
	long := strings.Repeat("é", 400) // 800 bytes
	if err := r.Record(ctx, Entry{ActorKind: ActorToken, ActorID: "tk-1", Action: "deleteCluster", ResourceType: "clusters", ResourceID: "cl-1",
		Outcome: OutcomeDenied, Status: 403, SourceAddress: "192.0.2.7", UserAgent: long, RequestID: "rq-1", Reason: long}); err != nil {
		t.Fatal(err)
	}
	got := entries(t, s)
	if len(got) != 1 {
		t.Fatalf("%d entries", len(got))
	}
	e := got[0]
	if e.ActorKind != "token" || e.ActorID.String != "tk-1" || e.Action != "deleteCluster" || e.ResourceType.String != "clusters" || e.ResourceID.String != "cl-1" ||
		e.Outcome != "denied" || e.Status != 403 || e.SourceAddress.String != "192.0.2.7" || e.RequestID.String != "rq-1" || e.Time == 0 || !strings.HasPrefix(e.ID, "au-") {
		t.Errorf("entry: %+v", e)
	}
	// What a caller sent is cut to its bound, between characters.
	if len(e.UserAgent.String) != 256 || len(e.Reason.String) != 256 || !utf8.ValidString(e.UserAgent.String) {
		t.Errorf("the User-Agent is %d bytes, the reason %d", len(e.UserAgent.String), len(e.Reason.String))
	}
	if len(p.ids) != 1 || p.ids[0] != e.ID {
		t.Errorf("the entry was not announced: %v", p.ids)
	}
}

// TestRecordRefusesAnEntryItCannotVouchFor: an entry that names nobody, or
// holds something too long to be an identifier of the hub, is refused and
// counted, not repaired.
func TestRecordRefusesAnEntryItCannotVouchFor(t *testing.T) {
	r, s, p := newRecorder(t)
	failures := 0
	r.OnFailure = func() { failures++ }
	good := Entry{ActorKind: ActorUser, ActorID: "us-1", Action: "createCluster", ResourceType: "clusters", Outcome: OutcomeSuccess, Status: 201}
	cases := map[string]func(e *Entry){
		"an anonymous actor":              func(e *Entry) { e.ActorKind, e.ActorID = "anonymous", "" },
		"an unknown kind of actor":        func(e *Entry) { e.ActorKind = "robot" },
		"a user without an id":            func(e *Entry) { e.ActorID = "" },
		"no action":                       func(e *Entry) { e.Action = "" },
		"an action longer than its bound": func(e *Entry) { e.Action = strings.Repeat("a", 65) },
		"an id longer than its bound":     func(e *Entry) { e.ResourceID = strings.Repeat("x", 129) },
		"an object without a collection":  func(e *Entry) { e.ResourceType, e.ResourceID = "", "cl-1" },
		"an unknown outcome":              func(e *Entry) { e.Outcome = "maybe" },
		"a status that is not one":        func(e *Entry) { e.Status = 0 },
		"an id that is not text":          func(e *Entry) { e.ResourceID = "cl-\xff" },
	}
	for name, change := range cases {
		e := good
		change(&e)
		if err := r.Record(context.Background(), e); err == nil {
			t.Errorf("%s was recorded", name)
		}
	}
	if failures != len(cases) {
		t.Errorf("%d failures counted, want %d", failures, len(cases))
	}
	if got := entries(t, s); len(got) != 0 || len(p.ids) != 0 {
		t.Errorf("refused entries were written or announced: %+v, %v", got, p.ids)
	}
	if err := r.Record(context.Background(), Entry{ActorKind: ActorSystem, Action: "sweep", Outcome: OutcomeSuccess, Status: 200}); err != nil {
		t.Errorf("an entry of the hub itself: %v", err)
	}
}

func TestOutcomeOf(t *testing.T) {
	for status, want := range map[int]string{200: OutcomeSuccess, 201: OutcomeSuccess, 204: OutcomeSuccess, 303: OutcomeSuccess,
		401: OutcomeDenied, 403: OutcomeDenied, 400: OutcomeFailed, 404: OutcomeFailed, 409: OutcomeFailed, 412: OutcomeFailed, 422: OutcomeFailed, 500: OutcomeFailed} {
		if got := OutcomeOf(status); got != want {
			t.Errorf("status %d is %s, want %s", status, got, want)
		}
	}
}

// TestRecordOutlivesTheRequest: an entry is the trail of something that has
// happened. The context of a request is cancelled when its caller closes the
// connection, and a caller must not be able to lose its own entry that way.
func TestRecordOutlivesTheRequest(t *testing.T) {
	r, s, _ := newRecorder(t)
	failures := 0
	r.OnFailure = func() { failures++ }
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := r.Record(ctx, Entry{ActorKind: ActorUser, ActorID: "us-1", Action: "deleteCluster", ResourceType: "clusters", ResourceID: "cl-1",
		Outcome: OutcomeSuccess, Status: 204}); err != nil {
		t.Errorf("an entry recorded with the context of a caller who left: %v", err)
	}
	if got := entries(t, s); len(got) != 1 || failures != 0 {
		t.Errorf("%d entries, %d failures counted; want 1 and 0", len(got), failures)
	}
}
