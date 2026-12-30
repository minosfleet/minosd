// Package linkclient is the agent's end of the agent link: it enrols with a
// join token, keeps the key and the certificate, renews the certificate and
// opens a session with Hello.
//
// What it trusts and what it sends:
//
//   - The hub is trusted through the pinned certificates of its link CA and
//     through nothing else: not the system's roots, and no name but the one
//     in the hub's address.
//   - The key is made here and never sent. What leaves is a certificate
//     request (the public half and a signature) and, once, the join token.
//   - No redirect is followed: what is sent goes to the pinned hub's
//     address and nowhere else.
//   - The join token is taken as the path of the file that holds it. Its
//     value is in no error and no log line; this package writes no log.
//   - A certificate the hub answers with is held against the key, the pin
//     and the cluster before it is kept. What the hub says decides nothing
//     else here, besides the offers of ApplyPoll that an agent in the
//     manage mode runs (an apply request, an agent update, an upgrade
//     request or its resume), each checked for its form here and by the
//     agent before anything is done.
//
// Of this module the package imports the generated protocol, internal/pki
// and internal/agentimage, and nothing else (a test holds the list): not
// the hub's listener, its store or its API. internal/pki is shared with the
// hub: it
// is where an agent's key and certificate request are made, and it also
// holds the hub's signing code, which an agent binary therefore carries and
// has no CA key to use with.
package linkclient

import (
	"bytes"
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/binary"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"os"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"connectrpc.com/connect"

	"github.com/minosfleet/minosd/internal/link/intentanswer"
	"github.com/minosfleet/minosd/internal/link/linkv1alpha1"
	"github.com/minosfleet/minosd/internal/link/linkv1alpha1/linkv1alpha1connect"
	"github.com/minosfleet/minosd/internal/pki"
)

// RefusedHeader is the response header in which the hub names why it
// refused a request. The reasons below are the hub's words; a test of the
// hub's side holds both to the hub's own constants.
const RefusedHeader = "Minosd-Link-Refused"

// What the hub refuses with, as errors. Unknown and revoked are final for
// the certificate the agent holds: it stops, and the owner attaches the
// cluster again (A2 of the protocol).
var (
	// ErrJoinRefused: the join token does not count: it is unknown, used,
	// expired or revoked. The owner issues another.
	ErrJoinRefused = errors.New("linkclient: the hub refused the join token")
	// ErrOtherCluster: the join token counts and is not spent: the record it
	// is for was another Kubernetes cluster's. The owner attaches this
	// cluster under a record of its own.
	ErrOtherCluster = errors.New("linkclient: the hub's record is of another Kubernetes cluster")
	// ErrJoinTokenForm: the join token file holds no value of the form a
	// hub gives, so nothing was sent. The owner creates the Secret again
	// from the token.
	ErrJoinTokenForm = errors.New("linkclient: the join token file does not hold a join token as the hub gives it; create the Secret again from that token")
	// ErrRevoked: the binding of the certificate was replaced by a new
	// enrolment of the cluster. Final.
	ErrRevoked = errors.New("linkclient: the hub has revoked this agent's binding")
	// ErrUnknown: the hub knows no such binding: it lost its records, or the
	// cluster was detached on the hub's side, which deletes its record. The
	// owner attaches the cluster again.
	ErrUnknown = errors.New("linkclient: the hub does not know this agent's binding")
	// ErrCertificate: the hub did not accept the certificate: it is past
	// its dates there, or, for an agent whose key the hub pins, its key was
	// replaced twice since (another process of the agent renewed: a copy
	// of its directory). The owner issues a join token.
	ErrCertificate = errors.New("linkclient: the hub did not accept this agent's certificate")
	// ErrRequest: the hub refused the form of the request, or the
	// certificate request.
	ErrRequest = errors.New("linkclient: the hub refused the request")
	// ErrForm: the cluster has an agent of today's form, in a Deployment:
	// the agents that Talos runs are not bound to it. The join token is not
	// spent. The owner detaches that agent first.
	ErrForm = errors.New("linkclient: the hub's record of the cluster has an agent of today's form")
	// ErrUnavailable: the hub could not decide now. Not final.
	ErrUnavailable = errors.New("linkclient: the hub cannot answer now")
	// ErrBusy: a live session belongs to another stream. Not final: back
	// off and say Hello again.
	ErrBusy = errors.New("linkclient: another stream holds the session")

	// ErrHubNotPinned: what answered at the hub's address did not show a
	// certificate of the pinned CA for the hub's name, inside its dates by
	// this machine's clock. Nothing was sent to it. If the hub's CA was
	// replaced, the owner attaches the cluster again; if not, something
	// else answers at that address.
	ErrHubNotPinned = errors.New("linkclient: the hub's certificate is not one of the pinned CA for the hub's name")
	// ErrHandshakeRefused: a call that showed this agent's certificate got
	// a connection to the pinned hub (the hub's certificate verified) and
	// was then ended by a TLS alert: the hub did not take the agent's
	// certificate at the handshake (it ended by the hub's clock, or is not
	// of the hub's CA). It is a hint for the owner, never final by itself:
	// the agent keeps trying, and the owner may have to attach the cluster
	// again. It is not complete either: in TLS 1.3 the refusal can also
	// show as a connection that closed, which cannot be told from a network
	// that failed and is reported as any other failure. An alert on a call
	// that had no verified connection, or showed no certificate, is never
	// reported as this.
	ErrHandshakeRefused = errors.New("linkclient: the hub refused this agent's certificate at the handshake")

	// ErrNoIdentity: there is no key and certificate to call with: enrol
	// first.
	ErrNoIdentity = errors.New("linkclient: no certificate; enrol first")
	// ErrExpired: the certificate is past its dates by this machine's
	// clock. It is not dialled with; the owner issues a join token.
	ErrExpired = errors.New("linkclient: the certificate is past its dates")
	// ErrBadAnswer: the hub answered with something that is not this
	// agent's certificate, or not an answer of the protocol. Nothing of it
	// was kept.
	ErrBadAnswer = errors.New("linkclient: the hub's answer is not what was asked for")
)

var refusals = map[string]error{
	"join":         ErrJoinRefused,
	"otherCluster": ErrOtherCluster,
	"revoked":      ErrRevoked,
	"unknown":      ErrUnknown,
	"certificate":  ErrCertificate,
	"request":      ErrRequest,
	"unavailable":  ErrUnavailable,
	"overload":     ErrUnavailable,
	"fenced":       ErrFenced,
	"report":       ErrReportRefused,
	"size":         ErrSnapshotTooLarge,
	"form":         ErrForm,
}

// Reasons returns the hub's words this client understands, for the test
// that holds them against the hub's.
func Reasons() []string {
	out := make([]string, 0, len(refusals))
	for r := range refusals {
		out = append(out, r)
	}
	return out
}

// Identity is what an agent keeps: its key and its certificate (DER).
type Identity struct {
	Key         crypto.Signer
	Certificate []byte
}

// IdentityStore keeps the identity across restarts. In a cluster it is the
// agent's Secret; here it is a file or memory.
type IdentityStore interface {
	// Load returns what was saved, or nil when nothing was.
	Load(ctx context.Context) (*Identity, error)
	// Save replaces what was saved, key and certificate together.
	Save(ctx context.Context, id *Identity) error
}

