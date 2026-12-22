// Package postgres is the PostgreSQL dialect of the hub's store: a database
// on a server, which several replicas of the hub can share. The driver is
// pgx, through database/sql, so that the code sqlc generates has the shape of
// the SQLite dialect's.
//
// Writes do not overlap, within one process or across replicas. Every write
// transaction first takes a transaction-level advisory lock that is the same
// for every replica of the database (pg_advisory_xact_lock), and the server
// releases it when the transaction ends. Writes run at READ COMMITTED,
// whatever the database's default, so that they see what the previous holder
// of the lock committed. Within a process, one write at a time waits for that
// lock, so that waiting writes do not hold connections.
// Reads run in read-only REPEATABLE READ transactions: one consistent view, in
// which the server refuses a write.
package postgres

import (
	"context"
	"database/sql"
	"embed"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"strings"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"
	"github.com/pressly/goose/v3/lock"

	"github.com/minosfleet/minosd/internal/store"
	"github.com/minosfleet/minosd/internal/store/postgres/db"
)

//go:embed migrations/*.sql
var migrations embed.FS

const (
	// conns is the most connections the store opens to the server.
	conns = 16

	// writeLock is the key of the advisory lock every write transaction
	// takes. The lock goose holds while it migrates has another key
	// (lock.DefaultLockID).
	writeLock int64 = 0x6d696e6f73640001 // "minosd", then 1

	// idleInTransaction is the default idle_in_transaction_session_timeout
	// of the store's sessions.
	idleInTransaction = "60s"

	// migrateWait is how long a replica that starts while another migrates
	// waits for it, in seconds, asking once a second.
	migrateWait = 300
)

// firstAnswer is how long the server may take to give its first answer when
// the store is opened, unless connect_timeout is longer. A variable, so that
// a test can shorten it.
var firstAnswer = 30 * time.Second

// Store is a store.Store in a PostgreSQL database.
type Store struct {
	db *sql.DB

	// writing holds one token while a write of this process runs or waits
	// for the lock of the database.
	writing chan struct{}

	// observer is told the times of every write; nil for none. Set by
	// Observe before the store is shared.
	observer store.WriteObserver
}

var _ store.Store = (*Store)(nil)

// OpenFile opens the database named by the connection string in the file at
// path, and brings its schema up to date. The file holds the string and
// nothing else; space around it is ignored. The string may hold a password,
// so it is read from a file and never repeated in an error.
func OpenFile(ctx context.Context, path string) (*Store, error) {
	return OpenFiles(ctx, Files{DSN: path})
}

// Files names the files the store's connection is read from. DSN is
// required; Password and User are optional, each a file that holds that one
// value, as a Kubernetes Secret mounted as files gives it.
type Files struct {
	DSN      string
	Password string
	User     string
}

// OpenFiles opens the database the files name and brings its schema up to
// date. The password and the user of their own files go to the connection
// as they are, never through the text of the connection string, so that
// no character of theirs needs quoting. A password file is refused when the
// connection string already gives a password: one place for it. Every file
// is read once, here; a changed password takes a restart. No value of a file
// is ever repeated in an error.
func OpenFiles(ctx context.Context, f Files) (*Store, error) {
	b, err := os.ReadFile(f.DSN)
	if err != nil {
		// The error names the path, never the content.
		return nil, fmt.Errorf("postgres: read the connection string file: %w", err)
	}
	dsn := strings.TrimSpace(string(b))
	if dsn == "" {
		return nil, fmt.Errorf("postgres: the connection string file %s is empty", f.DSN)
	}
	var c credentials
	if f.Password != "" {
		v, err := readValueFile(f.Password, "password")
		if err != nil {
			return nil, err
		}
		c.password = &v
	}
	if f.User != "" {
		v, err := readValueFile(f.User, "user")
		if err != nil {
			return nil, err
		}
		c.user = v
	}
	return open(ctx, dsn, c, migrations)
}

// maxValueFile bounds a password or user file: no credential is near it.
const maxValueFile = 64 << 10

