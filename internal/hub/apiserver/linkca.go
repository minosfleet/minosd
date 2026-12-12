package apiserver

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/pem"
	"errors"

	"github.com/minosfleet/minosd/internal/api/server"
)

// errLinkCANotPlain is what the hub logs when the link CA certificate it was
// given is not one plain CA certificate. It names nothing of the bytes.
var errLinkCANotPlain = errors.New("link CA read: what this hub holds as its link CA certificate is not exactly one plain CA certificate, so it is not served")

// GetLinkCA reads the certificate of the hub's link CA, its fingerprint and
// the address agents dial.
// The answer is built from the parsed certificate alone, never from the bytes
// as they were given, and anything in them besides one plain CA certificate
// refuses the read: a key that came with them can never be served.
func (s *Server) GetLinkCA(ctx context.Context, _ server.GetLinkCARequestObject) (server.GetLinkCAResponseObject, error) {
	caPEM, err := s.attach.linkCA(ctx)
	if err != nil {
		return nil, err
	}
	if len(caPEM) == 0 {
		return server.GetLinkCA404ApplicationProblemPlusJSONResponse(problem(404, noLinkCA)), nil
	}
	cert, err := OneCACertificate(caPEM)
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(cert.Raw)
	out := server.LinkCA{
		Authority:   string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cert.Raw})),
		Fingerprint: hex.EncodeToString(sum[:]),
	}
	// The address agents dial, as attach links carry it: public, as the
	// certificate is, and what an attach by join token needs besides.
	if s.attach.LinkURL != "" {
		out.Address = &s.attach.LinkURL
	}
	return server.GetLinkCA200JSONResponse(out), nil
}

// OneCACertificate returns the one CA certificate data holds in PEM. It
// refuses anything else: no block, a block of another type or with headers,
// a second block, text outside the block, bytes that do not parse, or a
// certificate that is not a CA's.
func OneCACertificate(data []byte) (*x509.Certificate, error) {
	// pem.Decode skips whatever comes before a block: the bytes must begin
	// with it.
	if !bytes.HasPrefix(bytes.TrimSpace(data), []byte("-----BEGIN CERTIFICATE-----")) {
		return nil, errLinkCANotPlain
	}
	block, rest := pem.Decode(data)
	if block == nil || block.Type != "CERTIFICATE" || len(block.Headers) != 0 || len(bytes.TrimSpace(rest)) != 0 {
		return nil, errLinkCANotPlain
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil || !cert.BasicConstraintsValid || !cert.IsCA {
		return nil, errLinkCANotPlain
	}
	return cert, nil
}
