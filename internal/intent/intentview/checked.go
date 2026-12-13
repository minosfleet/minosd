package intentview

import (
	"crypto/sha256"
	"slices"
	"sync"
	"sync/atomic"

	core "github.com/minosfleet/minosd/internal/intent"
)

// The verdicts of the texts this process has read, by the SHA-256 of the
// text, computed here and never taken from the store. A verdict depends
// only on the text and on this binary's checks, the Talos machinery it is
// built with included, so it holds for the life of the process; a hub
// built with another machinery starts with none and reads every stored
// text again on its first read. Saving a text puts its verdict here, so a
// read of the paths or a report after a save does not read the text again,
// and no check runs inside a transaction except on a text this process has
// not read yet.
var checked struct {
	sync.Mutex
	m     map[[sha256.Size]byte]verdict
	bytes int
}

type verdict struct {
	paths   []Path
	refused []core.Refusal
}

// checks counts the texts read, not the verdicts found kept.
var checks atomic.Int64

// Checks is the number of times this process has read a text, not counting
// the verdicts it found kept: a test holds it still across a transaction.
func Checks() int64 { return checks.Load() }

// maxChecked and maxCheckedBytes (variables for a test) bound the verdicts
// kept, by number and by the bytes of their paths (an accepted text names
// up to MaxPaths paths of up to 1 KiB): all are dropped when either would
// be passed.
var (
	maxChecked      = 256
	maxCheckedBytes = 16 << 20
)

// size is about what a verdict holds in memory.
func (v verdict) size() int {
	n := 64
	for _, p := range v.paths {
		n += len(p.Document) + len(p.Path) + 32
	}
	for _, r := range v.refused {
		n += len(r.Document) + 64
		if r.Part.Path != nil {
			n += len(*r.Part.Path)
		}
	}
	return n
}

// redaction is the machinery's own (core.TalosRedaction); a test puts a
// later machinery's in its place, with the verdicts kept dropped, to read
// texts as a hub built with that machinery would.
var redaction core.Redaction = core.TalosRedaction

// Serves reports whether this hub keeps the text: whether the agent may be
// given it. A stored text this hub refuses (an earlier hub kept it) is
// given to no agent, as no new save of it would be kept.
func Serves(text string) bool {
	_, refused := checkDetailed(text)
	return refused == nil
}

// checkDetailed is core.CheckDetailed through the verdicts kept.
func checkDetailed(text string) ([]Path, []core.Refusal) {
	key := sha256.Sum256([]byte(text))
	checked.Lock()
	v, ok := checked.m[key]
	checked.Unlock()
	if !ok {
		checks.Add(1)
		v.paths, v.refused = core.CheckDetailedWith(text, redaction)
		size := v.size()
		checked.Lock()
		if checked.m == nil || len(checked.m) >= maxChecked || checked.bytes+size > maxCheckedBytes {
			checked.m, checked.bytes = map[[sha256.Size]byte]verdict{}, 0
		}
		if _, there := checked.m[key]; !there {
			checked.m[key] = v
			checked.bytes += size
		}
		checked.Unlock()
	}
	return slices.Clone(v.paths), slices.Clone(v.refused)
}
