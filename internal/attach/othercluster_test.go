package attach

import (
	"context"
	"encoding/json"
	"encoding/pem"
	"errors"
	"strings"
	"testing"

	"github.com/minosfleet/minosd/internal/link/clusterca"
)

// The cluster is the record's when one CA certificate is in both, another
// when none is, and not known, which stops the wizard, when its
// certificates cannot be read. A record whose cluster the hub does not
// know asks nothing.
func TestOtherCluster(t *testing.T) {
	pemOf := func(names ...string) (out string) {
		for _, n := range names {
			out += string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: []byte(n)}))
		}
		return out
	}
	configMap := func(bundle string) []byte {
		b, _ := json.Marshal(map[string]any{"apiVersion": "v1", "kind": "ConfigMap", "data": map[string]string{"ca.crt": bundle}})
		return b
	}
	known := clusterca.Digests([]byte(pemOf("a")))
	for name, c := range map[string]struct {
		known []string
		out   []byte
		err   error
		other bool
		fails bool
	}{
		"the same":              {known, configMap(pemOf("a")), nil, false, false},
		"a CA being replaced":   {known, configMap(pemOf("a", "b")), nil, false, false},
		"another":               {known, configMap(pemOf("b")), nil, true, false},
		"the hub does not know": {nil, nil, errors.New("not asked"), false, false},
		"refused":               {known, nil, errors.New("forbidden"), false, true},
		"not there":             {known, nil, nil, false, true},
		"no certificate":        {known, configMap("none"), nil, false, true},
		"more than is taken":    {known, configMap(pemOf(strings.Split("abcdefghi", "")...)), nil, false, true},
	} {
		f := newFakeCluster(t, "v1.14.5")
		f.rootCA, f.rootCAErr = c.out, c.err
		other, err := f.access1().OtherCluster(context.Background(), c.known)
		if other != c.other || (err != nil) != c.fails {
			t.Errorf("%s: other %v, error %v", name, other, err)
		}
	}
}