// Pending is the next key of a renewal and the request for it, kept before
// the request is first sent and until it is answered: the request is sent
// again as it is, never made anew, so that a renewal whose answer was lost
// asks the hub for the key it may have signed already.
type Pending struct {
	Key     crypto.Signer
	Request []byte // the certificate request, DER
}

// ErrPendingExists: a renewal is kept already; SavePending keeps none in
// its place.
var ErrPendingExists = errors.New("linkclient: a renewal is kept already")

// PendingStore keeps a renewal's next key and its request across restarts:
// the store of an agent whose key the hub pins (Config.KeyPinned).
type PendingStore interface {
	// LoadPending returns the renewal kept, or nil when none is.
	LoadPending(ctx context.Context) (*Pending, error)
	// SavePending keeps the renewal, durably: when it returns nil, the
	// renewal is on disk and loads after a crash or a power loss. When one
	// is kept already it keeps nothing and returns ErrPendingExists: two
	// processes on one directory send one renewal.
	SavePending(ctx context.Context, p *Pending) error
	// ClearPending forgets the renewal kept, once its answer is kept.
	ClearPending(ctx context.Context) error
}

// Config is what a Client is made from.
type Config struct {
	// HubURL is the address of the hub's link: https://host[:port].
	HubURL string
	// HubCAPEM is the pin: the certificate of the hub's link CA, PEM.
	HubCAPEM []byte
	// ClusterID is the hub's identifier of this cluster.
	ClusterID string
	// Store keeps the key and the certificate.
	Store IdentityStore
	// KeyPinned says that the hub pins this agent's key: an agent that
	// Talos runs. Its certificate is renewed daily, its next key and the
	// request for it are kept in Store (which must be a PendingStore)
	// before the request is first sent, and that same request is sent
	// until it is answered. The hub revokes an agent that asks under its
	// previous key for any key but the one it signed last. Unset, the
	// client renews as today's agent does: after a third of the
	// certificate's life, with a new key at every try.
	KeyPinned bool
	// Now is the clock; nil for time.Now.
	Now func() time.Time
	// PingAfter and PingTimeout are the health check of a connection to
	// the hub (pingAfter and pingTimeout when zero); tests shorten them.
	PingAfter, PingTimeout time.Duration
	// UpgradesKubernetes says that this build runs upgrade requests of
	// kind kubernetes: its Hello says so with its upgrade requests, and it
	// takes an offer of that kind. Only the manage build sets it.
	UpgradesKubernetes bool
	// UpgradeSteps says that this build runs upgrade requests in steps: its
	// Hello says so with its upgrade requests, and it takes the pauses the
	// hub tells it. Only the manage build sets it.
	UpgradeSteps bool
	// KubernetesCA names the cluster the agent runs in (clusterca.OfPod);
	// nil for an agent that does not say it. It is asked again at each
	// call: the owner may rotate the CA.
	KubernetesCA func() []string
}

// Client is one agent's end of the link.
type Client struct {
	clusterID string
	// kubernetes says that this build runs upgrade requests of kind
	// kubernetes (Config.UpgradesKubernetes).
	kubernetes bool
	// steps says that this build runs upgrade requests in steps
	// (Config.UpgradeSteps).
	steps bool
	// kubeCA is Config.KubernetesCA, never nil.
	kubeCA func() []string
	roots  *x509.CertPool
	store  IdentityStore
	now    func() time.Time
	// pending keeps a renewal's next key; set only when the key is pinned
	// (Config.KeyPinned).
	pending PendingStore

	enrolTransport, linkTransport *http.Transport
	// links carries the calls of link and intentLink: linkTransport at
	// first, a new transport after each renewal of a pinned key.
	links     *identityTransport
	enrolment linkv1alpha1connect.AgentEnrolmentClient
	link      linkv1alpha1connect.AgentLinkClient
	// intentLink reads the intent, whose answer may be larger than any
	// other: the text of the intent is up to 256 KiB.
	intentLink linkv1alpha1connect.AgentLinkClient
	// waitTransport and waitLink carry ApplyWait alone, each wait on a
	// connection of its own that ends with it. A wait is held for seconds,
	// almost all the time: on the shared connection its stream would keep
	// that connection from ever being idle, so a new identity (use) and
	// Close would never retire it, and every other call would go on with
	// the certificate and the connection of before.
	waitTransport *http.Transport
	waitLink      linkv1alpha1connect.AgentLinkClient
	// renewTransport and renewLink carry the renewals of a pinned key,
	// each on a connection of its own, dialed with the identity held at
	// that moment. A connection that stayed busy since the last renewal
	// still shows the certificate of before, which is the previous key:
	// a renewal over it, for a new key, is what the hub takes for a copy
	// of the agent, and it revokes the binding.
	renewTransport *http.Transport
	renewLink      linkv1alpha1connect.AgentLinkClient

	// hubHost is host:port of the hub's link; pickupTLS the settings of a
	// Pickup's own connection (pinned, no certificate, HTTP/1.1); calls the
	// client options of every call.
	hubHost   string
	baseURL   string
	pickupTLS *tls.Config
	calls     []connect.ClientOption

	mu       sync.Mutex
	identity *tls.Certificate // with Leaf
}

const (
	// saveTimeout is how long keeping a signed identity may take, counted
	// apart from the caller's context.
	saveTimeout    = 20 * time.Second
	callTimeout    = 30 * time.Second
	maxAnswerBytes = 64 << 10
	// maxIntentAnswerBytes is the largest answer to a read of the intent,
	// the bound the hub keeps every intent within.
	maxIntentAnswerBytes = intentanswer.MaxBytes
	maxPinBytes          = 64 << 10
	maxPins              = 8
	maxTokenBytes        = 1 << 10
	identityURIForm      = `^minosd://cluster/%s/binding/[0-9a-f]{32}$`

	// The health check of a connection to the hub. A connection can go
	// silent without a reset: a route lost, a NAT mapping dropped on an
	// idle connection, a peer stuck. Without a check every later call is
	// written into it and ends at its deadline, until the kernel gives up
	// its retransmissions (about 15 minutes on Linux) or never, while
	// something on the path still acknowledges. HTTP/2's own guard, which
	// holds back a slot per call cancelled on a connection that read
	// nothing since, dials a new connection only after as many such calls
	// as the hub allows streams at once (250 with Go's defaults).
	//
	// When nothing has been read from a connection for pingAfter, the
	// client sends a PING; when no answer comes within pingTimeout, the
	// connection is closed, the calls on it fail at once, and the next
	// call dials. A dead connection is so left at most 30 seconds after
	// its last frame: no more than one call's own limit (callTimeout),
	// well inside the hub's 90 seconds of a session, and far inside the
	// two minutes after which the hub shows the agent as stale. A live
	// connection does not trip it: the hub answers a PING from its read
	// loop, beside any slow call, and sends window updates while a chunk
	// is uploaded; a chunk takes seconds. A false trip needs ten seconds
	// without an answer on a live path, and costs one new connection.
	// The price on an idle connection is one PING and its answer every
	// 20 seconds, until the hub closes a connection idle for two minutes.
	// A hub whose HTTP/2 loop answers while its handlers hang is not caught
	// here: those calls end at callTimeout.
	pingAfter   = 20 * time.Second
	pingTimeout = 10 * time.Second
)

