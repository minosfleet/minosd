// Package ids makes the identifiers the hub gives its objects and says
// whether a string has the form of one. The hub and its clients share it,
// so that what the hub makes and what a client checks cannot drift apart.
package ids

import (
	"crypto/rand"
	"encoding/hex"
	"regexp"
)

// The random part of an identifier: 12 bytes, written as 24 lower-case
// hexadecimal digits.
const randomBytes = 12

// ClusterPrefix starts the identifier of every cluster.
const ClusterPrefix = "cl"

// ClusterForm says the form of a cluster identifier in words, for messages.
const ClusterForm = `"cl-" followed by 24 lower-case hexadecimal digits`

var clusterRE = regexp.MustCompile(`^cl-[0-9a-f]{24}$`)

// New returns a new identifier: prefix, "-", and 24 random lower-case
// hexadecimal digits.
func New(prefix string) string {
	b := make([]byte, randomBytes)
	if _, err := rand.Read(b); err != nil {
		panic(err) // crypto/rand does not fail on supported platforms
	}
	return prefix + "-" + hex.EncodeToString(b)
}

// Cluster reports whether s has the form of a cluster identifier the hub
// makes. It says nothing about whether such a cluster exists.
func Cluster(s string) bool { return clusterRE.MatchString(s) }
