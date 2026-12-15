package apiserver

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"testing"

	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/link/linkv1alpha1"
	"github.com/minosfleet/minosd/internal/store"
)

// A read is judged before the write, and judged again in the write when
// the machines changed between the two steps: here one of the machines the
// read names leaves the cluster, and the write refuses the read instead of
// keeping what the first step made of it.
func TestAnImportReadIsJudgedAgainWhenTheMachinesChanged(t *testing.T) {
	h := newChosenHub(t, true, "10.5.0.2", "10.5.0.3")
	epoch := h.agentSays(true)
	both, err := json.Marshal(h.ids)
	if err != nil {
		t.Fatal(err)
	}
	h.write(func(q store.Queries) error {
		return q.InsertConfigImport(h.ctx, store.ConfigImport{ID: "ci-1", ClusterID: "cl-1", State: string(server.ConfigImportStateReading), Machines: "[]",
			RequestedByKind: "anonymous", CreatedAt: store.Micros(h.clock), SentEpoch: epoch, MachineIds: sql.NullString{String: string(both), Valid: true}})
	})
	text := "version: v1alpha1\nmachine:\n  token: !kept\n"
	reads := []*linkv1alpha1.ConfigImportMachine{{Machine: "10.5.0.2", Role: "controlplane", Text: text}, {Machine: "10.5.0.3", Role: "worker", Text: text}}
	link := &ImportLink{}
	var keep func(ctxQ store.Queries) error
	if err := h.db.Read(h.ctx, func(q store.Queries) error {
		w, err := link.Result(h.ctx, q, "cl-1", epoch, "ci-1", reads, false, h.clock)
		if err != nil {
			return err
		}
		keep = func(q store.Queries) error {
			known, _, err := w(h.ctx, q)
			if err == nil && !known {
				t.Error("the import was not known")
			}
			return err
		}
		return nil
	}); err != nil {
		t.Fatalf("the judging step: %v", err)
	}
	// Between the steps the second machine leaves the cluster, so the
	// import no longer asks for it.
	h.write(func(q store.Queries) error {
		_, err := q.DeleteMachine(h.ctx, h.ids[1])
		return err
	})
	err = h.db.Write(h.ctx, keep)
	if !errors.Is(err, ErrImportRead) {
		t.Fatalf("the write after a machine left: %v, want ErrImportRead", err)
	}
	if err := h.db.Read(h.ctx, func(q store.Queries) error {
		r, err := q.GetConfigImport(h.ctx, "cl-1", "ci-1")
		if err == nil && r.State != string(server.ConfigImportStateReading) {
			t.Errorf("the import is %s, want still reading", r.State)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

// A read judged before the write is not judged again in it when nothing
// changed between the two steps: the parse stays out of the store's one
// writer. Seen through the warning each judging of a refused text logs.
func TestAnImportReadIsJudgedOnceWhenNothingChanged(t *testing.T) {
	h := newChosenHub(t, true, "10.5.0.2", "10.5.0.3")
	epoch := h.agentSays(true)
	h.write(func(q store.Queries) error {
		return q.InsertConfigImport(h.ctx, store.ConfigImport{ID: "ci-1", ClusterID: "cl-1", State: string(server.ConfigImportStateReading), Machines: "[]",
			RequestedByKind: "anonymous", CreatedAt: store.Micros(h.clock), SentEpoch: epoch})
	})
	key := "version: v1alpha1\nmachine:\n  type: !kept\n  files:\n    - path: /k\n      op: create\n      content: |\n        -----BEGIN EC PRIVATE KEY-----\n        MHcCAQEEIOg=\n        -----END EC PRIVATE KEY-----\n"
	reads := []*linkv1alpha1.ConfigImportMachine{{Machine: "10.5.0.2", Role: "controlplane", Text: key}, {Machine: "10.5.0.3", Role: "worker", Text: "version: v1alpha1\nmachine:\n  token: !kept\n"}}
	var logged bytes.Buffer
	link := &ImportLink{Log: slog.New(slog.NewTextHandler(&logged, nil))}
	var write func(ctx context.Context, q store.Queries) (bool, func(), error)
	if err := h.db.Read(h.ctx, func(q store.Queries) error {
		var err error
		write, err = link.Result(h.ctx, q, "cl-1", epoch, "ci-1", reads, false, h.clock)
		return err
	}); err != nil {
		t.Fatalf("the judging step: %v", err)
	}
	if err := h.db.Write(h.ctx, func(q store.Queries) error {
		known, _, err := write(h.ctx, q)
		if err == nil && !known {
			t.Error("the import was not known")
		}
		return err
	}); err != nil {
		t.Fatalf("the write: %v", err)
	}
	if n := strings.Count(logged.String(), "reason=privateKey"); n != 1 {
		t.Errorf("the read was judged %d times, want once:\n%s", n, logged.String())
	}
}
