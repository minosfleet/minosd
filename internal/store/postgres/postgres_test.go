package postgres

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/minosfleet/minosd/internal/store"
	"github.com/minosfleet/minosd/internal/store/sqlite"
	"github.com/minosfleet/minosd/internal/store/storetest"
)

// TestStore runs the suite every dialect must pass.
func TestStore(t *testing.T) {
	testServer(t)
	storetest.Run(t, storetest.Dialect{
		Open: func(t *testing.T) store.Store { s, _ := openTemp(t); return s },
		Exec: func(ctx context.Context, s store.Store, statement string) error {
			_, err := s.(*Store).db.ExecContext(ctx, statement)
			return err
		},
		One: func(ctx context.Context, s store.Store, query string) (string, error) {
			var v string
			err := s.(*Store).db.QueryRowContext(ctx, query).Scan(&v)
			return v, err
		},
	})
}

// TestEveryTableOfTheMigrationsHasAClass opens a store with the real
// migrations, which Open refuses when a table has no class.
func TestEveryTableOfTheMigrationsHasAClass(t *testing.T) {
	s, _ := openTemp(t)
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
	s, err := open(context.Background(), testServer(t).database(t), credentials{}, fsys)
	if err == nil {
		_ = s.Close()
		t.Fatal("a store with a table that has no class was opened")
	}
	if !strings.Contains(err.Error(), `table "cluster_secrets" has no class`) {
		t.Errorf("the refusal does not name the table: %v", err)
	}
}

// column is one column as a dialect declares it.
type column struct {
	Name, Type string
	NotNull    bool
}

