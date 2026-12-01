//go:build !race

package conformance_test

// raceBuild says the tests run under the race detector, which makes the
// hub several times slower: a bound in time takes it into account.
const raceBuild = false
