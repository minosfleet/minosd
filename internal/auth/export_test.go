package auth

import "time"

// HintsKept is how many ID tokens a sign-in holds for sign-out.
func HintsKept(s *SignIn) int {
	n, _, _ := s.mem.held()
	return n
}

// SetNow replaces the clock of the service a sign-in uses.
func SetNow(s *SignIn, now func() time.Time) { s.svc.now = now }

// CodesWaiting is how many codes of minosctl sign-ins wait for their
// exchange.
func CodesWaiting(s *SignIn) int {
	s.codes.mu.Lock()
	defer s.codes.mu.Unlock()
	return len(s.codes.m)
}

// SetMaxCLICodes changes how many codes may wait at once and returns the
// previous bound.
func SetMaxCLICodes(n int) int {
	old := maxCLICodes
	maxCLICodes = n
	return old
}

// Settled reports whether nothing this sign-in started on its own is still
// running: no refresh of groups is in flight for a person it holds, and no
// revocation is. Only those two run apart from a request or a sweep, and
// only they can let a refresh token go afterwards (a refresh lets go only
// a person it still holds), so once they are done, what was revoked for the
// calls made so far is all that will be.
func Settled(s *SignIn) bool {
	s.mem.mu.Lock()
	defer s.mem.mu.Unlock()
	for _, p := range s.mem.people {
		if p.inflight != nil {
			return false
		}
	}
	return len(s.revoking) == 0
}
