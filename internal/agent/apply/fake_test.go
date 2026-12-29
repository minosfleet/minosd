package apply

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/netip"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/siderolabs/talos/pkg/machinery/config/machine"

	"github.com/minosfleet/minosd/internal/agent/observe"
	"github.com/minosfleet/minosd/internal/agentdocs"
)

// clock is a test's time: it moves only when the engine sleeps.
type clock struct {
	mu  sync.Mutex
	now time.Time
	// onSleep, when set, is what happens in the cluster during a sleep.
	onSleep func()
}

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *clock) Sleep(ctx context.Context, d time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if c.onSleep != nil {
		c.onSleep()
	}
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
	return nil
}

// fnode is one machine of the fake cluster, as Talos keeps it: the active
// configuration, the stored one, and a TRY's end.
type fnode struct {
	addr, hostname, tag string
	cp                  bool
	active, stored      []byte
	tryUntil            time.Time

	// What the machine does.
	lockAnswers   int   // so many applies are answered "locked"
	applyErr      error // every apply in this mode is refused...
	applyErrMode  Mode  // ...in this mode (0: none)
	appliedAnyway bool  // ...and taken all the same (a lost answer)
	sickAfterTry  bool  // the gates fail while a TRY is active
	deafAfterTry  bool  // the machine does not answer while a TRY is active
	sickBefore    bool  // the gates fail from the start
	noRollback    bool  // a TRY's window ends and nothing comes back
	healthyAfter  time.Duration
	etcdMissing   bool
	apiNotReady   bool // the API server's pod is not Ready while a TRY is active
	staleStatus   bool // the static pods' statuses never change (a reading older than the try)
	etcdDown      bool // this machine's etcd member answers with an error
	etcdDownTry   bool // ...while any machine of the cluster runs a try
	panicOnRead   int  // this read of the configuration panics with the configuration in its value
	failReadsFrom int  // this read of the configuration and every later one fail
	keptByOther   bool // what the machine keeps after the confirmation is another's
	lateTry       bool // a try whose answer was lost runs only 10 seconds later
	lateCfg       []byte
	lateAt        time.Time
	lateWindow    time.Duration
	sickAfterKeep bool          // the gates fail once a configuration was kept...
	sickKeepAfter time.Duration // ...and this long after it
	keptAt        time.Time
	kept          bool
	// sickReadsAfterKeep: so many reads of the machine's status after a
	// configuration was kept fail the gates, and the reads after them pass.
	sickReadsAfterKeep int
	// sickReads: so many next reads of the machine's status fail.
	sickReads   int
	statusReads int // reads of the machine's status
	// sickPattern, when not empty, is the machine's status read by read,
	// repeated: 'x' fails the gates, any other letter passes.
	sickPattern string
	podVersion  uint64
	// The resources of the configuration: the kept one exists only after
	// an apply that keeps (none after a boot); the active one's version is
	// 1 after a boot and grows with every apply and rollback. A machine of
	// the fake kept an apply since its boot, unless booted says otherwise.
	keptRes       bool
	activeVersion uint64
	// onRead, when set, is what happens right after a read of the
	// configuration's resources: what ("active", "stored", "version") and
	// which read of it (1-based).
	onRead map[string]func()
	counts map[string]int
	// lateKeep: an apply that keeps is answered with applyErr and lands
	// this much later.
	lateKeep      time.Duration
	lateKept      []byte
	lateKeptAt    time.Time
	changeOnRead  int    // the configuration changes at this read (1-based)
	overwriteRead int    // after the confirmation, this read sees another's write
	reads         int    // reads of the configuration
	other         []byte // what "another" writes
	flap          bool   // the gates pass on every other read only
	flapped       int
	slowReadAt    int           // this read of the configuration takes...
	slowBy        time.Duration // ...this long
	// The machine's networks: lower is a second address, below addr, that
	// Talos lists first; addr is the node IP. nodeIPErr: the node IP read
	// fails, nodeIPNone: it answers with none of the member's addresses.
	lower      string
	nodeIPErr  bool
	nodeIPNone bool
	nodeIPErrs int // so many of its node IP reads fail first
	nodeIPs    int // reads of the node IP
	// gone: the machine is switched off and still a member; an address it
	// shares with another machine (lower) is answered by that one.
	gone bool
	// fromNode: the member was listed from a Kubernetes Node (no Talos
	// discovery).
	fromNode bool
	// The API server as the gates ask it at the machine's address: apiGone,
	// it does not answer /readyz while a TRY is active, its static pod
	// status Ready all the same (Talos keeps the last status it read);
	// readyzDown, never; port, the port its configuration gives (0: 6443);
	// portErr, the port cannot be read; noCPRole, its Node lacks the
	// control-plane role; roleErr, its Node cannot be read.
	apiGone    bool
	readyzDown bool
	port       int
	portErr    bool
	noCPRole   bool
	roleErr    bool
	// unlisted: the control plane of a cluster made of workers alone in a
	// test: a member the run gates and reads the secrets from, never
	// chosen, and left out of what the test compares.
	unlisted bool
}

