//go:build race

package compare

// raceDetector says that the tests run under the race detector, which
// slows Talos's loader and generator many times: a read of a whole
// import's size is run without it (test-norace).
const raceDetector = true
