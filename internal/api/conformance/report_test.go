package conformance_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	_ "github.com/jackc/pgx/v5/stdlib" // the "pgx" driver of database/sql

	"github.com/minosfleet/minosd/internal/api/client"
	"github.com/minosfleet/minosd/internal/api/memory"
	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/hub/apiserver"
	"github.com/minosfleet/minosd/internal/store"
)

// These tests are about the hub's side of an agent's report. Whether a value
// leaves a cluster in clear is the agent's decision; the hub does not take
// its word for it. A report is what an untrusted party sent.

// planted is a value no report may get into the store. It has the form of a
// private key in a machine configuration.
const planted = "-----BEGIN ED25519 PRIVATE KEY-----\nMC4CAQAwBQYDK2VwBCIEIPLANTEDplantedPLANTEDplantedPLANTEDplanted00\n-----END ED25519 PRIVATE KEY-----\n"

// rawValue builds an observed value from JSON, as a sender that does not use
// the hub's types would.
func rawValue(t *testing.T, doc string) *server.ObservedValue {
	t.Helper()
	var v server.ObservedValue
	if err := json.Unmarshal([]byte(doc), &v); err != nil {
		t.Fatal(err)
	}
	return &v
}

// storeHolds reports whether the store holds a text: on SQLite in its files,
// on PostgreSQL in any row of any table of its database.
func storeHolds(t *testing.T, h *harness, text string) bool {
	t.Helper()
	if h.hub.path == "" {
		if h.hub.dsn == "" {
			t.Fatal("the hub of the test has neither a store file nor a database")
		}
		return databaseHolds(t, h.hub.dsn, text)
	}
	for _, suffix := range []string{"", "-wal"} {
		b, err := os.ReadFile(h.hub.path + suffix)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
		if bytes.Contains(b, []byte(text)) {
			return true
		}
	}
	return false
}

