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
