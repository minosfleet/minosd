package apiserver

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log/slog"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/hub/events"
	core "github.com/minosfleet/minosd/internal/intent"
	intent "github.com/minosfleet/minosd/internal/intent/intentview"
	"github.com/minosfleet/minosd/internal/store"
	"github.com/minosfleet/minosd/internal/store/sqlite"
)

// watchedStore counts the texts read while one of its transactions runs.
type watchedStore struct {
	store.Store
	inside atomic.Int64
}

func (w *watchedStore) watch(run func() error) error {
	before := intent.Checks()
	err := run()
	w.inside.Add(intent.Checks() - before)
	return err
}

func (w *watchedStore) Read(ctx context.Context, fn func(store.Queries) error) error {
	return w.Store.Read(ctx, func(q store.Queries) error { return w.watch(func() error { return fn(q) }) })
}

func (w *watchedStore) Write(ctx context.Context, fn func(store.Queries) error) error {
	return w.Store.Write(ctx, func(q store.Queries) error { return w.watch(func() error { return fn(q) }) })
}

// unique is a text no other test has: its verdict is not kept yet.
func unique(t *testing.T) string {
	t.Helper()
	b := make([]byte, 4)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return "machine:\n  nodeLabels:\n    example.com/run: r" + hex.EncodeToString(b) + "\n"
}

