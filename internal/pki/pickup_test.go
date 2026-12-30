package pki

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/sha256"
	"testing"
)

// The proof of a Pickup, held to the protocol page's words: an ECDSA
// signature by the request's key over the SHA-256 of "minosd link pickup
// v1", a zero byte, the 32 bytes of the export and the SHA-256 of the
// request. The digest here is written by hand from those words.
func TestAPickupProofIsTheSignatureThePageSays(t *testing.T) {
	key, err := NewAgentKey()
	if err != nil {
		t.Fatal(err)
	}
	csr, err := NewAgentCSR(key, "cl-1")
	if err != nil {
		t.Fatal(err)
	}
	exported := bytes.Repeat([]byte{7}, 32)
	proof, err := PickupProof(key, exported, csr)
	if err != nil {
		t.Fatal(err)
	}
	reqSum := sha256.Sum256(csr)
	var msg []byte
	msg = append(msg, "minosd link pickup v1"...)
	msg = append(msg, 0)
	msg = append(msg, exported...)
	msg = append(msg, reqSum[:]...)
	digest := sha256.Sum256(msg)
	pub := key.Public().(*ecdsa.PublicKey)
	if !ecdsa.VerifyASN1(pub, digest[:], proof) {
		t.Fatal("the proof is not the signature the page describes")
	}
	if !CheckPickupProof(pub, exported, csr, proof) {
		t.Fatal("the check refuses the proof")
	}
	other, _ := NewAgentKey()
	otherCSR, _ := NewAgentCSR(other, "cl-1")
	cases := map[string]bool{
		"another export":           CheckPickupProof(pub, bytes.Repeat([]byte{8}, 32), csr, proof),
		"another request":          CheckPickupProof(pub, exported, otherCSR, proof),
		"another key":              CheckPickupProof(other.Public().(*ecdsa.PublicKey), exported, csr, proof),
		"no proof":                 CheckPickupProof(pub, exported, csr, nil),
		"an export of 31 bytes":    CheckPickupProof(pub, exported[:31], csr, proof),
		"no request":               CheckPickupProof(pub, exported, nil, proof),
		"a proof with bytes after": CheckPickupProof(pub, exported, csr, append(bytes.Clone(proof), 0)),
		"a proof too long":         CheckPickupProof(pub, exported, csr, bytes.Repeat([]byte{0x30}, 81)),
		"no key":                   CheckPickupProof(nil, exported, csr, proof),
	}
	for name, ok := range cases {
		if ok {
			t.Errorf("%s: the proof was taken", name)
		}
	}
	if _, err := PickupProof(key, exported[:31], csr); err == nil {
		t.Error("a proof over an export of 31 bytes was made")
	}
}
