//go:build !stand

package attach

import "time"

// Against the model of a cluster nothing takes time. The tests on real
// clusters (build tag "stand") keep the real waits.
func init() {
	pollEvery, waitFor = time.Millisecond, 2*time.Second
}
