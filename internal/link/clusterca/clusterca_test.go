package clusterca

import (
	"encoding/pem"
	"slices"
	"strings"
	"testing"
)

func certs(names ...string) (out []byte) {
	for _, n := range names {
		out = append(out, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: []byte(n)})...)
	}
	return out
}

func TestAClusterIsNamedByItsCertificates(t *testing.T) {
	a, b, both := Digests(certs("a")), Digests(certs("b")), Digests(certs("b", "a", "b"))
	if len(a) != 1 || len(both) != 2 {
		t.Fatalf("digests: %v %v", a, both)
	}
	for _, c := range []struct {
		name  string
		x, y  []string
		other bool
	}{
		{"the same", a, a, false},
		{"another", a, b, true},
		{"one in common, during a rotation", a, both, false},
		{"not said", nil, a, false},
		{"not known", a, nil, false},
	} {
		if got := Other(c.x, c.y); got != c.other {
			t.Errorf("%s: other %v", c.name, got)
		}
	}
	if got := Split(Join(both)); !slices.Equal(got, both) {
		t.Errorf("kept and read: %v", got)
	}
}

// What is not a list of digests names no cluster: nothing of it is kept.
func TestWhatIsNotADigestNamesNoCluster(t *testing.T) {
	d := Digests(certs("a"))[0]
	many := make([]string, Max+1)
	for i := range many {
		many[i] = d
	}
	for _, said := range [][]string{nil, {""}, {strings.ToUpper(d)}, {d[:63]}, {d, "x"}, {strings.Repeat("g", 64)}, many} {
		if got := Said(said); got != nil {
			t.Errorf("%d said, %v taken", len(said), got)
		}
	}
	key := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: []byte("k")})
	if got := Digests(key); got != nil {
		t.Errorf("of a file without a certificate: %v", got)
	}
}
