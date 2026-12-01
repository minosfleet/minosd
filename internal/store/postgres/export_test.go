package postgres

import "testing"

// OpenTemp is openTemp for the tests of package postgres_test, which may
// import packages that import this one.
func OpenTemp(t *testing.T) (*Store, string) { return openTemp(t) }
