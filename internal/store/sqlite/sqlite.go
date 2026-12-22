// Package sqlite is the SQLite dialect of the hub's store: one database file,
// no server. The driver is modernc.org/sqlite, which needs no cgo.
//
// The file is opened twice. One connection writes, and every write
// transaction takes the write lock when it begins (BEGIN IMMEDIATE), so two
// writes never meet in the middle of a transaction. A pool of connections
// that cannot write serves the reads, which in WAL mode do not wait for the
// writer.
package sqlite

import (
	"context"
	"database/sql"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"time"

	"github.com/pressly/goose/v3"
	sqlitedriver "modernc.org/sqlite"

	"github.com/minosfleet/minosd/internal/store"
	"github.com/minosfleet/minosd/internal/store/sqlite/db"
)

//go:embed migrations/*.sql
var migrations embed.FS

// readers is the size of the pool of read connections.
const readers = 8

// Store is a store.Store in one SQLite file.
type Store struct {
	write *sql.DB
	read  *sql.DB

	// observer is told the times of every write; nil for none. Set by
	// Observe before the store is shared.
	observer store.WriteObserver
}

var _ store.Store = (*Store)(nil)

// busyTimeout is how long a statement waits for a lock another connection
// holds.
const busyTimeout = 5 * time.Second

// dsn builds the connection string of the file at path. The driver runs the
// pragmas on every connection a pool opens, so a connection that replaces a
// broken one gets them too.
//
// A commit is durable before it is acknowledged: with synchronous(FULL) the
// writer syncs the write-ahead log at every commit, where NORMAL syncs only
// at a checkpoint and can lose the last commits when the power goes.
// fullfsync asks macOS, whose fsync does not empty the drive's cache, for
// the sync that does (F_FULLFSYNC); other systems ignore it. Both settings
// belong to a connection, not to the file. Close shuts the readers first,
// so the writer runs the closing checkpoint; every connection gets them all
// the same, because SQLite lets a read connection checkpoint too, and a
// reader can outlive a writer connection the pool replaced.
//
// secure_delete makes the writer overwrite with zeros what it deletes. The
// hub promises to drop some values, those of a config import after an hour
// among them; without it they stay in the free pages of the file, and in
// every backup of it, until something else is written there. The write-ahead
// log keeps what was written before: EmptyLog takes that away.
func dsn(path string, readOnly bool) string {
	q := url.Values{}
	q.Add("_pragma", fmt.Sprintf("busy_timeout(%d)", busyTimeout.Milliseconds()))
	q.Add("_pragma", "foreign_keys(1)")
	q.Add("_pragma", "synchronous(FULL)")
	q.Add("_pragma", "fullfsync(1)")
	if readOnly {
		q.Add("_pragma", "query_only(1)")
	} else {
		q.Add("_pragma", "journal_mode(WAL)")
		q.Add("_pragma", "secure_delete(1)")
		q.Set("_txlock", "immediate")
	}
	return (&url.URL{Scheme: "file", Path: filepath.ToSlash(path), RawQuery: q.Encode()}).String()
}

// Open opens the database file at path, creating it if it is not there, and
// brings its schema up to date. It refuses a schema with a table that has no
// class.
func Open(ctx context.Context, path string) (*Store, error) {
	return open(ctx, path, migrations)
}

func open(ctx context.Context, path string, fsys fs.FS) (*Store, error) {
	if path == "" || path == ":memory:" {
		return nil, errors.New("sqlite: the store needs a file: the reads use connections of their own")
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, fmt.Errorf("sqlite: %w", err)
	}
	// The file holds the audit log, who the users are and the hashes of
	// their credentials: it is for the hub's own user only. SQLite gives
	// the files it keeps next to it (the write-ahead log) the same mode.
	f, err := os.OpenFile(abs, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, fmt.Errorf("sqlite: %w", err)
	}
	if err := errors.Join(f.Chmod(0o600), f.Close()); err != nil {
		return nil, fmt.Errorf("sqlite: %w", err)
	}
	// A connection string with more than one statement in a pragma is
	// refused by the driver.
	sqlitedriver.StrictPragmas(true)

	write, err := sql.Open("sqlite", dsn(abs, false))
	if err != nil {
		return nil, fmt.Errorf("sqlite: open: %w", err)
	}
	write.SetMaxOpenConns(1)
	s := &Store{write: write}
	if err := s.migrate(ctx, fsys); err != nil {
		_ = write.Close()
		return nil, err
	}
	read, err := sql.Open("sqlite", dsn(abs, true))
	if err != nil {
		_ = write.Close()
		return nil, fmt.Errorf("sqlite: open for reading: %w", err)
	}
	read.SetMaxOpenConns(readers)
	s.read = read
	if err := s.write.PingContext(ctx); err != nil {
		_ = s.Close()
		return nil, fmt.Errorf("sqlite: %w", err)
	}
	if err := s.Ping(ctx); err != nil {
		_ = s.Close()
		return nil, err
	}
	if err := store.CheckTableClasses(ctx, s); err != nil {
		_ = s.Close()
		return nil, err
	}
	return s, nil
}

func (s *Store) migrate(ctx context.Context, fsys fs.FS) error {
	dir, err := fs.Sub(fsys, "migrations")
	if err != nil {
		return fmt.Errorf("sqlite: migrations: %w", err)
	}
	provider, err := goose.NewProvider(goose.DialectSQLite3, s.write, dir)
	if err != nil {
		return fmt.Errorf("sqlite: migrations: %w", err)
	}
	// A database that a newer version migrated is refused: this version
	// would not know what its rows mean.
	has, err := provider.GetDBVersion(ctx)
	if err != nil {
		return fmt.Errorf("sqlite: migrations: %w", err)
	}
	known := provider.ListSources()
	if knows := known[len(known)-1].Version; has > knows {
		return fmt.Errorf("sqlite: %w", store.NewerSchema(has, knows))
	}
	if _, err := provider.Up(ctx); err != nil {
		return fmt.Errorf("sqlite: migrate: %w", err)
	}
	return nil
}

