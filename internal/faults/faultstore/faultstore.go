// Package faultstore wraps a store.Store so that a test can make one step
// of the store fail: the beginning of a transaction, one statement in it, or
// its commit. The error has the form the SQLite store returns for the same
// failure, with an error of the SQLite driver inside, so the code under test
// handles it as it would in production.
//
// It is for tests only. A test of package faults fails when a package that
// is not a test imports it.
//
// The sweep of SQLite's own test suite is built on it: run an operation
// with the fault at step 1, then 2, 3, ... until the operation runs with no
// fault fired, and after each failed run hold that the caller was told and
// that nothing half-written is visible.
package faultstore

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	sqlitedriver "modernc.org/sqlite"
	sqlitevfs "modernc.org/sqlite/vfs"

	"github.com/minosfleet/minosd/internal/store"
)

// Class is what kind of failure a fault is.
type Class int

const (
	// Busy: the database is locked by another connection past the busy
	// timeout (SQLITE_BUSY).
	Busy Class = iota + 1
	// Full: the disk or the database is full (SQLITE_FULL).
	Full
	// IO: the operating system failed a read or a write (SQLITE_IOERR).
	IO
	// Cancelled: the caller's context ended during the step.
	Cancelled
)

// Classes is every class, for tests that run each.
var Classes = []Class{Busy, Full, IO, Cancelled}

func (c Class) String() string {
	switch c {
	case Busy:
		return "busy"
	case Full:
		return "full"
	case IO:
		return "io"
	case Cancelled:
		return "cancelled"
	}
	return fmt.Sprintf("class(%d)", int(c))
}

// Point is where in a transaction a step is.
type Point int

const (
	// Begin: a read transaction is begun.
	Begin Point = iota + 1
	// BeginWrite: a write transaction is begun (BEGIN IMMEDIATE).
	BeginWrite
	// Statement: one query of store.Queries.
	Statement
	// Commit: a write transaction is committed. The kit fails it before
	// the real commit, by an error from the transaction's function, so the
	// store rolls the transaction back: it models a commit that failed and
	// wrote nothing. SQLite itself may instead leave a transaction open
	// after a failed commit (SQLITE_BUSY); the store's own path for a commit
	// that fails is not exercised by the kit.
	Commit
)

func (p Point) String() string {
	switch p {
	case Begin:
		return "begin"
	case BeginWrite:
		return "begin a write"
	case Statement:
		return "statement"
	case Commit:
		return "commit"
	}
	return fmt.Sprintf("point(%d)", int(p))
}

// Codes are the primary result codes of SQLite for the classes that come
// from the database.
const (
	codeBusy = 5
	codeFull = 13
	codeIO   = 10
)

var (
	driverOnce sync.Once
	driverErrs map[Class]error
	driverErr  error
)

// DriverError returns an error of the SQLite driver of the class, made by
// the driver itself: the kit provokes each once per process, in a temporary
// directory, so the error is the driver's own type with the driver's own
// code and text. Cancelled is the context's error, as the driver returns
// it.
func DriverError(c Class) (error, error) {
	if c == Cancelled {
		return context.Canceled, nil
	}
	driverOnce.Do(func() { driverErrs, driverErr = provoke() })
	if driverErr != nil {
		return nil, driverErr
	}
	e, ok := driverErrs[c]
	if !ok {
		return nil, fmt.Errorf("faultstore: no error of the class %s", c)
	}
	return e, nil
}

// At returns the error the SQLite store returns for a failure of the class
// at the point: the driver's error wrapped as the store wraps it.
func At(c Class, p Point) (error, error) {
	e, err := DriverError(c)
	if err != nil {
		return nil, err
	}
	switch p {
	case Begin, BeginWrite:
		return fmt.Errorf("sqlite: begin: %w", e), nil
	case Commit:
		return fmt.Errorf("sqlite: commit: %w", e), nil
	default:
		return fmt.Errorf("sqlite: %w", e), nil
	}
}

