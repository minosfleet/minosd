// Package pgtest gives tests a PostgreSQL server: the one make
// store-postgres-test starts in a container and names in
// MINOSD_TEST_POSTGRES_DSN_FILE. A test without it is skipped, unless
// MINOSD_REQUIRE_POSTGRES is set. Only tests import this package.
package pgtest

import (
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"fmt"
	"net/url"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
)

const (
	// envDSNFile names a file with the connection string, as a URL, of a
	// superuser of a PostgreSQL server that is there for tests only. make
	// store-postgres-test starts one in a container and sets it.
	envDSNFile = "MINOSD_TEST_POSTGRES_DSN_FILE"
	// envRequire makes a missing server a failure instead of a skip.
	envRequire = "MINOSD_REQUIRE_POSTGRES"

	// hubRole is the role the stores of the tests connect as: no superuser,
	// no right to create databases or roles, the owner of its database. It
	// is what an installation gives the hub.
	hubRole = "minosd_hub"
)

// Server is the PostgreSQL server of the tests.
type Server struct {
	admin    *sql.DB
	base     url.URL // the admin's URL, without its user and database
	password string  // of hubRole, made for this run
	created  atomic.Int64
}

var (
	serverOnce sync.Once
	theServer  *Server
	serverErr  error
)

// Get returns the server of the tests, and skips the test when there
// is none, unless one is required.
func Get(t testing.TB) *Server {
	t.Helper()
	path := os.Getenv(envDSNFile)
	if path == "" {
		if os.Getenv(envRequire) != "" {
			t.Fatalf("%s is set but %s is not: the PostgreSQL tests have no server", envRequire, envDSNFile)
		}
		t.Skipf("no PostgreSQL server for tests: %s names none (make store-postgres-test starts one)", envDSNFile)
	}
	serverOnce.Do(func() { theServer, serverErr = connectServer(path) })
	if serverErr != nil {
		t.Fatal(serverErr)
	}
	return theServer
}

func connectServer(path string) (*Server, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("the server of the tests: %w", err)
	}
	u, err := url.Parse(strings.TrimSpace(string(b)))
	if err != nil || (u.Scheme != "postgres" && u.Scheme != "postgresql") {
		return nil, fmt.Errorf("the server of the tests: %s must hold a postgres:// URL", path)
	}
	cfg, err := pgx.ParseConfig(u.String())
	if err != nil {
		return nil, fmt.Errorf("the server of the tests: the URL in %s cannot be read", path)
	}
	admin := stdlib.OpenDB(*cfg)
	if err := admin.Ping(); err != nil {
		return nil, fmt.Errorf("the server of the tests does not answer: %w", err)
	}
	pw := make([]byte, 16)
	if _, err := rand.Read(pw); err != nil {
		return nil, err
	}
	s := &Server{admin: admin, base: *u, password: hex.EncodeToString(pw)}
	s.base.User, s.base.Path = nil, "/"
	var exists bool
	if err := admin.QueryRow(`SELECT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = $1)`, hubRole).Scan(&exists); err != nil {
		return nil, err
	}
	// The password is hex: it needs no quoting beyond the quotes.
	statement := "CREATE ROLE " + hubRole + " LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE PASSWORD '" + s.password + "'"
	if exists {
		statement = "ALTER ROLE " + hubRole + " PASSWORD '" + s.password + "'"
	}
	if _, err := admin.Exec(statement); err != nil {
		return nil, fmt.Errorf("the role of the hub: %w", err)
	}
	return s, nil
}

// Database creates an empty database owned by the hub's role, dropped when
// the test ends, and returns the connection string of the hub's role to it.
// Each setting ("name = 'value'") becomes a default of the database, as an
// administrator sets one with ALTER DATABASE ... SET; the sessions of the
// stores opened afterwards start with it.
func (s *Server) Database(t testing.TB, settings ...string) string {
	t.Helper()
	name := fmt.Sprintf("minosd_test_%d_%d", os.Getpid(), s.created.Add(1))
	if _, err := s.admin.Exec("CREATE DATABASE " + name + " OWNER " + hubRole); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := s.admin.Exec("DROP DATABASE " + name + " WITH (FORCE)"); err != nil {
			t.Errorf("drop the database of the test: %v", err)
		}
	})
	for _, setting := range settings {
		if _, err := s.admin.Exec("ALTER DATABASE " + name + " SET " + setting); err != nil {
			t.Fatal(err)
		}
	}
	u := s.base
	u.User = url.UserPassword(hubRole, s.password)
	u.Path = "/" + name
	return u.String()
}
