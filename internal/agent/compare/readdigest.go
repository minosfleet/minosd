package compare

import (
	"encoding/hex"

	"github.com/minosfleet/minosd/internal/agent/observe"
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
