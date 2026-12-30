// Package talosaccess obtains the agent's short-lived access, to the other
// machines of its cluster and to Kubernetes, and holds it in memory only.
//
// The agent runs as a container that Talos itself runs on a control plane,
// with access to machined's socket. This package opens that socket, mints
// the Talos client key (GenerateClientConfiguration) and signs a
// certificate with the cluster's Kubernetes CA key. What a test holds of
// the rest of the module, and what no static test can hold, is written in
// static_test.go: in short, the module's non-test code under the build tags
// the product builds names none of these ways (the socket's path or a unix
// target, the mint by method, name or request, a CA key of a machine
// configuration, the secrets bundle, a signing in the agent) outside this
// package and a closed list of uses with their reasons. A way reached by a
// value computed at run time, by reflection, by unsafe or by code outside
// the module is not seen.
//
// Talos: one key of the role mintRole and the life mintLife, minted over
// the socket and used through the machine's own apid for every machine. It
// is renewed when half of its own life is gone, in the background while it
// still serves; once more when a call meets the client's own refusal of
// apid's certificate (a rotated Talos CA); a new connection is dialled
// after every renewal, because TLS checks a certificate at the handshake
// only.
//
// Kubernetes: a client certificate the agent signs for itself with the
// issuing CA of its machine's configuration, read over the socket for the
// signing. Subject minosd-agent:<the machine's node name>, read from the
// machine; groups fixed by the build: minosd:observe, and the manage group
// besides in the manage build only, whose name is written in that build's
// file alone. Never a system: group, never a name or a group handed in from
// outside: nothing of this package takes one. Life kubeLife; renewed like
// the key, and once more at a 401 or a TLS refusal of the transport, each
// time with a new client.
//
// Pacing, one rule for both (renewFloor): after an attempt that failed, no
// new one is made for renewFloor, and a key still valid is served
// meanwhile; between two renewals forced by a refusal lie at least
// renewFloor, and within it a refusal is reported without asking again; a
// renewal while a valid key serves runs in the background, so no caller
// waits for a socket that does not answer; a caller with no valid key waits
// at most turnWait for another's attempt.
//
// What the package does not do: it never asks for the administrator's
// kubeconfig; it writes no file, logs nothing, prints nothing and exports
// no trace. Its errors name the class of a failure and never carry Talos's
// or the API server's text, which can quote what was sent.
//
// What Go cannot promise: that a key's bytes are gone from memory. The PEM
// slices of keys this package is handed are cleared once parsed; the parsed
// keys (big integers inside crypto/ecdsa and crypto/rsa), the machine
// configuration's own bytes and its protobuf message, the gRPC and TLS
// buffers and copies the garbage collector made are not, and cannot be
// from Go. Swap, core dumps and /proc are closed by the container's
// settings and the process's start, not here.
package talosaccess

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/siderolabs/talos/pkg/machinery/client"
	"github.com/siderolabs/talos/pkg/machinery/constants"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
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
	// minLeft is the least life left that a minted key must have to be
	// taken. A shorter key is safer and is taken and renewed at half its
	// own life; one below minLeft would be renewed on almost every call.
	minLeft = 2 * time.Minute
	// renewFloor paces the attempts (see the package's comment).
	renewFloor = 30 * time.Second
	// groupObserve is the group of every certificate the agent signs.
	groupObserve = "minosd:observe"
	// subjectPrefix starts the certificate's common name; the machine's
	// node name follows.
	subjectPrefix = "minosd-agent:"
	// apidEndpoint is the machine's own apid, through which every machine
	// is reached.
	apidEndpoint = "127.0.0.1"
	// socketTimeout bounds each call on the socket; turnWait bounds a
	// caller's wait for another's attempt.
	socketTimeout = 20 * time.Second
	turnWait      = socketTimeout + 5*time.Second
	// probeWait bounds the handshake of its own that learns whether apid's
	// certificate was refused (see probe).
	probeWait = 5 * time.Second
)

// The classes of failure. No error of this package carries more than one of
// these and the caller's own context error.
var (
	ErrSocket         = errors.New("talosaccess: machined's socket cannot be reached")
	ErrMintRefused    = errors.New("talosaccess: the machine refused to mint a key")
	ErrMintInvalid    = errors.New("talosaccess: the minted key is not what was asked for")
	ErrTalosRefused   = errors.New("talosaccess: Talos refused a freshly minted key")
	ErrConfig         = errors.New("talosaccess: the machine configuration cannot be read")
	ErrConfigTooLarge = errors.New("talosaccess: the machine configuration is larger than the agent reads")
	ErrConfigNoText   = errors.New("talosaccess: the machine configuration gives no text, so its size cannot be bounded")
	ErrNoIssuingCA    = errors.New("talosaccess: the machine configuration holds no usable Kubernetes issuing CA")
	ErrNodeName       = errors.New("talosaccess: the machine's node name cannot be read or is not a valid name")
	ErrSign           = errors.New("talosaccess: the Kubernetes client certificate could not be made")
	ErrKubeRefused    = errors.New("talosaccess: the API server refused a freshly signed certificate")
	ErrKubeAway       = errors.New("talosaccess: the API server cannot be reached")
	ErrClosed         = errors.New("talosaccess: closed")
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
	// socketTimeout and turnWait are the constants of the same names; the
	// tests of this package shorten them.
	socketTimeout time.Duration
	turnWait      time.Duration
	probeWait     time.Duration

	// base ends background renewals at Close.
	base   context.Context
	cancel context.CancelFunc
	bg     sync.WaitGroup

	mu     sync.Mutex
	talos  slot
	kube   slot
	closed bool
	// probing counts the handshakes of probe that run; Close waits for them.
	probing int
}

