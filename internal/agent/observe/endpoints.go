package observe

import (
	"context"
	"errors"
	"log/slog"
	"math/rand/v2"
	"net"
	"net/netip"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/siderolabs/talos/pkg/machinery/client"
	clientconfig "github.com/siderolabs/talos/pkg/machinery/client/config"
	"github.com/siderolabs/talos/pkg/machinery/constants"
	"google.golang.org/grpc/status"
)

// MaxTalosEndpoints is the most learned addresses a client is opened with.
// Every address is dialled when a client is used, so the list is kept
// short: a cluster has a few control planes, each with an address or two.
const MaxTalosEndpoints = 32

// TalosEndpoints are the addresses of the cluster's API servers that the
// agent has learned from Talos, in this process's memory only. The
// credential the cluster mounts names Talos by the name of a Service
// (`talos.default`), which only the cluster's DNS resolves. A client opened
// with these addresses beside that name dials all of them and sends each
// call through any connection that is ready: once learned, calls go to
// these addresses also while DNS works, and the client reaches Talos while
// DNS is down. Nothing of them is written anywhere: Talos rewrites the
// credential's Secret when its endpoints differ from its own.
//
// The one source is Talos's resource Endpoints.kubernetes.talos.dev
// `kube-apiserver` (namespace `controlplane`), which Talos fills from
// Kubernetes's EndpointSlices of the Service `default/kubernetes`: the
// addresses the API servers themselves publish, which are the backends of
// Talos's own Service `talos`. Discovery's members are never used: each
// member's type and addresses are that machine's own words, and a worker
// can claim to be a control plane at any address. The agent's client
// verifies each address against the cluster's CA, as it verifies the
// Service's name. The zero value is empty and ready to use; a nil
// *TalosEndpoints is always empty.
type TalosEndpoints struct {
	mu    sync.Mutex
	addrs []netip.Addr
	// port is Talos's API port; zero for constants.ApidPort. Tests set it.
	port int
}

