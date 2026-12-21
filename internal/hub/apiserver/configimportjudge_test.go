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
	"time"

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

// The link holds machines of a read only for an import the cluster has
// reading in the session: not for an id it does not have, another
// cluster's, one given to another session, one not offered yet, one
// already read, or one that ran past its time.
func TestAnImportIsReadingOnlyInItsClusterAndSession(t *testing.T) {
	h := newChosenHub(t, true, "10.5.0.2")
	epoch := h.agentSays(true)
	row := func(id, cluster, state string, sent int64) store.ConfigImport {
		return store.ConfigImport{ID: id, ClusterID: cluster, State: state, Machines: "[]",
			RequestedByKind: "anonymous", CreatedAt: store.Micros(h.clock), SentEpoch: sent}
	}
	reading := string(server.ConfigImportStateReading)
	h.write(func(q store.Queries) error {
		if err := q.InsertCluster(h.ctx, store.Cluster{ID: "cl-2", Name: "two", Etag: "e", CreatedAt: store.Micros(h.clock), AttachmentState: "connected"}); err != nil {
			return err
		}
		for _, r := range []store.ConfigImport{
			row("ci-000000000000000000000001", "cl-1", reading, epoch),
			row("ci-000000000000000000000002", "cl-2", reading, epoch),
			row("ci-000000000000000000000003", "cl-1", reading, epoch+1),
			row("ci-000000000000000000000004", "cl-1", string(server.ConfigImportStatePending), 0),
			row("ci-000000000000000000000005", "cl-1", string(server.ConfigImportStateReady), epoch),
		} {
			if err := q.InsertConfigImport(h.ctx, r); err != nil {
				return err
			}
		}
		return nil
	})
	link := &ImportLink{}
	for name, c := range map[string]struct {
		id   string
		at   time.Time
		want bool
	}{
		"reading in the session":     {"ci-000000000000000000000001", h.clock, true},
		"no such import":             {"ci-00000000000000000000000f", h.clock, false},
		"another cluster's":          {"ci-000000000000000000000002", h.clock, false},
		"given to another session":   {"ci-000000000000000000000003", h.clock, false},
		"not offered yet":            {"ci-000000000000000000000004", h.clock, false},
		"already read":               {"ci-000000000000000000000005", h.clock, false},
		"past the time of an import": {"ci-000000000000000000000001", h.clock.Add(ConfigImportLost), false},
	} {
		if err := h.db.Read(h.ctx, func(q store.Queries) error {
			got, err := link.Reading(h.ctx, q, "cl-1", epoch, c.id, c.at)
			if err == nil && got != c.want {
				t.Errorf("%s: reading %v, want %v", name, got, c.want)
			}
			return err
		}); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
	}
}

