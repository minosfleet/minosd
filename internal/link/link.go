// Package link is the hub's side of the agent link: the listener that the
// agents of attached clusters connect to, the enrolment that gives an agent
// its certificate, and the sessions of the protocol.
//
// A connection comes with an agent certificate or with none, and the two
// kinds reach different things:
//
//   - A connection without a client certificate reaches the enrolment
//     (enrol.go), which a join token lets in, and the two calls of the
//     agents that Talos runs (enrolmachines.go): the owner's EnrolMachines,
//     which a join token lets in, and an agent's Pickup, which a proof of
//     its key on that connection lets in. Every other path and method on
//     such a connection is refused, the attach paths aside.
//   - A connection with a client certificate is let in twice, by two checks
//     that do not rely on each other. The TLS handshake accepts the
//     certificate only when it is an agent certificate of the hub's link
//     CA, inside its dates (pki.CA.Identify); it reads no record of the
//     hub. Every request then asks pki.CA.VerifyAgent again, with the hub's
//     record of the certificate's cluster: only a certificate of the
//     binding that is active now is served. A connection can stay open past
//     a detach and past a certificate's dates, so the handshake is never
//     the answer for a request.
//
// A valid certificate of a binding that is not the active one gets an
// answer and nothing else: "revoked" when the hub remembers ending that
// binding, "unknown" otherwise. The agent needs that answer (a revoked
// binding is final, an unknown one is attached again), which is why such a
// certificate is refused at the first request and not at the handshake.
//
// The calls are in proto/minosd/link/v1alpha1/link.proto: Enrol,
// EnrolMachines, Pickup, Renew,
// Hello, SnapshotChunk, Leave, HandOver, Intent, IntentReport, ApplyPoll,
// ApplyProgress, ApplyWait, AgentUpdateReport and UpgradeProgress. Deltas
// and heartbeats are not built yet. Beside them, WhoAmIPath tells an agent
// the identity the hub verified.
package link

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"log"
	"log/slog"
	"net"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/minosfleet/minosd/internal/pki"
	"github.com/minosfleet/minosd/internal/store"
)

// WhoAmIPath is the one call outside the protocol's service: GET returns the
// identity the hub verified for the caller's certificate.
const WhoAmIPath = "/link/v1alpha1/whoami"

// Refusal is why the link refused a connection or a request. The values are
// the labels of the hub's metric of refusals and the words an agent is
// answered with.
type Refusal string

const (
	// RefusedHandshake: a TLS handshake did not complete: a client
	// certificate that is not an agent certificate of the link CA, or
	// something that does not speak TLS 1.3.
	RefusedHandshake Refusal = "handshake"
	// RefusedCertificate: a request on a connection whose certificate is
	// not, or is no longer, a valid agent certificate: its dates ended
	// while the connection stayed open. Also any request but the enrolment
	// on a connection that showed no certificate.
	RefusedCertificate Refusal = "certificate"
	// RefusedUnknown: a valid certificate of a binding the hub has no
	// record of ending: its database was lost, the cluster was detached on
	// the hub's side (which deletes the cluster's record and its bindings
	// with it), or the binding was never joined.
	RefusedUnknown Refusal = "unknown"
	// RefusedRevoked: a valid certificate of a binding that a new enrolment
	// of its cluster replaced. Final. A detach on the hub's side deletes
	// the record and so answers "unknown", not this.
	RefusedRevoked Refusal = "revoked"
	// RefusedUnavailable: the hub's record could not be read, so nothing
	// could be decided. Not final: the agent tries again.
	RefusedUnavailable Refusal = "unavailable"
	// RefusedJoin: an enrolment whose join token does not count: unknown,
	// used, expired, revoked, or of a cluster that is gone. They are not
	// told apart.
	RefusedJoin Refusal = "join"
	// RefusedRequest: a request that is not in the form the link takes, or
	// a certificate request that is not the one the hub expects.
	RefusedRequest Refusal = "request"
	// RefusedBusy: a Hello while a live session belongs to another stream.
	// Not final: the agent backs off and asks again.
	RefusedBusy Refusal = "busy"
	// RefusedOverload: more enrolments in progress than the hub takes at
	// once, more snapshots being assembled than it keeps, or a second chunk
	// or report of one cluster on the same call while one is handled. Not
	// final.
	RefusedOverload Refusal = "overload"
	// RefusedFenced: a call that is not of the active session: another
	// epoch is active, the session belongs to another stream, or this
	// process took the session's hand-over. Not final: the agent says Hello
	// again.
	RefusedFenced Refusal = "fenced"
	// RefusedReport: a chunk that carries what a snapshot may not (a value
	// in clear where no list allows one, a path or a kind the hub does not
	// know), or a report that breaks a rule of its call. Sending it again
	// does not help.
	RefusedReport Refusal = "report"
	// RefusedSize: a snapshot that holds more than the hub takes of one:
	// bytes, machines, fields or paths. Nothing is wrong with what it
	// carries, and sending it again does not help.
	RefusedSize Refusal = "size"
	// RefusedOtherCluster: an enrolment, with a join token that counts,
	// from another Kubernetes cluster than the record's agent was in. The
	// token is not spent. Final for the token's file: the owner attaches
	// that cluster under a record of its own.
	RefusedOtherCluster Refusal = "otherCluster"
	// RefusedForm: an enrolment of machines (EnrolMachines) for a cluster
	// that has an agent of today's form, in a Deployment. The join token is
	// not spent. Final for that cluster until its agent is detached. An
	// enrolment by join token (Enrol) of a cluster whose agents Talos runs
	// is answered "join", the word today's agents know.
	RefusedForm Refusal = "form"
)