// cluster is the fake Talos API of a cluster.
type cluster struct {
	t       *testing.T
	mu      sync.Mutex
	clock   *clock
	nodes   map[string]*fnode
	order   []string
	was     map[string][]byte // what each machine held when the cluster was made
	applies []string          // "addr mode"
	openErr error
	// opensLeft, when above zero, is how many opens answer before openErr
	// is given: an API that goes away during a rollout.
	opensLeft int
	noAddr    bool
	errText   string // what a refusal of Talos says
	cancelAt  int    // cancel the context at this apply (1-based)
	cancel    context.CancelFunc
	// abandon, when set, cancels at cancelAt with apply.ErrAbandoned as the
	// cause in place of cancel: the agent's term left the run to a
	// takeover.
	abandon context.CancelCauseFunc
	tried   time.Time
	// slowTry is how long the answer of a try takes once Talos runs it;
	// keeps are the times of the applies that keep, in order.
	slowTry time.Duration
	keeps   []time.Time
	// tries are the times of the tries Talos took, in order.
	tries   []time.Time
	windows []time.Duration // the window of every try, in order
	apiDown bool            // the Kubernetes API refuses the agent while a try runs
	// blind: while a try runs the agent lists only the machine under it
	// (discovery switched off with nothing else to list the rest);
	// blindErr: the list fails instead.
	blind, blindErr bool
	// For the leak probe: the scenario's own intent, Events refused, a
	// rollout already running.
	intent     string
	eventsFail bool
	busy       bool
	widen      bool
	// x, when set, makes the fake read the machines' Nodes and hold the
	// tries of a batch together (batch_test.go).
	x *ext
	// line is the line of the machines; judged what each was shown to
	// differ in when a text was first applied (base_test.go).
	line   string
	judged map[string]map[string]string
	// asks are the gates' reads of the API servers, in order: "role ADDR"
	// for a Node's role, "readyz ADDR:PORT" for a /readyz; readyzLeft is
	// the time the last /readyz was given.
	asks       []string
	readyzLeft time.Duration
}

// readyzError is a /readyz that did not answer 200, with its class.
type readyzError string

func (r readyzError) Error() string { return "readyz: " + string(r) }
func (r readyzError) Class() string { return string(r) }

// Ready is the gates' /readyz at a machine's address.
func (c *cluster) Ready(ctx context.Context, addr string, port int) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.asks = append(c.asks, "readyz "+netip.AddrPortFrom(netip.MustParseAddr(addr), uint16(port)).String())
	if dl, ok := ctx.Deadline(); ok {
		c.readyzLeft = time.Until(dl)
	}
	n := c.nodes[addr]
	for _, o := range c.nodes {
		if n == nil && o.lower != "" && o.lower == addr && !o.gone {
			n = o // it listens on every address of its machine
		}
	}
	switch {
	case n == nil:
		return readyzError("unreachable")
	case n.readyzDown, n.apiGone && !n.tryUntil.IsZero():
		return readyzError("refused")
	case port != n.apiPort():
		return readyzError("refused")
	}
	return nil
}