// New returns a client. It dials nothing.
func New(cfg Config) (*Client, error) {
	if !pki.ValidID(cfg.ClusterID) {
		return nil, errors.New("linkclient: the cluster's identifier is not in the accepted form")
	}
	if cfg.Store == nil {
		return nil, errors.New("linkclient: a store for the identity is required")
	}
	u, err := url.Parse(cfg.HubURL)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Path != "" && u.Path != "/") {
		return nil, errors.New("linkclient: the hub's address must be https://host[:port] and nothing more")
	}
	roots, err := parsePins(cfg.HubCAPEM)
	if err != nil {
		return nil, err
	}
	c := &Client{clusterID: cfg.ClusterID, roots: roots, store: cfg.Store, now: cfg.Now, kubernetes: cfg.UpgradesKubernetes, steps: cfg.UpgradeSteps}
	if cfg.KeyPinned {
		p, ok := cfg.Store.(PendingStore)
		if !ok {
			return nil, errors.New("linkclient: an agent whose key the hub pins needs a store that keeps its next key")
		}
		c.pending = p
	}
	if c.now == nil {
		c.now = time.Now
	}
	if c.kubeCA = cfg.KubernetesCA; c.kubeCA == nil {
		c.kubeCA = func() []string { return nil }
	}
	if cfg.PingAfter < 0 || cfg.PingTimeout < 0 {
		return nil, errors.New("linkclient: the health check's times must not be negative")
	}
	h2 := &http.HTTP2Config{SendPingTimeout: pingAfter, PingTimeout: pingTimeout}
	if cfg.PingAfter > 0 {
		h2.SendPingTimeout = cfg.PingAfter
	}
	if cfg.PingTimeout > 0 {
		h2.PingTimeout = cfg.PingTimeout
	}
	base := func() *tls.Config {
		return &tls.Config{MinVersion: tls.VersionTLS13, RootCAs: roots, ServerName: u.Hostname(), Time: c.now}
	}
	// The enrolment shows no certificate, also when one is held: a
	// connection with a certificate does not reach it.
	// No proxy, whatever the environment says (HTTPS_PROXY): the agent
	// dials the pinned hub itself. Stated, not left to the zero value.
	c.enrolTransport = &http.Transport{Proxy: nil, TLSClientConfig: base(), ForceAttemptHTTP2: true, HTTP2: h2, TLSHandshakeTimeout: 10 * time.Second}
	withCert := base()
	withCert.GetClientCertificate = c.clientCertificate
	newLinkTransport := func() *http.Transport {
		return &http.Transport{Proxy: nil, TLSClientConfig: withCert, ForceAttemptHTTP2: true, HTTP2: h2, TLSHandshakeTimeout: 10 * time.Second}
	}
	c.linkTransport = newLinkTransport()
	c.links = &identityTransport{cur: c.linkTransport, fresh: newLinkTransport}
	// No connection of a wait is kept for another call: it is dialed with
	// the identity held at that moment and closed when the wait ends.
	c.waitTransport = &http.Transport{Proxy: nil, TLSClientConfig: withCert.Clone(), ForceAttemptHTTP2: true, HTTP2: h2, TLSHandshakeTimeout: 10 * time.Second,
		DisableKeepAlives: true}
	c.renewTransport = &http.Transport{Proxy: nil, TLSClientConfig: withCert.Clone(), ForceAttemptHTTP2: true, HTTP2: h2, TLSHandshakeTimeout: 10 * time.Second,
		DisableKeepAlives: true}
	baseURL := "https://" + u.Host
	opts := []connect.ClientOption{
		// Nothing compressed is asked for or sent.
		connect.WithAcceptCompression("gzip", nil, nil),
		connect.WithReadMaxBytes(maxAnswerBytes),
	}
	c.hubHost, c.baseURL, c.calls = u.Host, baseURL, opts
	if u.Port() == "" {
		c.hubHost = net.JoinHostPort(u.Hostname(), "443")
	}
	c.pickupTLS = base()
	c.pickupTLS.NextProtos = []string{"http/1.1"}
	// No redirect is followed. A 307 or 308 would send the request again,
	// the join token in it, to whatever address the answer names, plain
	// HTTP included; the link has one address, and it is the pinned one.
	stay := func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	c.enrolment = linkv1alpha1connect.NewAgentEnrolmentClient(&http.Client{Transport: reasonTripper{c.enrolTransport}, Timeout: callTimeout, CheckRedirect: stay}, baseURL, opts...)
	c.link = linkv1alpha1connect.NewAgentLinkClient(&http.Client{Transport: reasonTripper{c.links}, Timeout: callTimeout, CheckRedirect: stay}, baseURL, opts...)
	intentOpts := []connect.ClientOption{connect.WithAcceptCompression("gzip", nil, nil), connect.WithReadMaxBytes(maxIntentAnswerBytes)}
	c.intentLink = linkv1alpha1connect.NewAgentLinkClient(&http.Client{Transport: reasonTripper{c.links}, Timeout: callTimeout, CheckRedirect: stay}, baseURL, intentOpts...)
	c.waitLink = linkv1alpha1connect.NewAgentLinkClient(&http.Client{Transport: reasonTripper{c.waitTransport}, Timeout: callTimeout, CheckRedirect: stay}, baseURL, opts...)
	c.renewLink = linkv1alpha1connect.NewAgentLinkClient(&http.Client{Transport: reasonTripper{c.renewTransport}, Timeout: callTimeout, CheckRedirect: stay}, baseURL, opts...)
	return c, nil
}

// parsePins reads the pinned CA certificates: at least one, at most
// maxPins, each a CA, and nothing else in the text.
func parsePins(pemBytes []byte) (*x509.CertPool, error) {
	bad := errors.New("linkclient: the pin must be one to eight CA certificates in PEM and nothing else")
	if len(pemBytes) == 0 || len(pemBytes) > maxPinBytes {
		return nil, bad
	}
	pool := x509.NewCertPool()
	n := 0
	rest := pemBytes
	for {
		var block *pem.Block
		block, rest = pem.Decode(rest)
		if block == nil {
			break
		}
		if block.Type != "CERTIFICATE" || len(block.Headers) != 0 {
			return nil, bad
		}
		cert, err := x509.ParseCertificate(block.Bytes)
		if err != nil || !cert.IsCA || !cert.BasicConstraintsValid {
			return nil, bad
		}
		pool.AddCert(cert)
		if n++; n > maxPins {
			return nil, bad
		}
	}
	if n == 0 || len(bytes.TrimSpace(rest)) != 0 {
		return nil, bad
	}
	return pool, nil
}

