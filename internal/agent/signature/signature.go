// Package signature decides whether the manage agent may take an update to
// an image: the image's signature must be one this project's release
// workflow made, at a release tag, for that exact digest, and for the
// manage agent's image of a version higher than the agent's own.
//
// The check runs in the agent, offline, against a Sigstore trusted root
// built into the binary (trusted_root.json here, refreshed with make
// agent-trusted-root; never fetched at run time). The hub only relays the
// signature bundle it read from the registry: it cannot make one, and it
// cannot replace the root. sigstore-go links an HTTP client (its TUF
// client and the Rekor client); the verify path used here makes no network
// call (TestTheCheckMakesNoNetworkCall).
//
// Only the manage build links this package (cmd/minosd-agent,
// TestTheObserveBinaryLinksNoWriteCall).
//
// Each refusal is one word of a closed list (Refusals), which the hub
// shows. Nothing of the bundle is ever put in a word.
package signature

import (
	"bytes"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"errors"
	"regexp"
	"strings"

	intoto "github.com/in-toto/attestation/go/v1"
	"github.com/sigstore/sigstore-go/pkg/bundle"
	"github.com/sigstore/sigstore-go/pkg/fulcio/certificate"
	"github.com/sigstore/sigstore-go/pkg/root"
	"github.com/sigstore/sigstore-go/pkg/verify"
	"golang.org/x/mod/semver"
)

// The refusals of the signature check: words of the hub's closed list.
const (
	// SignatureMissing: the offer carries no signature bundle.
	SignatureMissing = "signatureMissing"
	// SignatureInvalid: the bundle does not read as a Sigstore bundle, or
	// does not verify against the built-in root (its certificate chain, its
	// transparency log entry, its signed timestamp, its signature).
	SignatureInvalid = "signatureInvalid"
	// SignerNotRelease: the bundle verifies, and was not made by this
	// project's release workflow at a release tag.
	SignerNotRelease = "signerNotRelease"
	// OtherDigest: the bundle signs another image than the one offered.
	OtherDigest = "otherDigest"
	// NotSignature: the bundle is another kind of statement than an image
	// signature (an SBOM attestation by the same workflow, for one).
	NotSignature = "notSignature"
	// OtherAgentImage: the signed image is not the manage agent's (the
	// observe agent's, or the hub's, signed by the same workflow).
	OtherAgentImage = "otherAgentImage"
	// VersionNotSigned: the signed version is missing, or is not the tag of
	// the workflow that signed it.
	VersionNotSigned = "versionNotSigned"
	// NotNewer: the signed version is not higher than the agent's own.
	NotNewer = "notNewer"
	// OwnVersionUnknown: the agent's own version is not a release version,
	// so no version can be shown to be higher.
	OwnVersionUnknown = "ownVersionUnknown"
)

// Refusals are the words above.
var Refusals = []string{
	SignatureMissing, SignatureInvalid, SignerNotRelease, OtherDigest, NotSignature,
	OtherAgentImage, VersionNotSigned, NotNewer, OwnVersionUnknown,
}

// Who signs, and what. A fork that publishes its own releases changes
// these and builds its own agent: they are not a setting, so that the hub
// cannot change them.
const (
	// Issuer is the OIDC issuer of GitHub Actions.
	Issuer = "https://token.actions.githubusercontent.com"
	// Repository is the source repository of the releases.
	Repository = "https://github.com/minosfleet/minosd"
	// Workflow is the release workflow's identity, without its tag.
	Workflow = Repository + "/.github/workflows/release.yml@refs/tags/"
	// RepositoryID and OwnerID are GitHub's numbers of this repository and
	// its organisation, which the certificate carries: a name can pass to
	// someone else (a rename, a transfer, a deletion), these numbers do not.
	RepositoryID = "1479801543"
	OwnerID      = "359639031"
	// SignPredicate is the predicate type of a cosign image signature.
	SignPredicate = "https://sigstore.dev/cosign/sign/v1"
	// statementType is the in-toto Statement the signature is.
	statementType = "https://in-toto.io/Statement/v1"
	// ManageImage is the short name the release signs the manage agent's
	// image under (cosign's -a image=...): a name, not a registry path.
	ManageImage = "minosd-agent-manage"
)

// MaxBundle is the largest bundle read. A cosign signature bundle is about
// 11 kB; an SBOM attestation, which is refused for what it states, is over
// 1 MB. The link carries at most agentimage.MaxBundle.
const MaxBundle = 2 << 20

// releaseVersion is the form of a release tag: semantic version 2.0 with a
// "v", a pre-release allowed, no build metadata.
const releaseVersion = `v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(-[0-9A-Za-z-]+(\.[0-9A-Za-z-]+)*)?`

var (
	releaseRE  = regexp.MustCompile(`^` + releaseVersion + `$`)
	identityRE = `^` + regexp.QuoteMeta(Workflow) + releaseVersion + `$`
)

//go:embed trusted_root.json
var trustedRootJSON []byte

// TrustedRoot is the Sigstore trusted root built into the agent.
func TrustedRoot() []byte { return bytes.Clone(trustedRootJSON) }

// Checker checks an update's signature against a trusted root.
type Checker struct {
	verifier *verify.Verifier
	identity verify.CertificateIdentity
}

// New returns the checker of the built-in root.
func New() (*Checker, error) { return NewWithRoot(trustedRootJSON) }

