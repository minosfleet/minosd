// Package pki is the hub's certificate authority for the agent link. It
// issues two kinds of certificate and nothing else: the hub's own server
// certificate for the link, and client certificates for agents, each bound
// to one cluster and to one attach of it (the binding).
//
// The CA key is a secret of the hub and of the whole fleet, not of any
// cluster: whoever holds it can stand for the hub towards every agent. It
// lives in one file whose path the caller gives, outside the hub's
// database; no function here returns it, prints it or puts it into an
// error.
//
// The hub's link listener (package link) is its caller: it loads the CA,
// serves with a certificate from IssueServer, asks VerifyAgent on every
// request, and calls SignAgent at an agent's enrolment and at its renewal.
package pki

import (
	"bytes"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/asn1"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"time"
)

const (
	// caLifetime is how long a link CA created here is valid. Replacing it
	// means a new pin in every cluster, so it is long.
	caLifetime = 10 * 365 * 24 * time.Hour

	// AgentCertificateLifetime is how long an agent certificate is valid.
	// It outlives an ordinary outage of the hub; an agent renews well
	// before it ends. There is no revocation: until these dates end, only
	// the hub's records (the binding) refuse a certificate.
	AgentCertificateLifetime = 7 * 24 * time.Hour

	// ServerCertificateLifetime is how long the hub's link certificate is
	// valid. Its key is never written anywhere, so a hub makes a new one at
	// every start and before this time ends.
	ServerCertificateLifetime = 30 * 24 * time.Hour

	// MaxCSRBytes bounds the certificate request SignAgent reads.
	MaxCSRBytes = 4096

	// backdate covers a clock that is slightly behind the hub's.
	backdate = time.Minute

	caCommonName = "minosd link CA"
)

// Errors of this package. They name what was refused, never a value.
var (
	// ErrBadRequest is returned for a certificate request that is not
	// exactly what an agent may ask for. Why is not said: the reasons are in
	// the tests, and an answer to an agent does not repeat them.
	ErrBadRequest = errors.New("pki: certificate request refused")

	// ErrCertificate is returned for a certificate that this CA did not
	// issue to an agent, or that is outside its dates.
	ErrCertificate = errors.New("pki: not a valid agent certificate of the link CA")

	// ErrNotCurrent is returned for a valid agent certificate whose binding
	// is not the current one in the hub's record of its cluster: the cluster
	// was detached, or attached again since.
	ErrNotCurrent = errors.New("pki: the certificate's binding is not the cluster's current one")

	// ErrKeyFile is returned when the CA key file cannot be trusted as it
	// is: wrong type of file, another user's file, or a mode that lets
	// others in.
	ErrKeyFile = errors.New("pki: the CA key file must be a regular file of the hub's own user with mode 0600 or stricter")

	// ErrNoCA is returned by the methods of a CA that was not made by NewCA,
	// CreateCA or LoadCA: a nil pointer or a zero value.
	ErrNoCA = errors.New("pki: no link CA")
)

// CA is the link certificate authority. Only NewCA, CreateCA and LoadCA make
// one. A nil *CA or a zero CA signs nothing and accepts nothing: its methods
// return ErrNoCA, an empty pool, no certificate and no fingerprint.
type CA struct {
	cert *x509.Certificate
	key  crypto.Signer
	now  func() time.Time
}

// ready reports whether ca was made by this package.
func (ca *CA) ready() bool {
	return ca != nil && ca.cert != nil && ca.key != nil && ca.now != nil
}

