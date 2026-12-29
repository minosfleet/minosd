package observe

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
)

// reGen is the form of a key generation.
var reGen = regexp.MustCompile(`^[0-9a-f]{16}$`)

// KeySize is the size of a digest key in bytes.
const KeySize = 32

// Key is the digest key of a cluster: generated in the cluster and kept in
// the agent's Secret, or derived in the cluster and kept nowhere; never
// sent. It has no method that returns its bytes, and
// it prints as its generation only, as a pointer and as a value.
type Key struct {
	gen string
	key [KeySize]byte
}

// NewKey makes a key from random bytes of the system.
func NewKey() (*Key, error) {
	k := &Key{}
	if _, err := rand.Read(k.key[:]); err != nil {
		return nil, errors.New("observe: no random bytes for a digest key")
	}
	var gen [8]byte
	if _, err := rand.Read(gen[:]); err != nil {
		return nil, errors.New("observe: no random bytes for a digest key")
	}
	k.gen = hex.EncodeToString(gen[:])
	return k, nil
}

// genDomain separates a derived key's generation from its digests.
const genDomain = "minosd-observe/v1 generation"

// DerivedKey makes the key of a cluster from KeySize bytes that every agent
// of the cluster derives alike and nobody stores. Its generation is made
// from the bytes with a keyed hash, so the same bytes are named the same
// generation by every agent, and a generation does not give the bytes away.
// The caller keeps its slice and clears it.
func DerivedKey(material []byte) (*Key, error) {
	if len(material) != KeySize {
		return nil, fmt.Errorf("observe: a derived digest key of %d bytes, want %d", len(material), KeySize)
	}
	k := &Key{}
	copy(k.key[:], material)
	mac := hmac.New(sha256.New, k.key[:])
	mac.Write([]byte(genDomain))
	var sum [sha256.Size]byte
	k.gen = hex.EncodeToString(mac.Sum(sum[:0])[:8])
	return k, nil
}

// keyFromBytes rebuilds a stored key.
func keyFromBytes(gen string, key []byte) (*Key, error) {
	if len(key) != KeySize {
		return nil, fmt.Errorf("observe: a stored digest key of %d bytes, want %d", len(key), KeySize)
	}
	if !reGen.MatchString(gen) {
		return nil, errors.New("observe: a stored digest key without a well-formed generation")
	}
	k := &Key{gen: gen}
	copy(k.key[:], key)
	return k, nil
}

// Gen returns the key's generation: for a key made here a random name made
// with it, for a derived key a keyed hash of it (DerivedKey).
func (k *Key) Gen() string { return k.gen }

// String, GoString and Format keep the key out of anything that prints it,
// whatever the verb, and whether the key is printed through its pointer or
// as a copy of the value.
func (k Key) String() string   { return "digest key generation " + k.gen }
func (k Key) GoString() string { return k.String() }

// Format writes the generation for every verb: without it "%x" or "%d" of
// a Key would print the bytes.
func (k Key) Format(f fmt.State, _ rune) { fmt.Fprint(f, k.String()) }

// digestDomain separates these digests from any other use of the key.
const digestDomain = "minosd-observe/v1"

// Digest returns the digest of a value. The object kind and the template
// path are part of what is digested: equal values at the same place of two
// machines give the same digest, equal values at different places do not.
func (k *Key) Digest(objectKind, template string, canonical []byte) Value {
	mac := hmac.New(sha256.New, k.key[:])
	for _, part := range []string{digestDomain, objectKind, template} {
		mac.Write([]byte(part))
		mac.Write([]byte{0})
	}
	mac.Write(canonical)
	v := Value{Kind: KindDigest, KeyGen: k.gen}
	mac.Sum(v.Digest[:0])
	return v
}