// readValueFile reads a file that holds one value: a password or a user
// name. Only one line end at its end is taken off ("\n" or "\r\n", as
// an editor or echo leaves it); spaces and every other character are the
// value's, since a password may have them. An empty value is refused, and so
// is a NUL byte, which the server's protocol cannot carry. Errors name the
// path and what is wrong, never a byte of the content.
func readValueFile(path, what string) (string, error) {
	fh, err := os.Open(path)
	if err != nil {
		return "", fmt.Errorf("postgres: read the %s file: %w", what, err)
	}
	defer fh.Close()
	b, err := io.ReadAll(io.LimitReader(fh, maxValueFile+1))
	if err != nil {
		return "", fmt.Errorf("postgres: read the %s file %s: %w", what, path, err)
	}
	if len(b) > maxValueFile {
		return "", fmt.Errorf("postgres: the %s file %s is larger than %d bytes: it is not one %s", what, path, maxValueFile, what)
	}
	v := string(b)
	if t, ok := strings.CutSuffix(v, "\r\n"); ok {
		v = t
	} else {
		v = strings.TrimSuffix(v, "\n")
	}
	switch {
	case v == "":
		return "", fmt.Errorf("postgres: the %s file %s is empty", what, path)
	case strings.IndexByte(v, 0) >= 0:
		return "", fmt.Errorf("postgres: the %s file %s holds a NUL byte, which no %s sent to the server can carry (the content is not shown)", what, path, what)
	}
	return v, nil
}

// credentials are what the files besides the connection string give: a
// password when one was given (it may not be empty), and a user.
type credentials struct {
	password *string
	user     string
}

// Open opens the database the connection string names (a URL or key=value
// pairs, as libpq reads them) and brings its schema up to date. It refuses a
// schema with a table that has no class.
func Open(ctx context.Context, dsn string) (*Store, error) {
	return open(ctx, dsn, credentials{}, migrations)
}

// passwordsFromTheEnvironment are the variables of the environment that pgx
// takes a password from when the connection string gives none, with what to
// do instead. A value there can be read by whoever can read the process's
// environment: /proc/<pid>/environ, the pod's description in Kubernetes, a
// crash dump. The connection string comes from a file for that reason, so
// the store does not open while either is set, even empty.
var passwordsFromTheEnvironment = []struct{ name, instead string }{
	{"PGPASSWORD", "put the password in a file named by store-password-file, in the connection string file, or in a password file named by passfile= in that string or by PGPASSFILE"},
	{"PGSSLPASSWORD", "put the password of the client key as sslpassword= in the connection string file"},
}

// refusePasswordsFromTheEnvironment names the first such variable that is
// set, never its value.
func refusePasswordsFromTheEnvironment() error {
	for _, v := range passwordsFromTheEnvironment {
		if _, set := os.LookupEnv(v.name); set {
			return fmt.Errorf("postgres: %s is set in the environment of the hub (its value is not shown), "+
				"which the hub does not take a password from: other processes and tools can read it there; %s, and unset %s",
				v.name, v.instead, v.name)
		}
	}
	return nil
}

func open(ctx context.Context, dsn string, c credentials, fsys fs.FS) (*Store, error) {
	cfg, err := connConfig(dsn, c)
	if err != nil {
		return nil, err
	}
	return openConfig(ctx, cfg, fsys)
}

// connConfig reads the connection string and puts the credentials of their
// own files into what it gives.
func connConfig(dsn string, c credentials) (*pgx.ConnConfig, error) {
	if err := refusePasswordsFromTheEnvironment(); err != nil {
		return nil, err
	}
	if strings.TrimSpace(dsn) == "" {
		// pgx would fill an empty string from the environment and the
		// defaults: the hub names its database.
		return nil, errors.New("postgres: the connection string is empty")
	}
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		// pgx's message quotes the string, with the password masked only
		// where it recognises one: it is not passed on.
		return nil, errors.New("postgres: the connection string cannot be read (it is not repeated here: it may hold a password)")
	}
	if c.password != nil {
		// pgx has filled Password from the string, or from a password
		// file the string, PGPASSFILE or the default ~/.pgpass names; it
		// cannot tell which. Either way there would be two passwords.
		if cfg.Password != "" {
			return nil, errors.New("postgres: a password file is given, and the connection string already gives a password " +
				"(as password=, in its URL, or through a password file it, PGPASSFILE or ~/.pgpass names; neither is shown): " +
				"give the password in one place, and remove it from the connection string")
		}
		cfg.Password = *c.password
	}
	if c.user != "" {
		// The fallback hosts of a string with several share User and
		// Password: they are fields of the one configuration.
		cfg.User = c.user
	}
	return cfg, nil
}