// NewCA creates a link CA in memory, for tests and for CreateCA. A hub that
// ran on one would lose every agent at its next start.
func NewCA() (*CA, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, fmt.Errorf("pki: generating the CA key: %w", err)
	}
	now := time.Now()
	serial, err := newSerial()
	if err != nil {
		return nil, err
	}
	tmpl := &x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{CommonName: caCommonName},
		NotBefore:             now.Add(-backdate),
		NotAfter:              now.Add(caLifetime),
		KeyUsage:              x509.KeyUsageCertSign,
		BasicConstraintsValid: true,
		IsCA:                  true,
		MaxPathLen:            0,
		MaxPathLenZero:        true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, key.Public(), key)
	if err != nil {
		return nil, fmt.Errorf("pki: signing the CA certificate: %w", err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, fmt.Errorf("pki: reading back the CA certificate: %w", err)
	}
	return &CA{cert: cert, key: key, now: time.Now}, nil
}

// CreateCA creates a link CA and writes its certificate and key to the two
// paths. It refuses to overwrite either file. The key file gets mode 0600.
// When the certificate cannot be written, the key file is removed again.
//
// After both files are written, the directory of each is synced, so that a
// power loss does not leave a CA whose certificate went out as the pin and
// whose files are gone. When that sync fails the files stay and the error
// says so: they are a complete CA, which LoadCA accepts.
func CreateCA(certPath, keyPath string) (*CA, error) {
	ca, err := NewCA()
	if err != nil {
		return nil, err
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(ca.key)
	if err != nil {
		return nil, errors.New("pki: encoding the CA key")
	}
	if err := writeNew(keyPath, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER}), 0o600); err != nil {
		return nil, err
	}
	if err := writeNew(certPath, ca.CertificatePEM(), 0o644); err != nil {
		// The key file is this call's own (it did not exist before) and is
		// of no use without its certificate; left behind, it would make the
		// next attempt refuse to overwrite it.
		if rmErr := os.Remove(keyPath); rmErr != nil {
			return nil, fmt.Errorf("%w; the key file %s could not be removed and must be removed by hand", err, keyPath)
		}
		return nil, err
	}
	synced := ""
	for _, dir := range []string{filepath.Dir(keyPath), filepath.Dir(certPath)} {
		if dir == synced {
			continue
		}
		if err := syncDir(dir); err != nil {
			return nil, fmt.Errorf("pki: the CA files %s and %s were written and are left, but their directory could not be synced: %w", certPath, keyPath, err)
		}
		synced = dir
	}
	return ca, nil
}

// Seams for the tests: each is the library's own function everywhere else.
var (
	// syncFile lets a test make a write fail after the file was created.
	syncFile = (*os.File).Sync
	// syncDir makes the entries of a directory durable; a test makes it
	// fail, or looks at what is there when it is called.
	syncDir = func(dir string) error {
		d, err := os.Open(dir)
		if err != nil {
			return err
		}
		return errors.Join(d.Sync(), d.Close())
	}
	// openKeyFile lets a test put another file in the key's place between
	// the look at the path and the opening of it.
	openKeyFile = os.Open
	// createCertificate lets a test sign something other than what SignAgent
	// asked for, as a fault in issuing would.
	createCertificate = x509.CreateCertificate
)

// maxKeyFileBytes bounds the key file LoadCA reads. A P-256 key in PKCS #8
// and PEM is about 240 bytes.
const maxKeyFileBytes = 16 << 10

// writeNew writes a file that must not exist yet. When anything fails after
// the file was created, the file is removed: it is this call's own, and a
// partial one left behind would make every later attempt refuse to
// overwrite it.
func writeNew(path string, data []byte, mode fs.FileMode) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		return fmt.Errorf("pki: creating %s: %w", path, err)
	}
	_, err = f.Write(data)
	if err == nil {
		err = syncFile(f)
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		if rmErr := os.Remove(path); rmErr != nil {
			return fmt.Errorf("pki: writing %s: %w; the partial file could not be removed and must be removed by hand", path, err)
		}
		return fmt.Errorf("pki: writing %s: %w", path, err)
	}
	return nil
}