// Refusals is every reason, for a metric that shows each from the start.
var Refusals = []Refusal{RefusedHandshake, RefusedCertificate, RefusedUnknown, RefusedRevoked, RefusedUnavailable,
	RefusedJoin, RefusedOtherCluster, RefusedForm, RefusedRequest, RefusedBusy, RefusedOverload, RefusedFenced, RefusedReport, RefusedSize}

// Options is what a Server is made from.
type Options struct {
	// CA is the hub's link CA, loaded.
	CA *pki.CA
	// Store holds the bindings.
	Store store.Store
	// DNSNames and IPs are what the hub's link certificate is valid for:
	// the address agents dial. At least one.
	DNSNames []string
	IPs      []net.IP

	Log *slog.Logger
	// OnRefused, when set, is told of every refusal.
	OnRefused func(Refusal)
	// Now is the clock; nil for time.Now. It decides when the hub's own
	// certificate is renewed; the dates of an agent's certificate are held
	// against the CA's clock.
	Now func() time.Time
	// SessionTimeout is how long a session stays live after the hub last
	// heard of it; zero for DefaultSessionTimeout.
	SessionTimeout time.Duration
	// OnEnrolled, when set, is told of every enrolment after it was
	// committed: the cluster, the id of the join token it spent and the ids
	// of the cluster's other unused join tokens, which it revoked.
	OnEnrolled func(clusterID, joinTokenID string, revokedJoinTokenIDs []string)
	// AgentRevoked, when set, is called in the transaction of a renewal
	// that revoked the binding of an agent that Talos runs because two
	// processes renewed its identity (a copy of its directory); it writes
	// with q what the owner reads of it (an entry of the audit log) and
	// returns what to announce once the transaction is committed. An error
	// undoes the revocation, and the renewal is answered "unavailable":
	// nothing is signed either way.
	AgentRevoked func(ctx context.Context, q store.Queries, clusterID, binding string, now time.Time) (announce func(), err error)
	// OldKeyUsed, when set, is called once per key, in a transaction of
	// its own, when a call of an agent that Talos runs came under a key its
	// binding no longer serves (replaced twice since) and was refused; it
	// writes with q what the owner reads of it, and returns what to
	// announce after the commit. notBefore is the refused certificate's.
	OldKeyUsed func(ctx context.Context, q store.Queries, clusterID, binding string, notBefore, now time.Time) (announce func(), err error)
	// OnAttachment, when set, is told after the link committed a new
	// attachment state of a cluster outside a publication: a goodbye that
	// recorded detached, a Hello that cleared it.
	OnAttachment func(clusterID string)
	// Goodbye, when set, is called in the transaction of a goodbye that
	// recorded the cluster detached, with the epoch of the session that
	// ended; it writes with q what the hub keeps of the goodbye (a
	// notification) and returns what to announce once the transaction is
	// committed. An error undoes the goodbye's record.
	Goodbye func(ctx context.Context, q store.Queries, clusterID string, epoch int64, now time.Time) (announce func(), err error)
	// Publish, when set, is called for a snapshot whose last chunk has
	// come, outside any transaction: it derives what the hub shows of the
	// cluster and returns write, which the link calls in the transaction
	// that publishes, after it wrote the view's position and objects.
	// write writes with q and returns what to announce once the
	// transaction is committed. An error of either undoes the publication;
	// one of Publish that wraps content.ErrRefused or content.ErrTooLarge
	// refuses the snapshot for what it carries or for its size. Publish
	// must end when ctx does: it runs under the deadline of the request.
	Publish func(ctx context.Context, p Publication) (write func(ctx context.Context, q store.Queries) (announce func(), err error), err error)
	// MaxAssemblyBytes is how much memory all snapshots being assembled
	// may hold together, as content.HeldBytes counts it; zero for
	// DefaultMaxAssemblyBytes.
	MaxAssemblyBytes int64
	// AssemblyTimeout is how long a snapshot may take from its first chunk
	// to its last; zero for DefaultAssemblyTimeout.
	AssemblyTimeout time.Duration
	// OnGateWaited, when set, is told how long a publication waited for
	// the one place in the hub where views are derived and written: from
	// asking for it to holding it, or to giving up when its request ended
	// first. Publications that arrive together queue here before they
	// reach the store.
	OnGateWaited func(time.Duration)
	// OnGateHeld, when set, is told how long a publication held that
	// place: from taking it to giving it back, whatever the publication
	// came to (published, refused, failed, or a panic of Publish). It is
	// called after the place is given back. Both are told only of a last
	// chunk that came that far, once each.
	OnGateHeld func(time.Duration)
	// IntentReport, when set, keeps an agent's comparison of a machine
	// with its cluster's intent (IntentReportFunc). Without it the hub
	// answers both intent calls "unimplemented", as a hub without them.
	IntentReport IntentReportFunc
	// IntentSet reads, in the read transaction of an Intent, the cluster's
	// intent as its agent is given it, with its layers' targets resolved,
	// and whether the agent said in its Hello that it takes layers
	// (IntentSetFunc). Required with IntentReport.
	IntentSet IntentSetFunc
	// Apply, when set, keeps the agent's mode from its Hello and serves
	// the apply requests of the API (ApplyHooks). Without it the hub
	// answers ApplyPoll and ApplyProgress "unimplemented" and its session
	// does not say apply_requests, as a hub without them.
	Apply ApplyHooks
	// Update, when set together with Apply, keeps the image the agent says
	// in its Hello and serves the agent updates of the API (UpdateHooks).
	// Without it the hub answers AgentUpdateReport "unimplemented", its
	// session does not say agent_updates, and no update is offered.
	Update UpdateHooks
	// Upgrade, when set together with Apply, keeps whether the agent says
	// in its Hello that it runs upgrade requests and serves the upgrade
	// requests of the API (UpgradeHooks). Without it the hub answers
	// UpgradeProgress "unimplemented", its session does not say
	// upgrade_requests, and no upgrade request is offered.
	Upgrade UpgradeHooks
	// ConfigImport keeps what the agent says in its Hello of config imports
	// and serves the imports of the API (ConfigImportHooks), in either
	// mode. Without it the hub answers ConfigImportPoll and
	// ConfigImportRead "unimplemented" and its session does not say
	// config_imports.
	ConfigImport ConfigImportHooks
	// ReadFailure, when set, keeps an agent's word that it cannot read its
	// cluster (ReadFailureFunc). Without it the hub answers ReadFailed
	// "unimplemented" and its session does not say read_failures.
	ReadFailure ReadFailureFunc
	// IntentMatch, when set, keeps what an agent says of the layers that
	// name their machine by keys (IntentMatchFunc). Without it the hub
	// answers IntentMatch "unimplemented", its session does not say
	// intent_match, and no Hello's intent_match is kept.
	IntentMatch IntentMatchFunc
	// ApplyHold is how long an ApplyWait is held without a word; zero for
	// DefaultApplyHold. Tests shorten it.
	ApplyHold time.Duration
	// ApplyWords says that this process tells the server of apply requests
	// made and canceled (Server.ApplyWord): the API runs in it. Only then
	// does a session say apply_wait and is ApplyWait served; a link alone
	// in its process would hold waits that no word ever answers.
	ApplyWords bool
}