// ControlPlane is the gates' read of a machine's Node's role.
func (c *cluster) ControlPlane(_ context.Context, addr string) (bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.asks = append(c.asks, "role "+addr)
	n := c.nodes[addr]
	switch {
	case n == nil:
		return false, errors.New("no node")
	case n.roleErr:
		return false, errors.New("the Nodes cannot be listed")
	}
	return n.cp && !n.noCPRole, nil
}

// apiPort is the port the machine's configuration gives its API server.
func (n *fnode) apiPort() int {
	if n.port != 0 {
		return n.port
	}
	return 6443
}

const tryWord, keepWord = "try", "no-reboot"

func (c *cluster) open(context.Context) (Talos, error) {
	c.mu.Lock()
	left := c.opensLeft
	if left > 0 {
		c.opensLeft--
	}
	c.mu.Unlock()
	if c.openErr != nil && left <= 0 {
		return nil, c.openErr
	}
	if c.x != nil {
		return &xfake{fake: &fake{c: c}}, nil
	}
	return &fake{c: c}, nil
}

type fake struct{ c *cluster }

func (f *fake) node(addr string) (*fnode, error) {
	f.c.mu.Lock()
	defer f.c.mu.Unlock()
	n := f.c.nodes[addr]
	for _, o := range f.c.nodes {
		if n == nil && o.lower != "" && o.lower == addr && !o.gone {
			n = o
		}
	}
	if n == nil || n.gone {
		return nil, errors.New("no such machine")
	}
	if n.lateKept != nil && !f.c.clock.Now().Before(n.lateKeptAt) {
		n.active, n.stored, n.lateKept = n.lateKept, n.lateKept, nil
		n.activeVersion++
		n.keptRes, n.tryUntil = true, time.Time{}
	}
	if n.lateCfg != nil && !f.c.clock.Now().Before(n.lateAt) {
		n.active, n.lateCfg = n.lateCfg, nil
		n.activeVersion++
		n.tryUntil = n.lateAt.Add(n.lateWindow)
	}
	if !n.tryUntil.IsZero() && !f.c.clock.Now().Before(n.tryUntil) {
		if !n.noRollback {
			n.active = n.stored
			n.activeVersion++
		}
		n.tryUntil = time.Time{}
	}
	return n, nil
}

// was runs what the test set to happen after this read.
func (n *fnode) was(what string) {
	if n.counts == nil {
		n.counts = map[string]int{}
	}
	n.counts[what]++
	if f := n.onRead[what+" "+strconv.Itoa(n.counts[what])]; f != nil {
		f()
	}
}

// booted is the machine right after a boot: Talos has no resource of a kept
// configuration, and the active one is at its first version.
func (n *fnode) booted() { n.keptRes, n.activeVersion = false, bootVersion }

func (f *fake) deaf(n *fnode) bool { return n.deafAfterTry && !n.tryUntil.IsZero() }

func (f *fake) Close() error { return nil }

func (f *fake) Members(context.Context) ([]observe.Member, error) {
	f.c.mu.Lock()
	tried := ""
	for a, n := range f.c.nodes {
		if !n.tryUntil.IsZero() {
			tried = a
		}
	}
	blind, blindErr := f.c.blind && tried != "", f.c.blindErr && tried != ""
	f.c.mu.Unlock()
	if blindErr {
		return nil, errors.New("observe: the machines cannot be listed")
	}
	var out []observe.Member
	for _, a := range f.c.order {
		if blind && a != tried {
			continue
		}
		n := f.c.nodes[a]
		m := observe.Member{ID: n.hostname, Hostname: n.hostname, ControlPlane: n.cp, FromNode: n.fromNode}
		if !f.c.noAddr {
			if n.lower != "" {
				m.Addresses = append(m.Addresses, netip.MustParseAddr(n.lower))
			}
			m.Addresses = append(m.Addresses, netip.MustParseAddr(a))
		}
		out = append(out, m)
	}
	return out, nil
}