// NewWithRoot returns a checker of the trusted root given; tests give
// another root.
func NewWithRoot(trustedRoot []byte) (*Checker, error) {
	tr, err := root.NewTrustedRootFromJSON(trustedRoot)
	if err != nil {
		return nil, errors.New("signature: the trusted root does not read")
	}
	// One embedded certificate timestamp, one transparency log entry, and
	// one RFC 3161 timestamp of a timestamping authority of the root: the
	// certificate is checked at that time, not now. Not
	// WithoutStatementPredicate: its summary of the statement drops the
	// subject's annotations, which the rules below read.
	v, err := newVerifier(tr)
	if err != nil {
		return nil, err
	}
	c := &Checker{verifier: v}
	if err := c.withIdentity(identityRE); err != nil {
		return nil, err
	}
	return c, nil
}

// newVerifier is the verifier of a trusted root: one embedded certificate
// timestamp, one transparency log entry, and one RFC 3161 timestamp of a
// timestamping authority of the root.
func newVerifier(tr *root.TrustedRoot) (*verify.Verifier, error) {
	v, err := verify.NewVerifier(tr,
		verify.WithSignedCertificateTimestamps(1),
		verify.WithTransparencyLog(1),
		verify.WithSignedTimestamps(1))
	if err != nil {
		return nil, errors.New("signature: no verifier can be made of the trusted root")
	}
	return v, nil
}

// withIdentity sets the identity the policy asks for: the issuer, and the
// certificate's identity by a regular expression.
func (c *Checker) withIdentity(re string) error {
	id, err := verify.NewShortCertificateIdentity(Issuer, "", "", re)
	if err != nil {
		return errors.New("signature: the release identity does not compile")
	}
	c.identity = id
	return nil
}

// Check says whether the agent, of version own, may take an update to the
// image of digest ("sha256:<64 hex>") signed by bundleJSON. It returns the
// signed version, or refused, one word of Refusals.
func (c *Checker) Check(bundleJSON []byte, digest, own string) (version, refused string) {
	if len(bundleJSON) == 0 {
		return "", SignatureMissing
	}
	hexDigest, ok := strings.CutPrefix(digest, "sha256:")
	want, err := hex.DecodeString(hexDigest)
	if !ok || err != nil || len(want) != sha256.Size || strings.ToLower(hexDigest) != hexDigest {
		return "", OtherDigest
	}
	if len(bundleJSON) > MaxBundle {
		return "", SignatureInvalid
	}
	var b bundle.Bundle
	if err := b.UnmarshalJSON(bundleJSON); err != nil {
		return "", SignatureInvalid
	}
	res, err := c.verifier.Verify(&b, verify.NewPolicy(verify.WithArtifactDigest("sha256", want), verify.WithCertificateIdentity(c.identity)))
	if err != nil {
		return "", c.classify(&b)
	}
	if res.Signature == nil {
		return "", SignerNotRelease
	}
	return judge(res.Statement, res.Signature.Certificate, hexDigest, own)
}

// judge holds what a verified bundle states to the rules of the update: an
// in-toto Statement of an image signature, of exactly the digest offered,
// signed by the release workflow at a release tag, for the manage agent's
// image at that tag's version, higher than the agent's own.
func judge(st *intoto.Statement, cert *certificate.Summary, hexDigest, own string) (version, refused string) {
	if st == nil || st.GetType() != statementType || st.GetPredicateType() != SignPredicate {
		return "", NotSignature
	}
	subjects := st.GetSubject()
	if len(subjects) != 1 || len(subjects[0].GetDigest()) != 1 || subjects[0].GetDigest()["sha256"] != hexDigest {
		return "", OtherDigest
	}
	notes := subjects[0].GetAnnotations().GetFields()
	if notes["image"].GetStringValue() != ManageImage {
		return "", OtherAgentImage
	}
	// The tag of the workflow that signed: the certificate's identity
	// matched identityRE, and its source repository and ref must say the
	// same.
	if cert == nil {
		return "", SignerNotRelease
	}
	tag, ok := strings.CutPrefix(cert.SubjectAlternativeName, Workflow)
	if !ok || !releaseRE.MatchString(tag) || cert.Issuer != Issuer || cert.SourceRepositoryURI != Repository || cert.SourceRepositoryRef != "refs/tags/"+tag ||
		cert.SourceRepositoryIdentifier != RepositoryID || cert.SourceRepositoryOwnerIdentifier != OwnerID {
		return "", SignerNotRelease
	}
	if notes["version"].GetStringValue() != tag {
		return "", VersionNotSigned
	}
	// Both must be valid semantic versions for the comparison: an invalid
	// one sorts below every valid one, which would let any release pass as
	// newer (a pre-release number with a leading zero passes releaseRE).
	if !semver.IsValid(tag) {
		return "", SignerNotRelease
	}
	if !releaseRE.MatchString(own) || !semver.IsValid(own) {
		return "", OwnVersionUnknown
	}
	if semver.Compare(tag, own) <= 0 {
		return tag, NotNewer
	}
	return tag, ""
}

// classify says why a bundle the policy refused is refused: it does not
// verify at all, it verifies and is not the release workflow's, or it is
// the release workflow's and signs another digest.
func (c *Checker) classify(b *bundle.Bundle) string {
	if _, err := c.verifier.Verify(b, verify.NewPolicy(verify.WithoutArtifactUnsafe(), verify.WithoutIdentitiesUnsafe())); err != nil {
		return SignatureInvalid
	}
	if _, err := c.verifier.Verify(b, verify.NewPolicy(verify.WithoutArtifactUnsafe(), verify.WithCertificateIdentity(c.identity))); err != nil {
		return SignerNotRelease
	}
	return OtherDigest
}