func provoke() (map[Class]error, error) {
	dir, err := os.MkdirTemp("", "faultstore-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	out := map[Class]error{}
	open := func(name string, pragmas ...string) (*sql.DB, error) {
		q := url.Values{}
		for _, p := range pragmas {
			q.Add("_pragma", p)
		}
		q.Set("_txlock", "immediate")
		db, err := sql.Open("sqlite", (&url.URL{Scheme: "file", Path: filepath.ToSlash(filepath.Join(dir, name)), RawQuery: q.Encode()}).String())
		if err != nil {
			return nil, err
		}
		db.SetMaxOpenConns(1)
		return db, nil
	}
	want := func(c Class, code int, err error) error {
		var se *sqlitedriver.Error
		if !errors.As(err, &se) || se.Code()&0xff != code {
			return fmt.Errorf("faultstore: provoking %s gave %v, not an error of the driver with the code %d", c, err, code)
		}
		out[c] = se
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	// Busy: one connection holds the write lock, another asks for it and
	// does not wait.
	holder, err := open("busy.db")
	if err != nil {
		return nil, err
	}
	defer holder.Close()
	if _, err := holder.ExecContext(ctx, "CREATE TABLE t (x)"); err != nil {
		return nil, err
	}
	tx, err := holder.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback() }()
	other, err := open("busy.db", "busy_timeout(0)")
	if err != nil {
		return nil, err
	}
	defer other.Close()
	_, err = other.BeginTx(ctx, nil)
	if err := want(Busy, codeBusy, err); err != nil {
		return nil, err
	}

	// Full: a database that may not grow past a few pages.
	full, err := open("full.db")
	if err != nil {
		return nil, err
	}
	defer full.Close()
	if _, err := full.ExecContext(ctx, "CREATE TABLE t (x)"); err != nil {
		return nil, err
	}
	if _, err := full.ExecContext(ctx, "PRAGMA max_page_count = 3"); err != nil {
		return nil, err
	}
	_, err = full.ExecContext(ctx, "INSERT INTO t VALUES (zeroblob(100000))")
	if err := want(Full, codeFull, err); err != nil {
		return nil, err
	}

	// IO: a database whose file system fails every read.
	name, vfs, err := sqlitevfs.New(failingFS{})
	if err != nil {
		return nil, err
	}
	defer vfs.Close()
	broken, err := sql.Open("sqlite", "file:broken.db?vfs="+name)
	if err != nil {
		return nil, err
	}
	defer broken.Close()
	_, err = broken.ExecContext(ctx, "SELECT count(*) FROM sqlite_master")
	if err := want(IO, codeIO, err); err != nil {
		return nil, err
	}
	return out, nil
}

// failingFS has one file of any name, which can be opened and sought in and
// fails every read, as a disk that fails does.
type failingFS struct{}

func (failingFS) Open(string) (fs.File, error) { return failingFile{}, nil }

type failingFile struct{}

var errDisk = errors.New("faultstore: the disk failed this read")

func (failingFile) Stat() (fs.FileInfo, error)           { return failingInfo{}, nil }
func (failingFile) Read([]byte) (int, error)             { return 0, errDisk }
func (failingFile) ReadAt([]byte, int64) (int, error)    { return 0, errDisk }
func (failingFile) Seek(off int64, _ int) (int64, error) { return off, nil }
func (failingFile) Close() error                         { return nil }

type failingInfo struct{}

func (failingInfo) Name() string       { return "broken.db" }
func (failingInfo) Size() int64        { return 1 << 20 }
func (failingInfo) Mode() fs.FileMode  { return 0o600 }
func (failingInfo) ModTime() time.Time { return time.Time{} }
func (failingInfo) IsDir() bool        { return false }
func (failingInfo) Sys() any           { return nil }

// Store is a store.Store that fails one step when armed.
type Store struct {
	store.Store

	mu       sync.Mutex
	steps    int // counted since the last Arm
	failAt   int // 0: not armed; -1: armed for the next step at failNext
	failNext Point
	class    Class
	fired    *Step
	log      []Step // every step since the last Arm or Disarm
	tx       int
	onCommit func()
}

// Step is one step through the wrapper.
type Step struct {
	N     int
	Point Point
	// Class is the class of the fault, on the step that failed.
	Class Class
	// Tx numbers the transaction the step is in, from 1 since the last
	// Arm or Disarm; Write says that it is a write. Both are right only
	// while transactions do not overlap.
	Tx    int
	Write bool
	// Query is the method of store.Queries, for a statement.
	Query string
}

var _ store.Store = (*Store)(nil)

// Wrap returns s, wrapped, with no fault armed.
func Wrap(s store.Store) *Store { return &Store{Store: s} }

// Arm makes the n-th step from now fail with the class, once. n counts from
// 1; every Read, Write, statement and commit through the wrapper is a step.
// Arm checks that the kit can make the class's error.
func (s *Store) Arm(n int, c Class) error {
	if n < 1 {
		return errors.New("faultstore: a step counts from 1")
	}
	if _, err := At(c, Statement); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.steps, s.failAt, s.class, s.fired = 0, n, c, nil
	s.log, s.tx = nil, 0
	return nil
}

// Disarm takes back a fault that has not fired, and starts counting again.
func (s *Store) Disarm() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.steps, s.failAt, s.fired = 0, 0, nil
	s.log, s.tx = nil, 0
}

// Fired returns the step that failed since the last Arm, if one did.
func (s *Store) Fired() (Step, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.fired == nil {
		return Step{}, false
	}
	return *s.fired, true
}

// Steps returns how many steps ran since the last Arm or Disarm.
func (s *Store) Steps() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.steps
}

// OnCommit sets fn to be called after every write transaction that the
// database committed, before Write returns; nil for none.
func (s *Store) OnCommit(fn func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.onCommit = fn
}