func (f *fake) Version(_ context.Context, a string) (observe.Version, error) {
	n, err := f.node(a)
	if err != nil || f.deaf(n) {
		return observe.Version{}, f.unreachable()
	}
	return observe.Version{Tag: n.tag}, nil
}

func (f *fake) sick(n *fnode) bool {
	if n.sickBefore || (n.sickAfterTry && !n.tryUntil.IsZero()) ||
		(n.sickAfterKeep && n.kept && !f.c.clock.Now().Before(n.keptAt.Add(n.sickKeepAfter))) {
		return true
	}
	if n.sickPattern != "" && n.statusReads > 0 && n.sickPattern[(n.statusReads-1)%len(n.sickPattern)] == 'x' {
		return true
	}
	if n.sickReads > 0 {
		n.sickReads--
		return true
	}
	if n.kept && n.sickReadsAfterKeep > 0 {
		n.sickReadsAfterKeep--
		return true
	}
	if n.flap && !n.tryUntil.IsZero() {
		n.flapped++
		return n.flapped%2 == 0
	}
	return n.healthyAfter > 0 && f.c.clock.Now().Before(f.c.tried.Add(n.healthyAfter))
}

func (f *fake) MachineStatus(_ context.Context, a string) (observe.MachineStatus, error) {
	n, err := f.node(a)
	if err != nil || f.deaf(n) {
		return observe.MachineStatus{}, f.unreachable()
	}
	f.c.mu.Lock()
	n.statusReads++
	f.c.mu.Unlock()
	if f.sick(n) {
		return observe.MachineStatus{Stage: "running", Unmet: []observe.UnmetCondition{{Name: "nodeReady"}}}, nil
	}
	return observe.MachineStatus{Stage: "running", Ready: true}, nil
}

func (f *fake) Services(_ context.Context, a string) ([]observe.Service, error) {
	n, err := f.node(a)
	if err != nil || f.deaf(n) {
		return nil, f.unreachable()
	}
	out := []observe.Service{{ID: "kubelet", State: "Running", Healthy: true}}
	if n.cp {
		out = append(out, observe.Service{ID: "etcd", State: "Running", Healthy: true})
	}
	return out, nil
}

func (f *fake) EtcdMembers(_ context.Context, a string) ([]observe.EtcdMember, error) {
	n, err := f.node(a)
	if err != nil || f.deaf(n) {
		return nil, f.unreachable()
	}
	var out []observe.EtcdMember
	for _, o := range f.c.order {
		if f.c.nodes[o].cp && !(n.etcdMissing && o != a) {
			out = append(out, observe.EtcdMember{Hostname: f.c.nodes[o].hostname})
		}
	}
	return out, nil
}

func (f *fake) rawConfig(ctx context.Context, a string) ([]byte, error) {
	// A call on an ended context fails, as a gRPC call does.
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	n, err := f.node(a)
	if err != nil || f.deaf(n) {
		return nil, f.unreachable()
	}
	f.c.mu.Lock()
	defer f.c.mu.Unlock()
	n.reads++
	if n.failReadsFrom > 0 && n.reads >= n.failReadsFrom {
		return nil, f.unreachable()
	}
	if n.reads == n.panicOnRead {
		panic("machine configuration: " + string(n.active))
	}
	if n.reads == n.slowReadAt {
		f.c.clock.mu.Lock()
		f.c.clock.now = f.c.clock.now.Add(n.slowBy)
		f.c.clock.mu.Unlock()
	}
	if n.reads == n.changeOnRead || (n.overwriteRead > 0 && n.reads == n.overwriteRead) {
		// Another's apply that keeps.
		n.active, n.stored = n.other, n.other
		n.keptRes = true
		n.activeVersion++
	}
	defer n.was("active")
	return n.active, nil
}

