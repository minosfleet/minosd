// Package faults is a kit for tests of the agent: it makes the Kubernetes
// API, the Talos API and the clock fail in the ways they fail in a real
// cluster, through the interfaces the agent already uses. It holds no
// failpoint and changes nothing in the agent's code.
//
// It is for tests only. A test of this package fails when a package that
// is not a test imports it.
package faults

import (
	"sync"
	"time"
)

// Canary is a text that every injected error carries in its message. The
// agent names the class of a failure and never quotes the API's message,
// which can quote an object: a log line, a status or a snapshot that holds
// Canary repeats what it should not.
const Canary = "FAULTS-CANARY-the-server-quoted-an-object"

// Clock is a clock that can be set ahead or behind the real one. Its Now
// fits every injected now of the agent.
type Clock struct {
	mu   sync.Mutex
	skew time.Duration
}

// Now returns the real time moved by the skew.
func (c *Clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return time.Now().Add(c.skew)
}

// Set moves the clock: ahead for a positive skew, behind for a negative
// one. It jumps, as a clock set by hand or by a broken time source does.
//
// The jump moves both readings of a time.Time, the wall clock and the
// monotonic one. A real clock that is set moves only the wall clock, and
// Go compares two readings of time.Now by the monotonic one. So a jump
// ahead in the middle of a run is time passing; a jump behind in the middle
// of a run is more than a real clock does, and a test that wants a clock
// behind sets it before the run.
func (c *Clock) Set(skew time.Duration) {
	c.mu.Lock()
	c.skew = skew
	c.mu.Unlock()
}