// New returns the agent's access on machined's socket. Nothing is minted or
// signed until the first call needs it.
func New() *Access {
	return newAccess(constants.MachineSocketPath, apidEndpoint, time.Now)
}

func newAccess(socket, apid string, now func() time.Time) *Access {
	a := &Access{socket: socket, apid: apid, now: now, socketTimeout: socketTimeout, turnWait: turnWait, probeWait: probeWait}
	a.base, a.cancel = context.WithCancel(context.Background())
	a.talos = slot{turn: make(chan struct{}, 1), obtain: a.mint, refused: ErrTalosRefused}
	a.kube = slot{turn: make(chan struct{}, 1), obtain: a.signKube, refused: ErrKubeRefused}
	return a
}

// Talos runs fn with a Talos client on the machine's own apid, authenticated
// by the minted key. fn reaches another machine with client.WithNode on its
// context. The client is meant for fn's run only; it is closed once a
// renewal has replaced it and no call holds it, and that is all that ends
// it (a client kept past fn works until then). When fn's call fails because
// the client refused apid's certificate, the key is minted once more and fn
// runs once more on a new connection; a second refusal returns
// ErrTalosRefused. Any other error of fn is returned as it is, and fn is
// not run again.
//
// The refusal is read from a handshake the package makes after fn's call
// failed with Unavailable (see probe), not from that call's own: a call
// that failed on a live connection, and may have reached apid, is run a
// second time when apid's certificate is refused at the probe, as after a
// rotation of the Talos CA in between. Until that is changed, fn is for
// reads only.
func (a *Access) Talos(ctx context.Context, fn func(context.Context, *client.Client) error) error {
	e, err := a.acquire(ctx, &a.talos, nil)
	if err != nil {
		return err
	}
	err, refused := a.runTalos(ctx, e, fn)
	if !refused {
		return err
	}
	again, err := a.acquire(ctx, &a.talos, e)
	if err != nil {
		return err
	}
	if err, refused := a.runTalos(ctx, again, fn); refused {
		return ErrTalosRefused
	} else {
		return err
	}
}

func (a *Access) runTalos(ctx context.Context, e *entry, fn func(context.Context, *client.Client) error) (err error, refused bool) {
	defer a.release(e)
	err = fn(ctx, e.talos)
	if err == nil || status.Code(err) != codes.Unavailable {
		return err, false
	}
	return err, a.probe(ctx, e)
}

// Kubernetes runs fn with a Kubernetes client authenticated by the agent's
// own certificate, meant for fn's run only, as Talos's. When fn meets a
// refusal of the certificate (a 401, or a TLS error of the transport), the
// machine configuration is read again, a new certificate is signed and fn
// runs once more on a new client; a second refusal returns ErrKubeRefused.
// When the API server cannot be reached, ErrKubeAway is returned and
// nothing is signed again. Any other error of fn is returned as it is, and
// fn is not run again.
func (a *Access) Kubernetes(ctx context.Context, fn func(context.Context, kubernetes.Interface) error) error {
	e, err := a.acquire(ctx, &a.kube, nil)
	if err != nil {
		return err
	}
	err = a.runKube(ctx, e, fn)
	switch {
	case kubeRefusal(err):
	case kubeAway(err):
		return ErrKubeAway
	default:
		return err
	}
	again, err := a.acquire(ctx, &a.kube, e)
	if err != nil {
		return err
	}
	err = a.runKube(ctx, again, fn)
	switch {
	case kubeRefusal(err):
		return ErrKubeRefused
	case kubeAway(err):
		return ErrKubeAway
	}
	return err
}

func (a *Access) runKube(ctx context.Context, e *entry, fn func(context.Context, kubernetes.Interface) error) error {
	defer a.release(e)
	return fn(ctx, e.kube)
}

// Close drops the access: background renewals end, connections not in use
// are closed now, the rest when their call ends; the held keys are dropped
// with them. Calls after Close return ErrClosed.
func (a *Access) Close() {
	a.mu.Lock()
	a.closed = true
	var now []*entry
	for _, s := range []*slot{&a.talos, &a.kube} {
		if e := s.cur; e != nil {
			s.cur = nil
			e.retired = true
			if e.refs == 0 {
				now = append(now, e)
			}
		}
	}
	a.mu.Unlock()
	a.cancel()
	a.bg.Wait()
	for _, e := range now {
		e.close()
	}
}

// lifeState says what a held certificate is good for at a moment: valid
// between its NotBefore and its NotAfter, fresh while less than half of its
// own life is gone. A clock set back before the NotBefore makes it invalid,
// so a new one is obtained rather than a key held that the machine would
// not take.
func lifeState(now, notBefore, notAfter time.Time) (valid, fresh bool) {
	valid = !now.Before(notBefore) && now.Before(notAfter)
	fresh = valid && now.Before(notBefore.Add(notAfter.Sub(notBefore)/2))
	return valid, fresh
}

// within says whether now lies in [since, since+d). A clock set back before
// since counts as past.
func within(now, since time.Time, d time.Duration) bool {
	return !now.Before(since) && now.Before(since.Add(d))
}
