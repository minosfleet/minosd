package pki

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/rand"
	"crypto/sha256"
	"errors"
)

// The proof that goes with a Pickup: the agent shows that it holds the key
// of its certificate request on the very connection it asks over.
//
// The construction is a channel binding, not one of this project's own:
// TLS 1.3 exports, from each connection, keying material that both ends
// derive from the whole handshake, the hub's certificate and both ends'
// random values included (RFC 8446, section 7.5). The label
// "EXPORTER-Channel-Binding" with no context is the channel binding
// "tls-exporter" of RFC 9266, the one SCRAM-PLUS and others sign or MAC to
// tie an authentication to its connection; signing it with a key, beside
// the request, is what Token Binding did (RFC 8471, section 3.3). So the
// signature holds for one connection, to one hub, for one request:
//
//   - replayed on another connection it fails: that connection's export is
//     another value;
//   - relayed by whoever ends the agent's TLS (a hub of another CA, which
//     the agent does not dial, or a proxy that holds the hub's key) it
//     fails at the real hub, whose connection exports another value;
//   - lifted from the request alone it is not there: the request's own
//     signature (PKCS #10) proves possession once and for all, and anyone
//     who has read the request can send it again; this one cannot be.
//
// No nonce is kept by the hub: the connection's random values are the
// nonce, and nothing is stored between two calls.

// PickupExporterLabel and PickupExporterBytes are the TLS export a proof
// signs: RFC 9266's channel binding.
const (
	PickupExporterLabel = "EXPORTER-Channel-Binding"
	PickupExporterBytes = 32
)

// pickupContext separates a proof from any other signature the key could
// make: a certificate request's, a TLS handshake's.
const pickupContext = "minosd link pickup v1"

// maxProofBytes bounds a proof: an ECDSA P-256 signature in DER has at most
// 72 bytes.
const maxProofBytes = 80

var errProof = errors.New("pki: the pickup proof cannot be made")

// pickupDigest is what a proof signs: the SHA-256 of the context, a zero
// byte, the connection's export and the SHA-256 of the request.
func pickupDigest(exported, csrDER []byte) []byte {
	reqSum := sha256.Sum256(csrDER)
	h := sha256.New()
	h.Write([]byte(pickupContext))
	h.Write([]byte{0})
	h.Write(exported)
	h.Write(reqSum[:])
	return h.Sum(nil)
}

// PickupProof signs, with the agent's key, the proof of a Pickup for the
// request on the connection whose export is exported.
func PickupProof(key crypto.Signer, exported, csrDER []byte) ([]byte, error) {
	if key == nil || len(exported) != PickupExporterBytes || len(csrDER) == 0 {
		return nil, errProof
	}
	if _, ok := key.Public().(*ecdsa.PublicKey); !ok {
		return nil, errProof
	}
	sig, err := key.Sign(rand.Reader, pickupDigest(exported, csrDER), crypto.SHA256)
	if err != nil {
		return nil, errProof
	}
	return sig, nil
}

// CheckPickupProof reports whether proof is a signature by pub of the
// Pickup of the request on the connection whose export is exported. It
// asks nothing of a record: whether a certificate waits for the key is the
// caller's question, asked only once this holds.
func CheckPickupProof(pub *ecdsa.PublicKey, exported, csrDER, proof []byte) bool {
	if pub == nil || len(exported) != PickupExporterBytes || len(csrDER) == 0 || len(proof) == 0 || len(proof) > maxProofBytes {
		return false
	}
	return ecdsa.VerifyASN1(pub, pickupDigest(exported, csrDER), proof)
}