// Server is the link listener.
type Server struct {
	ca         *pki.CA
	store      store.Store
	dnsNames   []string
	ips        []net.IP
	log        *slog.Logger
	refused    func(Refusal)
	now        func() time.Time
	enrolled   func(clusterID, joinTokenID string, revokedJoinTokenIDs []string)
	attachment func(clusterID string)
	goodbye    func(ctx context.Context, q store.Queries, clusterID string, epoch int64, now time.Time) (func(), error)
	// agentRevoked records a revocation by a renewal (Options.AgentRevoked).
	agentRevoked func(ctx context.Context, q store.Queries, clusterID, binding string, now time.Time) (func(), error)
	// oldKeyRecord is Options.OldKeyUsed; oldKeys the keys already told
	// of, by binding and key.
	oldKeyRecord func(ctx context.Context, q store.Queries, clusterID, binding string, notBefore, now time.Time) (func(), error)
	oldKeysMu    sync.Mutex
	oldKeys      map[string]map[string]bool
	publish      func(ctx context.Context, p Publication) (func(context.Context, store.Queries) (func(), error), error)
	// intentReport keeps comparisons; nil answers the intent calls
	// "unimplemented".
	intentReport IntentReportFunc
	// intentSet reads the intent as the agent is given it.
	intentSet IntentSetFunc
	// apply serves the apply requests; nil answers them "unimplemented".
	apply ApplyHooks
	// update serves the agent updates; nil answers them "unimplemented".
	update UpdateHooks
	// upgrade serves the upgrade requests; nil answers them
	// "unimplemented".
	upgrade UpgradeHooks
	// configImport serves the config imports; nil answers them
	// "unimplemented". importReads holds reads not yet whole.
	configImport ConfigImportHooks
	importReads  importReads
	// readFailure keeps an agent's word that it cannot read its cluster;
	// nil answers ReadFailed "unimplemented".
	readFailure ReadFailureFunc
	// intentMatchFn keeps what an agent says of the layers that name
	// their machine by keys; nil answers IntentMatch "unimplemented".
	intentMatchFn IntentMatchFunc
	// words holds the waits for apply words; applyHold how long one is
	// held.
	words      applyWords
	applyHold  time.Duration
	applyWords bool
	// unlayered holds, per cluster, the digest of an intent with layers
	// last withheld from an agent that does not take them: said once each.
	unlayered sync.Map
	// largeIntents holds, per cluster, the digest of an intent last
	// withheld because its answer passes what an agent reads: said once
	// each.
	largeIntents sync.Map
	// gateWaited and gateHeld are told the times of deriving (never nil).
	gateWaited, gateHeld func(time.Duration)
	// gateNow is the clock the gate is timed by: time.Now, which carries
	// the monotonic reading. Tests replace it to time the gate exactly.
	gateNow func() time.Time

	// chunks holds, per cluster and call (busyKey), the large calls being
	// read or handled.
	chunksMu sync.Mutex
	chunks   map[string]bool

	assemblyTimeout time.Duration
	// deriving is held while the view of a snapshot is derived and
	// written: one at a time.
	deriving chan struct{}

	assemblies     assemblies
	sessionTimeout time.Duration
	sessions       sessions
	enrolSlots     chan struct{}
	// pickupSlots bounds the Pickups at work at once; strangers holds the
	// limits of the calls without a certificate besides Enrol.
	pickupSlots chan struct{}
	strangers   *strangerLimits

	mu      sync.Mutex
	cert    *tls.Certificate
	renewAt time.Time

	// attach serves the attach paths to a connection without a client
	// certificate; nil: those paths are refused like any other. Set by
	// ServeAttach before Serve.
	attach http.Handler
}

