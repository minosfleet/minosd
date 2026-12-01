package pki

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"net/url"
)

func parseURI(s string) ([]*url.URL, error) {
	u, err := url.Parse(s)
	if err != nil {
		return nil, err
	}
	if u.String() != s {
		return nil, errors.New("pki: the name does not survive parsing")
	}
	return []*url.URL{u}, nil
}

// NewAgentKey creates the key an agent keeps in its cluster.
func NewAgentKey() (crypto.Signer, error) {
	return ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
}

// NewAgentCSR returns the certificate request, in DER, that an agent sends
// for its cluster: the form SignAgent accepts. It contains the public half
// of the key and a signature, never the key.
func NewAgentCSR(key crypto.Signer, clusterID string) ([]byte, error) {
	if !ValidID(clusterID) {
		return nil, ErrBadIdentity
	}
	uri, err := parseURI(clusterURI(clusterID))
	if err != nil {
		return nil, ErrBadIdentity
	}
	return x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{
		Subject:            pkix.Name{CommonName: clusterID},
		URIs:               uri,
		SignatureAlgorithm: x509.ECDSAWithSHA256,
	}, key)
}