// openConfig connects with cfg and brings the schema up to date.
func openConfig(ctx context.Context, cfg *pgx.ConnConfig, fsys fs.FS) (*Store, error) {
	if _, ok := cfg.RuntimeParams["application_name"]; !ok {
		cfg.RuntimeParams["application_name"] = "minosd"
	}
	// A replica stuck in the middle of a write holds the write lock of
	// every replica. The server ends a session that has been idle inside a
	// transaction this long, which releases the lock; a transaction of the
	// hub does not wait on anything outside the database for nearly as
	// long. The connection string may set another value.
	if _, ok := cfg.RuntimeParams["idle_in_transaction_session_timeout"]; !ok {
		cfg.RuntimeParams["idle_in_transaction_session_timeout"] = idleInTransaction
	}
	conn := stdlib.OpenDB(*cfg)
	conn.SetMaxOpenConns(conns)
	conn.SetMaxIdleConns(conns)
	conn.SetConnMaxIdleTime(5 * time.Minute)
	conn.SetConnMaxLifetime(time.Hour)
	s := &Store{db: conn, writing: make(chan struct{}, 1)}
	// A server that takes the connection and says nothing (a proxy whose
	// backend is gone) would hold the start for ever, also after the database
	// is back: the start fails, and whatever runs the hub starts it again.
	first, cancel := context.WithTimeout(ctx, max(firstAnswer, cfg.ConnectTimeout))
	err := s.Ping(first)
	cancel()
	if err != nil {
		_ = conn.Close()
		return nil, err
	}
	if err := s.migrate(ctx, fsys); err != nil {
		_ = conn.Close()
		return nil, err
	}
	if err := store.CheckTableClasses(ctx, s); err != nil {
		_ = conn.Close()
		return nil, err
	}
	return s, nil
}

// migrate applies the migrations that are not applied yet. Replicas that
// start together migrate one after the other: goose holds a session-level
// advisory lock while it works.
func (s *Store) migrate(ctx context.Context, fsys fs.FS) error {
	dir, err := fs.Sub(fsys, "migrations")
	if err != nil {
		return fmt.Errorf("postgres: migrations: %w", hide(err))
	}
	locker, err := lock.NewPostgresSessionLocker(lock.WithLockTimeout(1, migrateWait))
	if err != nil {
		return fmt.Errorf("postgres: migrations: %w", hide(err))
	}
	provider, err := goose.NewProvider(goose.DialectPostgres, s.db, dir, goose.WithSessionLocker(locker))
	if err != nil {
		return fmt.Errorf("postgres: migrations: %w", hide(err))
	}
	// A database that a newer version migrated is refused: this version
	// would not know what its rows mean.
	has, err := provider.GetDBVersion(ctx)
	if err != nil {
		return fmt.Errorf("postgres: migrations: %w", hide(err))
	}
	known := provider.ListSources()
	if knows := known[len(known)-1].Version; has > knows {
		return fmt.Errorf("postgres: %w", store.NewerSchema(has, knows))
	}
	if _, err := provider.Up(ctx); err != nil {
		return fmt.Errorf("postgres: migrate: %w", hide(err))
	}
	return nil
}

// Read runs fn in a read-only transaction that sees one snapshot.
func (s *Store) Read(ctx context.Context, fn func(store.Queries) error) error {
	return s.run(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true}, nil, fn)
}

// Observe makes o told the times of every write from now on. It is called
// once, before the store is shared; nil stops the telling.
func (s *Store) Observe(o store.WriteObserver) { s.observer = o }

// EmptyLog does nothing: the server keeps its own log and drops it as its
// owner set it to.
func (s *Store) EmptyLog(context.Context) error { return nil }

// Write runs fn in a transaction that holds the write lock of the database
// from its first statement to its end. The writer of this dialect is that
// lock: the observer is told how long a write waited for it (its turn in
// this process, the begin, and the lock, which other replicas may hold),
// and how long the transaction held it until the commit returned. What is
// committed and acknowledged is the same with an observer or without.
func (s *Store) Write(ctx context.Context, fn func(store.Queries) error) error {
	asked := time.Now()
	select {
	case s.writing <- struct{}{}:
	case <-ctx.Done():
		return fmt.Errorf("postgres: begin: %w", ctx.Err())
	}
	defer func() { <-s.writing }()
	// READ COMMITTED, whatever the database's default: each statement after
	// the lock must see what the previous holder of the lock committed. A
	// snapshot taken before the lock was granted would not, and the server
	// would refuse the write as a serialisation failure.
	return s.run(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted}, &asked, fn)
}

