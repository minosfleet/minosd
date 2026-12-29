// Package talosaccess obtains the agent's short-lived access, to the other
// machines of its cluster and to Kubernetes, and holds it in memory only.
//
// The agent runs as a container that Talos itself runs on a control plane,
// with access to machined's socket. This package is the one place of the
// module that opens that socket, the one caller of the minting of a Talos
// client key (GenerateClientConfiguration) and the one place that signs a
// certificate with the cluster's Kubernetes CA key. A test over the module
// holds all three.
//
// Talos: one key of the role mintRole and the life mintLife, minted over
// the socket and used through the machine's own apid for every machine.
// It is minted again when half of its life is left, and once more when a
// call meets a TLS refusal (a rotated Talos CA retires every key at once);
// a new connection is dialled after every renewal, because TLS checks a
// certificate at the handshake only.
//
// Kubernetes: a client certificate the agent signs for itself with the
// issuing CA of its machine's configuration, read over the socket for the
// signing and dropped after it. Subject minosd-agent:<the machine's node
// name>, read from the machine; groups fixed by the build: minosd:observe,
// and the manage group besides in the manage build only, whose name is
// written in that build's file alone. Never a system:
// group, never a name or a group handed in from outside: nothing of this
// package takes one. Life kubeLife; renewed when half of it is left, and
// once more at a refusal by the API server, each time with a new client.
//
// What is never done: the administrator's kubeconfig that Talos offers is
// never asked for; no key, certificate body or token is written to a file,
// logged, returned in an error or exported in a trace. The package logs
// nothing and writes no file. Errors name the class of a failure and never
// carry Talos's or the API server's text, which can quote what was sent.
//
// What Go cannot promise: that a key's bytes are gone from memory. Byte
// slices this package owns are cleared after use; the parsed keys (big
// integers inside crypto/ecdsa and crypto/rsa), the protobuf message that
// carried the machine configuration, the gRPC and TLS buffers and copies
// the garbage collector made are not, and cannot be from Go. Swap, core
// dumps and /proc are closed by the container's settings and the process's
// start, not here.
package talosaccess

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/siderolabs/talos/pkg/machinery/client"
	"github.com/siderolabs/talos/pkg/machinery/constants"
	"k8s.io/client-go/kubernetes"
)

// The roles, lives and names of the agent's access. They are constants of
// this package and of nowhere else; tests hold each one against the
// requirement, and a static test holds that the mint request is built from
// them.
const (
	// socketRole is the talos-role of every call on machined's socket.
	socketRole = "os:admin"
	// mintRole is the one role asked of GenerateClientConfiguration:
	// reading a machine's configuration needs os:admin.
	mintRole = "os:admin"
	// mintLife is the minted key's crt_ttl.
	mintLife = 10 * time.Minute
	// kubeLife is the whole life of the Kubernetes client certificate,
	// from its NotBefore to its NotAfter.
	kubeLife = 15 * time.Minute
	// kubeSkew is how far the certificate's NotBefore lies before the
	// signing, for API servers whose clocks run a little behind; it is
	// part of kubeLife, not added to it.
	kubeSkew = time.Minute
	// mintSkew is how far Talos back-dates a minted key's NotBefore.
	mintSkew = time.Minute
	// groupObserve is the group of every certificate the agent signs.
	groupObserve = "minosd:observe"
	// subjectPrefix starts the certificate's common name; the machine's
	// node name follows.
	subjectPrefix = "minosd-agent:"
	// apidEndpoint is the machine's own apid, through which every machine
	// is reached.
	apidEndpoint = "127.0.0.1"
	// socketTimeout bounds each call on the socket.
	socketTimeout = 20 * time.Second
)

// The classes of failure. No error of this package carries more than one of
// these and the caller's own context error.
var (
	ErrSocket       = errors.New("talosaccess: machined's socket cannot be reached")
	ErrMintRefused  = errors.New("talosaccess: the machine refused to mint a key")
	ErrMintInvalid  = errors.New("talosaccess: the minted key is not what was asked for")
	ErrTalosRefused = errors.New("talosaccess: Talos refused a freshly minted key")
	ErrConfig       = errors.New("talosaccess: the machine configuration cannot be read")
	ErrNoIssuingCA  = errors.New("talosaccess: the machine configuration holds no usable Kubernetes issuing CA")
	ErrNodeName     = errors.New("talosaccess: the machine's node name cannot be read or is not a valid name")
	ErrSign         = errors.New("talosaccess: the Kubernetes client certificate could not be made")
	ErrKubeRefused  = errors.New("talosaccess: the API server refused a freshly signed certificate")
	ErrKubeAway     = errors.New("talosaccess: the API server cannot be reached")
	ErrClosed       = errors.New("talosaccess: closed")
)

