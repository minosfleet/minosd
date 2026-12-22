// Package observe is what the agent reads from its cluster, and the only
// form in which any of it may leave: a snapshot of typed values, each in
// clear or as a keyed digest.
//
// The package reads; it has no call that changes Talos, and one call that
// writes to Kubernetes: the agent's own Secret with the digest key (see
// SecretKeyStore). The test in nowrite_test.go holds it to that.
//
// The link to the hub is not here. It takes a Snapshot through a Sink.
package observe

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"fmt"
)

// ValueKind says in which form a value is carried. The zero kind is not a
// value: nothing is in clear by default.
type ValueKind uint8

const (
	// KindClear: the text of an allow-listed, well-formed value.
	KindClear ValueKind = iota + 1
	// KindDigest: HMAC-SHA256 of the value under the cluster's digest key.
	KindDigest
	// KindWithheld: the field is set, and nothing derived from its value is
	// carried, not even a digest.
	KindWithheld
)

// Why a value is withheld.
const (
	// WithheldSecret: the Talos machinery's redaction changed the field; it
	// is a secret that Talos itself defines.
	WithheldSecret = "secret"
	// WithheldUnreadable: the value could not be put into a form to digest.
	WithheldUnreadable = "unreadable"
)

// Value is one observed value.
type Value struct {
	Kind ValueKind
	// Clear is the text when Kind is KindClear: a string as it is, a number
	// or a boolean in its JSON form.
	Clear string
	// Digest is set when Kind is KindDigest.
	Digest [32]byte
	// KeyGen names the generation of the key that made Digest. Digests of
	// different generations cannot be compared.
	KeyGen string
	// Withheld says why, when Kind is KindWithheld.
	Withheld string
}

// IsZero says that the value is not set.
func (v Value) IsZero() bool { return v.Kind == 0 }

// MarshalJSON writes the value with exactly one of clear, digest and
// withheld.
func (v Value) MarshalJSON() ([]byte, error) {
	switch v.Kind {
	case KindClear:
		return json.Marshal(struct {
			Clear string `json:"clear"`
		}{v.Clear})
	case KindDigest:
		return json.Marshal(struct {
			Digest string `json:"digest"`
			KeyGen string `json:"keyGen"`
		}{hex.EncodeToString(v.Digest[:]), v.KeyGen})
	case KindWithheld:
		return json.Marshal(struct {
			Withheld string `json:"withheld"`
		}{v.Withheld})
	case 0:
		return []byte("null"), nil
	}
	return nil, fmt.Errorf("observe: a value of the unknown kind %d", v.Kind)
}

// Field is one value of an object, at a path.
type Field struct {
	// Path is the field's path within its object. A step through a map
	// shows the entry's key as a digest, "{#...}".
	Path  string `json:"path"`
	Value Value  `json:"value"`
	// Setting is set only in an object of the settings: what the value is
	// by type, one of the Setting constants.
	Setting string `json:"setting,omitempty"`
}

// Object is one observed thing of a machine: a document of its
// configuration, its version, one of its services.
type Object struct {
	// Machine is the address the machine was read at.
	Machine string `json:"machine"`
	// Kind says what the object is: "config/<document kind>", or one of the
	// Kind constants of this package.
	Kind string `json:"kind"`
	// Name tells apart objects of one kind on one machine; not set for a
	// kind that exists once.
	Name Value `json:"name"`
	// Fields are sorted by path.
	Fields []Field `json:"fields"`
}

// Problem is something that could not be observed. It never carries a value
// read from the cluster, nor the text of an error that could quote one.
type Problem struct {
	Machine string `json:"machine"`
	// What was being read: one of the Kind constants, or "config".
	What string `json:"what"`
	// Code is one of the Problem constants.
	Code string `json:"code"`
}

// Problem codes.
const (
	// ProblemRead: the Talos API did not answer the read.
	ProblemRead = "read-failed"
	// ProblemDenied: the Talos API refused the read.
	ProblemDenied = "permission-denied"
	// ProblemConfigNotUnderstood: this build's Talos machinery cannot decode
	// the machine configuration (a node newer than the agent, for example).
	// Nothing of it is sent.
	ProblemConfigNotUnderstood = "config-not-understood"
	// ProblemNoAddress: a member of the cluster has no address that can be
	// sent and read: none at all, or only addresses with a zone. It is not
	// in the snapshot.
	ProblemNoAddress = "no-usable-address"
	// ProblemTooMany: more machines, services or members than a pass
	// reads. The rest is not in the snapshot. Of the kind member at a
	// machine: more than one member stands at the machine's address (or a
	// member has more addresses than are sent); one is shown.
	ProblemTooMany = "too-many"
	// ProblemTooLarge: a machine configuration larger than a pass reads.
	// Nothing of it is sent.
	ProblemTooLarge = "too-large"
	// ProblemLineNotSupported: the machine runs a Talos line without an
	// allow-list. Its configuration is sent as digests only.
	ProblemLineNotSupported = "talos-line-not-supported"
	// ProblemNoAPIServerAddresses: the member list was made while Talos
	// held no address of an API server (sight.go); only a hub whose
	// session says so takes it, any other is sent ProblemRead.
	ProblemNoAPIServerAddresses = "no-api-server-addresses"
	// ProblemMembersPartial: machines are missing from the member list. A
	// view keeps those it knew.
	ProblemMembersPartial = "members-partial"
)

// Snapshot is everything observed in one pass over the cluster.
type Snapshot struct {
	// KeyGen names the digest key generation used for this snapshot.
	KeyGen   string    `json:"keyGen"`
	Objects  []Object  `json:"objects"`
	Problems []Problem `json:"problems"`
}

// Sink takes snapshots out of the cluster. The link to the hub implements
// it; this package sends nothing by itself.
type Sink interface {
	Report(ctx context.Context, s Snapshot) error
}