// attachPrefixes are the only paths besides the enrolment that a
// connection without a client certificate reaches, and only when the hub
// gave ServeAttach a handler: the attach link with its claim and progress,
// the attach script, the minosctl files and the link CA certificate. The
// path is matched as sent; one that becomes one of these only once cleaned
// is refused here.
var attachPrefixes = []string{"/attach/", "/clients/"}

// attachPaths are the exact paths of the same list.
var attachPaths = []string{"/attach.sh", "/link-ca.pem"}

// isAttachPath reports whether r is for one of the attach paths.
func isAttachPath(r *http.Request) bool {
	p := r.URL.Path
	if p != r.URL.EscapedPath() {
		return false
	}
	if slices.Contains(attachPaths, p) {
		return true
	}
	for _, prefix := range attachPrefixes {
		if strings.HasPrefix(p, prefix) && len(p) > len(prefix) {
			return true
		}
	}
	return false
}

// ServeAttach makes the listener serve h to a connection without a client
// certificate, for the attach paths only (the attach link, attach.sh, the
// minosctl files, the link CA): a machine that reaches only this address
// attaches through it. The link is the credential of what h serves, as on
// the public address; nothing of a binding is reached this way. Call it
// before Serve.
func (s *Server) ServeAttach(h http.Handler) { s.attach = h }

// serverCertificateRenewal is how long the hub serves with one certificate
// before it issues the next: a third of the certificate's life.
const serverCertificateRenewal = pki.ServerCertificateLifetime / 3