// Read runs fn in a read transaction on a connection that cannot write.
func (s *Store) Read(ctx context.Context, fn func(store.Queries) error) error {
	return run(ctx, s.read, fn)
}

// Observe makes o told the times of every write from now on. It is called
// once, before the store is shared; nil stops the telling.
func (s *Store) Observe(o store.WriteObserver) { s.observer = o }

// Write runs fn in a transaction on the one connection that writes. The
// wait for that connection and the time the transaction holds it are told
// to the observer; what is committed and acknowledged is the same with one
// or without.
func (s *Store) Write(ctx context.Context, fn func(store.Queries) error) error {
	asked := time.Now()
	tx, err := s.write.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("sqlite: begin: %w", err)
	}
	began := time.Now()
	if s.observer != nil {
		s.observer.WriterWaited(began.Sub(asked))
	}
	if err := fn(queries{q: db.New(tx)}); err != nil {
		_ = tx.Rollback()
		return err
	}
	err = tx.Commit()
	if s.observer != nil {
		s.observer.Committed(time.Since(began))
	}
	if err != nil {
		return fmt.Errorf("sqlite: commit: %w", err)
	}
	return nil
}

// emptyLogWait is how long EmptyLog, which holds the writer, waits for the
// reads that still need the log.
const emptyLogWait = 500 * time.Millisecond

// EmptyLog folds the write-ahead log into the database file and cuts it to
// nothing. SQLite does the first by itself as the log grows and never the
// second while the store is open, so what was deleted and overwritten in
// the file stays readable in the log. A read in progress that needs the log
// keeps it as it is, which is no error: the next call finds it.
func (s *Store) EmptyLog(ctx context.Context) error {
	conn, err := s.write.Conn(ctx)
	if err != nil {
		return fmt.Errorf("sqlite: empty the log: %w", err)
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, fmt.Sprintf("PRAGMA busy_timeout(%d)", emptyLogWait.Milliseconds())); err != nil {
		return fmt.Errorf("sqlite: empty the log: %w", err)
	}
	// The connection is the writer's only one: it gets its own wait back
	// also when ctx has ended.
	defer func() {
		_, _ = conn.ExecContext(context.WithoutCancel(ctx), fmt.Sprintf("PRAGMA busy_timeout(%d)", busyTimeout.Milliseconds()))
	}()
	var busy, frames, folded int
	if err := conn.QueryRowContext(ctx, "PRAGMA wal_checkpoint(TRUNCATE)").Scan(&busy, &frames, &folded); err != nil {
		return fmt.Errorf("sqlite: empty the log: %w", err)
	}
	return nil
}

func run(ctx context.Context, pool *sql.DB, fn func(store.Queries) error) error {
	tx, err := pool.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("sqlite: begin: %w", err)
	}
	if err := fn(queries{q: db.New(tx)}); err != nil {
		_ = tx.Rollback()
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("sqlite: commit: %w", err)
	}
	return nil
}

// Ping reports whether the database file can be read: one query of its
// schema on a read connection. It never asks for the writer, so a long
// write does not make the hub's readiness probe fail behind it (in WAL mode
// a read does not wait for the writer). Open checks the writer once.
func (s *Store) Ping(ctx context.Context) error {
	var tables int
	if err := s.read.QueryRowContext(ctx, `SELECT count(*) FROM sqlite_master`).Scan(&tables); err != nil {
		return fmt.Errorf("sqlite: %w", err)
	}
	return nil
}

// TableClasses returns the recorded class of every table.
func (s *Store) TableClasses(ctx context.Context) ([]store.TableClass, error) {
	rows, err := db.New(s.read).ListTableClasses(ctx)
	if err != nil {
		return nil, fmt.Errorf("sqlite: %w", err)
	}
	out := make([]store.TableClass, len(rows))
	for i, r := range rows {
		out[i] = store.TableClass(r)
	}
	return out, nil
}

// Tables returns the tables of the schema. Those SQLite keeps for itself
// (sqlite_sequence and the like) are not the hub's and are left out.
func (s *Store) Tables(ctx context.Context) ([]string, error) {
	rows, err := s.read.QueryContext(ctx, `SELECT name FROM sqlite_master WHERE type = 'table' AND name NOT LIKE 'sqlite\_%' ESCAPE '\' ORDER BY name`)
	if err != nil {
		return nil, fmt.Errorf("sqlite: %w", err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, fmt.Errorf("sqlite: %w", err)
		}
		out = append(out, name)
	}
	return out, rows.Err()
}

// Close closes the readers, then the writer.
func (s *Store) Close() error {
	var errs []error
	if s.read != nil {
		errs = append(errs, s.read.Close())
	}
	errs = append(errs, s.write.Close())
	return errors.Join(errs...)
}

// The result codes of SQLite for a broken uniqueness rule.
const (
	constraintPrimaryKey = 1555
	constraintUnique     = 2067
)

// wrap turns the driver's errors into the store's.
func wrap(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, sql.ErrNoRows) {
		return store.ErrNotFound
	}
	var se *sqlitedriver.Error
	if errors.As(err, &se) && (se.Code() == constraintUnique || se.Code() == constraintPrimaryKey) {
		return store.ErrConflict
	}
	return fmt.Errorf("sqlite: %w", err)
}