// Addrs returns the learned addresses, sorted.
func (e *TalosEndpoints) Addrs() []netip.Addr {
	if e == nil {
		return nil
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	return slices.Clone(e.addrs)
}

// dialable says whether an address may stand in the list a client dials:
// one that names a machine on a network, not this pod, a link or a group.
// An address with a zone is refused on its own: netip keeps a zone on any
// IPv6 address, not only a link-local one, and the zone is free text.
func dialable(a netip.Addr) bool {
	return a.IsValid() && a.Zone() == "" && !a.IsUnspecified() && !a.IsLoopback() &&
		!a.IsMulticast() && !a.IsLinkLocalUnicast() && !a.IsInterfaceLocalMulticast()
}

// set replaces the learned addresses with those of addrs that may be
// dialled, deduplicated, sorted and bounded. It returns how many it
// learned; with none it keeps what it held: a read that gives nothing
// never empties the set.
func (e *TalosEndpoints) set(addrs []netip.Addr) int {
	var keep []netip.Addr
	for _, a := range addrs {
		a = a.Unmap()
		if dialable(a) {
			keep = append(keep, a)
		}
	}
	slices.SortFunc(keep, netip.Addr.Compare)
	keep = slices.Compact(keep)
	if len(keep) > MaxTalosEndpoints {
		keep = keep[:MaxTalosEndpoints]
	}
	if len(keep) == 0 || e == nil {
		return len(keep)
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	e.addrs = keep
	return len(keep)
}

// APIServerAddressReader reads the addresses of the cluster's API servers
// as Talos knows them: the resource Endpoints.kubernetes.talos.dev
// `kube-apiserver` in the namespace `controlplane`. The reader of the
// Talos client has it; a reader without it learns nothing.
type APIServerAddressReader interface {
	APIServerAddresses(ctx context.Context) ([]netip.Addr, error)
}

// errNoAddressRead is Learn's answer for a reader that cannot read the API
// servers' addresses.
var errNoAddressRead = errors.New("observe: this reader does not read the API servers' addresses")

// Learn reads the API servers' addresses once through r. It returns how
// many it learned; a failed or empty read keeps the set as it was.
func (e *TalosEndpoints) Learn(ctx context.Context, r TalosReader) (int, error) {
	ar, ok := r.(APIServerAddressReader)
	if !ok {
		return 0, errNoAddressRead
	}
	addrs, err := ar.APIServerAddresses(ctx)
	if err != nil {
		return 0, err
	}
	return e.set(addrs), nil
}

// endpoints is the list a client is opened with: the context's own
// endpoints, as the file names them, and every learned address at Talos's
// port. The order is not a preference: the client spreads its calls over
// every endpoint it has a ready connection to. Nil, so that the file's own list stands, when nothing is
// learned or the context names no endpoint.
func (e *TalosEndpoints) endpoints(own []string) []string {
	learned := e.Addrs()
	if len(learned) == 0 || len(own) == 0 {
		return nil
	}
	port := constants.ApidPort
	if e.port != 0 {
		port = e.port
	}
	out := slices.Clone(own)
	for _, a := range learned {
		ep := net.JoinHostPort(a.String(), strconv.Itoa(port))
		if !slices.Contains(out, ep) && !slices.Contains(out, a.String()) {
			out = append(out, ep)
		}
	}
	return out
}

// ClientOptions are the options of a Talos client of the credential cfg:
// its context (contextName, or the file's current one when empty) and,
// when addresses were learned, the context's own endpoints together with
// them. Every Talos client of the agent is opened with these.
func ClientOptions(cfg *clientconfig.Config, contextName string, e *TalosEndpoints) []client.OptionFunc {
	opts := []client.OptionFunc{client.WithConfig(cfg)}
	if contextName != "" {
		opts = append(opts, client.WithContextName(contextName))
	}
	name := contextName
	if name == "" {
		name = cfg.Context
	}
	ctxCfg, ok := cfg.Contexts[name]
	if !ok || ctxCfg == nil {
		// The client refuses a context the file does not hold.
		return opts
	}
	if list := e.endpoints(ctxCfg.Endpoints); list != nil {
		opts = append(opts, client.WithEndpoints(list...))
	}
	return opts
}

// The learner's pace.
const (
	// DefaultLearnEvery is how often a pod reads the addresses again once
	// it holds some.
	DefaultLearnEvery = 3 * time.Minute
	// DefaultLearnRetry is how often it tries while it holds none.
	DefaultLearnRetry = 30 * time.Second
	// DefaultLearnTimeout bounds one read, the opening of the client
	// included.
	DefaultLearnTimeout = 15 * time.Second
)

// Learner keeps TalosEndpoints current in every pod of the agent, whether
// or not the pod holds the agent's Lease: a pod that takes the Lease while
// the cluster's DNS is down reaches Talos with what it learned before. It
// only reads the API servers' addresses, opens no session with the hub and
// sends nothing. While Stopped says so it reads nothing.
type Learner struct {
	Endpoints *TalosEndpoints
	// Open opens a reader of the mounted credential.
	Open func(ctx context.Context) (TalosReader, error)
	// Stopped, when set, says that the agent of this process has stopped
	// (the hub's answer was final for its certificate): no read is made
	// until it says otherwise.
	Stopped func() bool
	Log     *slog.Logger
	// Zero for the defaults.
	Every, Retry, Timeout time.Duration
	// After is the clock's timer; nil for time.After.
	After func(time.Duration) <-chan time.Time
}

// Run reads at once and then on its timer, until ctx ends.
func (l *Learner) Run(ctx context.Context) {
	every, retry, timeout := l.Every, l.Retry, l.Timeout
	if every <= 0 {
		every = DefaultLearnEvery
	}
	if retry <= 0 {
		retry = DefaultLearnRetry
	}
	if timeout <= 0 {
		timeout = DefaultLearnTimeout
	}
	after := l.After
	if after == nil {
		after = time.After
	}
	log := l.Log
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	held := -1
	for {
		if l.Stopped != nil && l.Stopped() {
			// The stopped agent reads nothing; it looks again later.
			select {
			case <-ctx.Done():
				return
			case <-after(retry):
			}
			continue
		}
		n, err := l.once(ctx, timeout)
		switch {
		case ctx.Err() != nil:
			return
		case err != nil || n == 0:
			// The class of the failure only: Talos's text is not logged.
			log.Debug("agent: the API servers' addresses could not be read from Talos; the agent keeps those it has",
				"kept", len(l.Endpoints.Addrs()), "code", status.Code(err).String())
		case n != held:
			held = n
			log.Info("agent: the API servers' addresses were read from Talos; every Talos client of the agent now dials them beside talos.default and spreads its calls over all of them, so Talos is reached also while the cluster's DNS is down", "addresses", n)
		}
		wait := every
		if len(l.Endpoints.Addrs()) == 0 {
			wait = retry
		}
		// Up to a quarter more, so that the pods of the agent do not read
		// together.
		wait += rand.N(wait/4 + 1)
		select {
		case <-ctx.Done():
			return
		case <-after(wait):
		}
	}
}

// once is one bounded read.
func (l *Learner) once(ctx context.Context, timeout time.Duration) (int, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	r, err := l.Open(ctx)
	if err != nil {
		return 0, err
	}
	defer r.Close() //nolint:errcheck // a reader that does not close has nothing to lose
	return l.Endpoints.Learn(ctx, r)
}
