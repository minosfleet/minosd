package postgres

import (
	"context"
	"testing"

	"github.com/minosfleet/minosd/internal/store/postgres/pgtest"
)

// server is the PostgreSQL server of the tests (package pgtest).
type server struct{ *pgtest.Server }

func (s server) database(t *testing.T, settings ...string) string { return s.Database(t, settings...) }

// testServer returns the server of the tests, and skips the test when there
// is none, unless one is required.
func testServer(t *testing.T) server { return server{pgtest.Get(t)} }

// openTemp opens a store in a new database; it is closed when the test ends.
func openTemp(t *testing.T) (*Store, string) {
	t.Helper()
	dsn := testServer(t).database(t)
	s, err := Open(context.Background(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s, dsn
}
