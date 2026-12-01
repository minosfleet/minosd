package pki

import (
	"bytes"
	"crypto/rand"
	"crypto/x509"
	"encoding/asn1"
	"encoding/hex"
	"errors"
	"net/url"
	"regexp"
)

// Binding names one attach of one cluster: the trust relation an agent
// certificate belongs to. The hub makes a new one, at random, each time a
// cluster is attached, and keeps the current one in its records. It is 128
// random bits, written as 32 hexadecimal digits in lower case.
//
// A binding is not a secret: it is in the certificate. It is what the hub
// refuses when a cluster is detached or attached again, because an issued
// certificate cannot be taken back before its dates end.
type Binding string

// bindingBytes is the size of a binding.
const bindingBytes = 16

// NewBinding returns a new random binding.
func NewBinding() Binding {
	b := make([]byte, bindingBytes)
	// crypto/rand.Read fills b or ends the program; it returns no error.
	_, _ = rand.Read(b)
	return Binding(hex.EncodeToString(b))
}

// Valid reports whether b has the one accepted form.
func (b Binding) Valid() bool { return bindingRE.MatchString(string(b)) }

// AgentIdentity is who an agent certificate speaks for: one cluster, and the
// attach of it that the certificate descends from. A certificate carries it
// as its only name, a URI.
type AgentIdentity struct {
	// ClusterID is the hub's identifier of the cluster.
	ClusterID string
	// Binding is the attach the certificate was issued under. Renewal keeps
	// it; attaching the cluster again replaces it in the hub's records, and
	// the hub then refuses the old one.
	Binding Binding
}

// The forms of the names. An identifier is short and has no character that
// means anything in a URI, so that building and parsing a name cannot
// disagree.
const (
	idPattern      = `[A-Za-z0-9](?:[A-Za-z0-9._-]{0,62}[A-Za-z0-9])?`
	bindingPattern = `[0-9a-f]{32}`
)

var (
	idRE          = regexp.MustCompile(`^` + idPattern + `$`)
	bindingRE     = regexp.MustCompile(`^` + bindingPattern + `$`)
	clusterURIRE  = regexp.MustCompile(`^minosd://cluster/(` + idPattern + `)$`)
	identityURIRE = regexp.MustCompile(`^minosd://cluster/(` + idPattern + `)/binding/(` + bindingPattern + `)$`)
)

// ErrBadIdentity is returned for an identifier or a name that is not in the
// one accepted form.
var ErrBadIdentity = errors.New("pki: not a valid agent identity")

// ValidID reports whether s can be a cluster identifier in a certificate.
func ValidID(s string) bool { return idRE.MatchString(s) }

// Valid reports whether both parts are well formed.
func (id AgentIdentity) Valid() bool { return ValidID(id.ClusterID) && id.Binding.Valid() }

// Current reports whether the identity belongs to the binding that the
// hub's records name as the current one of the identity's cluster. A record
// without a well-formed binding (a detached cluster, a record that could
// not be read) matches no identity, and an identity that is not well formed
// (the zero value among them) is current under no record.
//
// For a certificate, CA.VerifyAgent asks this itself. Comparing bindings by
// hand with == is not the same: two empty bindings are equal.
func (id AgentIdentity) Current(active Binding) bool {
	return id.Valid() && active.Valid() && id.Binding == active
}

// clusterURI is the name a certificate request must carry.
func clusterURI(clusterID string) string { return "minosd://cluster/" + clusterID }

// uri is the name an issued certificate carries.
func (id AgentIdentity) uri() string {
	return clusterURI(id.ClusterID) + "/binding/" + string(id.Binding)
}

// soleURI returns the text of the only URI of a certificate or request, and
// false when there is not exactly one.
func soleURI(uris []*url.URL) (string, bool) {
	if len(uris) != 1 || uris[0] == nil {
		return "", false
	}
	return uris[0].String(), true
}

// The extensions of an agent certificate as this package issues them. A
// certificate with any other is not one.
var (
	oidKeyUsage         = asn1.ObjectIdentifier{2, 5, 29, 15}
	oidBasicConstraints = asn1.ObjectIdentifier{2, 5, 29, 19}
	oidAuthorityKeyID   = asn1.ObjectIdentifier{2, 5, 29, 35}
	oidExtKeyUsage      = asn1.ObjectIdentifier{2, 5, 29, 37}
)

// agentIdentity returns the identity an agent certificate carries. It does
// not verify the certificate: CA.verifyAgent does, and calls this. It
// refuses a certificate that is not exactly in the form SignAgent issues:
//
//   - the subject alternative name holds one URI in the accepted form and
//     nothing else, and its bytes are the bytes the hub would write for
//     that identity; it is not marked critical;
//   - the subject is CN=<the cluster of that URI>, byte for byte;
//   - the key usage is a signature and nothing else, the one purpose is
//     client authentication;
//   - basic constraints are present and say "not a CA";
//   - there is no extension besides those four and the authority key
//     identifier;
//   - it is valid for no longer than AgentCertificateLifetime plus the
//     backdate.
//
// The fields the parser fills are checked first, then the bytes: the parser
// does not show a name of a kind it does not read, and it gives two
// spellings of one URI the same text.
func agentIdentity(cert *x509.Certificate) (AgentIdentity, error) {
	if cert == nil || cert.IsCA || cert.KeyUsage != x509.KeyUsageDigitalSignature ||
		len(cert.DNSNames) != 0 || len(cert.IPAddresses) != 0 || len(cert.EmailAddresses) != 0 ||
		len(cert.ExtKeyUsage) != 1 || cert.ExtKeyUsage[0] != x509.ExtKeyUsageClientAuth ||
		len(cert.UnknownExtKeyUsage) != 0 {
		return AgentIdentity{}, ErrBadIdentity
	}
	raw, ok := soleURI(cert.URIs)
	if !ok {
		return AgentIdentity{}, ErrBadIdentity
	}
	m := identityURIRE.FindStringSubmatch(raw)
	if m == nil {
		return AgentIdentity{}, ErrBadIdentity
	}
	id := AgentIdentity{ClusterID: m[1], Binding: Binding(m[2])}

	// Basic constraints must be there: IsCA is also false when they are not.
	if !cert.BasicConstraintsValid {
		return AgentIdentity{}, ErrBadIdentity
	}
	if cert.NotAfter.Sub(cert.NotBefore) > AgentCertificateLifetime+backdate {
		return AgentIdentity{}, ErrBadIdentity
	}

	// The bytes of the name and of the subject, built from the identity
	// that was just read.
	wantSAN, err := sanValueDER(id.uri())
	if err != nil {
		return AgentIdentity{}, ErrBadIdentity
	}
	wantSubject, err := subjectDER(id.ClusterID)
	if err != nil || !bytes.Equal(cert.RawSubject, wantSubject) {
		return AgentIdentity{}, ErrBadIdentity
	}
	names := 0
	for _, ext := range cert.Extensions {
		switch {
		case ext.Id.Equal(oidSubjectAltName):
			if ext.Critical || !bytes.Equal(ext.Value, wantSAN) {
				return AgentIdentity{}, ErrBadIdentity
			}
			names++
		case ext.Id.Equal(oidKeyUsage), ext.Id.Equal(oidExtKeyUsage),
			ext.Id.Equal(oidBasicConstraints), ext.Id.Equal(oidAuthorityKeyID):
			// Read by the parser into the fields checked above; the
			// authority key identifier names the signer, which the chain
			// verification settles.
		default:
			return AgentIdentity{}, ErrBadIdentity
		}
	}
	if names != 1 {
		return AgentIdentity{}, ErrBadIdentity
	}
	return id, nil
}