// LoadCA reads a link CA from its certificate and key files. It refuses a
// key file that is not a regular file, that belongs to another user than
// the one the hub runs as, or that has any mode bit for the group or for
// others; a certificate that is not a self-signed CA or is outside its
// dates; and a key that does not belong to the certificate.
//
// Of the key file's protection it tests the nine mode bits and the owner,
// and nothing else: not access control lists, not extended attributes, not
// other hard links to the file, not the directories above it. A symbolic
// link is refused as the last component of the path only.
func LoadCA(certPath, keyPath string) (*CA, error) {
	certPEM, err := os.ReadFile(certPath)
	if err != nil {
		return nil, fmt.Errorf("pki: reading the CA certificate: %w", err)
	}
	block, rest := pem.Decode(certPEM)
	if block == nil || block.Type != "CERTIFICATE" || len(bytes.TrimSpace(rest)) != 0 {
		return nil, fmt.Errorf("pki: %s must hold exactly one certificate in PEM", certPath)
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return nil, fmt.Errorf("pki: %s is not a certificate", certPath)
	}

	// Lstat, then open and Stat the open file: the mode and the owner that
	// are checked are those of the file that is read. A symbolic link is
	// refused twice: it is not a regular file here, and the file that opens
	// through it is not the file at the path.
	li, err := os.Lstat(keyPath)
	if err != nil {
		return nil, fmt.Errorf("pki: the CA key file: %w", err)
	}
	if !li.Mode().IsRegular() {
		return nil, ErrKeyFile
	}
	f, err := openKeyFile(keyPath)
	if err != nil {
		return nil, fmt.Errorf("pki: the CA key file: %w", err)
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, fmt.Errorf("pki: the CA key file: %w", err)
	}
	if !fi.Mode().IsRegular() || fi.Mode().Perm()&0o077 != 0 || !os.SameFile(li, fi) {
		return nil, ErrKeyFile
	}
	if !ownedByHub(fi) {
		return nil, ErrKeyFile
	}
	if fi.Size() > maxKeyFileBytes {
		return nil, errors.New("pki: the CA key file is too large to be a key")
	}
	keyPEM := make([]byte, fi.Size())
	if _, err := io.ReadFull(f, keyPEM); err != nil {
		return nil, errors.New("pki: reading the CA key file failed")
	}
	// From here on no error wraps another: a parser's error may quote what
	// it read.
	kb, rest := pem.Decode(keyPEM)
	if kb == nil || kb.Type != "PRIVATE KEY" || len(bytes.TrimSpace(rest)) != 0 {
		return nil, errors.New("pki: the CA key file must hold exactly one PKCS #8 private key in PEM")
	}
	parsed, err := x509.ParsePKCS8PrivateKey(kb.Bytes)
	if err != nil {
		return nil, errors.New("pki: the CA key file does not hold a PKCS #8 private key")
	}
	key, ok := parsed.(*ecdsa.PrivateKey)
	if !ok || key.Curve != elliptic.P256() {
		return nil, errors.New("pki: the CA key must be an ECDSA P-256 key")
	}
	return newCAFrom(cert, key, time.Now)
}

func newCAFrom(cert *x509.Certificate, key *ecdsa.PrivateKey, now func() time.Time) (*CA, error) {
	if !cert.IsCA || !cert.BasicConstraintsValid || cert.KeyUsage&x509.KeyUsageCertSign == 0 {
		return nil, errors.New("pki: the CA certificate is not a certificate authority")
	}
	if t := now(); t.Before(cert.NotBefore) || !t.Before(cert.NotAfter) {
		return nil, errors.New("pki: the CA certificate is outside its dates")
	}
	pub, ok := cert.PublicKey.(*ecdsa.PublicKey)
	if !ok || !pub.Equal(key.Public()) {
		return nil, errors.New("pki: the CA key does not belong to the CA certificate")
	}
	if err := cert.CheckSignatureFrom(cert); err != nil {
		return nil, errors.New("pki: the CA certificate is not self-signed")
	}
	return &CA{cert: cert, key: key, now: now}, nil
}

