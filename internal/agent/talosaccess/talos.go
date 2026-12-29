package talosaccess

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"slices"
	"strings"
	"time"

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

// talosConn is one minted key and the connection to the own apid made with
// it. refs counts the calls that hold it; a retired one is closed when the
// last of them ends.
type talosConn struct {
	c         *client.Client
	key       *held
	notBefore time.Time
	notAfter  time.Time
	refs      int
	retired   bool
}

func (t *talosConn) close() {
	_ = t.c.Close()
	t.key.drop()
}

// socketClient opens machined's socket: the one place of the module that
// does. The socket is local and authenticated by the container's access to
// it, so the connection has no transport security of its own.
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
func (a *Access) mint(ctx context.Context) (*talosConn, error) {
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
	// What came back is held to what was asked: the one role, and no
	// longer than the life asked and Talos's back-dating.
	if !slices.Equal(leaf.Subject.Organization, []string{mintRole}) ||
		leaf.NotAfter.Sub(leaf.NotBefore) > mintLife+mintSkew {
		return nil, ErrMintInvalid
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(m.GetCa()) {
		return nil, ErrMintInvalid
	}
	pair.Leaf = leaf
	key := &held{cert: pair}
	c, err := client.New(ctx,
		client.WithTLSConfig(&tls.Config{
			RootCAs:              roots,
			GetClientCertificate: key.get,
			MinVersion:           tls.VersionTLS13,
		}),
		client.WithEndpoints(a.apid))
	if err != nil {
		key.drop()
		return nil, ErrMintInvalid
	}
	return &talosConn{c: c, key: key, notBefore: leaf.NotBefore, notAfter: leaf.NotAfter}, nil
}

// talosConn returns a held connection for a call. stale, when set, is the
// connection whose key a call has just seen refused: it is not handed out
// again.
func (a *Access) talosConn(ctx context.Context, stale *talosConn) (*talosConn, error) {
	if c, err, ok := a.heldTalos(stale); ok {
		return c, err
	}
	if err := take(ctx, a.talosTurn); err != nil {
		return nil, err
	}
	defer func() { <-a.talosTurn }()
	// Another caller may have minted while this one waited.
	if c, err, ok := a.heldTalos(stale); ok {
		return c, err
	}
	n, err := a.mint(ctx)

	a.mu.Lock()
	if a.closed {
		a.mu.Unlock()
		if n != nil {
			n.close()
		}
		return nil, ErrClosed
	}
	if err != nil {
		// A renewal that fails keeps a key that is still valid and was not
		// refused; it is tried again at the next call.
		if cur := a.talos; cur != nil && stale == nil {
			if valid, _ := lifeState(a.now(), cur.notBefore, cur.notAfter, mintLife); valid {
				cur.refs++
				a.mu.Unlock()
				return cur, nil
			}
		}
		a.mu.Unlock()
		return nil, err
	}
	old := a.talos
	a.talos = n
	n.refs++
	closeOld := false
	if old != nil {
		old.retired = true
		closeOld = old.refs == 0
	}
	a.mu.Unlock()
	if closeOld {
		old.close()
	}
	return n, nil
}

// heldTalos hands out the current connection when its key is fresh and not
// the stale one; ok is false when a mint is needed.
func (a *Access) heldTalos(stale *talosConn) (c *talosConn, err error, ok bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.closed {
		return nil, ErrClosed, true
	}
	cur := a.talos
	if cur == nil || cur == stale {
		return nil, nil, false
	}
	if _, fresh := lifeState(a.now(), cur.notBefore, cur.notAfter, mintLife); !fresh {
		return nil, nil, false
	}
	cur.refs++
	return cur, nil, true
}

func (a *Access) releaseTalos(c *talosConn) {
	a.mu.Lock()
	c.refs--
	closeNow := c.retired && c.refs == 0
	a.mu.Unlock()
	if closeNow {
		c.close()
	}
}

// tlsRefusal says whether a call's error is a TLS refusal of the key or of
// the peer: an unknown authority, a bad or expired certificate. gRPC hands
// these on as text in an Unavailable status, so the text is what is read.
// Under TLS 1.3 a server's refusal of the client's certificate can reach
// the client as a reset of the connection instead of an alert; that is not
// recognised here, and the call's error is returned as it is. A rotated
// Talos CA is recognised all the same: apid then presents a certificate of
// the new CA, which the client refuses itself.
func tlsRefusal(err error) bool {
	if err == nil || status.Code(err) != codes.Unavailable {
		return false
	}
	msg := status.Convert(err).Message()
	for _, s := range tlsRefusals {
		if strings.Contains(msg, s) {
			return true
		}
	}
	return false
}

var tlsRefusals = []string{
	"x509: ",
	"tls: bad certificate",
	"tls: unknown certificate authority",
	"tls: expired certificate",
	"tls: certificate required",
	"tls: revoked certificate",
	"tls: unknown certificate",
}
