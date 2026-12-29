package hub

import (
	"context"
	"io"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/audit"
	"github.com/minosfleet/minosd/internal/store"
	"github.com/minosfleet/minosd/internal/store/sqlite"
)

type countedEvents struct{ n int }

func (c *countedEvents) Publish(server.ResourceKind, string, server.ResourceAction, string) { c.n++ }

// A binding revoked because two processes renewed one agent's identity is
// in the owner's audit log, written with the revocation, and announced only
// once that write is committed. The entry names the cluster and the binding.
func TestACopiedAgentIsInTheAuditLog(t *testing.T) {
	ctx := context.Background()
	st, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "minosd.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	ev := &countedEvents{}
	record := agentRevoked(audit.NewRecorder(st, ev, slog.New(slog.NewTextHandler(io.Discard, nil))))
	const binding = "0123456789abcdef0123456789abcdef"
	var announce func()
	if err := st.Write(ctx, func(q store.Queries) error {
		var err error
		announce, err = record(ctx, q, "cl-1", binding, time.Now())
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if ev.n != 0 {
		t.Error("the entry was announced before its write was committed")
	}
	announce()
	if ev.n != 1 {
		t.Errorf("the entry was announced %d times", ev.n)
	}
	var got []store.AuditEvent
	if err := st.Read(ctx, func(q store.Queries) error {
		var err error
		got, err = q.ListAuditEvents(ctx, store.AuditFromStart(false, 10))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 {
		t.Fatalf("%d entries", len(got))
	}
	e := got[0]
	if e.ActorKind != "system" || e.Action != "revokeCopiedAgent" || e.ResourceType.String != "clusters" || e.ResourceID.String != "cl-1" ||
		e.Outcome != "success" || !strings.Contains(e.Reason.String, binding) || !strings.Contains(e.Reason.String, "revoked") {
		t.Errorf("the entry: %+v", e)
	}
}

// A call refused under a key the agent replaced is in the owner's audit
// log as refused, with the binding and the date of the certificate.
func TestACallUnderAReplacedKeyIsInTheAuditLog(t *testing.T) {
	ctx := context.Background()
	st, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "minosd.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	ev := &countedEvents{}
	record := oldKeyUsed(audit.NewRecorder(st, ev, slog.New(slog.NewTextHandler(io.Discard, nil))))
	const binding = "0123456789abcdef0123456789abcdef"
	notBefore := time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)
	var announce func()
	if err := st.Write(ctx, func(q store.Queries) error {
		var err error
		announce, err = record(ctx, q, "cl-1", binding, notBefore, time.Now())
		return err
	}); err != nil {
		t.Fatal(err)
	}
	announce()
	var got []store.AuditEvent
	if err := st.Read(ctx, func(q store.Queries) error {
		var err error
		got, err = q.ListAuditEvents(ctx, store.AuditFromStart(false, 10))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || ev.n != 1 {
		t.Fatalf("%d entries, %d announced", len(got), ev.n)
	}
	e := got[0]
	if e.ActorKind != "system" || e.Action != "refuseReplacedAgentKey" || e.ResourceID.String != "cl-1" || e.Outcome != "denied" ||
		!strings.Contains(e.Reason.String, binding) || !strings.Contains(e.Reason.String, "2026-12-28T10:00:00Z") || !strings.Contains(e.Reason.String, "minosctl") {
		t.Errorf("the entry: %+v", e)
	}
}