// Access holds the agent's access. Its zero value is not usable: New makes
// one. It is safe for use by many goroutines at once.
type Access struct {
	// socket is machined's socket; apid the endpoint of the own apid.
	socket string
	apid   string
	// kubeAt, when set, replaces the API server address read from the
	// machine configuration: for the tests of this package only.
	kubeAt string
	now    func() time.Time

	// talosTurn and kubeTurn let one renewal of each run at a time; a
	// caller waits for its turn or for its context.
	talosTurn chan struct{}
	kubeTurn  chan struct{}

	mu     sync.Mutex
	talos  *talosConn
	kube   *kubeConn
	closed bool
}

// New returns the agent's access on machined's socket. Nothing is minted or
// signed until the first call needs it.
func New() *Access {
	return newAccess(constants.MachineSocketPath, apidEndpoint, time.Now)
}

func newAccess(socket, apid string, now func() time.Time) *Access {
	return &Access{
		socket:    socket,
		apid:      apid,
		now:       now,
		talosTurn: make(chan struct{}, 1),
		kubeTurn:  make(chan struct{}, 1),
	}
}

// Talos runs fn with a Talos client on the machine's own apid, authenticated
// by the minted key. fn reaches another machine with client.WithNode on its
// context. The client is valid only while fn runs: it is closed once a
// renewal has replaced it and no call holds it. When fn's error is a TLS
// refusal, the key is minted once more and fn runs once more on a new
// connection; a second refusal returns ErrTalosRefused. Any other error of
// fn is returned as it is.
func (a *Access) Talos(ctx context.Context, fn func(context.Context, *client.Client) error) error {
	conn, err := a.talosConn(ctx, nil)
	if err != nil {
		return err
	}
	err = fn(ctx, conn.c)
	a.releaseTalos(conn)
	if !tlsRefusal(err) {
		return err
	}
	again, err := a.talosConn(ctx, conn)
	if err != nil {
		return err
	}
	defer a.releaseTalos(again)
	if err := fn(ctx, again.c); tlsRefusal(err) {
		return ErrTalosRefused
	} else {
		return err
	}
}

// Kubernetes runs fn with a Kubernetes client authenticated by the agent's
// own certificate. The client is valid only while fn runs. When fn meets a
// refusal of the certificate (401, or a TLS refusal), the machine
// configuration is read again, a new certificate is signed and fn runs once
// more on a new client; a second refusal returns ErrKubeRefused. When the
// API server cannot be reached, ErrKubeAway is returned and nothing is
// signed again. Any other error of fn is returned as it is.
func (a *Access) Kubernetes(ctx context.Context, fn func(context.Context, kubernetes.Interface) error) error {
	conn, err := a.kubeConn(ctx, nil)
	if err != nil {
		return err
	}
	err = fn(ctx, conn.cs)
	a.releaseKube(conn)
	switch {
	case kubeAway(err):
		return ErrKubeAway
	case !kubeRefusal(err):
		return err
	}
	again, err := a.kubeConn(ctx, conn)
	if err != nil {
		return err
	}
	defer a.releaseKube(again)
	err = fn(ctx, again.cs)
	switch {
	case kubeAway(err):
		return ErrKubeAway
	case kubeRefusal(err):
		return ErrKubeRefused
	}
	return err
}

// Close drops the access: connections not in use are closed now, the rest
// when their call ends; the held keys are dropped with them. Calls after
// Close return ErrClosed.
func (a *Access) Close() {
	a.mu.Lock()
	a.closed = true
	t, k := a.talos, a.kube
	a.talos, a.kube = nil, nil
	var closeT, closeK bool
	if t != nil {
		t.retired = true
		closeT = t.refs == 0
	}
	if k != nil {
		k.retired = true
		closeK = k.refs == 0
	}
	a.mu.Unlock()
	if closeT {
		t.close()
	}
	if closeK {
		k.close()
	}
}

// take waits for a turn or for the context.
func take(ctx context.Context, turn chan struct{}) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	select {
	case turn <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// lifeState says what a held certificate is good for at a moment: valid
// between its NotBefore and its NotAfter, fresh while more than half of the
// asked life is left. A clock set back before the NotBefore makes it
// invalid, so a new one is obtained rather than a key held that the
// machine would not take.
func lifeState(now, notBefore, notAfter time.Time, life time.Duration) (valid, fresh bool) {
	valid = !now.Before(notBefore) && now.Before(notAfter)
	fresh = valid && now.Before(notAfter.Add(-life/2))
	return valid, fresh
}