// Close ends the idle connections: every call after it dials anew. A wait
// held at that moment ends on its own connection, which is never reused.
// When the hub pins the key, the connections busy at that moment are
// retired too (identityTransport): a call refused on one of them is
// dialled again on a new one.
func (c *Client) Close() {
	c.enrolTransport.CloseIdleConnections()
	if c.pending != nil {
		c.links.retire()
	} else {
		c.links.closeIdle()
	}
	c.waitTransport.CloseIdleConnections()
	c.renewTransport.CloseIdleConnections()
}

// clientCertificate is asked by TLS at every handshake of a link call.
func (c *Client) clientCertificate(*tls.CertificateRequestInfo) (*tls.Certificate, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.identity == nil {
		return nil, ErrNoIdentity
	}
	return c.identity, nil
}

// accept holds a certificate against the key it was asked for, the pin and
// the cluster, and returns the identity only when all agree: the hub's
// answer is not trusted further than that. mustBe, when not empty, is the
// name the certificate must carry: a renewal keeps the binding.
func (c *Client) accept(der []byte, key crypto.Signer, mustBe string) (*tls.Certificate, error) {
	return c.acceptAt(der, key, mustBe, false)
}

// acceptAt is accept; with datesApart the certificate is held against the
// pin at the moment it began, whatever the clock says now: whose it is,
// its dates apart.
func (c *Client) acceptAt(der []byte, key crypto.Signer, mustBe string, datesApart bool) (*tls.Certificate, error) {
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, ErrBadAnswer
	}
	pub, ok := cert.PublicKey.(*ecdsa.PublicKey)
	own, ok2 := key.Public().(*ecdsa.PublicKey)
	if !ok || !ok2 || !pub.Equal(own) {
		return nil, ErrBadAnswer
	}
	// The hub's clock rules the certificate's dates: the hub checks them on
	// every call. A certificate that begins ahead of this machine's clock
	// was issued by a hub whose clock is ahead, and refusing it would cost
	// a join token; one that has ended is of no use.
	at := c.now()
	if at.Before(cert.NotBefore) || datesApart {
		at = cert.NotBefore
	}
	if _, err := cert.Verify(x509.VerifyOptions{Roots: c.roots, CurrentTime: at, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}}); err != nil {
		return nil, ErrBadAnswer
	}
	form := regexp.MustCompile(fmt.Sprintf(identityURIForm, regexp.QuoteMeta(c.clusterID)))
	if len(cert.URIs) != 1 || len(cert.DNSNames)+len(cert.IPAddresses)+len(cert.EmailAddresses) != 0 || !form.MatchString(cert.URIs[0].String()) {
		return nil, ErrBadAnswer
	}
	if mustBe != "" && cert.URIs[0].String() != mustBe {
		return nil, ErrBadAnswer
	}
	return &tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key, Leaf: cert}, nil
}

// use makes the identity the one the client calls with. Connections made
// with the one before are left to end.
func (c *Client) use(id *tls.Certificate) {
	c.mu.Lock()
	c.identity = id
	c.mu.Unlock()
	if c.pending != nil {
		// The hub serves a pinned key under its current and previous
		// certificates only: no call goes on over a connection made with
		// the one before.
		c.links.retire()
		return
	}
	c.links.closeIdle()
}

// identityTransport carries the link's calls on the transport of the
// identity in use. retire puts a new transport in its place for every call
// from then on, and closes the old one's connections now and again once
// the calls on them have ended (no call outlives callTimeout): a connection
// made with an earlier certificate is never used again.
type identityTransport struct {
	mu    sync.Mutex
	cur   *http.Transport
	fresh func() *http.Transport
}

func (t *identityTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	t.mu.Lock()
	tr := t.cur
	t.mu.Unlock()
	return tr.RoundTrip(r)
}

func (t *identityTransport) current() *http.Transport {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.cur
}

func (t *identityTransport) closeIdle() { t.current().CloseIdleConnections() }

func (t *identityTransport) retire() {
	t.mu.Lock()
	old := t.cur
	t.cur = t.fresh()
	t.mu.Unlock()
	old.CloseIdleConnections()
	time.AfterFunc(callTimeout+5*time.Second, old.CloseIdleConnections)
}

func (c *Client) current() *tls.Certificate {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.identity
}

// Load takes the identity the store holds, when it holds one that is this
// cluster's and the pin's. It reports whether the client now has one. An
// identity past its dates is reported as ErrExpired and not taken: this
// agent's own identity, that is; a certificate of another CA, cluster or
// key is never reported so, whatever its dates.
func (c *Client) Load(ctx context.Context) (bool, error) {
	saved, err := c.store.Load(ctx)
	if err != nil {
		return false, err
	}
	if saved == nil {
		return false, nil
	}
	if saved.Key == nil {
		return false, errors.New("linkclient: the stored identity has no key")
	}
	id, err := c.accept(saved.Certificate, saved.Key, "")
	if err != nil {
		// Ended is said only of this agent's own certificate: one of the
		// pinned CA, for this cluster and for the key beside it, that is
		// past its dates. Anything else that is past its dates is not
		// this agent's, and is not called ended: the agent enrols over an
		// identity that ended, and over nothing else.
		if cert, perr := x509.ParseCertificate(saved.Certificate); perr == nil && !c.now().Before(cert.NotAfter) {
			if _, own := c.acceptAt(saved.Certificate, saved.Key, "", true); own == nil {
				return false, ErrExpired
			}
		}
		return false, errors.New("linkclient: the stored identity is not this cluster's certificate of the pinned CA")
	}
	c.use(id)
	return true, nil
}

// readToken reads a join token from its file. No error says anything of
// the content.
func readToken(path string) (string, error) {
	fi, err := os.Stat(path)
	if err != nil || !fi.Mode().IsRegular() {
		return "", errors.New("linkclient: the join token file cannot be read")
	}
	f, err := os.Open(path)
	if err != nil {
		return "", errors.New("linkclient: the join token file cannot be read")
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, maxTokenBytes+1))
	defer clear(raw)
	if err != nil {
		return "", errors.New("linkclient: the join token file cannot be read")
	}
	// Only a value with the form of a join token goes to the hub: anything
	// else put into the Secret by mistake (too long, empty, another
	// credential) stays in the cluster, and the agent stops on it.
	if len(raw) > maxTokenBytes {
		return "", ErrJoinTokenForm
	}
	token := string(bytes.TrimSpace(raw))
	if !joinTokenForm(token) {
		return "", ErrJoinTokenForm
	}
	return token, nil
}

// joinTokenForm reports whether s has the form of a join token: the hub's
// rule (auth.WellFormed with auth.JoinTokenPrefix), written here so that
// the agent does not link the hub's sign-in code. A test holds the two
// equal.
func joinTokenForm(s string) bool {
	rest, ok := strings.CutPrefix(s, "minosd_join_")
	if !ok || len(rest) != 43 {
		return false
	}
	_, err := base64.RawURLEncoding.DecodeString(rest)
	return err == nil
}

