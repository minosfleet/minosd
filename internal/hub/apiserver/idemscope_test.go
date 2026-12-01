package apiserver

import (
	"regexp"
	"strings"
	"testing"
)

// TestIdemScopeIsTextEveryDialectStores: the scope of an Idempotency-Key is
// stored as text, and PostgreSQL refuses a NUL byte in text. Whatever the
// caller's name holds, the scope is 64 lower-case hexadecimal digits, and
// callers and operations that differ have scopes that differ.
func TestIdemScopeIsTextEveryDialectStores(t *testing.T) {
	hex64 := regexp.MustCompile(`^[0-9a-f]{64}$`)
	seen := map[string]string{}
	for _, c := range []struct{ caller, operation string }{
		{"user:us-1", "createToken"},
		{"user:us-1", "createJoinToken/cl-1"},
		{"user:us-\x00", "createToken"},
		{"user:us-\x00createToken", ""},
		{"nobody", "createCluster"},
	} {
		got := idemScopeOf(c.caller, c.operation)
		if !hex64.MatchString(got) || strings.ContainsRune(got, 0) {
			t.Errorf("the scope of %q, %q is %q: not 64 lower-case hex digits", c.caller, c.operation, got)
		}
		name := c.caller + " / " + c.operation
		if other, ok := seen[got]; ok {
			t.Errorf("%q and %q share a scope", name, other)
		}
		seen[got] = name
	}
}
