package signature

import (
	"bytes"
	"slices"
	"strings"
	"testing"

	intoto "github.com/in-toto/attestation/go/v1"
	"github.com/sigstore/sigstore-go/pkg/fulcio/certificate"
)

// The real signatures of the image factory's metal installers of the
// default (empty) schematic, as factory.talos.dev serves them among the
// referrers of each image, read on 2026-12-04: two for v1.14.7, signed a
// day apart, and one for v1.13.13.
const (
	installer1147Digest = "sha256:c2ea1eb57a282dc4b147a4fca59efa43dc493f463c3f25f893aae2b56cf7aa81"
	installer11313Digst = "sha256:f05a65dc7e0c4df62f446683c4f3bef5021c76ae7784d076dd33c30686bfa26b"
	installer1147Newer  = "testdata/factory-metal-v1.14.7-newer.sigstore.json"
	installer1147Older  = "testdata/factory-metal-v1.14.7-older.sigstore.json"
	installer11313      = "testdata/factory-metal-v1.13.13.sigstore.json"
	// metal is the installer image all three are signed as.
	metal = "metal-installer/376567988ad370138ad8b2698212367b8edcb69b5fd68c80be1f2ec7d603b4ba"
)

func installerChecker(t *testing.T) *InstallerChecker {
	t.Helper()
	c, err := NewInstaller()
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// The factory's signatures of its installers pass for exactly their
// digests, against the root built into the agent.
func TestTheFactorysInstallerSignaturesPass(t *testing.T) {
	c := installerChecker(t)
	for _, tc := range []struct{ file, digest string }{
		{installer1147Newer, installer1147Digest},
		{installer1147Older, installer1147Digest},
		{installer11313, installer11313Digst},
	} {
		if refused := c.Check(read(t, tc.file), tc.digest, metal); refused != "" {
			t.Errorf("%s: refused %q", tc.file, refused)
		}
	}
}

// Every refusal of a real bundle, with the word it gets: another image's
// signature, a signature by another identity (this project's release
// workflow, which the update path takes), an edited statement, no bundle.
func TestTheInstallerRefusals(t *testing.T) {
	c := installerChecker(t)
	factory, manage := read(t, installer1147Newer), read(t, manageBundle)
	for _, tc := range []struct {
		name, digest, want string
		bundle             []byte
		image              string
	}{
		{"the v1.13.13 signature for the v1.14.7 digest", installer1147Digest, OtherDigest, read(t, installer11313), ""},
		{"the v1.14.7 signature for the v1.13.13 digest", installer11313Digst, OtherDigest, factory, ""},
		{"the release workflow's signature for its own image", manageDigest, SignerNotFactory, manage, ""},
		{"the release workflow's signature for the installer", installer1147Digest, SignerNotFactory, manage, ""},
		{"a statement whose subject was edited", installer1147Digest, SignatureInvalid, editPayload(t, factory, func(st map[string]any) {
			st["subject"].([]any)[0].(map[string]any)["digest"] = map[string]any{"sha256": installer11313Digst[7:]}
		}), ""},
		{"no bundle", installer1147Digest, SignatureMissing, nil, ""},
		{"not JSON", installer1147Digest, SignatureInvalid, []byte("{"), ""},
		{"over the size bound", installer1147Digest, SignatureInvalid, append(bytes.Clone(factory), bytes.Repeat([]byte(" "), MaxBundle)...), ""},
		{"a digest in upper case", "sha256:C2EA" + installer1147Digest[11:], OtherDigest, factory, ""},
		{"a digest of another form", "sha512:" + installer1147Digest[7:], OtherDigest, factory, ""},
		{"a tag, not a digest", "v1.14.7", OtherDigest, factory, ""},
		{"signed as another platform's installer", installer1147Digest, OtherInstaller, factory, "aws-installer/" + metal[len("metal-installer/"):]},
		{"signed as another schematic's installer", installer1147Digest, OtherInstaller, factory, "metal-installer/" + strings.Repeat("0", 64)},
		{"no installer asked", installer1147Digest, OtherInstaller, factory, "-"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			image := tc.image
			if image == "" {
				image = metal
			} else if image == "-" {
				image = ""
			}
			if refused := c.Check(tc.bundle, tc.digest, image); refused != tc.want {
				t.Errorf("refused %q, want %q", refused, tc.want)
			}
			if !slices.Contains(InstallerRefusals, tc.want) {
				t.Errorf("%q is not a word of the installer's list", tc.want)
			}
		})
	}
}

