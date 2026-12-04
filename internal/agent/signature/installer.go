package signature

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"regexp"
	"strings"

	intoto "github.com/in-toto/attestation/go/v1"
	"github.com/sigstore/sigstore-go/pkg/bundle"
	"github.com/sigstore/sigstore-go/pkg/fulcio/certificate"
	"github.com/sigstore/sigstore-go/pkg/root"
	"github.com/sigstore/sigstore-go/pkg/verify"
)

// The Talos image factory's signature of the installer images it builds
// (factory.talos.dev/<platform>-installer/<schematic>:<version>): a cosign
// image signature, kept as an OCI referrer of the image, made keyless by
// the factory's Google service account. Talos documents this identity for
// its own image verification (the keyless rule of ImageVerificationConfig).
// Like the release identity above, it is not a setting: the hub cannot
// change it.
const (
	// FactoryIssuer is the OIDC issuer of the factory's certificate.
	FactoryIssuer = "https://accounts.google.com"
	// FactorySigner is the certificate's subject (its e-mail SAN), exactly.
	FactorySigner = "image-factory-signing@talos-production.iam.gserviceaccount.com"
)

// Words of the installer check only.
const (
	// SignerNotFactory: the bundle verifies, and was not made by the Talos
	// image factory.
	SignerNotFactory = "signerNotFactory"
	// OtherInstaller: the factory signed the digest under the name of
	// another installer than the one asked (another platform or schematic).
	OtherInstaller = "otherInstaller"
)

// InstallerRefusals are the words the installer check refuses with.
var InstallerRefusals = []string{SignatureMissing, SignatureInvalid, SignerNotFactory, OtherDigest, NotSignature, OtherInstaller}

// InstallerChecker checks the signature of a Talos installer image against
// a trusted root, under the image factory's identity. It shares the root
// and the verifier's rules with Checker and nothing else: no rule of the
// agent update (the release workflow, the image name, the version) applies
// to an installer, and no rule of the installer to an update.
type InstallerChecker struct {
	verifier *verify.Verifier
	identity verify.CertificateIdentity
}

// NewInstaller returns the installer checker of the built-in root.
func NewInstaller() (*InstallerChecker, error) { return NewInstallerWithRoot(trustedRootJSON) }

// NewInstallerWithRoot returns the installer checker of the trusted root
// given; tests give another root.
func NewInstallerWithRoot(trustedRoot []byte) (*InstallerChecker, error) {
	tr, err := root.NewTrustedRootFromJSON(trustedRoot)
	if err != nil {
		return nil, errors.New("signature: the trusted root does not read")
	}
	v, err := newVerifier(tr)
	if err != nil {
		return nil, err
	}
	// The subject exactly, not by a pattern: one service account signs.
	id, err := verify.NewShortCertificateIdentity(FactoryIssuer, "", FactorySigner, "")
	if err != nil {
		return nil, errors.New("signature: the factory identity does not compile")
	}
	return &InstallerChecker{verifier: v, identity: id}, nil
}

// Check says whether bundleJSON is the image factory's signature of the
// image of digest ("sha256:<64 hex>"), signed as the installer image
// ("<platform>-installer/<schematic>"): "" when it is, or one word of
// InstallerRefusals. The factory names the statement's subject by its own
// registry's path, which ends in "/<platform>-installer/<schematic>"; the
// version has no signed name and is read from the machine after its boot.
// Nothing of the bundle is put in a word.
func (c *InstallerChecker) Check(bundleJSON []byte, digest, image string) (refused string) {
	if len(bundleJSON) == 0 {
		return SignatureMissing
	}
	hexDigest, ok := strings.CutPrefix(digest, "sha256:")
	want, err := hex.DecodeString(hexDigest)
	if !ok || err != nil || len(want) != sha256.Size || strings.ToLower(hexDigest) != hexDigest {
		return OtherDigest
	}
	if len(bundleJSON) > MaxBundle {
		return SignatureInvalid
	}
	var b bundle.Bundle
	if err := b.UnmarshalJSON(bundleJSON); err != nil {
		return SignatureInvalid
	}
	res, err := c.verifier.Verify(&b, verify.NewPolicy(verify.WithArtifactDigest("sha256", want), verify.WithCertificateIdentity(c.identity)))
	if err != nil {
		return c.classify(&b)
	}
	if res.Signature == nil {
		return SignerNotFactory
	}
	return judgeInstaller(res.Statement, res.Signature.Certificate, hexDigest, image)
}

// installerImage is the form of an installer image as the factory names
// it: "<platform>-installer/<schematic>".
var installerImage = regexp.MustCompile(`^[a-z0-9]{1,24}(-[a-z0-9]{1,24}){0,2}-installer/[0-9a-f]{64}$`)

// judgeInstaller holds what a verified bundle states: an in-toto Statement
// of an image signature, of exactly the digest asked, by the factory's
// certificate. No version is read from the statement: the version an
// installer brings is read from the machine after it booted.
func judgeInstaller(st *intoto.Statement, cert *certificate.Summary, hexDigest, image string) string {
	if st == nil || st.GetType() != statementType || st.GetPredicateType() != SignPredicate {
		return NotSignature
	}
	subjects := st.GetSubject()
	if len(subjects) != 1 || len(subjects[0].GetDigest()) != 1 || subjects[0].GetDigest()["sha256"] != hexDigest {
		return OtherDigest
	}
	if cert == nil || cert.SubjectAlternativeName != FactorySigner || cert.Issuer != FactoryIssuer {
		return SignerNotFactory
	}
	if !installerImage.MatchString(image) || !strings.HasSuffix(subjects[0].GetName(), "/"+image) {
		return OtherInstaller
	}
	return ""
}

// classify says why a bundle the policy refused is refused: it does not
// verify at all, it verifies and is not the factory's, or it is the
// factory's and signs another digest.
func (c *InstallerChecker) classify(b *bundle.Bundle) string {
	if _, err := c.verifier.Verify(b, verify.NewPolicy(verify.WithoutArtifactUnsafe(), verify.WithoutIdentitiesUnsafe())); err != nil {
		return SignatureInvalid
	}
	if _, err := c.verifier.Verify(b, verify.NewPolicy(verify.WithoutArtifactUnsafe(), verify.WithCertificateIdentity(c.identity))); err != nil {
		return SignerNotFactory
	}
	return OtherDigest
}
