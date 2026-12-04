package upgrade

import (
	"context"
	"os"
	"testing"

	"github.com/minosfleet/minosd/internal/agent/signature"
)

// The engine with the agent's own verifier and the image factory's real
// signatures: the installer passes for its digest; another version's
// signature, and a signature by another identity (this project's release
// workflow), refuse the request before any machine changes.
func TestTheRealVerifierThroughTheEngine(t *testing.T) {
	v, err := signature.NewInstaller()
	if err != nil {
		t.Fatal(err)
	}
	read := func(p string) []byte {
		b, err := os.ReadFile("../signature/testdata/" + p)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	for _, tc := range []struct {
		name   string
		digest string
		bundle string
		end    End
		why    Reason
	}{
		{"the factory's signature of the installer", digest, "factory-metal-v1.14.7-newer.sigstore.json", "", ""},
		{"another version's signature", digest, "factory-metal-v1.13.13.sigstore.json", EndSignatureRefused, ReasonOtherDigest},
		{"the signature of another digest than the registry named", "sha256:f05a65dc7e0c4df62f446683c4f3bef5021c76ae7784d076dd33c30686bfa26b", "factory-metal-v1.14.7-newer.sigstore.json", EndSignatureRefused, ReasonOtherDigest},
		{"the release workflow's signature", digest, "manage-v0.2.0-alpha.4.sigstore.json", EndSignatureRefused, ReasonSigner},
		{"not a bundle", digest, "", EndSignatureRefused, ReasonSigInvalid},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newCluster(1, 1)
			c.resolved = tc.digest
			c.bundles = [][]byte{[]byte("{}")}
			if tc.bundle != "" {
				c.bundles = [][]byte{read(tc.bundle)}
			}
			rep := engine(t, c, "10.0.0.10", func(cfg *Config) { cfg.Verifier = v }).Run(context.Background(), req(), Control{})
			if rep.End != tc.end || rep.Refused != tc.why {
				t.Fatalf("ended %q, %q; want %q, %q", rep.End, rep.Refused, tc.end, tc.why)
			}
			if tc.end != "" && len(c.writes) != 0 {
				t.Errorf("written: %v", c.writes)
			}
		})
	}
}
