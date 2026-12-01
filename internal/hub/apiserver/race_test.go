//go:build race

package apiserver

// raceDetector says that the tests run under the race detector, which
// allocates for itself: a bound on what the code allocates is not held
// there.
const raceDetector = true