// Enrol makes a new key, sends its certificate request with the join token
// in the file, and keeps the key and the certificate the hub answers with.
// The token is spent by the call: a second Enrol needs another.
func (c *Client) Enrol(ctx context.Context, joinTokenFile string) error {
	token, err := readToken(joinTokenFile)
	if err != nil {
		return err
	}
	key, err := pki.NewAgentKey()
	if err != nil {
		return errors.New("linkclient: a key could not be made")
	}
	csr, err := pki.NewAgentCSR(key, c.clusterID)
	if err != nil {
		return errors.New("linkclient: a certificate request could not be made")
	}
	if ctx.Err() != nil {
		return errors.New("linkclient: the enrolment was not begun: the caller has ended")
	}
	// From here the hub may sign and spend the join token at any moment,
	// also when its answer is still on its way. The call is therefore
	// carried to its end, and what it brings is kept, whatever becomes of
	// the caller meanwhile: it runs apart from the caller's context, for
	// the time of one call at most.
	ctx, ended := context.WithTimeout(context.WithoutCancel(ctx), callTimeout)
	defer ended()
	ctx, try := newAttempt(ctx)
	resp, err := c.enrolment.Enrol(ctx, connect.NewRequest(&linkv1alpha1.EnrolRequest{JoinToken: token, CertificateRequest: csr, KubernetesCa: c.kubeCA()}))
	if err != nil {
		return try.failed("enrol", false, err)
	}
	id, err := c.accept(resp.Msg.GetCertificate(), key, "")
	if err != nil {
		return err
	}
	// The hub has signed and the join token is spent: the identity is kept
	// also when the caller is told to end at this moment.
	saveCtx, done := context.WithTimeout(context.WithoutCancel(ctx), saveTimeout)
	defer done()
	if err := c.store.Save(saveCtx, &Identity{Key: key, Certificate: id.Certificate[0]}); err != nil {
		return fmt.Errorf("linkclient: the new identity is not used by this process: %w", err)
	}
	c.use(id)
	return nil
}

// ready returns the identity to call with, when there is one inside its
// dates.
func (c *Client) ready() (*tls.Certificate, error) {
	id := c.current()
	if id == nil {
		return nil, ErrNoIdentity
	}
	if !c.now().Before(id.Leaf.NotAfter) {
		return nil, ErrExpired
	}
	return id, nil
}

// RenewalDue reports whether it is time to renew: after a third of the
// certificate's life, or, when the hub pins the key, a day after the
// certificate began, less a spread (renewalAt).
func (c *Client) RenewalDue() bool {
	id := c.current()
	if id == nil {
		return false
	}
	if c.pending != nil {
		return !c.now().Before(renewalAt(id.Leaf))
	}
	life := id.Leaf.NotAfter.Sub(id.Leaf.NotBefore)
	return !c.now().Before(id.Leaf.NotBefore.Add(life / 3))
}

const (
	// pinnedRenewal is how long a certificate whose key the hub pins is
	// used before it is renewed: a day, so that a copy of the agent's
	// directory that renews is found within a day (the hub revokes the
	// second of two processes to renew), and one that does not is refused
	// after the original's second renewal (the hub serves the current and
	// the previous key only). The certificate lives seven days: six days
	// of an outage of the hub pass before it ends.
	pinnedRenewal = 24 * time.Hour
	// renewalSpread is how much earlier than pinnedRenewal one
	// certificate is renewed, chosen by its serial number: the agents of a
	// fleet bound at one moment do not all renew at one moment.
	renewalSpread = 2 * time.Hour
)

// renewalAt is when a certificate whose key the hub pins is due: a day
// after it began, less a part of renewalSpread that its serial number
// chooses. The same certificate gives the same time after a restart.
func renewalAt(cert *x509.Certificate) time.Time {
	var serial []byte
	if cert.SerialNumber != nil {
		serial = cert.SerialNumber.Bytes()
	}
	sum := sha256.Sum256(serial)
	spread := time.Duration(binary.BigEndian.Uint64(sum[:8]) % uint64(renewalSpread))
	return cert.NotBefore.Add(pinnedRenewal - spread)
}

// Binding names the binding of the certificate the client holds, as the
// certificate's name; empty when it holds none.
func (c *Client) Binding() string {
	if id := c.current(); id != nil && len(id.Leaf.URIs) == 1 {
		return id.Leaf.URIs[0].String()
	}
	return ""
}

// NotAfter is the end of the certificate the client holds; the zero time
// when it holds none.
func (c *Client) NotAfter() time.Time {
	if id := c.current(); id != nil {
		return id.Leaf.NotAfter
	}
	return time.Time{}
}

// Renew asks for a new certificate of the same cluster and binding, for a
// new key, over a connection authenticated with the certificate in use.
// The call itself ends with the caller, unlike an enrolment's: a renewal
// whose answer is lost costs nothing, the certificate in use still counts.
// The new key and certificate are saved before they are used; when anything
// fails, the client goes on with what it had.
func (c *Client) Renew(ctx context.Context) error {
	cur, err := c.ready()
	if err != nil {
		return err
	}
	if c.pending != nil {
		return c.renewPinned(ctx, cur, false)
	}
	key, err := pki.NewAgentKey()
	if err != nil {
		return errors.New("linkclient: a key could not be made")
	}
	csr, err := pki.NewAgentCSR(key, c.clusterID)
	if err != nil {
		return errors.New("linkclient: a certificate request could not be made")
	}
	ctx, try := newAttempt(ctx)
	resp, err := c.link.Renew(ctx, connect.NewRequest(&linkv1alpha1.RenewRequest{CertificateRequest: csr}))
	if err != nil {
		return try.failed("renew", true, err)
	}
	id, err := c.accept(resp.Msg.GetCertificate(), key, cur.Leaf.URIs[0].String())
	if err != nil {
		return err
	}
	// The hub has signed: the certificate is kept also when the caller is
	// told to end at this moment.
	saveCtx, done := context.WithTimeout(context.WithoutCancel(ctx), saveTimeout)
	defer done()
	if err := c.store.Save(saveCtx, &Identity{Key: key, Certificate: id.Certificate[0]}); err != nil {
		return fmt.Errorf("linkclient: the renewed identity is not used by this process, which goes on with the one before: %w", err)
	}
	c.use(id)
	return nil
}

