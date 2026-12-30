package sqlite

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/minosfleet/minosd/internal/store"
	"github.com/minosfleet/minosd/internal/store/storetest"
)

func openTemp(t *testing.T) *Store {
	t.Helper()
	s, err := Open(context.Background(), filepath.Join(t.TempDir(), "minosd.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

// TestStore runs the suite every dialect must pass.
func TestStore(t *testing.T) {
	storetest.Run(t, storetest.Dialect{
		Open: func(t *testing.T) store.Store { return openTemp(t) },
		Exec: func(ctx context.Context, s store.Store, statement string) error {
			_, err := s.(*Store).write.ExecContext(ctx, statement)
			return err
		},
		One: func(ctx context.Context, s store.Store, query string) (string, error) {
			var v string
			err := s.(*Store).write.QueryRowContext(ctx, query).Scan(&v)
			return v, err
		},
	})
}

// TestEveryTableOfTheMigrationsHasAClass opens a store with the real
// migrations, which Open refuses when a table has no class.
func TestEveryTableOfTheMigrationsHasAClass(t *testing.T) {
	s := openTemp(t)
	classes, err := s.TableClasses(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	tables, err := s.Tables(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(classes) != len(tables) || len(tables) < 10 {
		t.Errorf("%d tables, %d classes", len(tables), len(classes))
	}
	// The first release delivers no configuration, so it keeps no copy of
	// any: a table of that class would be a surprise worth a look.
	for _, c := range classes {
		if c.Class == store.ClassDeliveryCopy {
			t.Errorf("table %s is a delivery copy; the first release has none", c.Name)
		}
	}
}

// TestOpenRefusesATableWithoutAClass adds a migration that creates a table
// and does not mark it: the store must not open.
func TestOpenRefusesATableWithoutAClass(t *testing.T) {
	first, err := migrations.ReadFile("migrations/00001_init.sql")
	if err != nil {
		t.Fatal(err)
	}
	fsys := fstest.MapFS{
		"migrations/00001_init.sql":     {Data: first},
		"migrations/00002_unmarked.sql": {Data: []byte("-- +goose Up\nCREATE TABLE cluster_secrets (id TEXT PRIMARY KEY, bundle TEXT NOT NULL);\n")},
	}
	s, err := open(context.Background(), filepath.Join(t.TempDir(), "minosd.db"), fsys)
	if err == nil {
		_ = s.Close()
		t.Fatal("a store with a table that has no class was opened")
	}
	if !strings.Contains(err.Error(), `table "cluster_secrets" has no class`) {
		t.Errorf("the refusal does not name the table: %v", err)
	}
}

// TestConnectionSettings reads back what every connection is opened with.
func TestConnectionSettings(t *testing.T) {
	s := openTemp(t)
	ctx := context.Background()
	pragma := func(pool string, name string) string {
		t.Helper()
		db := s.write
		if pool == "read" {
			db = s.read
		}
		var v string
		if err := db.QueryRowContext(ctx, "PRAGMA "+name).Scan(&v); err != nil {
			t.Fatalf("PRAGMA %s on the %s connection: %v", name, pool, err)
		}
		return v
	}
	for _, c := range []struct{ pool, name, want string }{
		{"write", "journal_mode", "wal"},
		// FULL: the write-ahead log is synced at every commit. With NORMAL
		// a commit that was acknowledged can be gone after a power loss.
		{"write", "synchronous", "2"},
		{"write", "fullfsync", "1"},
		{"write", "foreign_keys", "1"},
		{"write", "busy_timeout", "5000"},
		{"write", "query_only", "0"},
		{"write", "secure_delete", "1"},
		{"read", "journal_mode", "wal"},
		{"read", "synchronous", "2"},
		{"read", "fullfsync", "1"},
		{"read", "foreign_keys", "1"},
		{"read", "busy_timeout", "5000"},
		{"read", "query_only", "1"},
	} {
		if got := pragma(c.pool, c.name); got != c.want {
			t.Errorf("%s on the %s connection is %s, want %s", c.name, c.pool, got, c.want)
		}
	}
	if n := s.write.Stats().MaxOpenConnections; n != 1 {
		t.Errorf("the writer may open %d connections, want 1", n)
	}
	if n := s.read.Stats().MaxOpenConnections; n != readers {
		t.Errorf("the readers may open %d connections, want %d", n, readers)
	}
	// A write transaction takes the write lock when it begins.
	if !strings.Contains(dsn("/x", false), "_txlock=immediate") {
		t.Errorf("the writer's connection string does not ask for immediate transactions: %s", dsn("/x", false))
	}
}

// TestDroppedValuesLeaveTheFile: the values of a config import that expired
// are gone from the database file and from the write-ahead log next to it,
// and so from any copy of them, and not only from what the store answers.
func TestDroppedValuesLeaveTheFile(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "minosd.db")
	s, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	const text = "the owner's free text"
	imp := store.ConfigImport{ID: "ci-1", ClusterID: "cl-1", State: "pending", Machines: "[]", RequestedByKind: "user", CreatedAt: 1}
	held := func() int {
		t.Helper()
		n := 0
		for _, f := range []string{path, path + "-wal"} {
			b, err := os.ReadFile(f)
			if err != nil {
				t.Fatal(err)
			}
			n += bytes.Count(b, []byte(text))
		}
		return n
	}
	emptyLog := func() {
		t.Helper()
		if err := s.EmptyLog(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Write(ctx, func(q store.Queries) error {
		if err := q.InsertCluster(ctx, store.Cluster{ID: "cl-1", Name: "one", AttachmentState: "connected", Etag: "e"}); err != nil {
			return err
		}
		if err := q.InsertConfigImport(ctx, imp); err != nil {
			return err
		}
		imp.State, imp.ReadAt, imp.ExpiresAt = "ready", sql.NullInt64{Int64: 2, Valid: true}, sql.NullInt64{Int64: 3, Valid: true}
		imp.Reading = sql.NullString{String: strings.Repeat(text+" ", 2000), Valid: true}
		_, err := q.UpdateConfigImport(ctx, imp)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	emptyLog()
	if held() == 0 {
		t.Fatal("the values are not found in the file while they are kept: the test sees nothing")
	}
	if err := s.Write(ctx, func(q store.Queries) error {
		n, err := q.ExpireConfigImports(ctx, 4)
		if err == nil && n != 1 {
			t.Errorf("%d imports expired, want 1", n)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	// A read that began before keeps the log it needs, and the call does
	// not wait for its end; the next one empties the log.
	if err := s.Read(ctx, func(q store.Queries) error {
		if _, err := q.ListClusters(ctx); err != nil {
			return err
		}
		if err := s.Write(ctx, func(q store.Queries) error {
			return q.InsertCluster(ctx, store.Cluster{ID: "cl-2", Name: "two", AttachmentState: "connected", Etag: "e"})
		}); err != nil {
			return err
		}
		began := time.Now()
		emptyLog()
		if took := time.Since(began); took > busyTimeout/2 {
			t.Errorf("a read in progress held the writer for %s", took)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	emptyLog()
	if n := held(); n != 0 {
		t.Errorf("the store's files still hold the expired values, %d times", n)
	}
	var wait string
	if err := s.write.QueryRowContext(ctx, "PRAGMA busy_timeout").Scan(&wait); err != nil || wait != "5000" {
		t.Errorf("the writer waits %s ms for a lock after the log was emptied (%v), want 5000", wait, err)
	}
}

// TestTheFilesAreForTheHubOnly: the database and its write-ahead log are
// readable by the hub's own user and nobody else, also when the file was
// there before with a wider mode.
func TestTheFilesAreForTheHubOnly(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "minosd.db")
	if err := os.WriteFile(path, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	s, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.Write(ctx, func(q store.Queries) error {
		return q.InsertCluster(ctx, store.Cluster{ID: "cl-1", Name: "one", AttachmentState: "pending"})
	}); err != nil {
		t.Fatal(err)
	}
	seen := 0
	for _, suffix := range []string{"", "-wal", "-shm"} {
		info, err := os.Stat(path + suffix)
		if err != nil {
			continue
		}
		seen++
		if mode := info.Mode().Perm(); mode&0o077 != 0 {
			t.Errorf("%s has mode %o: others can read it", filepath.Base(path+suffix), mode)
		}
	}
	if seen < 2 {
		t.Errorf("only %d of the database's files were found: the test did not see the write-ahead log", seen)
	}
}

// TestOpenNeedsAFile: an in-memory database would give each connection a
// database of its own.
func TestOpenNeedsAFile(t *testing.T) {
	for _, path := range []string{"", ":memory:"} {
		if s, err := Open(context.Background(), path); err == nil {
			_ = s.Close()
			t.Errorf("Open(%q) succeeded", path)
		}
	}
}

// TestReopenKeepsTheData: a second start finds what the first one wrote, and
// applies no migration twice.
func TestReopenKeepsTheData(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "dir with spaces", "minosd.db")
	if _, err := Open(ctx, path); err == nil {
		t.Fatal("Open created a directory that was not there")
	}
	path = filepath.Join(t.TempDir(), "minosd ?#%.db")
	s, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Write(ctx, func(q store.Queries) error {
		return q.InsertCluster(ctx, store.Cluster{ID: "cl-1", Name: "kept", AttachmentState: "pending"})
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.Read(ctx, func(q store.Queries) error {
		c, err := q.GetCluster(ctx, "cl-1")
		if err != nil || c.Name != "kept" {
			t.Errorf("after reopening: %+v, %v", c, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// migrationsBefore holds the migrations whose names sort before name.
func migrationsBefore(t *testing.T, name string) fstest.MapFS {
	t.Helper()
	entries, err := fs.ReadDir(migrations, "migrations")
	if err != nil {
		t.Fatal(err)
	}
	fsys := fstest.MapFS{}
	for _, e := range entries {
		if e.Name() >= name {
			continue
		}
		data, err := migrations.ReadFile("migrations/" + e.Name())
		if err != nil {
			t.Fatal(err)
		}
		fsys["migrations/"+e.Name()] = &fstest.MapFile{Data: data}
	}
	return fsys
}

// TestTheMigrationKeepsTheCurrentIntentAsAVersion: a store made before the
// versions of an intent were kept gets each cluster's current intent as
// its first kept version.
func TestTheMigrationKeepsTheCurrentIntentAsAVersion(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "minosd.db")
	old, err := open(ctx, path, migrationsBefore(t, "00016"))
	if err != nil {
		t.Fatal(err)
	}
	for _, stmt := range []string{
		`INSERT INTO clusters (id, name, attachment_state, labels, etag, created_at) VALUES ('cl-1', 'one', 'pending', '{}', 'e', 1), ('cl-2', 'two', 'pending', '{}', 'e', 1)`,
		`INSERT INTO cluster_intents (cluster_id, id, patches, version, digest, saved_by_kind, saved_by_id, saved_at, created_at, etag)
		 VALUES ('cl-1', 'in-1', 'machine: {}', 7, 'sha256:x', 'user', 'us-1', 70, 10, 'et')`,
	} {
		if _, err := old.write.ExecContext(ctx, stmt); err != nil {
			t.Fatal(err)
		}
	}
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}
	s, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.Read(ctx, func(q store.Queries) error {
		got, err := q.GetIntentVersion(ctx, "cl-1", 7)
		want := store.IntentVersion{ClusterID: "cl-1", Version: 7, Patches: "machine: {}", Digest: "sha256:x", SavedByKind: "user",
			SavedByID: sql.NullString{String: "us-1", Valid: true}, SavedAt: 70, Layers: []store.IntentLayer{}, Form: "patches", Members: "[]", CoversBy: store.CoversImport}
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("the current intent as a version: %+v, %v; want %+v", got, err, want)
		}
		if rows, err := q.ListIntentVersions(ctx, "cl-2"); err != nil || len(rows) != 0 {
			t.Errorf("a cluster without an intent: %v, %v", rows, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// upTo is the store's migrations up to version last.
func upTo(t *testing.T, last int) fstest.MapFS {
	t.Helper()
	out := fstest.MapFS{}
	entries, err := fs.ReadDir(migrations, "migrations")
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		var n int
		if _, err := fmt.Sscanf(e.Name(), "%05d_", &n); err != nil || n > last {
			continue
		}
		b, err := migrations.ReadFile("migrations/" + e.Name())
		if err != nil {
			t.Fatal(err)
		}
		out["migrations/"+e.Name()] = &fstest.MapFile{Data: b}
	}
	if len(out) != last {
		t.Fatalf("%d migrations up to %d", len(out), last)
	}
	return out
}

// TestTheKindMigrationKeepsUpgradeRequests opens a store made before the
// migration that lets upgrade requests be of kind kubernetes, which
// SQLite makes by copying the table.
func TestTheKindMigrationKeepsUpgradeRequests(t *testing.T) {
	path := filepath.Join(t.TempDir(), "minosd.db")
	storetest.KindMigration(t, func(t *testing.T) (store.Store, func(string) error) {
		s, err := open(context.Background(), path, upTo(t, 32))
		if err != nil {
			t.Fatal(err)
		}
		return s, func(stmt string) error {
			_, err := s.write.ExecContext(context.Background(), stmt)
			return err
		}
	}, func(t *testing.T) store.Store {
		s, err := Open(context.Background(), path)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = s.Close() })
		return s
	})
}

// The migration that adds the bell's upgradeHeld makes the notifications
// table again: its rows stay, and the sequence goes on from where the old
// table's stood, also when the newest rows went with their cluster, so that
// no number is given twice (a read mark names one).
func TestTheBellMigrationKeepsTheNotificationsAndTheirSequence(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "minosd.db")
	old, err := open(ctx, path, upTo(t, 37))
	if err != nil {
		t.Fatal(err)
	}
	for _, stmt := range []string{
		`INSERT INTO clusters (id, name, etag, created_at, attachment_state) VALUES ('cl-1', 'one', 'e1', 1, 'connected'), ('cl-2', 'two', 'e2', 1, 'connected')`,
		`INSERT INTO notifications (natural_key, at, cluster_id, kind, outcome, apply_request_id) VALUES
			('a', 1, 'cl-1', 'applyEnded', 'succeeded', 'ar-1'), ('b', 2, 'cl-1', 'goodbye', NULL, NULL),
			('c', 3, 'cl-2', 'disconnected', NULL, NULL), ('d', 4, 'cl-2', 'reconnected', NULL, NULL)`,
		`DELETE FROM clusters WHERE id = 'cl-2'`,
	} {
		if _, err := old.write.ExecContext(ctx, stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}
	s, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	var seq int64
	if err := s.Write(ctx, func(q store.Queries) error {
		rows, err := q.ListNotifications(ctx)
		if err != nil {
			return err
		}
		if len(rows) != 2 || rows[1].Kind != store.NotificationApplyEnded || rows[1].ApplyRequestID.String != "ar-1" || rows[0].Seq != 2 {
			t.Errorf("the rows kept: %+v", rows)
		}
		seq, err = q.InsertNotification(ctx, store.Notification{Key: "e", At: 5, ClusterID: "cl-1", Kind: store.NotificationUpgradeHeld,
			UpgradeRequestID: sql.NullString{String: "up-1", Valid: true}})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if seq != 5 {
		t.Errorf("the first number after the migration is %d, want 5: 3 and 4 were given before", seq)
	}
	if err := s.Write(ctx, func(q store.Queries) error {
		_, err := q.InsertNotification(ctx, store.Notification{Key: "f", At: 6, ClusterID: "cl-1", Kind: store.NotificationUpgradeHeld})
		return err
	}); err == nil {
		t.Error("an upgradeHeld without its request was kept")
	}
	if _, err := s.write.ExecContext(ctx, `UPDATE notifications SET at = 9`); err == nil {
		t.Error("a notification was updated: the trigger did not come back")
	}
}

// TestTheRoleMigrationKeepsTheMatches opens a store made before the
// migration that lets a match be of another role, which SQLite makes by
// copying the table: what the agent said stays, and the new states are
// taken.
func TestTheRoleMigrationKeepsTheMatches(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "minosd.db")
	old, err := open(ctx, path, upTo(t, 54))
	if err != nil {
		t.Fatal(err)
	}
	said := []store.IntentMatch{
		{LayerID: "ly-1", ClusterID: "cl-1", KeysDigest: "sha256:a", State: store.IntentMatchMatched, Machines: `["10.5.0.3"]`, HeardAt: 10},
		{LayerID: "ly-2", ClusterID: "cl-1", KeysDigest: "sha256:b", State: store.IntentMatchSeveral, Machines: `["10.5.0.3","10.5.0.4"]`, HeardAt: 20},
	}
	// The cluster and its intent are written as the schema of then holds
	// them: the store's queries of now write columns added later.
	for _, stmt := range []string{
		`INSERT INTO clusters (id, name, attachment_state, labels, etag, created_at) VALUES ('cl-1', 'one', 'pending', '{}', 'e', 1)`,
		`INSERT INTO cluster_intents (cluster_id, id, patches, version, digest, saved_by_kind, saved_at, created_at, etag)
		 VALUES ('cl-1', 'in-1', '', 1, '', 'anonymous', 0, 0, 'e')`,
	} {
		if _, err := old.write.ExecContext(ctx, stmt); err != nil {
			t.Fatal(err)
		}
	}
	if err := old.Write(ctx, func(q store.Queries) error {
		var errs []error
		for _, id := range []string{"ly-1", "ly-2"} {
			errs = append(errs, q.PutIntentLayer(ctx, store.IntentLayer{ID: id, ClusterID: "cl-1", Target: `{"kind":"match","match":{"hostname":"w-1"}}`,
				Patches: "x", SavedByKind: "anonymous", Etag: "e"}))
		}
		for _, m := range said {
			errs = append(errs, q.UpsertIntentMatch(ctx, m))
		}
		return errors.Join(errs...)
	}); err != nil {
		t.Fatal(err)
	}
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}
	s, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	if err := s.Write(ctx, func(q store.Queries) error {
		all, err := q.ListIntentMatches(ctx, "cl-1")
		if err != nil || !reflect.DeepEqual(all, said) {
			t.Errorf("after the migration: %+v, %v; want %+v", all, err, said)
		}
		return q.UpsertIntentMatch(ctx, store.IntentMatch{LayerID: "ly-1", ClusterID: "cl-1", KeysDigest: "sha256:c",
			State: store.IntentMatchOtherRole, Machines: `["10.5.0.2"]`, HeardAt: 30})
	}); err != nil {
		t.Errorf("an otherRole after the migration: %v", err)
	}
}

// The migration that lets an intent be of the settings form makes both
// intent tables again: a current intent and a kept version made before it
// come through whole, their removals, form and machines included, with no
// contract.
func TestTheSettingsMigrationKeepsTheIntents(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "minosd.db")
	old, err := open(ctx, path, migrationsBefore(t, "00056"))
	if err != nil {
		t.Fatal(err)
	}
	const removals = `[{"document":"v1alpha1","path":"machine.sysctls.a"}]`
	for _, stmt := range []string{
		`INSERT INTO clusters (id, name, attachment_state, labels, etag, created_at) VALUES ('cl-1', 'one', 'pending', '{}', 'e', 1)`,
		`INSERT INTO cluster_intents (cluster_id, id, patches, version, digest, saved_by_kind, saved_by_id, saved_at, created_at, etag, removals, form, machine_ids)
		 VALUES ('cl-1', 'in-1', 'machine: {}', 7, 'sha256:x', 'user', 'us-1', 70, 10, 'et', '` + removals + `', 'whole', '["ma-1"]')`,
		`INSERT INTO cluster_intent_history (cluster_id, version, patches, digest, saved_by_kind, saved_by_id, saved_at, layers, removals, form, machine_ids)
		 VALUES ('cl-1', 6, 'machine: {}', 'sha256:y', 'user', 'us-1', 60, '[]', '` + removals + `', 'whole', '["ma-1"]')`,
	} {
		if _, err := old.write.ExecContext(ctx, stmt); err != nil {
			t.Fatal(err)
		}
	}
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}
	s, err := Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	machines := sql.NullString{String: `["ma-1"]`, Valid: true}
	if err := s.Read(ctx, func(q store.Queries) error {
		got, err := q.GetClusterIntent(ctx, "cl-1")
		want := store.ClusterIntent{ClusterID: "cl-1", ID: "in-1", Patches: "machine: {}", Version: 7, Digest: "sha256:x", SavedByKind: "user",
			SavedByID: sql.NullString{String: "us-1", Valid: true}, SavedAt: 70, CreatedAt: 10, Etag: "et", Removals: removals, Form: "whole", MachineIds: machines, Members: "[]", CoversBy: store.CoversImport}
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("the current intent: %+v, %v; want %+v", got, err, want)
		}
		v, err := q.GetIntentVersion(ctx, "cl-1", 6)
		if err != nil || v.Removals != removals || v.Form != "whole" || v.MachineIds != machines || v.Contract != "" || v.Digest != "sha256:y" {
			t.Errorf("the kept version: %+v, %v", v, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// TestANewerDatabaseIsRefused: a version of minosd does not start on a
// database that a newer one migrated, and says what to do; the newer one
// still does.
func TestANewerDatabaseIsRefused(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "minosd.db")
	newer, err := open(ctx, path, migrations)
	if err != nil {
		t.Fatal(err)
	}
	if err := newer.Close(); err != nil {
		t.Fatal(err)
	}
	if s, err := open(ctx, path, upTo(t, 59)); err == nil || !strings.Contains(err.Error(), "belongs to a newer version of minosd") {
		if err == nil {
			_ = s.Close()
		}
		t.Errorf("an older version on a newer database: %v", err)
	}
	again, err := open(ctx, path, migrations)
	if err != nil {
		t.Fatalf("the newer version after the refusal: %v", err)
	}
	_ = again.Close()
}

// TestTheAgentsMigrationKeepsWhatAHubInUseHas: a store of the last release,
// with bindings revoked, one live with its session and a pending one, is
// migrated in place: nothing is lost, the agent goes on, a second start
// changes nothing, a migration that fails leaves the old state, and the last
// release refuses the migrated store.
func TestTheAgentsMigrationKeepsWhatAHubInUseHas(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "minosd.db")
	last := storetest.LastReleaseSchema()
	storetest.AgentsMigration(t, func(t *testing.T) (store.Store, storetest.Raw) {
		s, err := open(ctx, path, upTo(t, last))
		if err != nil {
			t.Fatal(err)
		}
		return s, storetest.Raw{
			Exec: func(stmt string) error { _, err := s.write.ExecContext(ctx, stmt); return err },
			One: func(query string) (string, error) {
				var v string
				err := s.write.QueryRowContext(ctx, query).Scan(&v)
				return v, err
			},
		}
	}, func(t *testing.T) error {
		fsys := upTo(t, last+1)
		for name, f := range fsys {
			if strings.HasPrefix(name, fmt.Sprintf("migrations/%05d_", last+1)) {
				f.Data = append(slices.Clone(f.Data), []byte("\nINSERT INTO no_such_table (id) VALUES (1);\n")...)
			}
		}
		s, err := open(ctx, path, fsys)
		if err == nil {
			_ = s.Close()
		}
		return err
	}, func(t *testing.T) store.Store {
		s, err := Open(ctx, path)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}, func(t *testing.T) error {
		s, err := open(ctx, path, upTo(t, last))
		if err == nil {
			_ = s.Close()
		}
		return err
	})
}

// columnsOf lists every table of the store with its columns.
func columnsOf(t *testing.T, s *Store) map[string][]string {
	t.Helper()
	ctx := context.Background()
	tables, err := s.Tables(ctx)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string][]string{}
	for _, table := range tables {
		rows, err := s.write.QueryContext(ctx, `SELECT name FROM pragma_table_info(?)`, table)
		if err != nil {
			t.Fatal(err)
		}
		for rows.Next() {
			var c string
			if err := rows.Scan(&c); err != nil {
				t.Fatal(err)
			}
			out[table] = append(out[table], c)
		}
		if err := errors.Join(rows.Err(), rows.Close()); err != nil {
			t.Fatal(err)
		}
	}
	return out
}

// TestTheSchemaHoldsNoHardwareIdentifier: no table or column of the store is
// named for a machine's UUID, serial or MAC, or for machines the owner took
// the agent off; and the check finds them where a migration plants them.
func TestTheSchemaHoldsNoHardwareIdentifier(t *testing.T) {
	real := columnsOf(t, openTemp(t))
	fsys := migrationsBefore(t, "99999")
	fsys["migrations/99999_planted.sql"] = &fstest.MapFile{Data: []byte("-- +goose Up\n" + strings.Join(storetest.PlantedHardware.Statements, ";\n") +
		";\nINSERT INTO table_classes (name, class, note) VALUES ('agent_exclusions', 'minosd-owned', 'planted by a test');\n")}
	s, err := open(context.Background(), filepath.Join(t.TempDir(), "minosd.db"), fsys)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	storetest.NoHardwareIdentifiers(t, real, columnsOf(t, s), storetest.PlantedHardware.Names)
}

// TestTheFirstKeyMigrationGivesEachAgentItsFirstKey: a store at the schema
// before the first key, with agents of both forms, is given the first key
// of each as the migration says.
func TestTheFirstKeyMigrationGivesEachAgentItsFirstKey(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "minosd.db")
	raw := func(s *Store) storetest.Raw {
		return storetest.Raw{
			Exec: func(stmt string) error { _, err := s.write.ExecContext(ctx, stmt); return err },
			One: func(query string) (string, error) {
				var v string
				err := s.write.QueryRowContext(ctx, query).Scan(&v)
				return v, err
			},
		}
	}
	storetest.FirstKeyMigration(t, func(t *testing.T) (store.Store, storetest.Raw) {
		s, err := open(ctx, path, upTo(t, 67))
		if err != nil {
			t.Fatal(err)
		}
		return s, raw(s)
	}, func(t *testing.T) (store.Store, storetest.Raw) {
		s, err := open(ctx, path, migrations)
		if err != nil {
			t.Fatal(err)
		}
		return s, raw(s)
	})
}