// databaseHolds reports whether a row of any table of the PostgreSQL
// database holds a text, read as the row's text: a byte column shows as
// hexadecimal there, so the text is also looked for in that form. It reads
// what the database returns, not its files: a row deleted and not yet
// vacuumed is not seen, where the scan of SQLite's files would see it.
func databaseHolds(t *testing.T, dsn, text string) bool {
	t.Helper()
	ctx := context.Background()
	db, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	rows, err := db.QueryContext(ctx, `SELECT schemaname, tablename FROM pg_tables
		WHERE schemaname NOT IN ('pg_catalog', 'information_schema') ORDER BY 1, 2`)
	if err != nil {
		t.Fatal(err)
	}
	var tables []pgx.Identifier
	for rows.Next() {
		var schema, name string
		if err := rows.Scan(&schema, &name); err != nil {
			t.Fatal(err)
		}
		tables = append(tables, pgx.Identifier{schema, name})
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	rows.Close()
	if len(tables) == 0 {
		t.Fatal("the database of the store has no table: a scan of it would find nothing")
	}
	forms := []string{text, hex.EncodeToString([]byte(text))}
	for _, table := range tables {
		rows, err := db.QueryContext(ctx, "SELECT t::text FROM "+table.Sanitize()+" t")
		if err != nil {
			t.Fatal(err)
		}
		for rows.Next() {
			var row string
			if err := rows.Scan(&row); err != nil {
				rows.Close()
				t.Fatal(err)
			}
			for _, form := range forms {
				if strings.Contains(row, form) {
					rows.Close()
					return true
				}
			}
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		rows.Close()
	}
	return false
}

func TestReportWithKeyMaterialIsRefused(t *testing.T) {
	ctx := context.Background()
	h := newHarnessOf(t, stored)
	cl := attach(t, h, "report-keys")
	booted := time.Date(2026, 11, 21, 0, 0, 0, 0, time.UTC)
	good := func() memory.Observation { return observation(cl.Id, booted) }
	if err := h.srv.Observe(cl.Id, good()); err != nil {
		t.Fatalf("a report as an agent sends it is refused: %v", err)
	}
	cp1 := memory.MachineID(cl.Id, "uuid-cp-1")
	const marker = "PLANTEDplanted"
	encoded := base64.StdEncoding.EncodeToString([]byte(planted))
	const quiet = "s3cr3t-of-the-owner-PLANTEDplanted"

	cases := map[string]func(o *memory.Observation){
		"a private key in clear at the path of a key": func(o *memory.Observation) {
			o.Changes = append(o.Changes, server.Change{MachineId: &cp1, ObservedAt: booted, Path: "machine.ca.key", Kind: server.Modified, After: clearValue(planted)})
		},
		"a private key in clear at a path that names no secret": func(o *memory.Observation) {
			o.Changes = append(o.Changes, server.Change{MachineId: &cp1, ObservedAt: booted, Path: "machine.install.image", Kind: server.Modified, After: clearValue(planted)})
		},
		"a private key as the base64 text Talos keeps": func(o *memory.Observation) {
			o.Changes = append(o.Changes, server.Change{MachineId: &cp1, ObservedAt: booted, Path: "machine.install.image", Kind: server.Modified, Before: clearValue(encoded)})
		},
		"any clear value at the path of a token": func(o *memory.Observation) {
			o.Changes = append(o.Changes, server.Change{MachineId: &cp1, ObservedAt: booted, Path: "cluster.token", Kind: server.Added, After: clearValue(quiet)})
		},
		"any clear value at the path of a registry password": func(o *memory.Observation) {
			o.Changes = append(o.Changes, server.Change{MachineId: &cp1, ObservedAt: booted, Path: "machine.registries.config.registry.example.auth.password", Kind: server.Added, After: clearValue(quiet)})
		},
		"a private key in the message of a health condition": func(o *memory.Observation) {
			o.Health.Conditions[0].Message = ptr("could not load " + planted)
		},
		"a private key as a hostname": func(o *memory.Observation) {
			o.Machines[0].Machine.Hostname = planted
		},
		"a digest that carries the value beside it": func(o *memory.Observation) {
			o.Changes = append(o.Changes, server.Change{MachineId: &cp1, ObservedAt: booted, Path: "machine.files[0].content", Kind: server.Modified,
				After: rawValue(t, `{"kind":"digest","digest":{"algorithm":"hmac-sha256","hex":"`+strings.Repeat("ab", 32)+`"},"original":"`+quiet+`"}`)})
		},
		"a clear value that carries more beside it": func(o *memory.Observation) {
			o.Changes = append(o.Changes, server.Change{MachineId: &cp1, ObservedAt: booted, Path: "machine.install.image", Kind: server.Modified,
				After: rawValue(t, `{"kind":"clear","text":"ghcr.io/siderolabs/installer:v1.14.5","note":"`+quiet+`"}`)})
		},
		"a value of a kind the contract does not have": func(o *memory.Observation) {
			o.Changes = append(o.Changes, server.Change{MachineId: &cp1, ObservedAt: booted, Path: "machine.install.image", Kind: server.Modified,
				After: rawValue(t, `{"kind":"plain","text":"`+quiet+`"}`)})
		},
		"a digest that is not one": func(o *memory.Observation) {
			o.Changes = append(o.Changes, server.Change{MachineId: &cp1, ObservedAt: booted, Path: "machine.files[0].content", Kind: server.Modified,
				After: rawValue(t, `{"kind":"digest","digest":{"algorithm":"hmac-sha256","hex":"`+quiet+`"}}`)})
		},
	}
	for name, plant := range cases {
		o := good()
		// The refused report would also have removed a machine, had it
		// been taken.
		o.Machines = o.Machines[:2]
		plant(&o)
		err := h.srv.Observe(cl.Id, o)
		if !errors.Is(err, apiserver.ErrReportRefused) {
			t.Errorf("%s: the report is taken (%v)", name, err)
			continue
		}
		if strings.Contains(err.Error(), marker) {
			t.Errorf("%s: the refusal repeats the value: %v", name, err)
		}
	}

	// A digest at the path of a secret is how a secret is meant to arrive.
	o := good()
	o.Changes = append(o.Changes, server.Change{MachineId: &cp1, ObservedAt: booted.Add(time.Hour), Path: "machine.ca.key", Kind: server.Modified, Before: digestValue(0x11), After: digestValue(0x22)})
	if err := h.srv.Observe(cl.Id, o); err != nil {
		t.Errorf("a digest at the path of a key is refused: %v", err)
	}

	// Nothing of the refused reports is in the store or in a read.
	if storeHolds(t, h, marker) {
		t.Error("the files of the store hold a planted value")
	}
	for _, path := range []string{"/changes?pageSize=200", "/machines", "/clusters/" + cl.Id + "/health", "/clusters/" + cl.Id + "/machines"} {
		got, body := status(t, h, h.hub.session(t, h.userID), http.MethodGet, "/api/v1alpha1"+path, "")
		if got != http.StatusOK || strings.Contains(body, marker) {
			t.Errorf("GET %s: %d, holds a planted value: %v", path, got, strings.Contains(body, marker))
		}
	}
	machines, err := h.c.ListClusterMachinesWithResponse(ctx, cl.Id, nil)
	if err != nil || machines.JSON200 == nil || len(machines.JSON200.Items) != 3 {
		t.Errorf("a refused report changed the machines of the cluster")
	}
	// The check that scans the store sees a value that is there.
	if !storeHolds(t, h, "ghcr.io/siderolabs/installer:v1.14.5") {
		t.Error("the scan of the store does not find a value that was stored")
	}
}

func TestReportIsBounded(t *testing.T) {
	h := newHarnessOf(t, stored)
	cl := attach(t, h, "report-bounds")
	booted := time.Date(2026, 11, 21, 0, 0, 0, 0, time.UTC)
	cp1 := memory.MachineID(cl.Id, "uuid-cp-1")
	change := func(i int, text string) server.Change {
		return server.Change{MachineId: &cp1, ObservedAt: booted.Add(time.Duration(i) * time.Second), Path: "machine.install.image", Kind: server.Modified, After: clearValue(text)}
	}
	for name, grow := range map[string]func(o *memory.Observation){
		"20000 changes of 1 kB": func(o *memory.Observation) {
			for i := range 20000 {
				o.Changes = append(o.Changes, change(i, strings.Repeat("x", 1000)))
			}
		},
		"more changes than one report may carry": func(o *memory.Observation) {
			for i := range apiserver.MaxReportChanges + 1 {
				o.Changes = append(o.Changes, change(i, "v"))
			}
		},
		"a clear value of 1 kB": func(o *memory.Observation) {
			o.Changes = append(o.Changes, change(0, strings.Repeat("x", 1000)))
		},
		"a path of 1 kB": func(o *memory.Observation) {
			c := change(0, "v")
			c.Path = "machine." + strings.Repeat("p", 1000)
			o.Changes = append(o.Changes, c)
		},
		"a hostname of 2 kB": func(o *memory.Observation) {
			o.Machines[0].Machine.Hostname = strings.Repeat("h", 2000)
		},
		"more machines than one report may carry": func(o *memory.Observation) {
			m := o.Machines[0]
			for i := range apiserver.MaxReportMachines + 1 {
				m.UID = fmt.Sprintf("uuid-many-%d", i)
				o.Machines = append(o.Machines, m)
			}
		},
	} {
		o := observation(cl.Id, booted)
		grow(&o)
		if err := h.srv.Observe(cl.Id, o); !errors.Is(err, apiserver.ErrReportRefused) {
			t.Errorf("%s: the report is taken (%v)", name, err)
		}
	}
	list, err := h.c.ListChangesWithResponse(context.Background(), &client.ListChangesParams{ClusterId: &[]string{cl.Id}})
	if err != nil || list.JSON200 == nil || len(list.JSON200.Items) != 0 {
		t.Errorf("refused reports left changes")
	}

	// A full report of the largest size is taken.
	o := observation(cl.Id, booted)
	o.Changes = nil
	for i := range apiserver.MaxReportChanges {
		o.Changes = append(o.Changes, change(i, "ghcr.io/siderolabs/installer:v1.14.5"))
	}
	if err := h.srv.Observe(cl.Id, o); err != nil {
		t.Errorf("a report with as many changes as one may carry is refused: %v", err)
	}
}

// TestChangesOfAClusterAreBounded: the changes a cluster reported are kept
// up to a number; beyond it the oldest go, and only that cluster's.
func TestChangesOfAClusterAreBounded(t *testing.T) {
	ctx := context.Background()
	h := newHarnessOf(t, stored)
	cl, other := attach(t, h, "changes-kept"), attach(t, h, "changes-other")
	booted := time.Date(2026, 11, 21, 0, 0, 0, 0, time.UTC)
	if err := h.srv.Observe(other.Id, observation(other.Id, booted)); err != nil {
		t.Fatal(err)
	}
	cp1 := memory.MachineID(cl.Id, "uuid-cp-1")
	reports := apiserver.MaxChangesKept/apiserver.MaxReportChanges + 1
	n := 0
	for range reports {
		o := observation(cl.Id, booted)
		o.Changes = nil
		for range apiserver.MaxReportChanges {
			o.Changes = append(o.Changes, server.Change{MachineId: &cp1, ObservedAt: booted.Add(time.Duration(n) * time.Second), Path: "machine.install.image", Kind: server.Modified,
				After: clearValue(fmt.Sprintf("ghcr.io/siderolabs/installer:n%06d", n))})
			n++
		}
		if err := h.srv.Observe(cl.Id, o); err != nil {
			t.Fatal(err)
		}
	}
	// Counted in the store: a list of the API reads every change for each
	// of its pages.
	count := func(clusterID string) (total int, oldest string) {
		var first *store.Change
		if err := h.hub.store.Read(ctx, func(q store.Queries) error {
			rows, err := q.ListChanges(ctx)
			for _, row := range rows {
				if row.ClusterID != clusterID {
					continue
				}
				total++
				if first == nil || row.ObservedAt < first.ObservedAt {
					first = &row
				}
			}
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if first != nil {
			var c server.Change
			if err := json.Unmarshal([]byte(first.Doc), &c); err != nil {
				t.Fatal(err)
			}
			after, _ := c.After.AsClearValue()
			oldest = after.Text
		}
		return total, oldest
	}
	total, oldest := count(cl.Id)
	if want := fmt.Sprintf("ghcr.io/siderolabs/installer:n%06d", n-apiserver.MaxChangesKept); total != apiserver.MaxChangesKept || oldest != want {
		t.Errorf("after %d changes the hub keeps %d, the oldest %s; want %d and %s", n, total, oldest, apiserver.MaxChangesKept, want)
	}
	if total, _ := count(other.Id); total != 3 {
		t.Errorf("the other cluster has %d changes, want its 3", total)
	}
}