// MachineConfig is the fake's configuration, split as the agent's reader splits it.
func (f *fake) MachineConfig(ctx context.Context, a string) (agentdocs.Machine, error) {
	return splitRead(f.rawConfig(ctx, a))
}

func (f *fake) StaticPodStatuses(_ context.Context, a string) ([]observe.StaticPodStatus, error) {
	n, err := f.node(a)
	if err != nil || f.deaf(n) {
		return nil, f.unreachable()
	}
	if !n.cp {
		return nil, nil
	}
	return []observe.StaticPodStatus{{ID: "kube-system/kube-apiserver-" + n.hostname, Ready: true}}, nil
}

func (f *fake) StaticPods(_ context.Context, a string) ([]PodReading, error) {
	n, err := f.node(a)
	if err != nil || f.deaf(n) {
		return nil, f.unreachable()
	}
	if !n.cp {
		return nil, nil
	}
	ready := !(n.apiNotReady && !n.tryUntil.IsZero())
	return []PodReading{
		{ID: "kube-system/kube-scheduler-" + n.hostname, Ready: true, Version: n.podVersion},
		{ID: "kube-system/kube-controller-manager-" + n.hostname, Ready: true, Version: n.podVersion},
		{ID: "kube-system/kube-apiserver-" + n.hostname, Ready: ready, Version: n.podVersion},
	}, nil
}

func (f *fake) StoredConfig(ctx context.Context, a string) (agentdocs.Machine, bool, error) {
	raw, found, err := f.rawStored(ctx, a)
	if err != nil || !found {
		return agentdocs.Machine{}, found, err
	}
	m, err := agentdocs.Parse(raw)
	return m, err == nil, err
}

func (f *fake) rawStored(ctx context.Context, a string) ([]byte, bool, error) {
	if err := ctx.Err(); err != nil {
		return nil, false, err
	}
	n, err := f.node(a)
	if err != nil || f.deaf(n) {
		return nil, false, f.unreachable()
	}
	defer n.was("stored")
	if !n.keptRes {
		return nil, false, nil
	}
	return n.stored, true, nil
}

func (f *fake) ActiveVersion(_ context.Context, a string) (uint64, error) {
	n, err := f.node(a)
	if err != nil || f.deaf(n) {
		return 0, f.unreachable()
	}
	defer n.was("version")
	return n.activeVersion, nil
}

func (f *fake) EtcdMemberHealthy(_ context.Context, a string) (bool, error) {
	n, err := f.node(a)
	if err != nil || f.deaf(n) {
		return false, f.unreachable()
	}
	if n.etcdDownTry {
		for _, o := range f.c.nodes {
			if !o.tryUntil.IsZero() {
				return false, nil
			}
		}
	}
	return !n.etcdDown, nil
}

func (f *fake) APIServerPort(_ context.Context, a string) (int, error) {
	n, err := f.node(a)
	if err != nil || f.deaf(n) {
		return 0, f.unreachable()
	}
	if n.portErr {
		return 0, errors.New("the configuration gives no port")
	}
	return n.apiPort(), nil
}

func (f *fake) KubeletImage(context.Context, string) (string, error) {
	f.c.t.Error("the engine read the kubelet's image")
	return "", errors.New("not here")
}

// NodeIP is answered by the machine that holds the address now.
func (f *fake) NodeIP(_ context.Context, at string) ([]netip.Addr, error) {
	f.c.mu.Lock()
	defer f.c.mu.Unlock()
	member := false
	for _, n := range f.c.nodes {
		if at != n.addr && at != n.lower {
			continue
		}
		member = true
		if n.gone {
			continue
		}
		n.nodeIPs++
		switch {
		case n.nodeIPErr, n.nodeIPs <= n.nodeIPErrs:
			return nil, f.unreachable()
		case n.nodeIPNone:
			return []netip.Addr{netip.MustParseAddr("192.0.2.1")}, nil
		}
		return []netip.Addr{netip.MustParseAddr(n.addr)}, nil
	}
	if !member {
		f.c.t.Errorf("the node IP was read at %s, which is no member's address", at)
	}
	return nil, f.unreachable()
}