// CertificatePEM returns the CA certificate: the pin that goes into the
// attach material. It is public. A CA that was not made by this package has
// none: the result is nil.
func (ca *CA) CertificatePEM() []byte {
	if !ca.ready() {
		return nil
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: ca.cert.Raw})
}

// Fingerprint returns the SHA-256 of the CA certificate in hexadecimal, for
// an owner who compares the pin by eye. A CA that was not made by this
// package has none: the result is empty.
func (ca *CA) Fingerprint() string {
	if !ca.ready() {
		return ""
	}
	sum := sha256.Sum256(ca.cert.Raw)
	return hex.EncodeToString(sum[:])
}

// Pool returns a pool that holds the CA certificate and nothing else. For a
// CA that was not made by this package the pool is empty, never nil: an
// empty pool trusts nothing, while a nil one means the system's roots to
// crypto/tls.
func (ca *CA) Pool() *x509.CertPool {
	pool := x509.NewCertPool()
	if ca.ready() {
		pool.AddCert(ca.cert)
	}
	return pool
}

func newSerial() (*big.Int, error) {
	// 127 random bits: positive, and within the 20 octets RFC 5280 allows.
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 127))
	if err != nil {
		return nil, fmt.Errorf("pki: generating a serial number: %w", err)
	}
	return serial.Add(serial, big.NewInt(1)), nil
}

