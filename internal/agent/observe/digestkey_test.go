package observe

import (
	"bytes"
	"encoding/hex"
	"fmt"
	"strings"
	"testing"
)

// A digest is made with the key that stays in the cluster. The key's
// generation leaves with every digest: a digest made with that alone, or
// with anything else the hub knows, would let whoever reads the hub's
// database try words until one fits a withheld password.
func TestADigestIsMadeWithTheSecretKey(t *testing.T) {
	a, err := keyFromBytes("0123456789abcdef", bytes.Repeat([]byte{1}, KeySize))
	if err != nil {
		t.Fatal(err)
	}
	b, err := keyFromBytes("0123456789abcdef", bytes.Repeat([]byte{2}, KeySize))
	if err != nil {
		t.Fatal(err)
	}
	da, db := a.Digest("talos-config/v1alpha1", "machine.network.hostname", []byte("s:node-1")), b.Digest("talos-config/v1alpha1", "machine.network.hostname", []byte("s:node-1"))
	if da.KeyGen != db.KeyGen {
		t.Fatal("the two keys are of two generations: this test proves nothing")
	}
	if bytes.Equal(da.Digest[:], db.Digest[:]) {
		t.Error("two secret keys give one digest: it is made without the key, and whoever holds the hub can search it for the value")
	}
}

// A derived key is named by itself: the same bytes, derived alike on every
// control plane, give the same generation, and other bytes another. The
// generations were computed outside this code (Python's hmac and hashlib:
// HMAC-SHA256 of the bytes over "minosd-observe/v1 generation", the first
// 8 bytes as hex). A key of another size is refused, and the key prints
// as its generation only.
func TestADerivedKeyIsNamedByItself(t *testing.T) {
	for b, gen := range map[byte]string{1: "97f109e12ba087d6", 2: "d09c2c1f3047ddff"} {
		material := bytes.Repeat([]byte{b}, KeySize)
		k, err := DerivedKey(material)
		if err != nil {
			t.Fatal(err)
		}
		if k.Gen() != gen {
			t.Errorf("the bytes %d: generation %s, want %s", b, k.Gen(), gen)
		}
		again, _ := DerivedKey(material)
		if again.Digest("k", "t", []byte("v")) != k.Digest("k", "t", []byte("v")) {
			t.Error("the same bytes give another digest")
		}
		if s := fmt.Sprintf("%v %+v %#v %x %s", k, *k, k, k, k); strings.Contains(s, hex.EncodeToString(material)) || !strings.Contains(s, gen) {
			t.Errorf("the key prints as %q", s)
		}
	}
	for _, n := range []int{0, KeySize - 1, KeySize + 1} {
		if _, err := DerivedKey(make([]byte, n)); err == nil {
			t.Errorf("a key of %d bytes was taken", n)
		}
	}
}
