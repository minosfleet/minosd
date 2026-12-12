// Package handover holds the cause a run's context is canceled with when
// the agent's term ended before the run did and the hub takes the request
// over in the next session. It is its own package so that the run loop,
// which the observe build links, names it without importing the apply
// engine, which only the manage build may link.
package handover

import "errors"

// ErrAbandoned is that cause: the run sends nothing more and does not
// watch the machine under its try to its window's end; the session that
// takes the request over judges it.
var ErrAbandoned = errors.New("the run was left to the session that takes it over")