// TestTheIntentIsReadOutsideTransactions: a save reads its text before
// its transaction, and a read of the paths after its own; a text this
// process has read is not read again, and a stored text it has not read
// (as after an upgrade of the hub) is read on the next read of the paths,
// and refused there when this hub refuses it.
func TestTheIntentIsReadOutsideTransactions(t *testing.T) {
	ctx := context.Background()
	db, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "minosd.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	now := time.Date(2026, 11, 26, 12, 0, 0, 0, time.UTC)
	if err := db.Write(ctx, func(q store.Queries) error {
		for _, id := range []string{"cl-1", "cl-2"} {
			if err := q.InsertCluster(ctx, store.Cluster{ID: id, Name: id, Etag: "e", CreatedAt: store.Micros(now), AttachmentState: string(server.AttachmentStatePending)}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	st := &watchedStore{Store: db}
	s, err := New(Options{Store: st, Events: events.NewLog(100), Auth: noRevalidate{}, Log: slog.New(slog.DiscardHandler), AgentStale: time.Minute, AgentSilence: 2 * time.Minute, GroupsMaxAge: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	reads := func(cluster string) []server.IntentPathSummary {
		t.Helper()
		resp, err := s.ListIntentPaths(ctx, server.ListIntentPathsRequestObject{ClusterId: cluster})
		if err != nil {
			t.Fatal(err)
		}
		ok, isOK := resp.(server.ListIntentPaths200JSONResponse)
		if !isOK {
			t.Fatalf("paths: %T", resp)
		}
		return ok.Items
	}

	start := intent.Checks()
	text := unique(t)
	created, err := s.CreateClusterIntent(ctx, server.CreateClusterIntentRequestObject{ClusterId: "cl-1", Body: &server.ClusterIntentCreate{Contract: ptr("1.14"), Patches: ptr(text)}})
	if err != nil {
		t.Fatal(err)
	}
	c, isCreated := created.(server.CreateClusterIntent201JSONResponse)
	if !isCreated {
		t.Fatalf("create: %T", created)
	}
	for range 3 {
		if got := reads("cl-1"); len(got) != 1 || got[0].Path != "machine.nodeLabels.\"example.com/run\"" {
			t.Fatalf("paths: %+v", got)
		}
	}
	if got := intent.Checks() - start; got != 1 {
		t.Errorf("a save and three reads read the text %d times, want once", got)
	}

	replaced, err := s.ReplaceClusterIntent(ctx, server.ReplaceClusterIntentRequestObject{ClusterId: "cl-1", Params: server.ReplaceClusterIntentParams{IfMatch: `"` + c.Body.Etag + `"`}, Body: &server.ClusterIntentReplace{Patches: ptr(unique(t))}})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := replaced.(server.ReplaceClusterIntent200JSONResponse); !ok {
		t.Fatalf("replace: %T", replaced)
	}
	refused, err := s.CreateClusterIntent(ctx, server.CreateClusterIntentRequestObject{ClusterId: "cl-2", Body: &server.ClusterIntentCreate{Contract: ptr("1.14"), Patches: ptr("machine:\n  token: t" + hex.EncodeToString([]byte(unique(t))[44:52]) + "\n")}})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := refused.(server.CreateClusterIntent422ApplicationProblemPlusJSONResponse); !ok {
		t.Fatalf("a refused create: %T", refused)
	}

	// A text kept by an earlier hub that this one refuses: written past
	// the API, so this process has not read it.
	stored := "machine:\n  token: x" + hex.EncodeToString([]byte(unique(t))[44:52]) + "\n"
	if err := db.Write(ctx, func(q store.Queries) error {
		return q.PutClusterIntent(ctx, store.ClusterIntent{ClusterID: "cl-2", ID: "in-old", Form: core.FormSettings, Contract: "1.14", Patches: stored, Version: 1, Digest: intent.Digest(stored),
			SavedByKind: string(server.ActorKindAnonymous), SavedAt: store.Micros(now), CreatedAt: store.Micros(now), Etag: "e-old"})
	}); err != nil {
		t.Fatal(err)
	}
	before := intent.Checks()
	got := reads("cl-2")
	if len(got) != 1 || got[0].Refused == nil || *got[0].Refused != server.IntentRefusalReason("redactedPath") {
		t.Errorf("a stored text this hub refuses: %+v", got)
	}
	if n := intent.Checks() - before; n != 1 {
		t.Errorf("the first read of a stored text read it %d times, want once", n)
	}
	if n := st.inside.Load(); n != 0 {
		t.Errorf("%d texts were read inside a transaction", n)
	}
}

// TestAReportAgainstARefusedTextIsNotShown: a report the agent made
// against a stored text this hub refuses (an earlier hub kept it) is not
// shown: every machine is not compared (a machine's own report is held by
// the conformance test, which signs in), and the paths read lists the
// refused part. No text is read inside a transaction.
func TestAReportAgainstARefusedTextIsNotShown(t *testing.T) {
	ctx := asFleetAdmin() // a reader of the text: the refusal hides it
	db, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "minosd.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	now := time.Date(2026, 11, 26, 12, 0, 0, 0, time.UTC)
	// A text this hub refuses, unique so that its verdict is not kept yet.
	stored := "machine:\n  token: x" + hex.EncodeToString([]byte(unique(t))[44:52]) + "\n"
	entries := `[{"document":"v1alpha1","path":"machine.token","state":"matches"}]`
	if err := db.Write(ctx, func(q store.Queries) error {
		if err := q.InsertCluster(ctx, store.Cluster{ID: "cl-1", Name: "cl-1", Etag: "e", CreatedAt: store.Micros(now), AttachmentState: string(server.AttachmentStatePending)}); err != nil {
			return err
		}
		if err := q.UpsertMachine(ctx, store.Machine{ID: "mc-1", ClusterID: "cl-1", Doc: `{"id":"mc-1","clusterId":"cl-1","hostname":"n1"}`}); err != nil {
			return err
		}
		if err := q.PutClusterIntent(ctx, store.ClusterIntent{ClusterID: "cl-1", ID: "in-old", Form: core.FormSettings, Contract: "1.14", Patches: stored, Version: 1, Digest: intent.Digest(stored),
			SavedByKind: string(server.ActorKindAnonymous), SavedAt: store.Micros(now), CreatedAt: store.Micros(now), Etag: "e-old"}); err != nil {
			return err
		}
		return q.PutIntentReport(ctx, store.IntentReport{MachineID: "mc-1", ClusterID: "cl-1", IntentVersion: 1, IntentDigest: intent.Digest(stored),
			TalosVersion: "v1.14.5", ReportedAt: store.Micros(now), Paths: entries})
	}); err != nil {
		t.Fatal(err)
	}
	st := &watchedStore{Store: db}
	s, err := New(Options{Store: st, Events: events.NewLog(100), Auth: noRevalidate{}, Log: slog.New(slog.DiscardHandler), AgentStale: time.Minute, AgentSilence: 2 * time.Minute, GroupsMaxAge: time.Hour})
	if err != nil {
		t.Fatal(err)
	}

	resp, err := s.ListIntentReports(ctx, server.ListIntentReportsRequestObject{ClusterId: "cl-1"})
	if err != nil {
		t.Fatal(err)
	}
	list, ok := resp.(server.ListIntentReports200JSONResponse)
	if !ok || len(list.Items) != 1 || list.Items[0].Comparison != server.None || len(list.Items[0].Paths) != 0 {
		t.Errorf("the reports of a refused text: %T %+v", resp, list.Items)
	}
	paths, err := s.ListIntentPaths(ctx, server.ListIntentPathsRequestObject{ClusterId: "cl-1"})
	if err != nil {
		t.Fatal(err)
	}
	if p, ok := paths.(server.ListIntentPaths200JSONResponse); !ok || len(p.Items) != 1 || p.Items[0].Refused == nil || p.Items[0].NotCompared != 1 || p.Items[0].Matches != 0 {
		t.Errorf("the paths of a refused text: %T %+v", paths, paths)
	}
	// The read of the intent serves no text, only the refused parts.
	read, err := s.GetClusterIntent(ctx, server.GetClusterIntentRequestObject{ClusterId: "cl-1"})
	if err != nil {
		t.Fatal(err)
	}
	if r, ok := read.(server.GetClusterIntent200JSONResponse); !ok || r.Body.Patches != nil || r.Body.Digest != nil || r.Body.Refused == nil || len(*r.Body.Refused) == 0 || r.Body.Etag != "e-old" {
		t.Errorf("the read of a refused text: %T %+v", read, read)
	}
	if b, _ := json.Marshal(read); strings.Contains(string(b), strings.TrimPrefix(intent.Digest(stored), "sha256:")) {
		t.Errorf("the read of a refused text carries its digest: %s", b)
	}
	// The same text again is refused, not kept as it is.
	same, err := s.ReplaceClusterIntent(ctx, server.ReplaceClusterIntentRequestObject{ClusterId: "cl-1", Params: server.ReplaceClusterIntentParams{IfMatch: `"e-old"`}, Body: &server.ClusterIntentReplace{Patches: ptr(stored)}})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := same.(server.ReplaceClusterIntent422ApplicationProblemPlusJSONResponse); !ok {
		t.Errorf("the same refused text again: %T", same)
	}
	// Replaced, the report made against it is gone: it does not come
	// back as outdated with its states.
	replaced, err := s.ReplaceClusterIntent(ctx, server.ReplaceClusterIntentRequestObject{ClusterId: "cl-1", Params: server.ReplaceClusterIntentParams{IfMatch: `"e-old"`}, Body: &server.ClusterIntentReplace{Patches: ptr(unique(t))}})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := replaced.(server.ReplaceClusterIntent200JSONResponse); !ok {
		t.Fatalf("the replace: %T", replaced)
	}
	if err := db.Read(ctx, func(q store.Queries) error {
		if _, err := q.GetIntentReport(ctx, "mc-1"); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("the report against the refused text is still kept: %v", err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	resp, err = s.ListIntentReports(ctx, server.ListIntentReportsRequestObject{ClusterId: "cl-1"})
	if err != nil {
		t.Fatal(err)
	}
	if list, ok := resp.(server.ListIntentReports200JSONResponse); !ok || len(list.Items) != 1 || list.Items[0].Comparison != server.None || len(list.Items[0].Paths) != 0 {
		t.Errorf("the reports after the replace: %T %+v", resp, resp)
	}
	if n := st.inside.Load(); n != 0 {
		t.Errorf("%d texts were read inside a transaction", n)
	}
}

// TestTheIdempotencyRecordKeepsNoText: the record of a create keeps the
// answer without the text; a replay takes the text from its own request,
// and a replay of a text this hub refuses now is refused, not echoed.
func TestTheIdempotencyRecordKeepsNoText(t *testing.T) {
	ctx := context.Background()
	db, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "minosd.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	now := time.Date(2026, 11, 26, 12, 0, 0, 0, time.UTC)
	if err := db.Write(ctx, func(q store.Queries) error {
		for _, id := range []string{"cl-1", "cl-2"} {
			if err := q.InsertCluster(ctx, store.Cluster{ID: id, Name: id, Etag: "e", CreatedAt: store.Micros(now), AttachmentState: string(server.AttachmentStatePending)}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	s, err := New(Options{Store: db, Events: events.NewLog(100), Auth: noRevalidate{}, Log: slog.New(slog.DiscardHandler), AgentStale: time.Minute, AgentSilence: 2 * time.Minute, GroupsMaxAge: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	text := unique(t)
	key := "k-1"
	create := func(cluster, text string) server.CreateClusterIntentResponseObject {
		t.Helper()
		r, err := s.CreateClusterIntent(ctx, server.CreateClusterIntentRequestObject{ClusterId: cluster, Params: server.CreateClusterIntentParams{IdempotencyKey: &key}, Body: &server.ClusterIntentCreate{Contract: ptr("1.14"), Patches: ptr(text)}})
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	first, ok := create("cl-1", text).(server.CreateClusterIntent201JSONResponse)
	if !ok || first.Body.Patches == nil || *first.Body.Patches != text {
		t.Fatalf("the create: %+v", first)
	}
	label := text[strings.LastIndex(text, " r")+1 : len(text)-1]
	if err := db.Read(ctx, func(q store.Queries) error {
		rec, err := q.GetIdempotencyKey(ctx, idemScopeOf("nobody", "createClusterIntent/cl-1"), key)
		if err != nil {
			return err
		}
		if strings.Contains(rec.Response, label) || rec.Response == "" {
			t.Errorf("the record of the create: %q", rec.Response)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	again, ok := create("cl-1", text).(server.CreateClusterIntent201JSONResponse)
	if !ok || again.Body.Patches == nil || *again.Body.Patches != text || again.Body.Id != first.Body.Id {
		t.Errorf("the replay: %+v", again)
	}

	// A record of an earlier hub for a text this one refuses.
	refused := "machine:\n  token: x" + label + "\n"
	body := server.ClusterIntentCreate{Contract: ptr("1.14"), Patches: ptr(refused)}
	if err := db.Write(ctx, func(q store.Queries) error {
		return q.PutIdempotencyKey(ctx, store.IdempotencyKey{Scope: idemScopeOf("nobody", "createClusterIntent/cl-2"), Key: key, RequestHash: hashOf(body),
			CreatedAt: store.Micros(time.Now()), CreatedID: "in-x", Response: `{"id":"in-x","clusterId":"cl-2","patches":` + strconv.Quote(refused) + `}`})
	}); err != nil {
		t.Fatal(err)
	}
	if r, ok := create("cl-2", refused).(server.CreateClusterIntent422ApplicationProblemPlusJSONResponse); !ok {
		t.Errorf("the replay of a text refused now: %T %+v", r, r)
	}
}

// changingStore writes another text of the intent at the start of the
// first write transaction: the text changes between the replace's read,
// where it is judged, and its write.
type changingStore struct {
	store.Store
	text string
	done bool
}

func (c *changingStore) Write(ctx context.Context, fn func(store.Queries) error) error {
	return c.Store.Write(ctx, func(q store.Queries) error {
		if !c.done {
			c.done = true
			row, err := q.GetClusterIntent(ctx, "cl-1")
			if err != nil {
				return err
			}
			row.Patches, row.Version, row.Digest = c.text, row.Version+1, intent.Digest(c.text)
			if err := q.PutClusterIntent(ctx, row); err != nil {
				return err
			}
		}
		return fn(q)
	})
}

// TestAReplaceOfATextNotJudgedDropsItsReports: a replace whose stored text
// changed after it was judged (If-Match "*" races another save) cannot
// tell whether the reports against it stand, and deletes them.
func TestAReplaceOfATextNotJudgedDropsItsReports(t *testing.T) {
	ctx := context.Background()
	db, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "minosd.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	now := time.Date(2026, 11, 26, 12, 0, 0, 0, time.UTC)
	first := unique(t)
	if err := db.Write(ctx, func(q store.Queries) error {
		if err := q.InsertCluster(ctx, store.Cluster{ID: "cl-1", Name: "cl-1", Etag: "e", CreatedAt: store.Micros(now), AttachmentState: string(server.AttachmentStatePending)}); err != nil {
			return err
		}
		if err := q.UpsertMachine(ctx, store.Machine{ID: "mc-1", ClusterID: "cl-1", Doc: `{"id":"mc-1","clusterId":"cl-1","hostname":"n1"}`}); err != nil {
			return err
		}
		if err := q.PutClusterIntent(ctx, store.ClusterIntent{ClusterID: "cl-1", ID: "in-1", Form: core.FormSettings, Contract: "1.14", Patches: first, Version: 1, Digest: intent.Digest(first),
			SavedByKind: string(server.ActorKindAnonymous), SavedAt: store.Micros(now), CreatedAt: store.Micros(now), Etag: "e-1"}); err != nil {
			return err
		}
		return q.PutIntentReport(ctx, store.IntentReport{MachineID: "mc-1", ClusterID: "cl-1", IntentVersion: 1, IntentDigest: intent.Digest(first),
			TalosVersion: "v1.14.5", ReportedAt: store.Micros(now), Paths: `[]`})
	}); err != nil {
		t.Fatal(err)
	}
	st := &changingStore{Store: db, text: unique(t)}
	s, err := New(Options{Store: st, Events: events.NewLog(100), Auth: noRevalidate{}, Log: slog.New(slog.DiscardHandler), AgentStale: time.Minute, AgentSilence: 2 * time.Minute, GroupsMaxAge: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	resp, err := s.ReplaceClusterIntent(ctx, server.ReplaceClusterIntentRequestObject{ClusterId: "cl-1", Params: server.ReplaceClusterIntentParams{IfMatch: "*"}, Body: &server.ClusterIntentReplace{Patches: ptr(unique(t))}})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := resp.(server.ReplaceClusterIntent200JSONResponse); !ok || !st.done {
		t.Fatalf("the replace: %T, the text changed between: %v", resp, st.done)
	}
	if err := db.Read(ctx, func(q store.Queries) error {
		if _, err := q.GetIntentReport(ctx, "mc-1"); !errors.Is(err, store.ErrNotFound) {
			t.Errorf("a report against a text the replace did not judge is kept: %v", err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
