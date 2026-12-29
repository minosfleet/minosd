package talosaccess

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net"
	"slices"
	"sync/atomic"

	"github.com/siderolabs/talos/pkg/machinery/api/machine"
	"github.com/siderolabs/talos/pkg/machinery/client"
	"github.com/siderolabs/talos/pkg/machinery/constants"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/durationpb"
)

// socketClient opens machined's socket. The socket is local and
// authenticated by the container's access to it, so the connection has no
// transport security of its own.
func (a *Access) socketClient(ctx context.Context) (*client.Client, error) {
	return client.New(ctx, client.WithUnixSocket(a.socket),
		client.WithGRPCDialOptions(grpc.WithTransportCredentials(insecure.NewCredentials())))
}

// socketContext is the context of one call on the socket: bounded, and
// with the one role of every socket call.
func socketContext(ctx context.Context) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithTimeout(ctx, socketTimeout)
	return metadata.AppendToOutgoingContext(ctx, constants.APIAuthzRoleMetadataKey, socketRole), cancel
}

// socketError names the class of a failed call on the socket: the caller's
// context when it ended, ErrSocket when the socket did not answer, the
// given class otherwise. Talos's text is dropped.
func socketError(ctx context.Context, err error, class error) error {
	if ctxErr := ctx.Err(); ctxErr != nil {
		return ctxErr
	}
	switch status.Code(err) {
	case codes.Unavailable, codes.DeadlineExceeded, codes.Canceled:
		return ErrSocket
	}
	return class
}

// mintRequest is the one request of a key: the role and the life are the
// package's constants, and a static test holds that they are written here
// as constants.
func mintRequest() *machine.GenerateClientConfigurationRequest {
	return &machine.GenerateClientConfigurationRequest{
		Roles:  []string{mintRole},
		CrtTtl: durationpb.New(mintLife),
	}
}

// mint asks machined for a key and dials the own apid with it.
func (a *Access) mint(ctx context.Context) (*entry, error) {
	sc, err := a.socketClient(ctx)
	if err != nil {
		return nil, ErrSocket
	}
	defer sc.Close() //nolint:errcheck
	cctx, cancel := socketContext(ctx)
	defer cancel()
	resp, err := sc.GenerateClientConfiguration(cctx, mintRequest())
	if err != nil {
		return nil, socketError(ctx, err, ErrMintRefused)
	}
	msgs := resp.GetMessages()
	for _, m := range msgs {
		// The talosconfig holds the same key again; it is never used.
		clear(m.GetTalosconfig())
		defer clear(m.GetKey())
	}
	if len(msgs) != 1 {
		return nil, ErrMintInvalid
	}
	m := msgs[0]
	pair, err := tls.X509KeyPair(m.GetCrt(), m.GetKey())
	if err != nil {
		return nil, ErrMintInvalid
	}
	leaf, err := x509.ParseCertificate(pair.Certificate[0])
	if err != nil {
		return nil, ErrMintInvalid
	}
	// What came back is held to what was asked: exactly the one role, no
	// longer than the life asked and Talos's back-dating, and not so short
	// that it would be renewed at almost every call.
	if !slices.Equal(leaf.Subject.Organization, []string{mintRole}) ||
		leaf.NotAfter.Sub(leaf.NotBefore) > mintLife+mintSkew ||
		leaf.NotAfter.Sub(a.now()) < minLeft {
		return nil, ErrMintInvalid
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(m.GetCa()) {
		return nil, ErrMintInvalid
	}
	pair.Leaf = leaf
	key := newHeld(pair)
	v := &verifier{roots: roots, name: hostOf(a.apid)}
	c, err := client.New(ctx,
		client.WithTLSConfig(&tls.Config{
			// The chain is verified in VerifyConnection, in full, so that
			// a refusal is known by its type and not by gRPC's text.
			InsecureSkipVerify:   true, //nolint:gosec
			VerifyConnection:     v.verify,
			GetClientCertificate: key.get,
			MinVersion:           tls.VersionTLS13,
		}),
		client.WithEndpoints(a.apid))
	if err != nil {
		key.drop()
		return nil, ErrMintInvalid
	}
	return &entry{talos: c, verify: v, key: key, notBefore: leaf.NotBefore, notAfter: leaf.NotAfter}, nil
}

// verifier verifies apid's certificate as crypto/tls would by default (the
// chain to the CA machined gave, the server name, server authentication)
// and keeps whether its latest handshake was refused, which gRPC would
// hand on as text only.
type verifier struct {
	roots *x509.CertPool
	// name is the host dialled. crypto/tls sends no server name for an IP
	// address, so ConnectionState.ServerName is empty for apid's
	// 127.0.0.1 and the name is taken from the endpoint instead.
	name string
	// refused is the latest handshake's outcome. A connection in gRPC's
	// backoff fails a call with the cached error of that handshake
	// without a new one, so the outcome is kept, not counted per call.
	refused atomic.Bool
}

// hostOf is the host of an endpoint with or without a port.
func hostOf(endpoint string) string {
	if h, _, err := net.SplitHostPort(endpoint); err == nil {
		return h
	}
	return endpoint
}

var errNoPeer = errors.New("no peer certificate or no name to verify")

func (v *verifier) verify(cs tls.ConnectionState) error {
	err := errNoPeer
	if len(cs.PeerCertificates) > 0 && v.name != "" {
		inter := x509.NewCertPool()
		for _, c := range cs.PeerCertificates[1:] {
			inter.AddCert(c)
		}
		_, err = cs.PeerCertificates[0].Verify(x509.VerifyOptions{
			Roots: v.roots, Intermediates: inter, DNSName: v.name,
			KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		})
	}
	v.refused.Store(err != nil)
	return err
}

// talosRefusal says whether a call failed because the client refused
// apid's certificate: an Unavailable status while the latest handshake
// was refused by the verifier. What is left: a refusal of the agent's key
// by apid reaches the client under TLS 1.3 as a reset or an alert that
// gRPC hands on as text only; it is not recognised, and the call's error
// is returned as it is. A rotated Talos CA is recognised all the same:
// apid then presents a certificate of the new CA, which the client refuses
// itself.
func talosRefusal(err error, refused bool) bool {
	return err != nil && refused && status.Code(err) == codes.Unavailable
}
