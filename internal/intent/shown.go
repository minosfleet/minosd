package intent

import (
	"crypto/sha256"
	"encoding/hex"
	"slices"
	"strings"
)

// Shown is one difference a comparison of the whole form names on a
// machine: a path (Path "" for the document alone) and its state
// ("differs", "absent" or "extra"). No value.
type Shown struct {
	Document, Path, State string
}

// ShownDigest is the digest of the differences a comparison of the whole
// form names on a machine, whatever their order and the part each came
// from: the hub binds an apply request to it, the agent computes it again
// from the machine before it changes anything, and refuses a machine whose
// differences are no longer those the request was judged on. Two equal
// differences count once.
func ShownDigest(ds []Shown) string {
	lines := make([]string, 0, len(ds))
	for _, d := range ds {
		// NUL cannot be in a document id, a path or a state: the joined
		// line reads back one way.
		lines = append(lines, d.Document+"\x00"+d.Path+"\x00"+d.State)
	}
	slices.Sort(lines)
	lines = slices.Compact(lines)
	sum := sha256.Sum256([]byte(strings.Join(lines, "\n")))
	return hex.EncodeToString(sum[:])
}