// renewPinned is the renewal of an agent whose key the hub pins. The next
// key and its request are kept before the request is first sent; the same
// request is sent at every try until the hub answers it, also after a
// restart; the key and the certificate the hub signs are kept, and only
// then is the renewal forgotten. A crash at any step leaves the hub one of
// two questions it answers: the next key under the current one, or the
// same again under the previous one once the first answer was lost.
//
// Nothing is sent when the renewal cannot be kept or read: a new key made
// at each try would be, to the hub, a second process under the previous
// key, and it revokes the binding.
func (c *Client) renewPinned(ctx context.Context, cur *tls.Certificate, refused bool) error {
	binding := cur.Leaf.URIs[0].String()
	// Another process on the same directory (one that started while this
	// one still runs) may have renewed: its identity is taken, and with it
	// the renewal is done. A new key made under the certificate held here
	// would come under a key the hub replaced, and the hub revokes the
	// binding.
	stored, took, err := c.takeStored(ctx, cur)
	if err != nil {
		return err
	}
	if took {
		cur = stored
		if refused || !c.RenewalDue() {
			return nil
		}
	}
	p, err := c.kept(ctx, cur)
	if err != nil {
		return err
	}
	if p == nil {
		key, err := pki.NewAgentKey()
		if err != nil {
			return errors.New("linkclient: a key could not be made")
		}
		csr, err := pki.NewAgentCSR(key, c.clusterID)
		if err != nil {
			return errors.New("linkclient: a certificate request could not be made")
		}
		p = &Pending{Key: key, Request: csr}
		saveCtx, done := context.WithTimeout(context.WithoutCancel(ctx), saveTimeout)
		err = c.pending.SavePending(saveCtx, p)
		done()
		switch {
		case errors.Is(err, ErrPendingExists):
			// Another process kept one first: that one is sent, by both.
			if p, err = c.kept(ctx, cur); err != nil {
				return err
			}
			if p == nil {
				return errors.New("linkclient: another process of this agent is renewing at this moment; this one asks again later")
			}
		case err != nil:
			return fmt.Errorf("linkclient: the next key could not be kept in the agent's directory, so no renewal is sent; the agent goes on with the certificate it holds; give the directory room or write access: %w", err)
		default:
			// Another process may have kept its renewed identity between
			// the look above and this save: the renewal kept here is not
			// sent under the key it replaced, but taken away, unsent.
			if _, took, err := c.takeStored(ctx, cur); err != nil {
				return err
			} else if took {
				if err := c.pending.ClearPending(ctx); err != nil {
					return fmt.Errorf("linkclient: another process of this agent renewed, and the renewal this one kept and did not send could not be removed; nothing is sent: %w", err)
				}
				return nil
			}
		}
	}
	ctx, try := newAttempt(ctx)
	resp, err := c.renewLink.Renew(ctx, connect.NewRequest(&linkv1alpha1.RenewRequest{CertificateRequest: p.Request}))
	if err != nil {
		return try.failed("renew", true, err)
	}
	id, err := c.accept(resp.Msg.GetCertificate(), p.Key, binding)
	if err != nil {
		return err
	}
	saveCtx, done := context.WithTimeout(context.WithoutCancel(ctx), saveTimeout)
	defer done()
	if err := c.store.Save(saveCtx, &Identity{Key: p.Key, Certificate: id.Certificate[0]}); err != nil {
		// The renewal stays kept: the next try sends it again under the
		// key in use, and the hub answers with this same certificate.
		return fmt.Errorf("linkclient: the renewed identity could not be kept in the agent's directory, so this process goes on with the one before and sends the same renewal again: %w", err)
	}
	c.use(id)
	// The answer is kept; a renewal not forgotten here is found answered
	// at the next one.
	_ = c.pending.ClearPending(saveCtx)
	return nil
}

// takeStored reads the identity in the store and takes it in place of cur
// when it is another certificate of the hub's CA for the same binding that
// does not begin before cur (a renewal in the same second is the hub's
// later answer: the disk holds the last one kept). An older one is never
// taken.
func (c *Client) takeStored(ctx context.Context, cur *tls.Certificate) (*tls.Certificate, bool, error) {
	stored, err := c.store.Load(ctx)
	if err != nil {
		return nil, false, fmt.Errorf("linkclient: the identity in the agent's directory cannot be read, so no renewal is sent; the agent goes on with the certificate it holds until it ends: %w", err)
	}
	if stored == nil || stored.Key == nil || bytes.Equal(stored.Certificate, cur.Certificate[0]) {
		return nil, false, nil
	}
	id, err := c.accept(stored.Certificate, stored.Key, cur.Leaf.URIs[0].String())
	if err != nil || id.Leaf.NotBefore.Before(cur.Leaf.NotBefore) {
		return nil, false, nil
	}
	c.use(id)
	return id, true, nil
}

// RenewRefused is the one renewal an agent whose key the hub pins makes
// when the hub refused its certificate on a call: the hub serves only its
// current and previous keys. It reads the agent's directory first: an
// identity there newer than the one held (another process of the same
// directory renewed) is taken, nothing is sent, and it returns nil. Else
// it renews under the certificate held, due or not: if another holder of
// the agent's identity renewed twice, the hub revokes the binding and
// ErrRevoked is returned, which is final. For a key the hub does not pin it
// does nothing and returns ErrCertificate.
func (c *Client) RenewRefused(ctx context.Context) error {
	if c.pending == nil {
		return ErrCertificate
	}
	cur, err := c.ready()
	if err != nil {
		return err
	}
	return c.renewPinned(ctx, cur, true)
}

// kept returns the renewal kept in the store that is still to be sent, or
// nil when there is none: one whose key is the key in use was answered and
// kept, and is forgotten here. A renewal kept that cannot be read, or is
// not a request of this cluster for its own key, is an error, and nothing
// is sent in its place: a key the hub may have signed would be lost.
func (c *Client) kept(ctx context.Context, cur *tls.Certificate) (*Pending, error) {
	const bindAgain = "the agent goes on with the certificate it holds until it ends; if this stays, bind the agent again with minosctl attach --node (removing the file could lose a key the hub has signed, and the hub would revoke the agent)"
	p, err := c.pending.LoadPending(ctx)
	if err != nil {
		return nil, fmt.Errorf("linkclient: the renewal kept in the agent's directory cannot be read, so none is sent; %s: %w", bindAgain, err)
	}
	if p == nil {
		return nil, nil
	}
	switch same, err := sameKey(p.Key, cur.PrivateKey); {
	case err != nil:
		return nil, fmt.Errorf("linkclient: the renewal kept cannot be compared with the identity in use, so none is sent; %s", bindAgain)
	case same:
		if err := c.pending.ClearPending(ctx); err != nil {
			return nil, fmt.Errorf("linkclient: a renewal already answered could not be forgotten, so none is sent; give the agent's directory write access: %w", err)
		}
		return nil, nil
	}
	asked, err := pki.RequestKey(p.Request, c.clusterID)
	if err != nil {
		return nil, fmt.Errorf("linkclient: the renewal kept is not a request of this cluster, so none is sent; %s", bindAgain)
	}
	if !asked.Equal(p.Key.Public()) {
		return nil, fmt.Errorf("linkclient: the renewal kept is not a request for the key kept beside it, so none is sent; %s", bindAgain)
	}
	return p, nil
}

// sameKey reports whether two private keys have the same public half.
func sameKey(a crypto.Signer, b crypto.PrivateKey) (bool, error) {
	bs, ok := b.(crypto.Signer)
	if a == nil || !ok {
		return false, errors.New("linkclient: a key is missing")
	}
	pa, ok1 := a.Public().(*ecdsa.PublicKey)
	pb, ok2 := bs.Public().(*ecdsa.PublicKey)
	if !ok1 || !ok2 {
		return false, errors.New("linkclient: a key is not an ECDSA key")
	}
	return pa.Equal(pb), nil
}

