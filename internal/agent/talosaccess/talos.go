package talosaccess

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"net"
	"slices"
	"strconv"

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
	// crypto/tls verifies apid's certificate: the chain to the CA machined
	// gave, the name dialled (an IP address against the certificate's
	// addresses), server authentication. Under TLS 1.3 it does so before
	// the agent's own certificate is sent.
	cfg := &tls.Config{
		RootCAs:              roots,
		ServerName:           hostOf(a.apid),
		GetClientCertificate: key.get,
		MinVersion:           tls.VersionTLS13,
	}
	c, err := client.New(ctx, client.WithTLSConfig(cfg), client.WithEndpoints(a.apid))
	if err != nil {
		key.drop()
		return nil, ErrMintInvalid
	}
	return &entry{talos: c, tlsConfig: cfg, apidAddr: withApidPort(a.apid), key: key, notBefore: leaf.NotBefore, notAfter: leaf.NotAfter}, nil
}

// hostOf is the host of an endpoint with or without a port.
func hostOf(endpoint string) string {
	if h, _, err := net.SplitHostPort(endpoint); err == nil {
		return h
	}
	return endpoint
}

// withApidPort is the endpoint with apid's port when it names none, as the
// Talos client dials it.
func withApidPort(endpoint string) string {
	if _, _, err := net.SplitHostPort(endpoint); err == nil {
		return endpoint
	}
	return net.JoinHostPort(endpoint, strconv.Itoa(constants.ApidPort))
}

// probe says whether apid's certificate is refused, after a call of fn
// failed with Unavailable. gRPC hands a failed handshake on as text only,
// so the package makes one handshake of its own, with the entry's own TLS
// settings, to the entry's endpoint, and reads the error's type: a
// *tls.CertificateVerificationError is a refusal; any other failure
// (nobody listens, a reset, a timeout) is not, and a success is not.
//
// The handshake is bounded by probeWait and by the caller's context, and
// ends at Close, which waits for it; none starts after Close. It is made
// at most once in renewFloor for an entry: inside that time the call's
// error is returned as it is, which is the stricter of the two readings
// (no outcome is kept to be reused). The connection is closed at once
// below TLS, so nothing is written on it after the handshake.
func (a *Access) probe(ctx context.Context, e *entry) bool {
	a.mu.Lock()
	now := a.now()
	if a.closed || within(now, e.probedAt, renewFloor) {
		a.mu.Unlock()
		return false
	}
	e.probedAt = now
	a.probing++
	a.bg.Add(1)
	wait := a.probeWait
	a.mu.Unlock()
	defer func() {
		a.mu.Lock()
		a.probing--
		a.mu.Unlock()
		a.bg.Done()
	}()
	pctx, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	stop := context.AfterFunc(a.base, cancel)
	defer stop()
	d := &tls.Dialer{Config: e.tlsConfig.Clone()}
	conn, err := d.DialContext(pctx, "tcp", e.apidAddr)
	if err == nil {
		if tc, ok := conn.(*tls.Conn); ok {
			_ = tc.NetConn().Close()
		} else {
			_ = conn.Close()
		}
		return false
	}
	var refused *tls.CertificateVerificationError
	return errors.As(err, &refused)
}