func (f *fake) EtcdStatus(context.Context, string) (observe.EtcdStatus, error) {
	f.c.t.Error("the engine read etcd's status through the observer")
	return observe.EtcdStatus{}, errors.New("not here")
}

func (f *fake) Apply(_ context.Context, a string, cfg []byte, mode Mode, window time.Duration) error {
	n, err := f.node(a)
	if err != nil || f.deaf(n) {
		return f.unreachable()
	}
	f.c.mu.Lock()
	defer f.c.mu.Unlock()
	word := map[Mode]string{ModeTry: tryWord, ModeNoReboot: keepWord}[mode]
	f.c.applies = append(f.c.applies, a+" "+word)
	if f.c.cancelAt == len(f.c.applies) {
		if f.c.abandon != nil {
			f.c.abandon(ErrAbandoned)
		} else {
			f.c.cancel()
		}
	}
	if n.lockAnswers > 0 {
		n.lockAnswers--
		return ErrLocked
	}
	if n.applyErrMode == mode {
		if !n.appliedAnyway {
			return n.applyErr
		}
	}
	switch mode {
	case ModeTry:
		f.c.windows = append(f.c.windows, window)
		if n.lateTry {
			n.lateCfg, n.lateAt, n.lateWindow = cfg, f.c.clock.Now().Add(10*time.Second), window
			f.c.tried = f.c.clock.Now()
			return n.applyErr
		}
		n.active = cfg
		n.activeVersion++
		n.tryUntil = f.c.clock.Now().Add(window)
		f.c.tried = f.c.clock.Now()
		f.c.tries = append(f.c.tries, f.c.tried)
		f.c.clock.Sleep(context.Background(), f.c.slowTry) //nolint:errcheck // the test's clock
		if !n.staleStatus {
			// The kubelet restarts the static pods; their statuses change.
			n.podVersion += 2
		}
	case ModeNoReboot:
		if n.lateKeep > 0 {
			n.lateKept, n.lateKeptAt, n.lateKeep = cfg, f.c.clock.Now().Add(n.lateKeep), 0
			return ErrApply
		}
		f.c.keeps = append(f.c.keeps, f.c.clock.Now())
		n.active, n.stored = cfg, cfg
		n.activeVersion++
		n.keptRes = true
		n.tryUntil = time.Time{}
		n.kept, n.keptAt = true, f.c.clock.Now()
		if n.keptByOther {
			n.stored = n.other
		}
	default:
		f.c.t.Errorf("an apply in mode %d", mode)
		return ErrApply
	}
	if n.applyErrMode == mode {
		return n.applyErr
	}
	return nil
}

// events records the steps.
type events struct {
	mu    sync.Mutex
	steps []Step
	fail  bool
}

func (e *events) Record(_ context.Context, s Step) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.fail {
		return errors.New("the API server refused")
	}
	e.steps = append(e.steps, s)
	return nil
}

var (
	genMu    sync.Mutex
	genCache = map[string][]byte{}
)

// genConfig is a generated configuration of a line and a type, made once per
// test binary.
func genConfig(t *testing.T, line string, cp bool) []byte {
	t.Helper()
	key := line
	mt := machine.TypeWorker
	if cp {
		key += "cp"
		mt = machine.TypeControlPlane
	}
	genMu.Lock()
	defer genMu.Unlock()
	if b, ok := genCache[key]; ok {
		return b
	}
	b := node(t, line, mt, "")
	genCache[key] = b
	return b
}