// A machine's rendering rides through the judging into the import kept:
// the rendering and its version, or the agent's reason for none.
func TestAnImportKeepsTheRenderingsItsReadCarries(t *testing.T) {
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
	rendered := "version: v1alpha1\nmachine:\n  token: !kept\n  sysctls:\n    a: \"1\"\n"
	reads := []*linkv1alpha1.ConfigImportMachine{
		{Machine: "10.5.0.2", Role: "controlplane", Text: text, Rendered: rendered, RenderedVersion: 3},
		{Machine: "10.5.0.3", Role: "worker", Text: text, RenderedReason: "noCluster"},
	}
	link := &ImportLink{}
	if err := h.db.Write(h.ctx, func(q store.Queries) error {
		w, err := link.Result(h.ctx, q, "cl-1", epoch, "ci-1", reads, false, h.clock)
		if err != nil {
			return err
		}
		_, _, err = w(h.ctx, q)
		return err
	}); err != nil {
		t.Fatalf("the read: %v", err)
	}
	if err := h.db.Read(h.ctx, func(q store.Queries) error {
		r, err := q.GetConfigImport(h.ctx, "cl-1", "ci-1")
		if err != nil {
			return err
		}
		if r.State != string(server.ConfigImportStateReady) || !r.Reading.Valid {
			t.Fatalf("the import is %s", r.State)
		}
		for _, want := range []string{`"renderedVersion":3`, `sysctls`, `"renderedReason":"noCluster"`} {
			if !strings.Contains(r.Reading.String, want) {
				t.Errorf("the reading kept lacks %s: %s", want, r.Reading.String)
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// An import that asked for a contract keeps through the judging only the
// settings of that contract: a machine read against another is kept
// without its settings, as unknownContract.
func TestAnImportKeepsOnlySettingsOfTheContractItAskedFor(t *testing.T) {
	h := newChosenHub(t, true, "10.5.0.2", "10.5.0.3")
	epoch := h.agentSays(true)
	both, err := json.Marshal(h.ids)
	if err != nil {
		t.Fatal(err)
	}
	h.write(func(q store.Queries) error {
		return q.InsertConfigImport(h.ctx, store.ConfigImport{ID: "ci-1", ClusterID: "cl-1", State: string(server.ConfigImportStateReading), Machines: "[]",
			RequestedByKind: "anonymous", CreatedAt: store.Micros(h.clock), SentEpoch: epoch, MachineIds: sql.NullString{String: string(both), Valid: true}, Contract: "1.13"})
	})
	text := "version: v1alpha1\nmachine:\n  token: !kept\n"
	reads := []*linkv1alpha1.ConfigImportMachine{
		{Machine: "10.5.0.2", Role: "controlplane", Text: text, Settings: "machine:\n  sysctls:\n    asked: \"1\"\n", Contract: "1.13"},
		{Machine: "10.5.0.3", Role: "worker", Text: text, Settings: "machine:\n  sysctls:\n    other: \"1\"\n", Contract: "1.14"},
	}
	link := &ImportLink{}
	if err := h.db.Write(h.ctx, func(q store.Queries) error {
		w, err := link.Result(h.ctx, q, "cl-1", epoch, "ci-1", reads, false, h.clock)
		if err != nil {
			return err
		}
		_, _, err = w(h.ctx, q)
		return err
	}); err != nil {
		t.Fatalf("the read: %v", err)
	}
	if err := h.db.Read(h.ctx, func(q store.Queries) error {
		r, err := q.GetConfigImport(h.ctx, "cl-1", "ci-1")
		if err != nil {
			return err
		}
		if r.State != string(server.ConfigImportStateReady) || !r.Reading.Valid {
			t.Fatalf("the import is %s", r.State)
		}
		if !strings.Contains(r.Reading.String, "asked") || strings.Contains(r.Reading.String, "other") || !strings.Contains(r.Reading.String, `"settingsReason":"unknownContract"`) {
			t.Errorf("the reading kept: %s", r.Reading.String)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// An import's contract goes to the agent only when the hub knows it: a
// row whose contract the hub makes no defaults for (written by hand) is
// offered without one, so that the agent's poll does not refuse it.
func TestAnImportOffersOnlyAContractTheHubKnows(t *testing.T) {
	for _, c := range []struct{ stored, offered string }{{"1.13", "1.13"}, {"9.99", ""}, {"", ""}} {
		h := newChosenHub(t, true, "10.5.0.2")
		epoch := h.agentSays(true)
		h.write(func(q store.Queries) error {
			if _, err := q.SetClusterAgentConfigImport(h.ctx, "cl-1", epoch, store.ConfigImportAllowed); err != nil {
				return err
			}
			return q.InsertConfigImport(h.ctx, store.ConfigImport{ID: "ci-1", ClusterID: "cl-1", State: string(server.ConfigImportStatePending), Machines: "[]",
				RequestedByKind: "anonymous", CreatedAt: store.Micros(h.clock), Contract: c.stored})
		})
		link := &ImportLink{}
		var o *linkv1alpha1.ConfigImportOffer
		if err := h.db.Write(h.ctx, func(q store.Queries) error {
			var err error
			o, _, err = link.Offer(h.ctx, q, "cl-1", epoch, h.clock)
			return err
		}); err != nil || o == nil {
			t.Fatalf("%q: the offer %v, %v", c.stored, o, err)
		}
		if o.GetContract() != c.offered {
			t.Errorf("stored %q: offered %q, want %q", c.stored, o.GetContract(), c.offered)
		}
	}
}