// New returns a link listener. It issues the hub's first link certificate,
// so a CA that cannot sign or a name that cannot be in a certificate is
// refused here, before anything listens.
func New(o Options) (*Server, error) {
	if o.CA == nil || o.Store == nil || o.Log == nil {
		return nil, errors.New("link: a CA, a store and a log are required")
	}
	if o.IntentReport != nil && o.IntentSet == nil {
		return nil, errors.New("link: the intent calls need IntentSet, which reads the intent as the agent is given it")
	}
	s := &Server{ca: o.CA, store: o.Store, dnsNames: o.DNSNames, ips: o.IPs, log: o.Log, refused: o.OnRefused, now: o.Now,
		enrolled: o.OnEnrolled, attachment: o.OnAttachment, goodbye: o.Goodbye, agentRevoked: o.AgentRevoked, oldKeyRecord: o.OldKeyUsed, oldKeys: map[string]map[string]bool{}, sessionTimeout: o.SessionTimeout, publish: o.Publish, intentReport: o.IntentReport, intentSet: o.IntentSet, apply: o.Apply, update: o.Update, upgrade: o.Upgrade, configImport: o.ConfigImport, readFailure: o.ReadFailure, intentMatchFn: o.IntentMatch, gateWaited: o.OnGateWaited, gateHeld: o.OnGateHeld,
		assemblies: assemblies{of: map[string]*assembly{}, max: o.MaxAssemblyBytes, published: map[string]publishedIn{}},
		sessions:   sessions{last: map[string]heard{}, locks: map[string]chan struct{}{}, versions: map[string]saidVersion{}, over: map[string]int64{}}, enrolSlots: make(chan struct{}, enrolments)}
	if s.refused == nil {
		s.refused = func(Refusal) {}
	}
	if s.now == nil {
		s.now = time.Now
	}
	if s.enrolled == nil {
		s.enrolled = func(string, string, []string) {}
	}
	if s.gateWaited == nil {
		s.gateWaited = func(time.Duration) {}
	}
	if s.gateHeld == nil {
		s.gateHeld = func(time.Duration) {}
	}
	s.gateNow = time.Now
	s.pickupSlots = make(chan struct{}, pickups)
	s.strangers = newStrangerLimits(time.Now)
	s.chunks = map[string]bool{}
	s.words = newApplyWords()
	if o.ApplyHold < 0 {
		return nil, errors.New("link: the hold of a wait for apply words must not be negative")
	}
	s.applyWords = o.ApplyWords
	if s.applyHold = o.ApplyHold; s.applyHold == 0 {
		s.applyHold = DefaultApplyHold
	}
	s.deriving = make(chan struct{}, 1)
	if o.AssemblyTimeout < 0 {
		return nil, errors.New("link: the deadline of a snapshot must not be negative")
	}
	if s.assemblyTimeout = o.AssemblyTimeout; s.assemblyTimeout == 0 {
		s.assemblyTimeout = DefaultAssemblyTimeout
	}
	if o.MaxAssemblyBytes < 0 {
		return nil, errors.New("link: the bound of the snapshots being assembled must not be negative")
	}
	if s.assemblies.max == 0 {
		s.assemblies.max = DefaultMaxAssemblyBytes
	}
	if o.SessionTimeout < 0 {
		return nil, errors.New("link: the session timeout must not be negative")
	}
	if s.sessionTimeout == 0 {
		s.sessionTimeout = DefaultSessionTimeout
	}
	if _, err := s.certificate(nil); err != nil {
		return nil, err
	}
	return s, nil
}

// certificate returns the hub's link certificate, issuing a new one when
// the one it has was served for a third of its life. The key is made here
// and stays in memory. When a new one cannot be issued, the one there is
// serves on until its own end.
func (s *Server) certificate(*tls.ClientHelloInfo) (*tls.Certificate, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.now()
	if s.cert != nil && now.Before(s.renewAt) {
		return s.cert, nil
	}
	chain, key, err := s.ca.IssueServer(s.dnsNames, s.ips)
	if err == nil {
		var leaf *x509.Certificate
		if leaf, err = x509.ParseCertificate(chain[0]); err == nil {
			s.cert = &tls.Certificate{Certificate: chain, PrivateKey: key, Leaf: leaf}
			s.renewAt = now.Add(serverCertificateRenewal)
			return s.cert, nil
		}
	}
	if s.cert != nil && now.Before(s.cert.Leaf.NotAfter) {
		s.log.Error("link: the hub's link certificate could not be renewed; the one in use serves until its end", "error", err.Error(), "until", s.cert.Leaf.NotAfter)
		// Not at every handshake: try again in a minute.
		s.renewAt = now.Add(time.Minute)
		return s.cert, nil
	}
	return nil, err
}

// errNotAnAgent is all a refused handshake says.
var errNotAnAgent = errors.New("link: the client certificate is not an agent certificate of this hub")