// run runs fn in a transaction. With asked, the time a write asked to
// write, the transaction takes the write lock first and its times are told
// to the observer.
func (s *Store) run(ctx context.Context, opts *sql.TxOptions, asked *time.Time, fn func(store.Queries) error) error {
	tx, err := s.db.BeginTx(ctx, opts)
	if err != nil {
		return fmt.Errorf("postgres: begin: %w", hide(err))
	}
	var began time.Time
	if asked != nil {
		if _, err := tx.ExecContext(ctx, "SELECT pg_advisory_xact_lock($1)", writeLock); err != nil {
			_ = tx.Rollback()
			return fmt.Errorf("postgres: the write lock: %w", hide(err))
		}
		began = time.Now()
		if s.observer != nil {
			s.observer.WriterWaited(began.Sub(*asked))
		}
	}
	if err := fn(queries{q: db.New(tx)}); err != nil {
		_ = tx.Rollback()
		return err
	}
	err = tx.Commit()
	if asked != nil && s.observer != nil {
		s.observer.Committed(time.Since(began))
	}
	if err != nil {
		return fmt.Errorf("postgres: commit: %w", hide(err))
	}
	return nil
}

// Ping reports whether the server answers.
func (s *Store) Ping(ctx context.Context) error {
	if err := s.db.PingContext(ctx); err != nil {
		return fmt.Errorf("postgres: %w", hide(err))
	}
	return nil
}

// TableClasses returns the recorded class of every table.
func (s *Store) TableClasses(ctx context.Context) ([]store.TableClass, error) {
	rows, err := db.New(s.db).ListTableClasses(ctx)
	if err != nil {
		return nil, fmt.Errorf("postgres: %w", hide(err))
	}
	out := make([]store.TableClass, len(rows))
	for i, r := range rows {
		out[i] = store.TableClass(r)
	}
	return out, nil
}

// Tables returns the tables, partitioned ones included, of the schema the
// hub works in: the first schema of its search path, where the migrations
// create theirs.
func (s *Store) Tables(ctx context.Context) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT c.relname FROM pg_catalog.pg_class c
		JOIN pg_catalog.pg_namespace n ON n.oid = c.relnamespace
		WHERE n.nspname = current_schema() AND c.relkind IN ('r', 'p')
		ORDER BY c.relname`)
	if err != nil {
		return nil, fmt.Errorf("postgres: %w", hide(err))
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return nil, fmt.Errorf("postgres: %w", hide(err))
		}
		out = append(out, name)
	}
	return out, rows.Err()
}

// Close closes the connections.
func (s *Store) Close() error { return s.db.Close() }

// uniqueViolation is the SQLSTATE of a broken uniqueness rule.
const uniqueViolation = "23505"

// wrap turns the driver's errors into the store's. The server's message
// names the rule that was broken; the values of the row are in its detail,
// which the error text does not carry.
func wrap(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, sql.ErrNoRows) {
		return store.ErrNotFound
	}
	var pe *pgconn.PgError
	if errors.As(err, &pe) && pe.Code == uniqueViolation {
		return store.ErrConflict
	}
	return fmt.Errorf("postgres: %w", hide(err))
}

// hide replaces an error of pgx that failed to connect with one that names
// no field of the connection string. pgx's text names the user, the
// database and the host, and its cause may repeat the host (a failed name
// lookup) or the user (the server's refusal of a sign-in); a malformed
// string can put the password in any of those, as in
// postgres://PASSWORD@host/db or postgres://minosd@PASSWORD@host/db. What
// is kept is the kind of failure, and whether the caller's context ended,
// so that errors.Is still tells a cancelled request.
func hide(err error) error {
	var ce *pgconn.ConnectError
	if err == nil || !errors.As(err, &ce) {
		return err
	}
	const text = "could not connect to the database the connection string names (the string is not repeated: it may hold a password)"
	var (
		pe  *pgconn.PgError
		dns *net.DNSError
		ne  net.Error
	)
	switch {
	case errors.Is(err, context.Canceled):
		return fmt.Errorf("%s: %w", text, context.Canceled)
	case errors.Is(err, context.DeadlineExceeded):
		return fmt.Errorf("%s: %w", text, context.DeadlineExceeded)
	case errors.As(err, &pe):
		return fmt.Errorf("%s: the server refused it, SQLSTATE %s", text, pe.Code)
	case errors.As(err, &dns):
		return fmt.Errorf("%s: the host name could not be resolved", text)
	case errors.Is(err, syscall.ECONNREFUSED):
		return fmt.Errorf("%s: the connection was refused", text)
	case errors.As(err, &ne) && ne.Timeout():
		return fmt.Errorf("%s: it timed out", text)
	}
	return errors.New(text)
}
