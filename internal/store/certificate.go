package store

import (
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
)

// ErrCertificate: what was given as a certificate the hub issued is not
// one, or does not say what it was given with. The store keeps nothing of
// it.
var ErrCertificate = errors.New("store: not a certificate as given")

// MaxCertificate is the most bytes of PEM the store keeps of a certificate,
// as the database also holds it.
const MaxCertificate = 16384

// Check holds c to what the store keeps of a certificate, before either
// dialect writes it; the database's own checks stay as a second guard. Its
// PEM is exactly one CERTIFICATE block without headers, in the form
// encoding/pem writes, with nothing before or after it, of at most
// MaxCertificate bytes; the block parses as an X.509 certificate;
// KeyFingerprint is the SHA-256, in lower-case hexadecimal, of its public key
// in PKIX form; NotBefore and NotAfter are its times in Unix seconds. The
// error names what failed and never holds the text.
func (c IssuedCertificate) Check() error {
	if len(c.PEM) > MaxCertificate {
		return fmt.Errorf("%w: longer than %d bytes", ErrCertificate, MaxCertificate)
	}
	block, rest := pem.Decode([]byte(c.PEM))
	if block == nil || block.Type != "CERTIFICATE" || len(block.Headers) != 0 || len(rest) != 0 ||
		string(pem.EncodeToMemory(block)) != c.PEM {
		return fmt.Errorf("%w: not one CERTIFICATE block alone", ErrCertificate)
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return fmt.Errorf("%w: the block is not an X.509 certificate", ErrCertificate)
	}
	der, err := x509.MarshalPKIXPublicKey(cert.PublicKey)
	if err != nil {
		return fmt.Errorf("%w: its public key cannot be encoded", ErrCertificate)
	}
	sum := sha256.Sum256(der)
	if hex.EncodeToString(sum[:]) != c.KeyFingerprint {
		return fmt.Errorf("%w: the fingerprint is not of its key", ErrCertificate)
	}
	if cert.NotBefore.Unix() != c.NotBefore || cert.NotAfter.Unix() != c.NotAfter {
		return fmt.Errorf("%w: its times are not the ones given", ErrCertificate)
	}
	return nil
}