// TLSConfig returns the TLS settings of the listener: TLS 1.3 only, the
// hub's link certificate, and a client certificate that is asked for.
//
// A client that shows a certificate is let through the handshake only when
// it is an agent certificate of the link CA. A client that shows none is
// let through as well: it is on its way to the enrolment, and Handler
// serves a connection without a certificate that one call and nothing
// else.
//
// The library is told to ask for a certificate and not to verify it:
// verifying is VerifyConnection's work, which holds the certificate against
// more than a chain (pki.CA.Identify). No session is resumed, so that every
// connection shows its certificate.
func (s *Server) TLSConfig() *tls.Config {
	return &tls.Config{
		MinVersion:             tls.VersionTLS13,
		GetCertificate:         s.certificate,
		ClientAuth:             tls.RequestClientCert,
		ClientCAs:              s.ca.Pool(),
		SessionTicketsDisabled: true,
		VerifyConnection: func(cs tls.ConnectionState) error {
			if len(cs.PeerCertificates) == 0 {
				return nil
			}
			// The first certificate is the client's own. Whatever else it
			// sent is not looked at: an agent certificate is signed by
			// the CA itself.
			if _, err := s.ca.Identify(cs.PeerCertificates[0]); err != nil {
				return errNotAnAgent
			}
			return nil
		},
	}
}

type identityKey struct{}

type presentedKey struct{}

// presentedCertificate returns the certificate that authenticated the
// request, beside the identity the hub verified for it; nil when there is
// none.
func presentedCertificate(ctx context.Context) *x509.Certificate {
	c, _ := ctx.Value(presentedKey{}).(*x509.Certificate)
	return c
}

// Identity returns the agent a request comes from, as the hub verified it
// for this request. Handlers behind the link's check always have one.
func Identity(ctx context.Context) (pki.AgentIdentity, bool) {
	id, ok := ctx.Value(identityKey{}).(pki.AgentIdentity)
	return id, ok
}

// verify is the check of every request: the identity of the request's
// certificate when its binding is the active one of its cluster, and the
// reason otherwise. One read of the store answers both questions, whether
// the binding is active and whether it was revoked, on one view.
func (s *Server) verify(ctx context.Context, r *http.Request) (pki.AgentIdentity, Refusal, error) {
	if r.TLS == nil || len(r.TLS.PeerCertificates) == 0 {
		return pki.AgentIdentity{}, RefusedCertificate, nil
	}
	cert := r.TLS.PeerCertificates[0]
	// Whose certificate it is, before any record is read.
	who, err := s.ca.Identify(cert)
	if err != nil {
		return pki.AgentIdentity{}, RefusedCertificate, nil
	}
	var (
		id      pki.AgentIdentity
		refusal Refusal
		current store.LinkBinding
		oldKey  bool
	)
	err = s.store.Read(ctx, func(q store.Queries) error {
		var verr error
		id, verr = s.ca.VerifyAgent(cert, func(clusterID string) (pki.Binding, error) {
			// A cluster whose agents Talos runs has a binding for each:
			// the certificate's own binding is the one asked about.
			// Today's form has one, and is asked as it always was.
			if own, err := q.GetLinkBinding(ctx, string(who.Binding)); err == nil && own.Form == store.LinkFormTalosContainer {
				if own.State != store.LinkBindingActive || own.ClusterID != clusterID {
					return "", nil
				}
				current = own
				return pki.Binding(own.Binding), nil
			} else if err != nil && !errors.Is(err, store.ErrNotFound) {
				return "", err
			}
			b, err := q.GetCurrentLinkBinding(ctx, clusterID)
			switch {
			case errors.Is(err, store.ErrNotFound):
				return "", nil
			case err != nil:
				return "", err
			// A pending binding has no certificate yet: one that names
			// it was not issued by a join.
			case b.State != store.LinkBindingActive || b.ClusterID != clusterID:
				return "", nil
			}
			current = b
			return pki.Binding(b.Binding), nil
		})
		switch {
		case verr == nil:
			if current.Form != store.LinkFormDeployment {
				var kerr error
				if oldKey, kerr = replacedKey(cert, current); kerr != nil {
					return kerr
				}
				// A renewal under such a key is not refused here: it is
				// judged by the rule of the keys (renewPinned), and it
				// revokes the binding there: two processes hold it.
				if oldKey && r.URL.Path != renewPath {
					refusal = RefusedCertificate
				}
			}
			return nil
		case errors.Is(verr, pki.ErrNotCurrent):
			b, err := q.GetLinkBinding(ctx, string(who.Binding))
			switch {
			case errors.Is(err, store.ErrNotFound):
				refusal = RefusedUnknown
			case err != nil:
				return err
			case b.ClusterID == who.ClusterID && b.State == store.LinkBindingRevoked:
				refusal = RefusedRevoked
			default:
				refusal = RefusedUnknown
			}
			return nil
		case errors.Is(verr, pki.ErrCertificate), errors.Is(verr, pki.ErrNoCA):
			refusal = RefusedCertificate
			return nil
		default:
			// The record could not be read.
			return verr
		}
	})
	if err != nil {
		return pki.AgentIdentity{}, RefusedUnavailable, err
	}
	if oldKey && refusal == RefusedCertificate {
		s.oldKeyUsed(ctx, id, cert)
	}
	if refusal != "" {
		// The cluster a refused certificate names is for the log only.
		return pki.AgentIdentity{ClusterID: who.ClusterID}, refusal, nil
	}
	return id, "", nil
}

