package auth

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"strings"
)

// The prefixes of the values the hub issues. They let a secret scanner
// recognise a leaked value, and let the hub refuse anything else without
// looking it up.
const (
	TokenPrefix     = "minosd_token_"
	JoinTokenPrefix = "minosd_join_"
	// AttachLinkPrefix starts the last part of a one-time attach link.
	AttachLinkPrefix = "minosd_attach_"
	sessionPrefix    = "minosd_session_"
)

// secretBytes is the size of the random part of an issued value.
const secretBytes = 32

// NewSecret returns a value to show once, and its hash, which is all the hub
// keeps. The value is 256 random bits, so a plain SHA-256 is enough to keep
// it: there is nothing to guess that a slow hash would slow down.
func NewSecret(prefix string) (value, hash string) {
	b := make([]byte, secretBytes)
	if _, err := rand.Read(b); err != nil {
		panic(err) // crypto/rand does not fail on supported platforms
	}
	value = prefix + base64.RawURLEncoding.EncodeToString(b)
	return value, HashSecret(value)
}

// HashSecret is the form in which the hub keeps an issued value.
func HashSecret(value string) string {
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:])
}

// WellFormed reports whether value has the shape of one NewSecret made with
// this prefix. Anything else is refused before the store is asked.
func WellFormed(value, prefix string) bool { return wellFormed(value, prefix) }

func wellFormed(value, prefix string) bool {
	rest, ok := strings.CutPrefix(value, prefix)
	if !ok || len(rest) != base64.RawURLEncoding.EncodedLen(secretBytes) {
		return false
	}
	_, err := base64.RawURLEncoding.DecodeString(rest)
	return err == nil
}

// randomString returns n random bytes in base64url.
func randomString(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return base64.RawURLEncoding.EncodeToString(b)
}

// randomHex returns n random bytes in hexadecimal.
func randomHex(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b)
}