// step counts one step and returns the error of the fault when it is the
// armed one.
func (s *Store) step(p Point, query string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.steps++
	if p == Begin || p == BeginWrite {
		s.tx++
	}
	st := Step{N: s.steps, Point: p, Tx: s.tx, Query: query}
	st.Write = p == BeginWrite || p == Commit || (len(s.log) > 0 && s.log[len(s.log)-1].Tx == s.tx && s.log[len(s.log)-1].Write)
	s.log = append(s.log, st)
	switch {
	case s.failAt == -1 && p == s.failNext:
	case s.failAt <= 0 || s.steps != s.failAt:
		return nil
	}
	s.failAt = 0
	st.Class = s.class
	s.fired = &st
	err, mkErr := At(s.class, p)
	if mkErr != nil {
		// Arm checked that the error can be made; it cannot fail here.
		return mkErr
	}
	return err
}

// Read is the inner Read, with its beginning and each statement a step.
func (s *Store) Read(ctx context.Context, fn func(store.Queries) error) error {
	if err := s.step(Begin, ""); err != nil {
		return err
	}
	return s.Store.Read(ctx, func(q store.Queries) error { return fn(queries{q: q, s: s}) })
}

// Write is the inner Write, with its beginning, each statement and its
// commit a step. A failed commit is made before the real one, as an error
// of fn: the store rolls fn's work back and the caller is told (see
// Commit).
func (s *Store) Write(ctx context.Context, fn func(store.Queries) error) error {
	if err := s.step(BeginWrite, ""); err != nil {
		return err
	}
	err := s.Store.Write(ctx, func(q store.Queries) error {
		if err := fn(queries{q: q, s: s}); err != nil {
			return err
		}
		return s.step(Commit, "")
	})
	if err != nil {
		return err
	}
	s.mu.Lock()
	hook := s.onCommit
	s.mu.Unlock()
	if hook != nil {
		hook()
	}
	return nil
}

// queries is store.Queries with every statement a step; its methods are in
// queries_gen.go.
type queries struct {
	q store.Queries
	s *Store
}

// Dump returns every row of every table of the SQLite database file at
// path, as text that is equal for equal contents: what a test compares
// before and after a run that failed. Tables named in skip are left out.
// It opens the file with a connection of its own that cannot write.
func Dump(ctx context.Context, path string, skip ...string) (string, error) {
	q := url.Values{}
	q.Add("_pragma", "query_only(1)")
	q.Add("_pragma", "busy_timeout(5000)")
	db, err := sql.Open("sqlite", (&url.URL{Scheme: "file", Path: filepath.ToSlash(path), RawQuery: q.Encode()}).String())
	if err != nil {
		return "", err
	}
	defer db.Close()
	var tables []string
	rows, err := db.QueryContext(ctx, `SELECT name FROM sqlite_master WHERE type = 'table' AND name NOT LIKE 'sqlite\_%' ESCAPE '\' ORDER BY name`)
	if err != nil {
		return "", err
	}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			rows.Close()
			return "", err
		}
		if !slices.Contains(skip, name) {
			tables = append(tables, name)
		}
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return "", err
	}
	var out strings.Builder
	for _, table := range tables {
		rows, err := db.QueryContext(ctx, `SELECT * FROM "`+strings.ReplaceAll(table, `"`, `""`)+`"`)
		if err != nil {
			return "", err
		}
		cols, err := rows.Columns()
		if err != nil {
			rows.Close()
			return "", err
		}
		var lines []string
		for rows.Next() {
			vals := make([]any, len(cols))
			ptrs := make([]any, len(cols))
			for i := range vals {
				ptrs[i] = &vals[i]
			}
			if err := rows.Scan(ptrs...); err != nil {
				rows.Close()
				return "", err
			}
			var b strings.Builder
			for i, v := range vals {
				if b.Len() > 0 {
					b.WriteString(" ")
				}
				if raw, ok := v.([]byte); ok {
					fmt.Fprintf(&b, "%s=%x", cols[i], raw)
				} else {
					fmt.Fprintf(&b, "%s=%v", cols[i], v)
				}
			}
			lines = append(lines, b.String())
		}
		if err := errors.Join(rows.Err(), rows.Close()); err != nil {
			return "", err
		}
		slices.Sort(lines)
		fmt.Fprintf(&out, "%s: %d rows\n", table, len(lines))
		for _, l := range lines {
			out.WriteString("  " + l + "\n")
		}
	}
	return out.String(), nil
}

// ArmNext makes the next step at the point fail with the class, once:
// ArmNext(Commit, c) fails the next commit, after the write ran.
func (s *Store) ArmNext(p Point, c Class) error {
	if _, err := At(c, p); err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.steps, s.failAt, s.failNext, s.class, s.fired = 0, -1, p, c, nil
	s.log, s.tx = nil, 0
	return nil
}

// Log returns every step since the last Arm or Disarm. A run with no fault
// armed (after Disarm) gives the map of a call's steps: which transaction
// each is in and which query it runs.
func (s *Store) Log() []Step {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.log)
}