// newCluster is a cluster of the line, its machines given as "cp" and
// "worker" in the order the member list names them.
func newCluster(t *testing.T, line string, kinds ...string) *cluster {
	c := &cluster{t: t, line: line, clock: &clock{now: time.Date(2026, 11, 26, 12, 0, 0, 0, time.UTC)}, nodes: map[string]*fnode{}, was: map[string][]byte{}}
	named := len(kinds)
	if !slices.Contains(kinds, "cp") {
		kinds = append(slices.Clone(kinds), "cp")
	}
	for i, k := range kinds {
		cp := k == "cp"
		addr := netip.AddrFrom4([4]byte{10, 99, 0, byte(10 + i)}).String()
		host := "worker-" + string(rune('a'+i))
		if cp {
			host = "cp-" + string(rune('a'+i))
		}
		raw := genConfig(t, line, cp)
		c.nodes[addr] = &fnode{addr: addr, hostname: host, tag: tags[line], cp: cp, active: raw, stored: raw, podVersion: 7, keptRes: true, activeVersion: 2,
			other: patched(t, raw, "machine:\n  nodeAnnotations:\n    by-another: \"1\"\n")}
		c.nodes[addr].unlisted = i >= named
		c.order = append(c.order, addr)
		c.was[addr] = raw
	}
	return c
}

func (c *cluster) engine(t *testing.T, ev Events, log *bytes.Buffer) *Engine {
	t.Helper()
	if log == nil {
		log = &bytes.Buffer{}
	}
	cfg := Config{
		Open: c.open, Events: ev, Log: slog.New(slog.NewJSONHandler(log, &slog.HandlerOptions{Level: slog.LevelDebug})),
		APIAnswers: c.apiAnswers, APIServer: c, Roles: c,
		Now: c.clock.Now, Sleep: c.clock.Sleep,
	}
	// The extended fake reads the Nodes' taints too, unless a test says
	// the agent cannot.
	if c.x != nil && !c.x.noTaints {
		cfg.Taints = c.taints
	}
	e, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	of.Store(e, c)
	t.Cleanup(func() { of.Delete(e) })
	return e
}

// byHost is the address of the machine of a hostname.
func (c *cluster) byHost(h string) *fnode {
	for _, n := range c.nodes {
		if n.hostname == h {
			return n
		}
	}
	c.t.Fatalf("no machine %s", h)
	return nil
}

// unreachable is a failed read; it says what the test plants in Talos's
// words.
func (f *fake) unreachable() error { return errors.New("rpc error: unreachable " + f.c.errText) }

// widen adds fields to the 1.13 list for a test's length: a field the
// engine refuses, to reach a check behind the list (a secret under the
// registries, the restarted pods).
func widen(t *testing.T, fs ...field) {
	t.Helper()
	saved := lines["1.13"]
	l := saved
	l.allow = append(slices.Clone(saved.allow), fs...)
	lines["1.13"] = l
	t.Cleanup(func() { lines["1.13"] = saved })
}

// unrefuse takes fields off the refused list of line 1.13 for one test.
func unrefuse(t *testing.T, fs ...field) {
	t.Helper()
	saved := lines["1.13"]
	l := saved
	l.refuse = slices.DeleteFunc(slices.Clone(saved.refuse), func(x field) bool {
		return slices.ContainsFunc(fs, func(y field) bool { return x.kind == y.kind && slices.Equal(x.path, y.path) })
	})
	lines["1.13"] = l
	t.Cleanup(func() { lines["1.13"] = saved })
}

// apiAnswers is the Kubernetes API as the agent's account sees it.
func (c *cluster) apiAnswers(context.Context) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.apiDown {
		for _, n := range c.nodes {
			if !n.tryUntil.IsZero() {
				return errors.New("Unauthorized")
			}
		}
	}
	return nil
}

func (f *fake) KernelRelease(context.Context, string) (string, error) {
	return "", errors.New("not read in this test")
}

func (f *fake) BootTime(context.Context, string) (time.Time, error) {
	return time.Time{}, errors.New("not read in this test")
}
