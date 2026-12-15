package intent

import (
	"crypto/sha256"
	"encoding/hex"
	"regexp"
	"slices"
	"strings"
)

// Shown is one difference a comparison of the whole form names on a
// machine: a path (Path "" for the document alone), its state ("differs",
// "absent" or "extra") and the layer whose value takes effect there ("" for
// the intent's text, an extra path and a document). No value.
type Shown struct {
	Document, Path, State, Layer string
}

// ShownDigest is the digest of the differences a comparison of the whole
// form names on a machine, whatever their order: the hub binds an apply
// request to it, the agent computes it again from the machine before it
// changes anything, and refuses a machine whose differences are no longer
// those the request was judged on. The layer is in it: a machine whose
// node labels moved it to another layer's value at the same path differs
// from what was shown. Two equal differences count once.
func ShownDigest(ds []Shown) string {
	lines := make([]string, 0, len(ds))
	for _, d := range ds {
		// NUL cannot be in a document id, a path or a state: the joined
		// line reads back one way.
		lines = append(lines, d.Document+"\x00"+d.Path+"\x00"+d.State+"\x00"+d.Layer)
	}
	slices.Sort(lines)
	lines = slices.Compact(lines)
	sum := sha256.Sum256([]byte(strings.Join(lines, "\n")))
	return hex.EncodeToString(sum[:])
}

// ReadDigestForm is the form of a machine's read digest (the agent's
// keyed digest of a config import's text for one machine): the digest
// key's generation, ":", 64 lowercase hex digits. The hub never computes
// one: it cannot, the key stays in the cluster; it only carries it from
// the import to the request.
var ReadDigestForm = regexp.MustCompile(`^[0-9a-f]{16}:[0-9a-f]{64}$`)
