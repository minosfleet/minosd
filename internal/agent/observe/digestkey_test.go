package observe

import (
	"bytes"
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