// dnsNameRE is a host name of letters, digits and hyphens in labels of at
// most 63 characters. It has no wildcard, no underscore and no final dot.
var dnsNameRE = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9-]{0,61}[A-Za-z0-9])?(?:\.[A-Za-z0-9](?:[A-Za-z0-9-]{0,61}[A-Za-z0-9])?)*$`)

// lastLabelRE finds a last label that is a number: digits only, or "0x"
// or "0X" and then hexadecimal digits or nothing. It is the "ends in a
// number" rule of the WHATWG URL standard's host parser.
var lastLabelRE = regexp.MustCompile(`(?:^|\.)(?:[0-9]+|0[xX][0-9A-Fa-f]*)$`)

// EndsInNumber reports whether the last label of s is a number, decimal or
// hexadecimal: the reason ValidDNSName refuses "1.2.3" and "0x7f.0x1".
func EndsInNumber(s string) bool { return lastLabelRE.MatchString(s) }

// ValidDNSName reports whether s may be a DNS name of the hub's link
// certificate. An address written as a name is not one: it belongs among
// the addresses. Nor is a name whose last label is a number, decimal or
// hexadecimal, such as "1.2.3", "01.2.3.4", "0x7f000001" or "1.2.3.0x4":
// no top-level domain is one, and programs that still read the short,
// zero-padded and hexadecimal forms of an IPv4 address would dial an
// address where the certificate holds a name.
func ValidDNSName(s string) bool {
	return len(s) <= 253 && dnsNameRE.MatchString(s) && !EndsInNumber(s) && net.ParseIP(s) == nil
}

// IssueServer creates a key and a certificate for the hub's link listener,
// valid for the given names and addresses, for server authentication only
// and for ServerCertificateLifetime (or until the CA's own end, if that is
// sooner). It returns the certificate chain in DER (leaf only: agents hold the
// CA) and the key. The key stays in the hub's memory; the caller does not
// write it anywhere.
//
// Every name must be a DNS host name (no wildcard, not empty, not an
// address, its last label not a decimal or hexadecimal number) and every
// address an IPv4 or IPv6 address; one that is not refuses the whole call.
func (ca *CA) IssueServer(dnsNames []string, ips []net.IP) (chain [][]byte, key crypto.Signer, err error) {
	if !ca.ready() {
		return nil, nil, ErrNoCA
	}
	if len(dnsNames)+len(ips) == 0 {
		return nil, nil, errors.New("pki: a server certificate needs a name or an address")
	}
	for _, name := range dnsNames {
		if !ValidDNSName(name) {
			return nil, nil, errors.New("pki: a name of the server certificate is not a DNS host name")
		}
	}
	for _, ip := range ips {
		if ip.To16() == nil {
			return nil, nil, errors.New("pki: an address of the server certificate is not an IP address")
		}
	}
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, nil, fmt.Errorf("pki: generating the server key: %w", err)
	}
	serial, err := newSerial()
	if err != nil {
		return nil, nil, err
	}
	now := ca.now()
	if !now.Before(ca.cert.NotAfter) {
		return nil, nil, errors.New("pki: the CA certificate is outside its dates")
	}
	notAfter := now.Add(ServerCertificateLifetime)
	if notAfter.After(ca.cert.NotAfter) {
		notAfter = ca.cert.NotAfter
	}
	tmpl := &x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{CommonName: "minosd link"},
		NotBefore:             now.Add(-backdate),
		NotAfter:              notAfter,
		KeyUsage:              x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		DNSNames:              dnsNames,
		IPAddresses:           ips,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, ca.cert, k.Public(), ca.key)
	if err != nil {
		return nil, nil, fmt.Errorf("pki: signing the server certificate: %w", err)
	}
	return [][]byte{der}, k, nil
}

var (
	// oidSubjectAltName is the only extension a certificate request may
	// carry.
	oidSubjectAltName = asn1.ObjectIdentifier{2, 5, 29, 17}
	// oidExtensionRequest is the only attribute a certificate request may
	// carry (PKCS #9): the list of requested extensions.
	oidExtensionRequest = asn1.ObjectIdentifier{1, 2, 840, 113549, 1, 9, 14}
)

// subjectDER returns the DER of the subject CN=<cluster> as the standard
// library writes it: one attribute, a PrintableString, or a UTF8String when
// the identifier has an underscore.
func subjectDER(clusterID string) ([]byte, error) {
	return asn1.Marshal(pkix.Name{CommonName: clusterID}.ToRDNSequence())
}

// sanValueDER returns the DER of the value of a subject alternative name
// extension that holds the one URI and nothing else: a sequence of one
// GeneralName, uniformResourceIdentifier [6].
func sanValueDER(uri string) ([]byte, error) {
	return asn1.Marshal([]asn1.RawValue{{Class: asn1.ClassContextSpecific, Tag: 6, Bytes: []byte(uri)}})
}

// requestInfoDER returns the DER of the signed part of the one certificate
// request an agent may send for the cluster with the key (RFC 2986,
// CertificationRequestInfo): version 0, the subject CN=<cluster>, the key,
// and one attribute, an extension request with one extension, the subject
// alternative name with the cluster's URI, not marked critical.
func requestInfoDER(clusterID string, pub *ecdsa.PublicKey) ([]byte, error) {
	subject, err := subjectDER(clusterID)
	if err != nil {
		return nil, err
	}
	san, err := sanValueDER(clusterURI(clusterID))
	if err != nil {
		return nil, err
	}
	spki, err := x509.MarshalPKIXPublicKey(pub)
	if err != nil {
		return nil, err
	}
	attribute, err := asn1.Marshal(struct {
		Type   asn1.ObjectIdentifier
		Values [][]pkix.Extension `asn1:"set"`
	}{oidExtensionRequest, [][]pkix.Extension{{{Id: oidSubjectAltName, Value: san}}}})
	if err != nil {
		return nil, err
	}
	return asn1.Marshal(struct {
		Version    int
		Subject    asn1.RawValue
		PublicKey  asn1.RawValue
		Attributes []asn1.RawValue `asn1:"tag:0"`
	}{0, asn1.RawValue{FullBytes: subject}, asn1.RawValue{FullBytes: spki}, []asn1.RawValue{{FullBytes: attribute}}})
}

// ecdsaWithSHA256DER is the AlgorithmIdentifier of ecdsa-with-SHA256
// (1.2.840.10045.4.3.2) with its parameters absent.
var ecdsaWithSHA256DER = []byte{0x30, 0x0a, 0x06, 0x08, 0x2a, 0x86, 0x48, 0xce, 0x3d, 0x04, 0x03, 0x02}

// checkAgentCSR parses a certificate request and returns its public key if
// the request is exactly what an agent may send for the cluster.
//
// Two layers, each enough to refuse on its own what it covers:
//
//   - The bytes. The hub knows what it expects, so it builds the signed part
//     of the request itself from the cluster's identifier and the request's
//     key, and compares it byte for byte with what was sent; the algorithm
//     identifier beside it is compared with its one encoding. The key and
//     the signature are all a request can choose. This is what refuses the
//     parts the parser does not show: a name of a kind it does not read, a
//     second attribute, a second value in the attribute, another version,
//     another spelling of the same URI or of the same subject.
//   - The fields the parser fills, checked one by one, as before.
func checkAgentCSR(csrDER []byte, clusterID string) (*ecdsa.PublicKey, error) {
	if len(csrDER) == 0 || len(csrDER) > MaxCSRBytes {
		return nil, ErrBadRequest
	}
	csr, err := x509.ParseCertificateRequest(csrDER)
	if err != nil {
		return nil, ErrBadRequest
	}
	// The parser refuses trailing bytes and Raw is its input, so this cannot
	// fail with the pinned Go. It says what the rest relies on.
	if !bytes.Equal(csr.Raw, csrDER) {
		return nil, ErrBadRequest
	}
	if csr.SignatureAlgorithm != x509.ECDSAWithSHA256 || csr.CheckSignature() != nil {
		return nil, ErrBadRequest
	}
	pub, ok := csr.PublicKey.(*ecdsa.PublicKey)
	if !ok || pub.Curve != elliptic.P256() {
		return nil, ErrBadRequest
	}

	// The bytes.
	want, err := requestInfoDER(clusterID, pub)
	if err != nil || !bytes.Equal(csr.RawTBSCertificateRequest, want) {
		return nil, ErrBadRequest
	}
	// The algorithm identifier beside the signed part is not under the
	// signature, and the parser reads its object identifier only: its
	// parameters would be free bytes. It must be the one encoding of
	// ecdsa-with-SHA256, which has no parameters (RFC 5758, section 3.2).
	var outer struct {
		Info      asn1.RawValue
		Algorithm asn1.RawValue
		Signature asn1.BitString
	}
	if rest, err := asn1.Unmarshal(csrDER, &outer); err != nil || len(rest) != 0 ||
		!bytes.Equal(outer.Algorithm.FullBytes, ecdsaWithSHA256DER) {
		return nil, ErrBadRequest
	}

	// The fields.
	if csr.Version != 0 {
		return nil, ErrBadRequest
	}
	if len(csr.Subject.Names) != 1 || csr.Subject.CommonName != clusterID || len(csr.Subject.ExtraNames) != 0 {
		return nil, ErrBadRequest
	}
	if len(csr.DNSNames) != 0 || len(csr.IPAddresses) != 0 || len(csr.EmailAddresses) != 0 {
		return nil, ErrBadRequest
	}
	raw, ok := soleURI(csr.URIs)
	if !ok || raw != clusterURI(clusterID) || clusterURIRE.FindStringSubmatch(raw) == nil {
		return nil, ErrBadRequest
	}
	if len(csr.Extensions) != 1 || !csr.Extensions[0].Id.Equal(oidSubjectAltName) {
		return nil, ErrBadRequest
	}
	return pub, nil
}

// CheckAgentRequest reports whether SignAgent would accept the certificate
// request for the cluster, without signing anything, so that a caller can
// refuse a request before it spends anything on it.
func (ca *CA) CheckAgentRequest(csrDER []byte, clusterID string) error {
	if !ca.ready() {
		return ErrNoCA
	}
	if !ValidID(clusterID) {
		return ErrBadIdentity
	}
	_, err := checkAgentCSR(csrDER, clusterID)
	return err
}

// KeyFingerprint returns how the hub's records name a public key: the
// SHA-256, in lower-case hexadecimal, of its SubjectPublicKeyInfo. A public
// key is not a secret, and neither is this.
func KeyFingerprint(pub crypto.PublicKey) (string, error) {
	der, err := x509.MarshalPKIXPublicKey(pub)
	if err != nil {
		return "", errors.New("pki: the public key cannot be encoded")
	}
	sum := sha256.Sum256(der)
	return hex.EncodeToString(sum[:]), nil
}

// RequestKey returns the public key of an agent's certificate request for
// the cluster when the request is exactly the form SignAgent accepts, and
// ErrBadRequest otherwise. It signs nothing and needs no CA: the hub names
// the key a renewal asks for with it, and the agent checks with it that a
// request it kept is for the key it kept.
func RequestKey(csrDER []byte, clusterID string) (*ecdsa.PublicKey, error) {
	if !ValidID(clusterID) {
		return nil, ErrBadIdentity
	}
	return checkAgentCSR(csrDER, clusterID)
}

// SignAgent issues a client certificate for an agent.
//
// The identity comes from the caller, who took it from the hub's records
// (first contact) or from the certificate that authenticated the call
// (renewal), never from the request. The request contributes its public key
// and nothing else; it must name the same cluster, or it is refused, so
// that a request written for one cluster is never answered with a
// certificate at all when it arrives under another identity.
//
// The certificate is valid for AgentCertificateLifetime. Whether the
// binding is still the cluster's current one is the caller's question to
// the hub's records, before this call: this function signs what it is
// given. At a renewal VerifyAgent has asked it.
//
// What was signed is parsed and checked again before it is returned: it
// must verify as an agent certificate of this CA in exactly the issued form
// (agentIdentity), for the identity asked for and for the request's key. A
// fault in issuing gives an error, not a certificate.
func (ca *CA) SignAgent(csrDER []byte, id AgentIdentity) ([]byte, error) {
	if !ca.ready() {
		return nil, ErrNoCA
	}
	if !id.Valid() {
		return nil, ErrBadIdentity
	}
	pub, err := checkAgentCSR(csrDER, id.ClusterID)
	if err != nil {
		return nil, err
	}
	uri, err := parseURI(id.uri())
	if err != nil {
		return nil, ErrBadIdentity
	}
	serial, err := newSerial()
	if err != nil {
		return nil, err
	}
	now := ca.now()
	notAfter := now.Add(AgentCertificateLifetime)
	if !notAfter.Before(ca.cert.NotAfter) {
		return nil, errors.New("pki: the CA certificate expires before the certificate would")
	}
	tmpl := &x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{CommonName: id.ClusterID},
		NotBefore:             now.Add(-backdate),
		NotAfter:              notAfter,
		KeyUsage:              x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
		BasicConstraintsValid: true,
		URIs:                  uri,
	}
	der, err := createCertificate(rand.Reader, tmpl, ca.cert, pub, ca.key)
	if err != nil {
		return nil, errors.New("pki: signing the agent certificate failed")
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, errors.New("pki: the issued certificate does not parse")
	}
	got, err := ca.verifyAgent(cert)
	if err != nil || got != id {
		return nil, errors.New("pki: the issued certificate is not the agent certificate asked for")
	}
	if issuedTo, ok := cert.PublicKey.(*ecdsa.PublicKey); !ok || !issuedTo.Equal(pub) {
		return nil, errors.New("pki: the issued certificate is not for the key of the request")
	}
	return der, nil
}

// VerifyAgent is the one question the hub asks about a certificate an agent
// presents: is it an agent certificate of this CA, inside its dates now, and
// of the attach that the hub's record of its cluster names as the current
// one? It returns the identity only when all of that holds.
//
// current is the hub's record: for the cluster's identifier it returns the
// binding the record holds now, the empty binding for a cluster that is
// detached or unknown, and an error when the record could not be read.
// VerifyAgent calls it only for a certificate that passed every other
// check, with the identifier from that certificate.
//
// The errors: ErrCertificate for anything that is not a valid agent
// certificate of this CA; ErrNotCurrent for a valid one of an attach that
// has ended; current's own error, wrapped, when the record could not be
// read. The identity is the zero value with every error.
//
// It is for every call, not only for a handshake: a connection can stay
// open past a certificate's dates and past a detach.
func (ca *CA) VerifyAgent(cert *x509.Certificate, current func(clusterID string) (Binding, error)) (AgentIdentity, error) {
	if !ca.ready() {
		return AgentIdentity{}, ErrNoCA
	}
	if current == nil {
		return AgentIdentity{}, errors.New("pki: VerifyAgent needs the hub's record of the cluster")
	}
	id, err := ca.verifyAgent(cert)
	if err != nil {
		return AgentIdentity{}, err
	}
	active, err := current(id.ClusterID)
	if err != nil {
		return AgentIdentity{}, fmt.Errorf("pki: the record of the certificate's cluster could not be read: %w", err)
	}
	if !id.Current(active) {
		return AgentIdentity{}, ErrNotCurrent
	}
	return id, nil
}

// Identify says whose certificate cert is: the identity it carries, when it
// is an agent certificate of this CA inside its dates now. It does not ask
// whether the binding is the current one, so it lets nobody in: only
// VerifyAgent does that. It is for what comes before and after VerifyAgent:
// a TLS handshake, which refuses whatever is not an agent certificate
// without reading a record, and the answer to an agent whose binding has
// ended, which says whether the hub remembers that binding.
//
// The error is ErrCertificate for anything that is not a valid agent
// certificate of this CA; the identity is then the zero value.
func (ca *CA) Identify(cert *x509.Certificate) (AgentIdentity, error) {
	return ca.verifyAgent(cert)
}

// verifyAgent returns the identity of an agent certificate after checking
// that this CA signed it directly, that it is inside its dates now, that
// its key is an ECDSA P-256 key, and that it is an agent certificate in
// exactly the issued form (agentIdentity). It does not ask whether the
// binding is current: VerifyAgent does.
func (ca *CA) verifyAgent(cert *x509.Certificate) (AgentIdentity, error) {
	if !ca.ready() {
		return AgentIdentity{}, ErrNoCA
	}
	if cert == nil {
		return AgentIdentity{}, ErrCertificate
	}
	now := ca.now()
	// The library's own dates check accepts the last instant; the hub
	// does not.
	if now.Before(cert.NotBefore) || !now.Before(cert.NotAfter) {
		return AgentIdentity{}, ErrCertificate
	}
	chains, err := cert.Verify(x509.VerifyOptions{
		Roots:       ca.Pool(),
		CurrentTime: now,
		KeyUsages:   []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	})
	if err != nil {
		return AgentIdentity{}, ErrCertificate
	}
	// Signed by the CA itself: leaf, then the CA, and nothing between. The
	// verification above is given no intermediate certificates and the CA
	// has path length 0, so this is a third statement of the same rule.
	direct := false
	for _, chain := range chains {
		if len(chain) == 2 && chain[1].Equal(ca.cert) {
			direct = true
		}
	}
	if !direct {
		return AgentIdentity{}, ErrCertificate
	}
	if pub, ok := cert.PublicKey.(*ecdsa.PublicKey); !ok || pub.Curve != elliptic.P256() {
		return AgentIdentity{}, ErrCertificate
	}
	id, err := agentIdentity(cert)
	if err != nil {
		return AgentIdentity{}, ErrCertificate
	}
	return id, nil
}
