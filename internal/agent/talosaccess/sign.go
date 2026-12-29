package talosaccess

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"slices"
	"strings"
	"time"

	"k8s.io/apimachinery/pkg/util/validation"
)

// signed is a Kubernetes client certificate the agent made for itself, with
// its key.
type signed struct {
	key       *held
	notBefore time.Time
	notAfter  time.Time
}

// commonName is the certificate's subject for a node name read from the
// machine: refused unless it is a name Kubernetes would give a node.
func commonName(nodeName string) (string, bool) {
	if nodeName == "" || len(validation.IsDNS1123Subdomain(nodeName)) != 0 {
		return "", false
	}
	return subjectPrefix + nodeName, true
}

// sign makes the agent's client certificate with the issuing CA: subject
// commonName(nodeName), the build's groups, kubeLife from kubeSkew before
// now, for client authentication only. sign clears caKeyPEM before it
// returns, whatever the outcome; the parsed CA key is dropped with the
// function's frame (see the package's comment for what that does not
// promise).
func sign(now time.Time, caCrtPEM, caKeyPEM []byte, nodeName string) (*signed, error) {
	defer clear(caKeyPEM)
	cn, ok := commonName(nodeName)
	if !ok {
		return nil, ErrNodeName
	}
	groups := kubeGroups()
	for _, g := range groups {
		if strings.HasPrefix(g, "system:") {
			return nil, ErrSign
		}
	}
	caCrt, caKey, err := issuer(caCrtPEM, caKeyPEM)
	if err != nil {
		return nil, err
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, ErrSign
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 127))
	if err != nil {
		return nil, ErrSign
	}
	notBefore := now.Add(-kubeSkew).UTC().Truncate(time.Second)
	notAfter := notBefore.Add(kubeLife)
	tmpl := &x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{CommonName: cn, Organization: groups},
		NotBefore:             notBefore,
		NotAfter:              notAfter,
		KeyUsage:              x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
		BasicConstraintsValid: true,
		IsCA:                  false,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, caCrt, key.Public(), caKey)
	if err != nil {
		return nil, ErrSign
	}
	// What was signed is read back and held to what was meant, so that a
	// change of the template cannot pass unseen.
	leaf, err := x509.ParseCertificate(der)
	if err != nil || leaf.CheckSignatureFrom(caCrt) != nil ||
		leaf.Subject.CommonName != cn || !sameSet(leaf.Subject.Organization, groups) ||
		leaf.NotAfter.Sub(leaf.NotBefore) > kubeLife || leaf.IsCA ||
		leaf.KeyUsage != x509.KeyUsageDigitalSignature ||
		!slices.Equal(leaf.ExtKeyUsage, []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}) {
		return nil, ErrSign
	}
	return &signed{
		key:       newHeld(tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key, Leaf: leaf}),
		notBefore: leaf.NotBefore,
		notAfter:  leaf.NotAfter,
	}, nil
}

// sameSet compares groups as a set: DER sorts the values of one name's
// attribute, so the order signed is not the order read back.
func sameSet(a, b []string) bool {
	a, b = slices.Clone(a), slices.Clone(b)
	slices.Sort(a)
	slices.Sort(b)
	return slices.Equal(a, b)
}

// issuer parses the issuing CA and checks that its key is the
// certificate's.
func issuer(caCrtPEM, caKeyPEM []byte) (*x509.Certificate, crypto.Signer, error) {
	cb, _ := pem.Decode(caCrtPEM)
	kb, _ := pem.Decode(caKeyPEM)
	if cb == nil || kb == nil {
		return nil, nil, ErrNoIssuingCA
	}
	defer clear(kb.Bytes)
	caCrt, err := x509.ParseCertificate(cb.Bytes)
	if err != nil || !caCrt.IsCA {
		return nil, nil, ErrNoIssuingCA
	}
	signer := parseSigner(kb.Bytes)
	if signer == nil {
		return nil, nil, ErrNoIssuingCA
	}
	pub, ok := signer.Public().(interface{ Equal(crypto.PublicKey) bool })
	if !ok || !pub.Equal(caCrt.PublicKey) {
		return nil, nil, ErrNoIssuingCA
	}
	return caCrt, signer, nil
}

func parseSigner(der []byte) crypto.Signer {
	if k, err := x509.ParsePKCS8PrivateKey(der); err == nil {
		if s, ok := k.(crypto.Signer); ok {
			return s
		}
		return nil
	}
	if k, err := x509.ParseECPrivateKey(der); err == nil {
		return k
	}
	if k, err := x509.ParsePKCS1PrivateKey(der); err == nil {
		return k
	}
	return nil
}