// replacedKey reports whether cert, a certificate the hub's CA issued for
// the current binding b, is under a key the binding no longer serves. An
// agent that Talos runs is served under its current key, its previous key
// (a renewal whose answer was lost, a connection of before still open) or
// a certificate newer than the record (a hub restored from a copy: the
// renewal takes it as current). Any other is a key replaced twice since:
// a copy of the agent's directory, or a connection left open past two
// renewals. Its call is refused and the binding stays, except a renewal,
// which the rule of the keys judges: under such a key it revokes.
// Today's form keeps no key, and is not asked. A binding of the form
// that keeps keys without one recorded is an error: nothing decides.
func replacedKey(cert *x509.Certificate, b store.LinkBinding) (bool, error) {
	if b.Form != store.LinkFormTalosContainer {
		return false, errors.New("link: the binding is of a form the hub does not know")
	}
	if !b.KeyFingerprint.Valid || !b.CertNotBefore.Valid {
		return false, errors.New("link: the binding of an agent that Talos runs has no key recorded")
	}
	fp, err := pki.KeyFingerprint(cert.PublicKey)
	if err != nil {
		return false, err
	}
	switch {
	case fp == b.KeyFingerprint.String:
		return false, nil
	case b.PrevKeyFingerprint.Valid && fp == b.PrevKeyFingerprint.String:
		return false, nil
	case cert.NotBefore.Unix() > b.CertNotBefore.Int64:
		return false, nil
	}
	return true, nil
}

// oldKeyUsed tells the owner, once per key, that a call came under a key
// the binding no longer serves: the first call under it is recorded, and
// the next ones under the same key write nothing (a flood of them adds no
// entry). What is remembered is bounded for each binding, so that a
// holder of one binding's keys cannot silence the notice of another; once
// a binding's share is full, no new key of it is recorded until the hub
// restarts.
func (s *Server) oldKeyUsed(ctx context.Context, id pki.AgentIdentity, cert *x509.Certificate) {
	fp, err := pki.KeyFingerprint(cert.PublicKey)
	if err != nil {
		return
	}
	binding := string(id.Binding)
	s.oldKeysMu.Lock()
	told := s.oldKeys[binding]
	switch {
	case told[fp]:
		s.oldKeysMu.Unlock()
		return
	case len(told) >= maxOldKeysPerBinding:
		s.oldKeysMu.Unlock()
		s.log.Debug("link: a call came under a key the agent has replaced, and was refused; no more such keys of this binding are recorded until the hub restarts", "cluster", id.ClusterID, "binding", binding)
		return
	case told == nil:
		told = map[string]bool{}
		s.oldKeys[binding] = told
	}
	told[fp] = true
	s.oldKeysMu.Unlock()
	s.log.Warn("link: a call came under a key the agent has replaced twice since, and was refused; the binding stays", "cluster", id.ClusterID, "binding", string(id.Binding), "certificate_not_before", cert.NotBefore.UTC().Format(time.RFC3339))
	if s.oldKeyRecord == nil {
		return
	}
	var announce func()
	err = s.store.Write(ctx, func(q store.Queries) error {
		var werr error
		announce, werr = s.oldKeyRecord(ctx, q, id.ClusterID, string(id.Binding), cert.NotBefore, s.now())
		return werr
	})
	if err != nil {
		// Not recorded: the next call under the key tries again.
		s.oldKeysMu.Lock()
		delete(told, fp)
		s.oldKeysMu.Unlock()
		s.log.Warn("link: a call under a replaced key could not be recorded for the owner", "cluster", id.ClusterID, "binding", string(id.Binding), "error", err.Error())
		return
	}
	if announce != nil {
		announce()
	}
}

// maxOldKeysPerBinding bounds oldKeyUsed's memory of one binding: its keys
// come only from the hub's CA, and a renewal under a replaced key revokes
// the binding, so a binding seldom has more than two or three.
const maxOldKeysPerBinding = 16