// Hello is what the agent tells the hub when it asks for a session.
type Hello struct {
	// Stream is the stream the process numbers its observations in.
	Stream string
	// KeyGeneration names the digest key in use.
	KeyGeneration string
	// BufferedLow and BufferedHigh are the sequence numbers still in the
	// buffer; an empty buffer is BufferedLow = BufferedHigh + 1.
	BufferedLow, BufferedHigh uint64
	// AgentVersion is the version of the agent's program, or "". A hub
	// takes a version that is not in the form of a version as none.
	AgentVersion string
	// Manage says that the owner switched the agent to the manage mode.
	// The hub offers apply requests only to a session whose Hello says so.
	// An agent in the manage mode of this version also says that it takes
	// a request limited to chosen machines (ApplyOffer.Machines).
	Manage bool
	// Image is the image of the agent's own container, read from its
	// Deployment, only in the manage mode; "" when it was not read.
	Image string
	// Updates says that the agent takes an agent update: only in the
	// manage mode.
	Updates bool
	// Upgrades says that the agent runs upgrade requests: only in the
	// manage mode, and only when its own pod is named to it and its account
	// has the rights of the manage mode's ClusterRole.
	Upgrades bool
	// DrainHolds says that a held drain pauses the agent's run with the
	// pods named, and that it deletes the pods a resume picks: only with
	// Upgrades, in a build that runs steps, and when its account may list
	// disruption budgets and delete pods.
	DrainHolds bool
	// UpgradeChecks says, with Upgrades, that the agent answers checks of
	// upgrades and takes a request's accepted findings.
	UpgradeChecks bool
	// ConfigImport is the owner's setting of config imports, an argument
	// of the agent's Deployment: ConfigImportAllowed, ConfigImportForbidden,
	// or "" for an agent that does not say.
	ConfigImport string
}

// Session is a granted session.
type Session struct {
	// Epoch names the session in every later request.
	Epoch uint64
	// Snapshot says that the agent must send a snapshot; otherwise it goes
	// on with deltas after Position.
	Snapshot bool
	// Position is the hub's committed position of the agent's stream, when
	// the hub told one (HasPosition).
	Position    uint64
	HasPosition bool
	// Numbered says that the hub takes numbered snapshots: each whole read
	// may take the next sequence number of the stream, declared
	// ReasonReRead. A hub that does not say so refuses that reason.
	Numbered bool
	// Components says that the hub takes the system components in a
	// snapshot. A hub that does not say so refuses a chunk that holds one.
	Components bool
	// Settings says that the hub takes the cluster's settings in a
	// snapshot; another hub is sent snapshots without them.
	Settings bool
	// HostNames says that the hub takes a member's host name in clear in
	// the form of a host name.
	HostNames bool
	// EtcdMemberStatus says that the hub takes the member id, the error
	// count and the leader flag of etcd's status.
	EtcdMemberStatus bool
	// KernelAndBoot says that the hub takes a machine's kernel release and
	// boot time.
	KernelAndBoot bool
	// DrainHolds says that the hub takes the pods disruption budgets hold
	// in a snapshot (the kind kube/drain-hold).
	DrainHolds bool
	// PinnedPods says that the hub takes the pods a drain could not move
	// in a snapshot (the kind kube/pinned-pod).
	PinnedPods bool
	// ConfigNames says that the hub takes kernel parameter names and
	// registry hosts in clear in the configuration; another hub is sent
	// their digests.
	ConfigNames bool
	// ApplyRequests says that the hub takes ApplyPoll and ApplyProgress.
	// An agent asks them only of a hub that says so.
	ApplyRequests bool
	// ApplyTakeover says that the hub gives a running apply request whose
	// session is gone to the next session that takes it over: the agent
	// then does not report the end of a run its term left.
	ApplyTakeover bool
	// ApplyWait says that the hub takes ApplyWait: it tells a waiting
	// agent when what its poll would be given changed.
	ApplyWait bool
	// AgentUpdates says that the hub takes AgentUpdateReport and may offer
	// an agent update in the reply of ApplyPoll.
	AgentUpdates bool
	// UpgradeRequests says that the hub takes UpgradeProgress and may
	// offer an upgrade request, or its resume, in the reply of ApplyPoll.
	UpgradeRequests bool
	// ConfigImports says that the hub takes ConfigImportPoll and
	// ConfigImportRead. An agent asks them only of a hub that says so.
	ConfigImports bool
	// ReadFailures says that the hub takes ReadFailed. An agent sends it
	// only to a hub that says so.
	ReadFailures bool
	// APIServerAddressesProblem says that the hub takes the problem code
	// "no-api-server-addresses"; another is sent "read-failed" instead.
	APIServerAddressesProblem bool
	// MembersPartialProblem says that the hub takes the problem code
	// "members-partial"; another is sent "read-failed" instead.
	MembersPartialProblem bool
	// IntentMatch says that the hub takes IntentMatch. An agent sends it
	// only to a hub that says so.
	IntentMatch bool
}

// sessionOf is what the hub's answer to a Hello says of the session.
func sessionOf(s *linkv1alpha1.Session) Session {
	return Session{Epoch: s.GetEpoch(), Position: s.GetPosition(), HasPosition: s.Position != nil, Numbered: s.GetNumberedSnapshots(), Components: s.GetComponents(), Settings: s.GetSettings(), HostNames: s.GetHostNames(), EtcdMemberStatus: s.GetEtcdMemberStatus(), KernelAndBoot: s.GetKernelAndBoot(), DrainHolds: s.GetDrainHolds(), PinnedPods: s.GetPinnedPods(), ConfigNames: s.GetConfigNames(), ApplyRequests: s.GetApplyRequests(), ApplyTakeover: s.GetApplyTakeover(), ApplyWait: s.GetApplyWait(), AgentUpdates: s.GetAgentUpdates(), UpgradeRequests: s.GetUpgradeRequests(), ConfigImports: s.GetConfigImports(), ReadFailures: s.GetReadFailures(), IntentMatch: s.GetIntentMatch(), APIServerAddressesProblem: s.GetApiServerAddressesProblem(), MembersPartialProblem: s.GetMembersPartialProblem()}
}