// TestTheDialectsAgree: the PostgreSQL schema has the tables, the classes and
// the columns of the SQLite one, in the same order and with the same types
// and nullability, and the same indexes, unique keys, foreign keys, triggers
// and number of CHECK constraints.
func TestTheDialectsAgree(t *testing.T) {
	ctx := context.Background()
	pg, _ := openTemp(t)
	path := filepath.Join(t.TempDir(), "minosd.db")
	lite, err := sqlite.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer lite.Close()

	for what, get := range map[string]func(store.Store) (any, error){
		"tables":  func(s store.Store) (any, error) { return s.Tables(ctx) },
		"classes": func(s store.Store) (any, error) { return s.TableClasses(ctx) },
	} {
		a, errA := get(lite)
		b, errB := get(pg)
		if err := errors.Join(errA, errB); err != nil {
			t.Fatal(err)
		}
		if fmt.Sprint(a) != fmt.Sprint(b) {
			t.Errorf("the %s differ:\nsqlite:   %v\npostgres: %v", what, a, b)
		}
	}

	// The SQLite file is read on a connection of this test, after the
	// store made it.
	ldb, err := sql.Open("sqlite", "file:"+filepath.ToSlash(path)+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer ldb.Close()
	tables, err := lite.Tables(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, table := range tables {
		if table == "goose_db_version" {
			// goose makes its own table, in each dialect's way.
			continue
		}
		var want, got []column
		rows, err := ldb.QueryContext(ctx, `SELECT name, lower(type), "notnull" OR pk > 0 FROM pragma_table_info(?) ORDER BY cid`, table)
		if err != nil {
			t.Fatal(err)
		}
		for rows.Next() {
			var c column
			if err := rows.Scan(&c.Name, &c.Type, &c.NotNull); err != nil {
				t.Fatal(err)
			}
			if as, ok := sqliteTypeIn[c.Type]; ok {
				c.Type = as
			}
			want = append(want, c)
		}
		_ = rows.Close()
		rows, err = pg.db.QueryContext(ctx, `SELECT column_name, data_type, is_nullable = 'NO' FROM information_schema.columns
			WHERE table_schema = current_schema() AND table_name = $1 ORDER BY ordinal_position`, table)
		if err != nil {
			t.Fatal(err)
		}
		for rows.Next() {
			var c column
			if err := rows.Scan(&c.Name, &c.Type, &c.NotNull); err != nil {
				t.Fatal(err)
			}
			got = append(got, c)
		}
		_ = rows.Close()
		if !slices.Equal(want, got) {
			t.Errorf("the columns of %s differ:\nsqlite:   %v\npostgres: %v", table, want, got)
		}
		for what, q := range rulesQueries {
			want, got := column1(t, ldb, q.sqlite, table), column1(t, pg.db, q.postgres, table)
			if what == "triggers" {
				// TRUNCATE, which SQLite does not have, is refused by a
				// trigger of its own.
				got = slices.DeleteFunc(got, func(name string) bool { return strings.HasSuffix(name, "_no_truncate") })
			}
			if !slices.Equal(want, got) {
				t.Errorf("the %s of %s differ:\nsqlite:   %q\npostgres: %q", what, table, want, got)
			}
		}
	}
}

// sqliteTypeIn names the PostgreSQL type of a SQLite column whose declared
// type has another name there: SQLite's INTEGER is a 64-bit integer, and
// its BLOB is PostgreSQL's BYTEA.
var sqliteTypeIn = map[string]string{"integer": "bigint", "blob": "bytea"}

// rulesQueries read, for one table ($1 or ?1), what the schema enforces
// besides the columns: one row of text per rule.
var rulesQueries = map[string]struct{ sqlite, postgres string }{
	// Indexes, the unique ones (the primary key among them) and the others,
	// with their columns in order. Names differ: SQLite names those of its
	// constraints itself. A primary key that is one INTEGER column is
	// SQLite's rowid and has no index of its own: it is read from the
	// columns, as the unique key it is.
	"indexes": {
		sqlite: `SELECT CASE WHEN il."unique" THEN 'unique' ELSE 'index' END || ' (' ||
				(SELECT group_concat(name, ', ') FROM (SELECT name FROM pragma_index_info(il.name) ORDER BY seqno)) || ')' AS rule
			FROM pragma_index_list(?1) il
			UNION ALL
			SELECT 'unique (' || name || ')' FROM pragma_table_info(?1)
			WHERE pk = 1 AND lower(type) = 'integer' AND (SELECT count(*) FROM pragma_table_info(?1) WHERE pk > 0) = 1`,
		postgres: `SELECT CASE WHEN ix.indisunique THEN 'unique' ELSE 'index' END || ' (' ||
				(SELECT string_agg(a.attname, ', ' ORDER BY k.ord) FROM unnest(ix.indkey::int2[]) WITH ORDINALITY k(attnum, ord)
					JOIN pg_catalog.pg_attribute a ON a.attrelid = ix.indrelid AND a.attnum = k.attnum) || ')' AS rule
			FROM pg_catalog.pg_index ix JOIN pg_catalog.pg_class t ON t.oid = ix.indrelid
			JOIN pg_catalog.pg_namespace n ON n.oid = t.relnamespace
			WHERE n.nspname = current_schema() AND t.relname = $1`,
	},
	// Foreign keys: the column, what it refers to, and what a delete there
	// does.
	"foreign keys": {
		sqlite: `SELECT "from" || ' -> ' || "table" || ' (' || "to" || ') on delete ' || lower(on_delete) AS rule
			FROM pragma_foreign_key_list(?1)`,
		postgres: `SELECT a.attname || ' -> ' || ft.relname || ' (' || fa.attname || ') on delete ' ||
				CASE c.confdeltype WHEN 'a' THEN 'no action' WHEN 'r' THEN 'restrict' WHEN 'c' THEN 'cascade'
					WHEN 'n' THEN 'set null' WHEN 'd' THEN 'set default' END AS rule
			FROM pg_catalog.pg_constraint c JOIN pg_catalog.pg_class t ON t.oid = c.conrelid
			JOIN pg_catalog.pg_namespace n ON n.oid = t.relnamespace
			JOIN pg_catalog.pg_class ft ON ft.oid = c.confrelid
			CROSS JOIN LATERAL unnest(c.conkey, c.confkey) k(col, fcol)
			JOIN pg_catalog.pg_attribute a ON a.attrelid = c.conrelid AND a.attnum = k.col
			JOIN pg_catalog.pg_attribute fa ON fa.attrelid = c.confrelid AND fa.attnum = k.fcol
			WHERE c.contype = 'f' AND n.nspname = current_schema() AND t.relname = $1`,
	},
	// CHECK constraints, counted: SQLite keeps no catalog of them, only the
	// text of the table, so their conditions are not compared.
	"checks": {
		sqlite: `SELECT CAST((length(sql) - length(replace(lower(sql), 'check (', ''))) / 7 +
				(length(sql) - length(replace(lower(sql), 'check(', ''))) / 6 AS TEXT)
			FROM sqlite_schema WHERE type = 'table' AND name = ?1`,
		postgres: `SELECT count(*)::text FROM pg_catalog.pg_constraint c JOIN pg_catalog.pg_class t ON t.oid = c.conrelid
			JOIN pg_catalog.pg_namespace n ON n.oid = t.relnamespace
			WHERE c.contype = 'c' AND n.nspname = current_schema() AND t.relname = $1`,
	},
	"triggers": {
		sqlite: `SELECT name FROM sqlite_schema WHERE type = 'trigger' AND tbl_name = ?1`,
		postgres: `SELECT tgname::text AS name FROM pg_catalog.pg_trigger tg JOIN pg_catalog.pg_class t ON t.oid = tg.tgrelid
			JOIN pg_catalog.pg_namespace n ON n.oid = t.relnamespace
			WHERE NOT tg.tgisinternal AND n.nspname = current_schema() AND t.relname = $1`,
	},
}

// column1 runs a query with one argument and returns its one column, sorted
// by bytes.
func column1(t *testing.T, conn *sql.DB, query, arg string) []string {
	t.Helper()
	rows, err := conn.QueryContext(context.Background(), query, arg)
	if err != nil {
		t.Fatalf("%v\n%s", err, query)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			t.Fatal(err)
		}
		out = append(out, s)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	slices.Sort(out)
	return out
}

// TestTextIsOrderedByteByByte: ids, names and groups are ordered as SQLite
// orders them, by their bytes, whatever the locale of the database. The
// database of the test has a locale that orders otherwise.
func TestTextIsOrderedByteByByte(t *testing.T) {
	ctx := context.Background()
	s, _ := openTemp(t)
	var localeByBytes bool
	if err := s.db.QueryRowContext(ctx, `SELECT ('aB' < 'ab') = ('aB' COLLATE "C" < 'ab' COLLATE "C")`).Scan(&localeByBytes); err != nil {
		t.Fatal(err)
	}
	if localeByBytes {
		t.Fatal("the database of the test orders text by its bytes anyway: this test cannot see the difference (use a server whose default locale is not C)")
	}
	ids := []string{"b", "aB", "a_c", "ab", "Ab", "a-b", "A", "a"}
	if err := s.Write(ctx, func(q store.Queries) error {
		for _, id := range ids {
			if err := q.InsertCluster(ctx, store.Cluster{ID: id, Name: "name " + id, AttachmentState: "pending"}); err != nil {
				return err
			}
		}
		return q.InsertUser(ctx, store.User{ID: "us-1", Issuer: "i", Subject: "s"})
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.Write(ctx, func(q store.Queries) error { return q.ReplaceUserGroups(ctx, "us-1", ids) }); err != nil {
		t.Fatal(err)
	}
	want := slices.Clone(ids)
	slices.Sort(want)
	if err := s.Read(ctx, func(q store.Queries) error {
		clusters, err := q.ListClusters(ctx)
		if err != nil {
			return err
		}
		var got []string
		for _, c := range clusters {
			got = append(got, c.ID)
		}
		if !slices.Equal(got, want) {
			t.Errorf("clusters in the order %q, want %q", got, want)
		}
		groups, err := q.ListUserGroups(ctx, "us-1")
		if err != nil {
			return err
		}
		if !slices.Equal(groups, want) {
			t.Errorf("groups in the order %q, want %q", groups, want)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// TestAReadSeesOneSnapshot: what is written while a read runs is not seen by
// that read.
func TestAReadSeesOneSnapshot(t *testing.T) {
	ctx := context.Background()
	s, _ := openTemp(t)
	count := func(q store.Queries) int {
		l, err := q.ListClusters(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return len(l)
	}
	if err := s.Read(ctx, func(q store.Queries) error {
		before := count(q)
		if err := s.Write(ctx, func(w store.Queries) error {
			return w.InsertCluster(ctx, store.Cluster{ID: "cl-1", Name: "one", AttachmentState: "pending"})
		}); err != nil {
			t.Fatal(err)
		}
		if after := count(q); after != before {
			t.Errorf("a read saw a write made while it ran: %d clusters, then %d", before, after)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// TestTheAuditLogCannotBeEmptied: TRUNCATE, which SQLite does not have, is
// refused like a DELETE.
func TestTheAuditLogCannotBeEmptied(t *testing.T) {
	ctx := context.Background()
	s, _ := openTemp(t)
	if err := s.Write(ctx, func(q store.Queries) error {
		return q.InsertAuditEvent(ctx, store.AuditEvent{ID: "au-1", Time: 1, ActorKind: "user", Action: "x", Outcome: "success", Status: 200})
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.ExecContext(ctx, `TRUNCATE audit_events`); err == nil {
		t.Error("the database accepted TRUNCATE audit_events")
	}
	if err := s.Read(ctx, func(q store.Queries) error { _, err := q.GetAuditEvent(ctx, "au-1"); return err }); err != nil {
		t.Errorf("the entry afterwards: %v", err)
	}
}

// TestTwoReplicasShareOneDatabase: two stores on one database, as two
// replicas of the hub have, write one after the other, and give a lease to
// one of them at a time.
func TestTwoReplicasShareOneDatabase(t *testing.T) {
	shareOneDatabase(t, testServer(t).database(t))
}

// TestWritesDoNotDependOnTheDefaultIsolation: an administrator may give the
// database another default isolation level. Writes still see what the
// previous holder of the write lock committed, and none of them fails.
func TestWritesDoNotDependOnTheDefaultIsolation(t *testing.T) {
	for _, level := range []string{"repeatable read", "serializable"} {
		t.Run(level, func(t *testing.T) {
			shareOneDatabase(t, testServer(t).database(t, "default_transaction_isolation = '"+level+"'"))
		})
	}
}

// shareOneDatabase opens two stores on the database dsn names and writes
// from both at once.
func shareOneDatabase(t *testing.T, dsn string) {
	t.Helper()
	ctx := context.Background()
	a, err := Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	b, err := Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	var level string
	if err := a.db.QueryRowContext(ctx, `SHOW default_transaction_isolation`).Scan(&level); err != nil {
		t.Fatal(err)
	}
	t.Logf("the database's default isolation: %s", level)
	if err := a.Write(ctx, func(q store.Queries) error { return q.InsertOperation(ctx, store.Operation{ID: "counter", State: "0"}) }); err != nil {
		t.Fatal(err)
	}
	const workers, each = 4, 25
	var wg sync.WaitGroup
	errs := make(chan error, 2*workers*each)
	for _, s := range []*Store{a, b} {
		for w := 0; w < workers; w++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for i := 0; i < each; i++ {
					errs <- s.Write(ctx, func(q store.Queries) error {
						op, err := q.GetOperation(ctx, "counter")
						if err != nil {
							return err
						}
						var n int
						if _, err := fmt.Sscan(op.State, &n); err != nil {
							return err
						}
						op.State = fmt.Sprint(n + 1)
						_, err = q.UpdateOperation(ctx, op)
						return err
					})
				}
			}()
		}
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("under concurrent use: %v", err)
		}
	}
	if err := b.Read(ctx, func(q store.Queries) error {
		op, err := q.GetOperation(ctx, "counter")
		if err == nil && op.State != fmt.Sprint(2*workers*each) {
			t.Errorf("the counter is %s, want %d: writes of the two replicas overlapped", op.State, 2*workers*each)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}

	// Each round the lease has run out, and both replicas ask for it at
	// once: one gets it.
	for round := int64(1); round <= 30; round++ {
		now := round * 100
		var got [2]bool
		var start, done sync.WaitGroup
		start.Add(1)
		for i, s := range []*Store{a, b} {
			done.Add(1)
			go func() {
				defer done.Done()
				start.Wait()
				if err := s.Write(ctx, func(q store.Queries) (err error) {
					got[i], err = q.AcquireLease(ctx, "jobs", fmt.Sprint("replica-", i), now, now+50)
					return err
				}); err != nil {
					t.Error(err)
				}
			}()
		}
		start.Done()
		done.Wait()
		if got[0] == got[1] {
			t.Fatalf("round %d: the lease was given to %v of the two replicas", round, got)
		}
	}
}

// TestReplicasThatStartTogetherMigrateOnce: three stores opened at once on a
// new database all open, and each migration is applied once.
func TestReplicasThatStartTogetherMigrateOnce(t *testing.T) {
	ctx := context.Background()
	dsn := testServer(t).database(t)
	var wg sync.WaitGroup
	stores := make([]*Store, 3)
	errs := make([]error, 3)
	for i := range stores {
		wg.Add(1)
		go func() {
			defer wg.Done()
			stores[i], errs[i] = Open(ctx, dsn)
		}()
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("replica %d: %v", i, err)
		}
		defer stores[i].Close()
	}
	var applied int
	if err := stores[0].db.QueryRowContext(ctx, `SELECT count(*) FROM goose_db_version WHERE version_id = 1`).Scan(&applied); err != nil {
		t.Fatal(err)
	}
	if applied != 1 {
		t.Errorf("the first migration is recorded %d times", applied)
	}
}

// TestReopenKeepsTheData: a second start finds what the first one wrote, and
// applies no migration twice.
func TestReopenKeepsTheData(t *testing.T) {
	ctx := context.Background()
	s, dsn := openTemp(t)
	if err := s.Write(ctx, func(q store.Queries) error {
		return q.InsertCluster(ctx, store.Cluster{ID: "cl-1", Name: "kept", AttachmentState: "pending"})
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err := Open(ctx, dsn)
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

// TestTheConnectionStringIsNeverRepeated: the string may hold a password, and
// no refusal repeats it, whether it cannot be read, names a server that does
// not answer, or is missing. These need no server.
func TestTheConnectionStringIsNeverRepeated(t *testing.T) {
	const marker = "pw-marker-6f1d0c"
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	closed := l.Addr().String()
	_ = l.Close()
	dir := t.TempDir()
	write := func(name, content string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	for what, path := range map[string]string{
		"a URL that cannot be read":       write("bad-url", "postgres://minosd:"+marker+"@[::1/minosd\n"),
		"pairs that cannot be read":       write("bad-pairs", "host=127.0.0.1 port=notaport password="+marker),
		"a server that does not answer":   write("no-server", "postgres://minosd:"+marker+"@"+closed+"/minosd?sslmode=disable&connect_timeout=2"),
		"pairs naming no server":          write("no-server-pairs", "host=127.0.0.1 port="+strings.Split(closed, ":")[1]+" user=minosd password="+marker+" sslmode=disable connect_timeout=2"),
		"an empty file":                   write("empty", " \n"),
		"a file that is not there":        filepath.Join(dir, "missing"),
		"a password with a quote in it":   write("quoted", "host=127.0.0.1 port=1 password='"+marker+"\\' x"),
		"a URL with an unknown parameter": write("unknown", "postgres://minosd:"+marker+"@"+closed+"/minosd?sslmode=sometimes"),
		// A password written where the user goes, or after a second @,
		// reaches pgx as a user name or a host name, which its errors print.
		"a password where the user goes":   write("user", "postgres://"+marker+"@"+closed+"/minosd?sslmode=disable&connect_timeout=2"),
		"pairs with the password as user":  write("user-pairs", "host=127.0.0.1 port="+strings.Split(closed, ":")[1]+" user="+marker+" sslmode=disable connect_timeout=2"),
		"a password after a second @":      write("second-at", "postgres://minosd@"+marker+"@"+closed+"/minosd?sslmode=disable&connect_timeout=2"),
		"a password where the host goes":   write("host", "postgres://minosd@"+marker+".invalid:5432/minosd?sslmode=disable&connect_timeout=2"),
		"a database named by the password": write("database", "postgres://minosd@"+closed+"/"+marker+"?sslmode=disable&connect_timeout=2"),
	} {
		s, err := OpenFile(context.Background(), path)
		if err == nil {
			_ = s.Close()
			t.Errorf("%s: the store opened", what)
			continue
		}
		if strings.Contains(err.Error(), marker) {
			t.Errorf("%s: the refusal repeats the password: %v", what, err)
		}
	}
	if s, err := Open(context.Background(), ""); err == nil {
		_ = s.Close()
		t.Error("an empty connection string opened a store: it would be filled from the environment")
	}
}

// TestPasswordsFromTheEnvironmentAreRefused: pgx takes a password from
// PGPASSWORD (or a client key's from PGSSLPASSWORD) when the connection
// string has none, and a value there is readable where the process's
// environment is. The store does not open while either is set, even empty,
// and the refusal names the variable and never its value. Needs no server:
// the string names a port where none listens, so the refusal cannot be a
// failed connection.
func TestPasswordsFromTheEnvironmentAreRefused(t *testing.T) {
	const marker = "pw-marker-2c9e41"
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	closed := l.Addr().String()
	_ = l.Close()
	dsn := "postgres://minosd@" + closed + "/minosd?sslmode=disable&connect_timeout=2"
	for _, name := range []string{"PGPASSWORD", "PGSSLPASSWORD"} {
		for _, value := range []string{marker, ""} {
			t.Run(name+"="+map[bool]string{true: "empty", false: "a value"}[value == ""], func(t *testing.T) {
				t.Setenv(name, value)
				s, err := Open(context.Background(), dsn)
				if err == nil {
					_ = s.Close()
					t.Fatal("the store opened")
				}
				msg := err.Error()
				if !strings.Contains(msg, name+" is set in the environment of the hub") || !strings.Contains(msg, "connection string file") {
					t.Errorf("the refusal does not name %s and what to do instead: %v", name, err)
				}
				if strings.Contains(msg, marker) {
					t.Errorf("the refusal repeats the value: %v", err)
				}
			})
		}
	}
	// With neither set, the same string is not refused for them: it fails
	// to connect.
	for _, name := range []string{"PGPASSWORD", "PGSSLPASSWORD"} {
		if v, set := os.LookupEnv(name); set {
			t.Setenv(name, v) // restored when the test ends
			if err := os.Unsetenv(name); err != nil {
				t.Fatal(err)
			}
		}
	}
	s, err := Open(context.Background(), dsn)
	if err == nil {
		_ = s.Close()
		t.Fatal("a store opened on a port where nothing listens")
	}
	if strings.Contains(err.Error(), "is set in the environment") {
		t.Errorf("refused without either variable set: %v", err)
	}
}

// TestARawRevokeIsNotRacedByTheLinkTriggers: a statement that goes around
// the store does not take its write lock. A revoke of a binding that is not
// committed yet must not let a mark or a session be taken for it: the
// triggers read the binding FOR SHARE, so they wait for the revoke and see
// it. Only "a mark" proves FOR SHARE: the session case is held as well by
// the unique key of the session row the revoke's own trigger writes, and
// stays green without FOR SHARE. The view trigger's FOR SHARE has no test.
func TestARawRevokeIsNotRacedByTheLinkTriggers(t *testing.T) {
	ctx := context.Background()
	const b = "0000000000000000000000000000c0de"
	for what, take := range map[string]func(q store.Queries) error{
		"a mark":    func(q store.Queries) error { return q.RaiseLinkStreamMark(ctx, b, "s-1", 1) },
		"a session": func(q store.Queries) error { _, err := q.OpenLinkSession(ctx, "cl-1", b, "s-1"); return err },
	} {
		t.Run(what, func(t *testing.T) {
			s, _ := openTemp(t)
			if err := s.Write(ctx, func(q store.Queries) error {
				if err := q.InsertCluster(ctx, store.Cluster{ID: "cl-1", Name: "one", Etag: "e", AttachmentState: "pending"}); err != nil {
					return err
				}
				if err := q.InsertLinkBinding(ctx, b, "cl-1", 1); err != nil {
					return err
				}
				_, err := q.ActivateLinkBinding(ctx, b)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			raw, err := s.db.BeginTx(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = raw.Rollback() }()
			if _, err := raw.ExecContext(ctx, `UPDATE link_bindings SET state = 'revoked', revoked_at = 2 WHERE binding = '`+b+`'`); err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() { done <- s.Write(ctx, take) }()
			select {
			case err := <-done:
				t.Fatalf("%s was decided while the revoke was not committed (%v): it read the binding as it was", what, err)
			case <-time.After(500 * time.Millisecond):
			}
			if err := raw.Commit(); err != nil {
				t.Fatal(err)
			}
			if err := <-done; err == nil {
				t.Errorf("%s was taken for a binding revoked before it", what)
			}
		})
	}
}

// TestAWriteStuckIdleIsEnded: a replica stuck inside a write would hold the
// write lock of every replica. The store's sessions end a transaction left
// idle for a minute, unless the connection string says otherwise.
func TestAWriteStuckIdleIsEnded(t *testing.T) {
	ctx := context.Background()
	show := func(s *Store) string {
		var v string
		if err := s.db.QueryRowContext(ctx, `SHOW idle_in_transaction_session_timeout`).Scan(&v); err != nil {
			t.Fatal(err)
		}
		return v
	}
	s, dsn := openTemp(t)
	if got := show(s); got != "1min" {
		t.Errorf("idle_in_transaction_session_timeout is %q, want 1min", got)
	}
	other, err := Open(ctx, dsn+"&idle_in_transaction_session_timeout=5s")
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	if got := show(other); got != "5s" {
		t.Errorf("with the string's own value: %q, want 5s", got)
	}
}

// TestTheMigrationKeepsTheCurrentIntentAsAVersion: a store made before the
// versions of an intent were kept gets each cluster's current intent as
// its first kept version.
func TestTheMigrationKeepsTheCurrentIntentAsAVersion(t *testing.T) {
	ctx := context.Background()
	entries, err := migrations.ReadDir("migrations")
	if err != nil {
		t.Fatal(err)
	}
	before := fstest.MapFS{}
	for _, e := range entries {
		if e.Name() >= "00016" {
			continue
		}
		data, err := migrations.ReadFile("migrations/" + e.Name())
		if err != nil {
			t.Fatal(err)
		}
		before["migrations/"+e.Name()] = &fstest.MapFile{Data: data}
	}
	dsn := testServer(t).database(t)
	old, err := open(ctx, dsn, credentials{}, before)
	if err != nil {
		t.Fatal(err)
	}
	for _, stmt := range []string{
		`INSERT INTO clusters (id, name, attachment_state, labels, etag, created_at) VALUES ('cl-1', 'one', 'pending', '{}', 'e', 1), ('cl-2', 'two', 'pending', '{}', 'e', 1)`,
		`INSERT INTO cluster_intents (cluster_id, id, patches, version, digest, saved_by_kind, saved_by_id, saved_at, created_at, etag)
		 VALUES ('cl-1', 'in-1', 'machine: {}', 7, 'sha256:x', 'user', 'us-1', 70, 10, 'et')`,
	} {
		if _, err := old.db.ExecContext(ctx, stmt); err != nil {
			t.Fatal(err)
		}
	}
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}
	s, err := Open(ctx, dsn)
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
	entries, err := migrations.ReadDir("migrations")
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
// migration that lets upgrade requests be of kind kubernetes.
func TestTheKindMigrationKeepsUpgradeRequests(t *testing.T) {
	dsn := testServer(t).database(t)
	storetest.KindMigration(t, func(t *testing.T) (store.Store, func(string) error) {
		s, err := open(context.Background(), dsn, credentials{}, upTo(t, 32))
		if err != nil {
			t.Fatal(err)
		}
		return s, func(stmt string) error {
			_, err := s.db.ExecContext(context.Background(), stmt)
			return err
		}
	}, func(t *testing.T) store.Store {
		s, err := open(context.Background(), dsn, credentials{}, migrations)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = s.Close() })
		return s
	})
}

// TestANewerDatabaseIsRefused: a version of minosd does not start on a
// database that a newer one migrated, and says what to do; the newer one
// still does.
func TestANewerDatabaseIsRefused(t *testing.T) {
	ctx := context.Background()
	dsn := testServer(t).database(t)
	newer, err := open(ctx, dsn, credentials{}, migrations)
	if err != nil {
		t.Fatal(err)
	}
	if err := newer.Close(); err != nil {
		t.Fatal(err)
	}
	if s, err := open(ctx, dsn, credentials{}, upTo(t, 59)); err == nil || !strings.Contains(err.Error(), "belongs to a newer version of minosd") {
		if err == nil {
			_ = s.Close()
		}
		t.Errorf("an older version on a newer database: %v", err)
	}
	again, err := open(ctx, dsn, credentials{}, migrations)
	if err != nil {
		t.Fatalf("the newer version after the refusal: %v", err)
	}
	_ = again.Close()
}

// TestTheAgentsMigrationKeepsWhatAHubInUseHas: the SQLite test of the same
// name, on PostgreSQL.
func TestTheAgentsMigrationKeepsWhatAHubInUseHas(t *testing.T) {
	ctx := context.Background()
	dsn := testServer(t).database(t)
	last := storetest.LastReleaseSchema()
	storetest.AgentsMigration(t, func(t *testing.T) (store.Store, storetest.Raw) {
		s, err := open(ctx, dsn, credentials{}, upTo(t, last))
		if err != nil {
			t.Fatal(err)
		}
		return s, storetest.Raw{
			Exec: func(stmt string) error { _, err := s.db.ExecContext(ctx, stmt); return err },
			One: func(query string) (string, error) {
				var v string
				err := s.db.QueryRowContext(ctx, query).Scan(&v)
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
		s, err := open(ctx, dsn, credentials{}, fsys)
		if err == nil {
			_ = s.Close()
		}
		return err
	}, func(t *testing.T) store.Store {
		s, err := open(ctx, dsn, credentials{}, migrations)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}, func(t *testing.T) error {
		s, err := open(ctx, dsn, credentials{}, upTo(t, last))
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
	rows, err := s.db.QueryContext(ctx, `SELECT table_name, column_name FROM information_schema.columns
		WHERE table_schema = current_schema() ORDER BY table_name, ordinal_position`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := map[string][]string{}
	for rows.Next() {
		var table, c string
		if err := rows.Scan(&table, &c); err != nil {
			t.Fatal(err)
		}
		out[table] = append(out[table], c)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// TestTheSchemaHoldsNoHardwareIdentifier: the SQLite test of the same name,
// on PostgreSQL.
func TestTheSchemaHoldsNoHardwareIdentifier(t *testing.T) {
	s, _ := openTemp(t)
	real := columnsOf(t, s)
	fsys := upTo(t, len(mustEntries(t)))
	fsys["migrations/99999_planted.sql"] = &fstest.MapFile{Data: []byte("-- +goose Up\n" + strings.Join(storetest.PlantedHardware.Statements, ";\n") +
		";\nINSERT INTO table_classes (name, class, note) VALUES ('agent_exclusions', 'minosd-owned', 'planted by a test');\n")}
	planted, err := open(context.Background(), testServer(t).database(t), credentials{}, fsys)
	if err != nil {
		t.Fatal(err)
	}
	defer planted.Close()
	storetest.NoHardwareIdentifiers(t, real, columnsOf(t, planted), storetest.PlantedHardware.Names)
}

// mustEntries is the store's migrations.
func mustEntries(t *testing.T) []string {
	t.Helper()
	entries, err := migrations.ReadDir("migrations")
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range entries {
		out = append(out, e.Name())
	}
	return out
}

// TestTheOneFormRuleIsNotRacedByAWriteAroundTheStore: a binding of today's
// form inserted around the store, not yet committed, holds its cluster: an
// agent of the other form waits for it and is then refused, so the cluster
// never has live bindings of both forms.
func TestTheOneFormRuleIsNotRacedByAWriteAroundTheStore(t *testing.T) {
	ctx := context.Background()
	s, _ := openTemp(t)
	const dep, agent = "0000000000000000000000000000d0e1", "0000000000000000000000000000a0e1"
	if err := s.Write(ctx, func(q store.Queries) error {
		return q.InsertCluster(ctx, store.Cluster{ID: "cl-1", Name: "one", Etag: "e", AttachmentState: "pending"})
	}); err != nil {
		t.Fatal(err)
	}
	raw, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = raw.Rollback() }()
	if _, err := raw.ExecContext(ctx, `INSERT INTO link_bindings (binding, cluster_id, state, created_at) VALUES ('`+dep+`', 'cl-1', 'pending', 1)`); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		done <- s.Write(ctx, func(q store.Queries) error {
			return q.InsertAgentBinding(ctx, store.NewAgentBinding{Binding: agent, ClusterID: "cl-1", CreatedAt: 2, BoundBy: store.LinkBoundByAttach})
		})
	}()
	select {
	case err := <-done:
		t.Fatalf("the agent's binding was decided while the other form's was not committed (%v)", err)
	case <-time.After(500 * time.Millisecond):
	}
	if err := raw.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err == nil {
		t.Error("an agent of the new form was bound beside a live binding of today's form")
	}
	if err := s.Read(ctx, func(q store.Queries) error {
		got, err := q.ListLinkBindings(ctx, "cl-1")
		if len(got) != 1 || got[0].Binding != dep || got[0].Form != store.LinkFormDeployment {
			t.Errorf("the bindings after the race: %+v", got)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

// TestTheFirstKeyMigrationGivesEachAgentItsFirstKey: the SQLite test of
// the same name, on PostgreSQL.
func TestTheFirstKeyMigrationGivesEachAgentItsFirstKey(t *testing.T) {
	ctx := context.Background()
	dsn := testServer(t).database(t)
	raw := func(s *Store) storetest.Raw {
		return storetest.Raw{
			Exec: func(stmt string) error { _, err := s.db.ExecContext(ctx, stmt); return err },
			One: func(query string) (string, error) {
				var v string
				err := s.db.QueryRowContext(ctx, query).Scan(&v)
				return v, err
			},
		}
	}
	storetest.FirstKeyMigration(t, func(t *testing.T) (store.Store, storetest.Raw) {
		s, err := open(ctx, dsn, credentials{}, upTo(t, 67))
		if err != nil {
			t.Fatal(err)
		}
		return s, raw(s)
	}, func(t *testing.T) (store.Store, storetest.Raw) {
		s, err := open(ctx, dsn, credentials{}, migrations)
		if err != nil {
			t.Fatal(err)
		}
		return s, raw(s)
	})
}