// refusalStatus is the HTTP status of each refusal.
var refusalStatus = map[Refusal]int{
	RefusedCertificate: http.StatusUnauthorized,
	RefusedUnknown:     http.StatusForbidden,
	RefusedRevoked:     http.StatusForbidden,
	RefusedUnavailable: http.StatusServiceUnavailable,
	RefusedRequest:     http.StatusBadRequest,
	RefusedOverload:    http.StatusServiceUnavailable,
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// authenticated serves next only to a request whose certificate VerifyAgent
// accepts now. Every other request gets the reason and nothing of next,
// whatever its path or method.
func (s *Server) authenticated(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id, refusal, err := s.verify(r.Context(), r)
		if refusal != "" {
			// The cluster a refused certificate names is for the log only.
			s.refuse(w, r, refusal, id.ClusterID, err)
			return
		}
		ctx := context.WithValue(r.Context(), identityKey{}, id)
		// The certificate the check just verified: a renewal decides by its
		// key and its dates.
		ctx = context.WithValue(ctx, presentedKey{}, r.TLS.PeerCertificates[0])
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// Handler returns what the listener serves.
//
// A connection that showed no client certificate reaches the enrolment and,
// when the hub gave ServeAttach a handler, the attach paths; any other path
// on it is answered "certificate", before a record is read. A connection that showed one reaches every other call,
// each behind the check of that certificate against the record; the
// enrolment is not among them, so a certificate never stands in for a join
// token.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc(WhoAmIPath, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			w.Header().Set("Allow", http.MethodGet)
			writeJSON(w, http.StatusMethodNotAllowed, map[string]string{"error": "method not allowed"})
			return
		}
		id, ok := Identity(r.Context())
		if !ok {
			// Not reachable behind authenticated; closed if it ever is.
			writeJSON(w, http.StatusUnauthorized, map[string]string{"refused": string(RefusedCertificate)})
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"clusterId": id.ClusterID, "binding": string(id.Binding)})
	})
	mux.Handle(s.linkHandler())
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "no such call"})
	})
	withCertificate := s.authenticated(mux)
	enrol := s.enrolHandler()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.TLS != nil && len(r.TLS.PeerCertificates) == 0 {
			switch r.URL.Path {
			case EnrolPath, EnrolMachinesPath:
				enrol.ServeHTTP(w, r)
				return
			case PickupPath:
				// The proof of a Pickup is made over this connection's
				// export: the call reads it from here, never from the
				// request.
				if r.TLS.Version == tls.VersionTLS13 {
					if exported, err := r.TLS.ExportKeyingMaterial(pki.PickupExporterLabel, nil, pki.PickupExporterBytes); err == nil {
						r = r.WithContext(context.WithValue(r.Context(), pickupKey{}, exported))
					}
				}
				enrol.ServeHTTP(w, r)
				return
			}
			if s.attach != nil && isAttachPath(r) {
				s.attach.ServeHTTP(w, r)
				return
			}
			s.refuse(w, r, RefusedCertificate, "", nil)
			return
		}
		// A request that did not come over TLS at all has no certificate
		// either, and the check below refuses it.
		withCertificate.ServeHTTP(w, r)
	})
}

// handshakeErrorPrefix is how net/http starts the line it writes for a TLS
// handshake that failed.
const handshakeErrorPrefix = "http: TLS handshake error from "

// serverLog takes what net/http writes about the listener. A failed
// handshake is counted and logged at debug with the peer's address and
// nothing of the library's text, which may quote a certificate. Anything
// else is a fault of the server and is logged as it is.
type serverLog struct{ s *Server }

func (l serverLog) Write(p []byte) (int, error) {
	line := strings.TrimSpace(string(p))
	if rest, ok := strings.CutPrefix(line, handshakeErrorPrefix); ok {
		l.s.refused(RefusedHandshake)
		remote, _, _ := strings.Cut(rest, ": ")
		l.s.log.Debug("link: a TLS handshake was refused or did not complete", "reason", string(RefusedHandshake), "remote", remote)
		return len(p), nil
	}
	l.s.log.Warn("link: the listener reports", "message", line)
	return len(p), nil
}

// Serve serves agents on ln until ctx ends, then gives the requests in
// flight grace to finish. It closes ln.
func (s *Server) Serve(ctx context.Context, ln net.Listener, grace time.Duration) error {
	srv := &http.Server{
		Handler:           s.Handler(),
		TLSConfig:         s.TLSConfig(),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		IdleTimeout:       2 * time.Minute,
		MaxHeaderBytes:    16 << 10,
		ErrorLog:          log.New(serverLog{s}, "", 0),
		// "OPTIONS *" goes to the handler like every other request: the
		// library's own answer to it would come before the check of the
		// caller's certificate.
		DisableGeneralOptionsHandler: true,
		BaseContext:                  func(net.Listener) context.Context { return context.Background() },
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		<-ctx.Done()
		// A wait for apply words is answered now: the shutdown does not
		// wait out its hold.
		s.endApplyWaits()
		shut, cancel := context.WithTimeout(context.Background(), grace)
		defer cancel()
		if err := srv.Shutdown(shut); err != nil {
			_ = srv.Close()
		}
	}()
	err := srv.ServeTLS(ln, "", "")
	if errors.Is(err, http.ErrServerClosed) {
		<-done
		return nil
	}
	return err
}