// The update path takes no factory signature: the identities do not mix.
func TestTheUpdatePathRefusesTheFactorysSignature(t *testing.T) {
	if _, refused := checker(t).Check(read(t, installer1147Newer), installer1147Digest, "v0.2.0-alpha.3"); refused != SignerNotRelease {
		t.Errorf("the update path: refused %q, want %q", refused, SignerNotRelease)
	}
}

// What the statement and the certificate must say, past the verifier:
// each rule turns a verified signature down on its own.
func TestJudgeInstaller(t *testing.T) {
	hexDigest := installer1147Digest[7:]
	st := func(edit func(*intoto.Statement)) *intoto.Statement {
		s := &intoto.Statement{Type: statementType, PredicateType: SignPredicate,
			Subject: []*intoto.ResourceDescriptor{{Name: "public-registry.image-factory.svc/image-factory/20260914/" + metal, Digest: map[string]string{"sha256": hexDigest}}}}
		if edit != nil {
			edit(s)
		}
		return s
	}
	cert := func(san, issuer string) *certificate.Summary {
		return &certificate.Summary{SubjectAlternativeName: san, Extensions: certificate.Extensions{Issuer: issuer}}
	}
	good := cert(FactorySigner, FactoryIssuer)
	for _, tc := range []struct {
		name string
		st   *intoto.Statement
		cert *certificate.Summary
		want string
	}{
		{"as signed", st(nil), good, ""},
		{"no statement", nil, good, NotSignature},
		{"another statement type", st(func(s *intoto.Statement) { s.Type = "https://in-toto.io/Statement/v0.1" }), good, NotSignature},
		{"an SBOM", st(func(s *intoto.Statement) { s.PredicateType = "https://spdx.dev/Document" }), good, NotSignature},
		{"two subjects", st(func(s *intoto.Statement) { s.Subject = append(s.Subject, s.Subject[0]) }), good, OtherDigest},
		{"another digest", st(func(s *intoto.Statement) { s.Subject[0].Digest["sha256"] = installer11313Digst[7:] }), good, OtherDigest},
		{"two digests", st(func(s *intoto.Statement) { s.Subject[0].Digest["sha512"] = "00" }), good, OtherDigest},
		{"no certificate", st(nil), nil, SignerNotFactory},
		{"another signer", st(nil), cert("someone@talos-production.iam.gserviceaccount.com", FactoryIssuer), SignerNotFactory},
		{"the signer as a prefix", st(nil), cert(FactorySigner+".evil", FactoryIssuer), SignerNotFactory},
		{"another issuer", st(nil), cert(FactorySigner, "https://token.actions.githubusercontent.com"), SignerNotFactory},
		{"no subject name", st(func(s *intoto.Statement) { s.Subject[0].Name = "" }), good, OtherInstaller},
		{"the image as the whole name", st(func(s *intoto.Statement) { s.Subject[0].Name = metal }), good, OtherInstaller},
		{"a name that ends in more", st(func(s *intoto.Statement) { s.Subject[0].Name += "x" }), good, OtherInstaller},
		{"a name that only shares the end", st(func(s *intoto.Statement) {
			s.Subject[0].Name = "registry/xmetal-installer/" + metal[len("metal-installer/"):]
		}), good, OtherInstaller},
	} {
		if got := judgeInstaller(tc.st, tc.cert, hexDigest, metal); got != tc.want {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}
}
