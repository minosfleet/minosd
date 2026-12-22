package compare

import (
	"encoding/hex"
	"fmt"
	"slices"
	"strings"

	"github.com/minosfleet/minosd/internal/agent/observe"
	"github.com/minosfleet/minosd/internal/intent/wholeimport"
)

// readKind separates a read's digest from the snapshot's digests made
// with the same key.
const readKind = "ConfigImportRead"

// ReadDigest is the keyed digest of a machine's read in the whole form
// (intent.ReadWhole's text), in intent.ReadDigestForm: the key's
// generation, ":", the digest. The machine's address is in it: the read
// of one machine never binds another. The hub cannot make one: the key
// never leaves the cluster.
func ReadDigest(k *observe.Key, addr, text string) string {
	v := k.Digest(readKind, addr, []byte(text))
	return v.KeyGen + ":" + hex.EncodeToString(v.Digest[:])
}

// valuesKind separates the digest of a comparison's values from the others
// made with the same key.
const valuesKind = "IntentReportValues"

// Held is what a machine holds at a path its comparison names as not
// matching. Value is the machine's own text: only its keyed digest leaves
// the agent.
type Held struct {
	Document, Path, State, Value string
}

// ValuesDigest is the keyed digest of what a machine held at the paths its
// comparison named, whatever their order, in intent.ReadDigestForm. An
// apply request is bound to it: the agent computes it again right before it
// changes the machine, so that a value changed after the comparison, also
// at a path that differed already, is not overwritten. The hub cannot make
// one or read a value from it: the key never leaves the cluster.
func ValuesDigest(k *observe.Key, addr string, hs []Held) string {
	lines := make([]string, 0, len(hs))
	for _, h := range hs {
		lines = append(lines, fmt.Sprintf("%q %q %q %q", h.Document, h.Path, h.State, h.Value))
	}
	slices.Sort(lines)
	v := k.Digest(valuesKind, addr, []byte(strings.Join(lines, "\n")))
	return v.KeyGen + ":" + hex.EncodeToString(v.Digest[:])
}

// HeldWhole are the differences of the whole form's comparison with what
// the machine holds at each (wholeimport.CompareHeld).
func HeldWhole(diffs []wholeimport.Difference, held []string) []Held {
	hs := make([]Held, 0, len(diffs))
	for i, d := range diffs {
		hs = append(hs, Held{Document: d.Path.Document, Path: d.Path.Path, State: d.State, Value: held[i]})
	}
	return hs
}