// Hello asks for a session. ErrBusy says that another stream holds one;
// ErrRevoked and ErrUnknown are final for this certificate.
func (c *Client) Hello(ctx context.Context, h Hello) (Session, error) {
	if _, err := c.ready(); err != nil {
		return Session{}, err
	}
	ctx, try := newAttempt(ctx)
	mode := linkv1alpha1.AgentMode_AGENT_MODE_OBSERVE
	if h.Manage {
		mode = linkv1alpha1.AgentMode_AGENT_MODE_MANAGE
	}
	resp, err := c.link.Hello(ctx, connect.NewRequest(&linkv1alpha1.HelloRequest{
		Stream: h.Stream, KeyGeneration: h.KeyGeneration, BufferedLow: h.BufferedLow, BufferedHigh: h.BufferedHigh,
		AgentVersion: h.AgentVersion, Mode: mode, ChosenMachines: h.Manage,
		// An agent of this version compares and applies the layers of an
		// intent, in either mode.
		IntentLayers: true,
		// Whose texts are settings, which it renders from Talos's base and
		// compares in either mode; the forms before them it does not take
		// (intent_whole, intent_removals).
		IntentSettings: true,
		// And layers that name their machine by keys, which it matches in
		// either mode.
		IntentMatch: true,
		// And the members of an intent saved from a description, which it
		// matches with their roles in either mode.
		IntentMembers: true,
		// A manage agent of this version takes an apply request's workers
		// in batches.
		ApplyBatches: h.Manage,
		// The image and the agent update are said only in the manage mode.
		AgentImage:   imageIf(h.Manage, h.Image),
		AgentUpdates: h.Manage && h.Updates,
		// Upgrade requests too, and an agent that runs them takes a named
		// schematic.
		UpgradeRequests:  h.Manage && h.Upgrades,
		UpgradeSchematic: h.Manage && h.Upgrades,
		// And of kind kubernetes, by a build that runs them.
		UpgradeKubernetes: h.Manage && h.Upgrades && c.kubernetes,
		// And in steps, by a build that runs them.
		UpgradeSteps: h.Manage && h.Upgrades && c.steps,
		// And pauses on a held drain, when its account has the rights.
		UpgradeDrainHolds: h.Manage && h.Upgrades && c.steps && h.DrainHolds,
		// The owner's setting of config imports, in either mode.
		ConfigImport: configImportSetting(h.ConfigImport),
		// And checks of upgrades, with the names a request accepts.
		UpgradeChecks: h.Manage && h.Upgrades && h.UpgradeChecks,
		KubernetesCa:  c.kubeCA(),
	}))
	if err != nil {
		return Session{}, try.failed("hello", true, err)
	}
	switch r := resp.Msg.GetReply().(type) {
	case *linkv1alpha1.HelloResponse_Busy:
		return Session{}, ErrBusy
	case *linkv1alpha1.HelloResponse_Session:
		s := r.Session
		out := sessionOf(s)
		switch s.GetResume() {
		case linkv1alpha1.Resume_RESUME_SNAPSHOT:
			out.Snapshot = true
		case linkv1alpha1.Resume_RESUME_DELTAS:
			// Deltas go on from a position; without one the answer is not
			// one of the protocol.
			if !out.HasPosition {
				return Session{}, ErrBadAnswer
			}
		default:
			return Session{}, ErrBadAnswer
		}
		if out.Epoch == 0 {
			return Session{}, ErrBadAnswer
		}
		return out, nil
	}
	return Session{}, ErrBadAnswer
}

// attempt is what one call learns on its way: the hub's reason for a
// refusal, and whether the call was given a connection.
type attempt struct {
	// reason is the hub's word from RefusedHeader, when it answered.
	reason string
	// connected is set when the call was handed a connection. The
	// transports hand out a connection only after its TLS handshake is
	// done on the agent's side, which includes verifying the peer's
	// certificate against the pinned CA for the hub's name: so a call that
	// got a connection spoke to the pinned hub, and a call that got none
	// did not get that far.
	connected atomic.Bool
}

type attemptKey struct{}

func newAttempt(ctx context.Context) (context.Context, *attempt) {
	a := &attempt{}
	ctx = httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{GotConn: func(httptrace.GotConnInfo) { a.connected.Store(true) }})
	return context.WithValue(ctx, attemptKey{}, a), a
}

// reasonTripper reads the hub's reason from the response's header, which is
// there whichever layer of the hub refused.
type reasonTripper struct{ next http.RoundTripper }

func (t reasonTripper) RoundTrip(r *http.Request) (*http.Response, error) {
	resp, err := t.next.RoundTrip(r)
	if err == nil {
		if a, ok := r.Context().Value(attemptKey{}).(*attempt); ok {
			a.reason = resp.Header.Get(RefusedHeader)
		}
	}
	return resp, err
}

// failed turns a failed call into the error the agent acts on. The hub's
// reason decides when it gave one. Otherwise the error names the call and
// the protocol's code and nothing else: the text of a transport error may
// quote what was sent.
//
// withCertificate says that the call showed the agent's certificate (Renew
// and Hello; the enrolment shows none).
func (a *attempt) failed(call string, withCertificate bool, err error) error {
	if known, ok := refusals[a.reason]; ok {
		return known
	}
	if errors.Is(err, ErrNoIdentity) {
		return ErrNoIdentity
	}
	// The hub's address did not prove to be the pinned hub.
	var (
		verification *tls.CertificateVerificationError
		authority    x509.UnknownAuthorityError
		hostname     x509.HostnameError
		invalid      x509.CertificateInvalidError
	)
	if errors.As(err, &verification) || errors.As(err, &authority) || errors.As(err, &hostname) || errors.As(err, &invalid) {
		return ErrHubNotPinned
	}
	// A TLS alert from the peer is named as a refusal of this agent's
	// certificate only when the call showed that certificate and had a
	// connection to the pinned hub: an alert proves nothing about who sent
	// it until the peer's certificate was verified, and anything that
	// answers at the hub's address can send one before that. Every other
	// alert is a failure like any other.
	var op *net.OpError
	if withCertificate && a.connected.Load() && errors.As(err, &op) && op.Op == "remote error" {
		return ErrHandshakeRefused
	}
	return fmt.Errorf("linkclient: %s failed: %s", call, connect.CodeOf(err))
}

// Leave says goodbye in the session of the epoch and the stream: the agent
// is going for good. nil means that the hub ended the session; ErrFenced
// that the session was not the active one, and nothing changed. It is sent
// once and never again: the caller bounds it with ctx, and a goodbye that
// is lost leaves the session to end by the hub's timeout.
func (c *Client) Leave(ctx context.Context, epoch uint64, stream string) error {
	if _, err := c.ready(); err != nil {
		return err
	}
	ctx, try := newAttempt(ctx)
	resp, err := c.link.Leave(ctx, connect.NewRequest(&linkv1alpha1.LeaveRequest{Epoch: epoch, Stream: stream}))
	if err != nil {
		return try.failed("leave", true, err)
	}
	switch resp.Msg.GetReply().(type) {
	case *linkv1alpha1.LeaveResponse_Left:
		return nil
	case *linkv1alpha1.LeaveResponse_Fenced:
		return ErrFenced
	}
	return ErrBadAnswer
}

// HandOver ends the session of the epoch and the stream because this pod
// gives up the agent's Lease: the next pod's Hello is then granted at once.
// It is not a goodbye: the hub shows the cluster as it was. nil means that
// the hub ended the session; ErrFenced that the session was not the active
// one, and nothing changed; ErrUnimplemented that the hub has no such call
// (an older hub), and the session ends by its timeout. It is sent once and
// never again: the caller bounds it with ctx. upgradeRequest, when not
// empty, names the upgrade request the session hands over at a step's
// boundary: the hub gives it to the next session without waiting for it to
// go quiet.
func (c *Client) HandOver(ctx context.Context, epoch uint64, stream, upgradeRequest string) error {
	if _, err := c.ready(); err != nil {
		return err
	}
	ctx, try := newAttempt(ctx)
	resp, err := c.link.HandOver(ctx, connect.NewRequest(&linkv1alpha1.HandOverRequest{Epoch: epoch, Stream: stream, UpgradeRequest: upgradeRequest}))
	if err != nil {
		return unimplemented(try, "hand-over", err)
	}
	switch resp.Msg.GetReply().(type) {
	case *linkv1alpha1.HandOverResponse_HandedOver:
		return nil
	case *linkv1alpha1.HandOverResponse_Fenced:
		return ErrFenced
	}
	return ErrBadAnswer
}
