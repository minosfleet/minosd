package upgrade

import (
	"context"
	"errors"
	"fmt"
	"hash/fnv"
	"io"
	"log/slog"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/siderolabs/talos/pkg/machinery/resources/block"

	"github.com/minosfleet/minosd/internal/agent/observe"
)

const (
	from = "v1.13.13"
	// No patch the machinery is pinned to: its own version is held to more
	// of Talos's rules (installerconfig_test.go).
	target  = "v1.14.99"
	empty   = "376567988ad370138ad8b2698212367b8edcb69b5fd68c80be1f2ec7d603b4ba"
	digest  = "sha256:c2ea1eb57a282dc4b147a4fca59efa43dc493f463c3f25f893aae2b56cf7aa81"
	kubelet = "ghcr.io/siderolabs/kubelet:v1.34.2"
)

// fm is one machine of a fake cluster.
type fm struct {
	addr, host string
	// mode is Talos's word for how it runs; raw is its configuration in a
	// Talos upgrade, a plain one of its role when nil.
	mode string
	raw  []byte
	cp   bool
	// volumes and volumeStatuses are its volumes, STATE and EPHEMERAL
	// ready when volumesSet is false; volumesFail fails their read.
	volumes        []*block.VolumeConfig
	volumeStatuses []*block.VolumeStatus
	volumesSet     bool
	volumesFail    bool
	// fromNode: listed from a Kubernetes Node (no Talos discovery);
	// nodeIPElse: its node IP is an address none of its own.
	fromNode   bool
	nodeIPElse bool
	version    string
	boot       int
	src        Source
	kubelet    string
	apiserver  string
	installed  string // the ref installed on the other slot
	// What the machine does.
	pullFails   bool
	installExit int
	installLost bool
	rollsBack   bool // boots its previous version after the reboot
	ignoresBoot bool // answers the reboot and does not reboot
	neverBack   bool // does not answer after the reboot
	sick        bool // fails its gates
	flaps       bool // every other read of its status fails its gates
	flapped     bool
	sickReads   int // so many next reads of its status fail its gates
	mute        int // so many next reads of its Node's kubelet fail
	noVersion   int // so many next reads of its version fail, after versionsAt of them
	versionsAt  int
	configFails bool // its configuration cannot be read
	sickAfter   bool // fails its gates after its reboot
	learner     bool // its etcd member is a learner
	etcdSick    bool // its etcd member has no leader
	cordonedYet bool // its node was cordoned before the run
	// nodeUID is the UID of its Node; "" for one made of its address.
	// Changing it is a Node replaced at the same address.
	nodeUID      string
	drainTimeout bool
	drainFails   bool
	// holds are what Holds reads and what holds the drain to its bound
	// (a *DrainHeld) while any is not picked; holdsFail fails the read.
	holds []Hold
	// waiting are the pins a held drain of it names.
	waiting   []Pin
	holdsFail bool
	// holdsHidden: Holds reads none, the drain still holds (budgets that
	// change once the node is cordoned); clearAfter > 0: the holds go at
	// that read of Holds.
	holdsHidden bool
	// heldMidDrain are said by the drain while it waits, before it ends
	// as the other fields say (a budget that let go, or a drain that
	// failed).
	heldMidDrain []Hold
	clearAfter   int
	holdsRead    int
	sourceFails  bool
	// More of what a machine does.
	bootAt        time.Time // when it booted, by its clock
	bootsTo       string    // the version it boots after its reboot, when not the target
	bootIDFails   bool
	cordonFails   bool
	uncordonFails bool
	rebootFails   int          // the reboot calls refused (answered, not taken) before one is taken
	rebootLost    bool         // takes the reboot, and its answer is lost
	etcdExtra     bool         // its etcd member list holds one member more
	etcdUnstarted bool         // its etcd member has no name yet
	etcdMissing   bool         // its etcd member is not in the list
	noScheduler   bool         // no scheduler static pod
	more          []netip.Addr // its addresses besides addr
	nodeIPFails   bool
	nodeIPErrs    int    // so many reads of its node IP fail first
	vip           string // a virtual IP it holds: it answers there too
	// A Kubernetes upgrade's machine (kubefake_test.go).
	kc *kfake
	// cm and sched are its controller manager's and scheduler's images
	// when set; otherwise made of the API server's.
	cm, sched   string
	podNotReady map[string]bool
	// podSig is what the container of a static pod, by its field, says
	// once the pod runs an image of the target version (k8sTo), from the
	// second read of it on that image (the first still shows a container
	// that starts), or from the first with staleSig (a status left by an
	// earlier try), and not before sigAt after that first read; with a
	// waiting reason the pod is then not Ready. With an Image of its own,
	// it is said whatever the pod runs, and Ready stays as it is: a status
	// Talos has not refreshed.
	podSig   map[string]observe.ContainerStatus
	staleSig bool
	sigAt    time.Duration
	// sigGrows adds one restart to a shown signal per read on the target
	// after the first; sigGap, when set, is the read on the target that
	// shows no signal (a container that started again for a moment).
	sigGrows bool
	sigGap   int
	// podAt, by field, is what a static pod's container says so long after
	// it was first read on the target, and whether the pod is Ready.
	podAt map[string]func(since time.Duration) (observe.ContainerStatus, bool)
	// onTarget is, by field, when the pod was first read on the target and
	// how many reads since.
	onTarget map[string]*targetReads
	// The kubelet service ends Failed when the kubelet runs
	// kubeletFailedOn, after kubeletPreparing reads that say Preparing;
	// kubeletMsg is its last message.
	kubeletFailedOn  string
	kubeletPreparing int
	kubeletMsg       string
	// kubeletSeq, when set, are the states the service shows instead, one
	// for each moment of the clock it is read at (every read of one poll
	// sees the same state), over and over.
	kubeletSeq   []string
	kubeletReads int
	kubeletAt    time.Time
	// Its API server: the port its configuration gives (0: Talos's
	// default), whether that cannot be read, and what /readyz answers
	// (0: 200; a status code otherwise; -1: the connection is refused).
	apiPort      int
	apiPortFails bool
	readyz       int
	apiDownAfter bool // its API server refuses after the machine's reboot
	// Its Node: without the control-plane role label, or unreadable.
	nodeNoCPRole bool
	nodeCPFails  bool
}

type targetReads struct {
	since time.Time
	reads int
}

// cluster is a fake cluster: its Talos API, its nodes, its registry and a
// verifier, with a log of every write in order.
type cluster struct {
	mu       sync.Mutex
	machines []*fm
	writes   []string
	clock    time.Time
	// onPull, when set, runs in each Pull of an installer, which then
	// fails as a pull cut by a call-off does.
	onPull func()
	// onCordon, when set, runs in each Cordon, which then fails as one
	// cut by a call-off does.
	onCordon func()
	// onWrite, when set, runs after each write is logged, with the count
	// of writes so far (c.mu held).
	onWrite func(n int)
	// Registry.
	unreachable, notFound, noSig bool
	resolved                     string
	bundles                      [][]byte
	resolves                     int
	// schematics are the factory's texts by id (the real factory's two
	// below when nil); schematicErr fails every read of one; schematicReads
	// counts them.
	schematics     map[string]string
	schematicErr   error
	schematicReads int
	// Verifier.
	refuse string
	// Nodes: unschedulable nodes, by address.
	cordoned map[string]bool
	// twice lists the first member twice.
	twice bool
	// alone are the nodes that are the cluster's only Ready, schedulable
	// node, by address; aloneFails fails the question.
	alone      map[string]bool
	aloneFails bool
	// Manifests: the syncs and pre-checks asked, and the words they give
	// (syncWords by control plane, the first word of a sync otherwise).
	syncs, checks []string
	// syncCPs is how many control planes each sync was given, syncNodes
	// how many members; syncBound the time the last one was given.
	syncCPs, syncNodes []int
	syncBound          time.Duration
	checkBound         time.Duration
	syncWord           Reason
	syncWords          map[string]Reason
	// syncProxies are the kube-proxy images each sync was given.
	syncProxies [][]string
	checkWord   Reason
	// findings are what the pre-checks name; checkLeave whether the last
	// one was told to leave the manifests; previews the dry runs asked.
	findings   []Finding
	checkLeave bool
	previews   []string
	// KubeImages: the images checked, in order, with the bound each was
	// given; the word each answers (none: it passes); how many checks in a
	// row answer that the registry did not answer before one passes.
	images      []string
	imageBounds []time.Duration
	imageWords  map[string]Reason
	imageDown   int
	// readyzAsked are the API servers asked, "addr:port", in order.
	readyzAsked []string
}

func newCluster(cps, workers int) *cluster {
	c := &cluster{clock: time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC), resolved: digest, cordoned: map[string]bool{}}
	for i := range cps {
		c.machines = append(c.machines, &fm{addr: fmt.Sprintf("10.0.0.%d", 10+i), host: fmt.Sprintf("cp-%d", i+1), cp: true})
	}
	for i := range workers {
		c.machines = append(c.machines, &fm{addr: fmt.Sprintf("10.0.1.%d", 10+i), host: fmt.Sprintf("w-%02d", i+1)})
	}
	for _, m := range c.machines {
		m.version, m.boot, m.kubelet, m.mode = from, 1, kubelet, "metal"
		m.bootAt = c.clock.Add(-24 * time.Hour)
		m.src = Source{Schematic: empty, Factory: FactoryURL, Platform: "metal"}
		if m.cp {
			m.apiserver = "registry.k8s.io/kube-apiserver:v1.34.2"
		}
	}
	return c
}

func (c *cluster) m(addr string) *fm {
	for _, m := range c.machines {
		if m.addr == addr || (m.vip != "" && m.vip == addr) {
			return m
		}
	}
	return nil
}

func (c *cluster) write(f string, a ...any) {
	c.writes = append(c.writes, fmt.Sprintf(f, a...))
	if c.onWrite != nil {
		c.onWrite(len(c.writes))
	}
}

// written are the writes of a kind ("install", "reboot", "cordon", ...),
// by machine address, in order.
func (c *cluster) written(kind string) []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []string
	for _, w := range c.writes {
		if k, addr, ok := strings.Cut(w, " "); ok && k == kind {
			addr, _, _ = strings.Cut(addr, " ")
			out = append(out, addr)
		}
	}
	return out
}

func (c *cluster) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.clock
}

func (c *cluster) sleep(ctx context.Context, d time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	c.mu.Lock()
	c.clock = c.clock.Add(d)
	c.mu.Unlock()
	return nil
}

var errFake = errors.New("fake: refused")

// The Talos API.

type ft struct{ c *cluster }

func (t ft) Close() error { return nil }

func (t ft) Members(context.Context) ([]observe.Member, error) {
	t.c.mu.Lock()
	defer t.c.mu.Unlock()
	var out []observe.Member
	for _, m := range t.c.machines {
		addrs := append([]netip.Addr{netip.MustParseAddr(m.addr)}, m.more...)
		out = append(out, observe.Member{ID: m.host, Hostname: m.host, Addresses: addrs, ControlPlane: m.cp, FromNode: m.fromNode})
	}
	if t.c.twice {
		out = append(out, out[0])
	}
	return out, nil
}

func (t ft) NodeIP(_ context.Context, node string) ([]netip.Addr, error) {
	t.c.mu.Lock()
	defer t.c.mu.Unlock()
	if m := t.c.m(node); m != nil && m.nodeIPFails {
		return nil, errFake
	}
	if m := t.c.m(node); m != nil && m.nodeIPErrs > 0 {
		m.nodeIPErrs--
		return nil, errFake
	}
	if m := t.c.m(node); m != nil && m.nodeIPElse {
		return []netip.Addr{netip.MustParseAddr("192.0.2.1")}, nil
	}
	return []netip.Addr{netip.MustParseAddr(node)}, nil
}

// up says whether a machine answers now: not one that never comes back
// after its reboot.
func (t ft) up(m *fm) bool { return m != nil && !(m.neverBack && m.boot > 1) }

func (t ft) Version(_ context.Context, node string) (observe.Version, error) {
	t.c.mu.Lock()
	defer t.c.mu.Unlock()
	m := t.c.m(node)
	if !t.up(m) {
		return observe.Version{}, errFake
	}
	if m.versionsAt > 0 {
		m.versionsAt--
	} else if m.noVersion > 0 {
		m.noVersion--
		return observe.Version{}, errFake
	}
	return observe.Version{Tag: m.version, Mode: m.mode}, nil
}

func (t ft) sick(m *fm) bool {
	if m.sickReads > 0 {
		m.sickReads--
		return true
	}
	if m.flaps {
		m.flapped = !m.flapped
		return m.flapped
	}
	return m.sick || (m.sickAfter && m.boot > 1)
}

func (t ft) MachineStatus(_ context.Context, node string) (observe.MachineStatus, error) {
	t.c.mu.Lock()
	defer t.c.mu.Unlock()
	m := t.c.m(node)
	if !t.up(m) {
		return observe.MachineStatus{}, errFake
	}
	if t.sick(m) {
		return observe.MachineStatus{Stage: "running", Unmet: []observe.UnmetCondition{{Name: "nodeReady"}}}, nil
	}
	return observe.MachineStatus{Stage: "running", Ready: true}, nil
}

func (t ft) Services(_ context.Context, node string) ([]observe.Service, error) {
	t.c.mu.Lock()
	defer t.c.mu.Unlock()
	kubelet := observe.Service{ID: "kubelet", State: "Running", Healthy: true}
	if m := t.c.m(node); m != nil && m.kubeletFailedOn != "" && m.kubelet == m.kubeletFailedOn {
		kubelet = observe.Service{ID: "kubelet", State: "Failed", LastMessage: m.kubeletMsg}
		if len(m.kubeletSeq) > 0 {
			if !t.c.clock.Equal(m.kubeletAt) {
				m.kubeletAt = t.c.clock
				m.kubeletReads++
			}
			kubelet.State = m.kubeletSeq[(m.kubeletReads-1)%len(m.kubeletSeq)]
		} else if m.kubeletPreparing > 0 {
			m.kubeletPreparing--
			kubelet = observe.Service{ID: "kubelet", State: "Preparing", LastMessage: m.kubeletMsg}
		}
	}
	return []observe.Service{kubelet, {ID: "etcd", State: "Running", Healthy: true}}, nil
}

func (t ft) EtcdMembers(context.Context, string) ([]observe.EtcdMember, error) {
	t.c.mu.Lock()
	defer t.c.mu.Unlock()
	var out []observe.EtcdMember
	for _, m := range t.c.machines {
		if m.cp && !m.etcdMissing {
			host := m.host
			if m.etcdUnstarted {
				host = ""
			}
			out = append(out, observe.EtcdMember{ID: uint64(len(out) + 1), Hostname: host, Learner: m.learner})
			if m.etcdExtra {
				out = append(out, observe.EtcdMember{ID: 99, Hostname: "extra"})
			}
		}
	}
	return out, nil
}

func (t ft) EtcdMemberHealthy(_ context.Context, node string) (bool, error) {
	t.c.mu.Lock()
	defer t.c.mu.Unlock()
	m := t.c.m(node)
	if !t.up(m) {
		return false, errFake
	}
	return !m.etcdSick, nil
}

func (t ft) StaticPodStatuses(_ context.Context, node string) ([]observe.StaticPodStatus, error) {
	t.c.mu.Lock()
	defer t.c.mu.Unlock()
	m := t.c.m(node)
	if !m.cp {
		return nil, nil
	}
	cm := strings.Replace(m.apiserver, "kube-apiserver", "kube-controller-manager", 1)
	sch := strings.Replace(m.apiserver, "kube-apiserver", "kube-scheduler", 1)
	if m.cm != "" {
		cm, sch = m.cm, m.sched
	}
	pod := func(field, name, image string) observe.StaticPodStatus {
		c, ready := observe.ContainerStatus{Image: image}, !m.podNotReady[field]
		shown, reads := false, 0
		if imageVersion(image) == k8sTo {
			if m.onTarget == nil {
				m.onTarget = map[string]*targetReads{}
			}
			at := m.onTarget[field]
			if at == nil {
				at = &targetReads{since: t.c.clock}
				m.onTarget[field] = at
			}
			at.reads++
			shown = (m.staleSig || at.reads >= 2) && !t.c.clock.Before(at.since.Add(m.sigAt)) && at.reads != m.sigGap
			reads = at.reads
		} else if m.onTarget != nil {
			delete(m.onTarget, field)
		}
		if sig, ok := m.podSig[field]; ok && sig.Image == "" && sig.Waiting != "" && imageVersion(image) == k8sTo {
			// A container that cannot start is never Ready, before its
			// status says why too.
			ready = false
		}
		if sig, ok := m.podSig[field]; ok && (sig.Image != "" || shown) {
			if sig.Image == "" {
				sig.Image = image
				ready = ready && sig.Waiting == ""
				if m.sigGrows {
					sig.Restarts += reads - 1
				}
			}
			c = sig
		}
		if at := m.podAt[field]; at != nil && imageVersion(image) == k8sTo {
			c, ready = at(t.c.clock.Sub(m.onTarget[field].since))
			c.Image = image
		}
		return observe.StaticPodStatus{ID: "kube-system/" + name + "-" + m.host, Ready: ready, Images: []string{image},
			Containers: []observe.ContainerStatus{c}}
	}
	pods := []observe.StaticPodStatus{pod("apiServer", "kube-apiserver", m.apiserver), pod("controllerManager", "kube-controller-manager", cm)}
	if !m.noScheduler {
		pods = append(pods, pod("scheduler", "kube-scheduler", sch))
	}
	return pods, nil
}

func (t ft) APIServerPort(_ context.Context, node string) (int, error) {
	t.c.mu.Lock()
	defer t.c.mu.Unlock()
	m := t.c.m(node)
	if m == nil || !t.up(m) || m.apiPortFails {
		return 0, errFake
	}
	if m.apiPort == 0 {
		return 6443, nil
	}
	return m.apiPort, nil
}

// fa is the fake cluster's API servers: each answers /readyz at its
// machine's address and port as the machine says, and is down when the
// machine does not answer.
type fa struct{ c *cluster }

// classErr is an answer that is not 200, with its class.
type classErr string

func (e classErr) Error() string { return "fake: " + string(e) }
func (e classErr) Class() string { return string(e) }

func (a fa) Ready(_ context.Context, addr string, port int) error {
	a.c.mu.Lock()
	defer a.c.mu.Unlock()
	a.c.readyzAsked = append(a.c.readyzAsked, fmt.Sprintf("%s:%d", addr, port))
	m := a.c.m(addr)
	want := 6443
	if m != nil && m.apiPort != 0 {
		want = m.apiPort
	}
	switch {
	case m == nil || !m.cp || port != want || !(ft{a.c}).up(m) || m.readyz < 0 || m.apiDownAfter && m.boot > 1:
		return classErr("refused")
	case m.readyz > 0 && m.readyz != 200:
		return classErr(fmt.Sprintf("status %d", m.readyz))
	}
	return nil
}

func (t ft) KubeletImage(_ context.Context, node string) (string, error) {
	t.c.mu.Lock()
	defer t.c.mu.Unlock()
	if m := t.c.m(node); m.kubelet != "" {
		return m.kubelet, nil
	}
	return "", errFake
}

func (t ft) Source(_ context.Context, node, _ string) (Source, error) {
	t.c.mu.Lock()
	defer t.c.mu.Unlock()
	m := t.c.m(node)
	if m.sourceFails {
		return Source{}, errFake
	}
	return m.src, nil
}

func (t ft) Volumes(_ context.Context, node string) ([]*block.VolumeConfig, []*block.VolumeStatus, error) {
	t.c.mu.Lock()
	defer t.c.mu.Unlock()
	m := t.c.m(node)
	if m.volumesFail {
		return nil, nil, errFake
	}
	if !m.volumesSet {
		return nil, []*block.VolumeStatus{volumeStatus("STATE", block.VolumePhaseReady), volumeStatus("EPHEMERAL", block.VolumePhaseReady)}, nil
	}
	return m.volumes, m.volumeStatuses, nil
}

// volumeStatus is a volume's status of the phase.
func volumeStatus(id string, phase block.VolumePhase) *block.VolumeStatus {
	s := block.NewVolumeStatus(block.NamespaceName, id)
	s.TypedSpec().Phase = phase
	return s
}

// volumeConfig is a volume's configuration, encrypted with keys of the
// types.
func volumeConfig(id string, keys ...block.EncryptionKeyType) *block.VolumeConfig {
	c := block.NewVolumeConfig(block.NamespaceName, id)
	for i, k := range keys {
		c.TypedSpec().Encryption.Keys = append(c.TypedSpec().Encryption.Keys, block.EncryptionKey{Slot: i, Type: k})
	}
	return c
}

func (t ft) BootID(ctx context.Context, node string) (string, error) {
	if ctx.Err() != nil {
		return "", ctx.Err() // as the client: a call on an ended context is not made
	}
	t.c.mu.Lock()
	defer t.c.mu.Unlock()
	m := t.c.m(node)
	if !t.up(m) || m.bootIDFails {
		return "", errFake
	}
	return fmt.Sprintf("boot-%s-%d", m.addr, m.boot), nil
}

func (t ft) BootTime(_ context.Context, node string) (time.Time, error) {
	t.c.mu.Lock()
	defer t.c.mu.Unlock()
	m := t.c.m(node)
	if !t.up(m) {
		return time.Time{}, errFake
	}
	return m.bootAt, nil
}

func (t ft) Pull(_ context.Context, node, ref string, cri bool) error {
	t.c.mu.Lock()
	defer t.c.mu.Unlock()
	if cri {
		t.c.write("pullcri %s %s", node, ref)
	} else {
		t.c.write("pull %s %s", node, ref)
	}
	if t.c.m(node).pullFails {
		return errFake
	}
	if !cri && t.c.onPull != nil {
		t.c.onPull()
		return context.Canceled
	}
	return nil
}

func (t ft) Install(_ context.Context, node, ref string) error {
	t.c.mu.Lock()
	defer t.c.mu.Unlock()
	t.c.write("install %s %s", node, ref)
	m := t.c.m(node)
	switch {
	case m.installLost:
		return ErrInstallLost
	case m.installExit != 0:
		return ErrInstall
	}
	m.installed = ref
	return nil
}

func (t ft) Reboot(_ context.Context, node string) error {
	t.c.mu.Lock()
	defer t.c.mu.Unlock()
	t.c.write("reboot %s", node)
	m := t.c.m(node)
	if m.rebootFails > 0 {
		m.rebootFails--
		return ErrRebootRefused
	}
	if m.ignoresBoot {
		return nil
	}
	m.boot++
	m.bootAt = t.c.clock.Add(time.Second)
	switch {
	case m.installed == "" || m.rollsBack:
	case m.bootsTo != "":
		m.version = m.bootsTo
	default:
		m.version = target
	}
	if m.rebootLost {
		return ErrRebootLost
	}
	return nil
}

// The nodes.

type fn struct{ c *cluster }

// uid is the UID of the machine's Node.
func (f *fm) uid() string {
	if f.nodeUID != "" {
		return f.nodeUID
	}
	h := fnv.New64a()
	_, _ = h.Write([]byte(f.addr))
	return fmt.Sprintf("0000aaaa-0000-4000-8000-%012x", h.Sum64()&0xffffffffffff)
}

func (n fn) Cordon(_ context.Context, m Machine) (bool, string, error) {
	n.c.mu.Lock()
	defer n.c.mu.Unlock()
	n.c.write("cordon %s", m.Address)
	if n.c.m(m.Address).cordonFails {
		return false, "", errFake
	}
	if n.c.onCordon != nil {
		n.c.onCordon()
		return false, "", context.Canceled
	}
	already := n.c.cordoned[m.Address] || n.c.m(m.Address).cordonedYet
	n.c.cordoned[m.Address] = true
	return already, n.c.m(m.Address).uid(), nil
}

func (n fn) Drain(_ context.Context, m Machine, _ time.Duration, w DrainWait) error {
	held := w.Held
	n.c.mu.Lock()
	mid := slices.Clone(n.c.m(m.Address).heldMidDrain)
	n.c.mu.Unlock()
	if len(mid) > 0 && held != nil {
		held(mid)
	}
	var picks []PodPick
	if w.Picks != nil {
		picks = w.Picks()
	}
	err, said := n.drain(m, picks, w.Deleted)
	if len(said) > 0 && held != nil {
		// Said while the drain waits, outside the cluster's lock, as the
		// real drain calls it from its own goroutine between rounds.
		held(said)
	}
	return err
}

func (n fn) drain(m Machine, picks []PodPick, deleted func(PodPick)) (error, []Hold) {
	n.c.mu.Lock()
	defer n.c.mu.Unlock()
	n.c.write("drain %s", m.Address)
	fm := n.c.m(m.Address)
	var left []Hold
	for _, h := range fm.holds {
		if slices.ContainsFunc(picks, func(p PodPick) bool { return p.UID == h.UID }) {
			n.c.write("delete %s/%s", h.Namespace, h.Name)
			if deleted != nil {
				deleted(PodPick{Namespace: h.Namespace, Name: h.Name, UID: h.UID})
			}
			continue
		}
		left = append(left, h)
	}
	fm.holds = left
	switch {
	case len(left) > 0:
		return &DrainHeld{Holds: slices.Clone(left), Waiting: slices.Clone(fm.waiting)}, slices.Clone(left)
	case fm.drainTimeout:
		return ErrDrainTimeout, nil
	case fm.drainFails:
		return errFake, nil
	}
	return nil, nil
}

func (n fn) Holds(_ context.Context, m Machine) ([]Hold, error) {
	n.c.mu.Lock()
	defer n.c.mu.Unlock()
	n.c.write("holds %s", m.Address)
	fm := n.c.m(m.Address)
	fm.holdsRead++
	switch {
	case fm.holdsFail:
		return nil, errFake
	case fm.clearAfter > 0 && fm.holdsRead >= fm.clearAfter:
		fm.holds = nil
	case fm.holdsHidden:
		return nil, nil
	}
	return slices.Clone(fm.holds), nil
}

func (n fn) Uncordon(_ context.Context, m Machine, uid string) error {
	n.c.mu.Lock()
	defer n.c.mu.Unlock()
	if uid != n.c.m(m.Address).uid() {
		// Read, not written: another Node at the address.
		return ErrNodeReplaced
	}
	n.c.write("uncordon %s", m.Address)
	if n.c.m(m.Address).uncordonFails {
		return errFake
	}
	n.c.cordoned[m.Address] = false
	return nil
}

func (n fn) Alone(_ context.Context, m Machine) (bool, error) {
	n.c.mu.Lock()
	defer n.c.mu.Unlock()
	if n.c.aloneFails {
		return false, errFake
	}
	return n.c.alone[m.Address], nil
}

func (n fn) Kubelet(_ context.Context, m Machine) (KubeletState, error) {
	n.c.mu.Lock()
	defer n.c.mu.Unlock()
	fm := n.c.m(m.Address)
	if fm.mute > 0 {
		fm.mute--
		return KubeletState{}, errFake
	}
	k := KubeletState{Version: imageVersion(fm.kubelet), Ready: !fm.sick, Heartbeat: n.c.clock.Add(-time.Minute)}
	if fm.kc != nil {
		k.Heartbeat = fm.kc.heartbeat
		if fm.kc.staleNode {
			k.Version = fm.kc.nodeVersion
		}
		if fm.kc.notReadyOn != "" && imageVersion(fm.kubelet) == fm.kc.notReadyOn {
			k.Ready = false
		}
	}
	return k, nil
}

func (n fn) ControlPlane(_ context.Context, m Machine) (bool, error) {
	n.c.mu.Lock()
	defer n.c.mu.Unlock()
	fm := n.c.m(m.Address)
	// The Node is found by its InternalIP, which a virtual IP is not.
	if fm == nil || fm.addr != m.Address || fm.nodeCPFails {
		return false, errFake
	}
	return fm.cp && !fm.nodeNoCPRole, nil
}

func (n fn) Ready(_ context.Context, m Machine) (bool, error) {
	n.c.mu.Lock()
	defer n.c.mu.Unlock()
	fm := n.c.m(m.Address)
	return !(fm.sick || (fm.sickAfter && fm.boot > 1)), nil
}

// The registry and the verifier.

type fr struct{ c *cluster }

// factoryTexts are texts the real factory serves (GET /schematics/<id>,
// read 2026-12-04 from factory.talos.dev, Image Factory v1.8.0).
var factoryTexts = map[string]string{
	empty: "customization: {}\n",
	other: "customization:\n    systemExtensions:\n        officialExtensions:\n            - siderolabs/qemu-guest-agent\n",
}

func (r fr) Schematic(_ context.Context, id string) ([]byte, error) {
	r.c.mu.Lock()
	defer r.c.mu.Unlock()
	r.c.schematicReads++
	if r.c.schematicErr != nil {
		return nil, r.c.schematicErr
	}
	texts := r.c.schematics
	if texts == nil {
		texts = factoryTexts
	}
	t, ok := texts[id]
	if !ok {
		return nil, ErrNotFound
	}
	return []byte(t), nil
}

func (r fr) Resolve(_ context.Context, repo, tag string) (string, error) {
	r.c.mu.Lock()
	defer r.c.mu.Unlock()
	r.c.resolves++
	switch {
	case r.c.unreachable:
		return "", ErrRegistryUnreachable
	case r.c.notFound || tag != target:
		return "", ErrNotFound
	}
	return r.c.resolved, nil
}

func (r fr) Bundles(_ context.Context, repo, d string, n int) ([][]byte, error) {
	r.c.mu.Lock()
	defer r.c.mu.Unlock()
	switch {
	case r.c.noSig:
		return nil, ErrNoSignature
	case r.c.bundles != nil:
		return r.c.bundles[:min(n, len(r.c.bundles))], nil
	}
	return [][]byte{[]byte("signed " + d)}, nil
}

type fv struct{ c *cluster }

func (v fv) Check(b []byte, d, image string) string {
	v.c.mu.Lock()
	defer v.c.mu.Unlock()
	if v.c.refuse != "" {
		return v.c.refuse
	}
	if !strings.HasSuffix(image, "-installer/"+empty) {
		return "otherInstaller"
	}
	if string(b) != "signed "+d {
		return "otherDigest"
	}
	return ""
}

// engine is an engine on the fake cluster, its own machine own.
func engine(t *testing.T, c *cluster, own string, edit ...func(*Config)) *Engine {
	t.Helper()
	cfg := Config{
		Open:        func(context.Context) (Talos, error) { return ft{c}, nil },
		Nodes:       fn{c},
		Registry:    fr{c},
		Verifier:    fv{c},
		APIAnswers:  func(context.Context) error { return nil },
		APIServer:   fa{c},
		Own:         own,
		OpenConfigs: func(context.Context) (Configs, error) { return tc{fc{c}}, nil },
		Log:         slog.New(slog.NewTextHandler(io.Discard, nil)),
		Now:         c.now,
		Sleep:       c.sleep,
	}
	for _, f := range edit {
		f(&cfg)
	}
	e, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return e
}

// tc is what a Talos upgrade reads of the machines' configurations.
type tc struct{ fc }

func (t tc) Active(_ context.Context, node string) ([]byte, error) {
	t.c.mu.Lock()
	defer t.c.mu.Unlock()
	m := t.c.m(node)
	switch {
	case m.configFails:
		return nil, errFake
	case m.raw != nil:
		return m.raw, nil
	case m.cp:
		return []byte(plainConfig("controlplane", "key: a2V5")), nil
	}
	return []byte(plainConfig("worker", `key: ""`)), nil
}

// plainConfig is a configuration Talos takes, of a role; caKey is the line
// of its CA's key.
func plainConfig(role, caKey string) string {
	return "version: v1alpha1\nmachine:\n  type: " + role + "\n  token: abcdef.0123456789abcdef\n  ca:\n    crt: Y3J0\n    " + caKey +
		"\n  install:\n    disk: /dev/sda\n    image: ghcr.io/siderolabs/installer:v1.13.13\ncluster:\n  controlPlane:\n    endpoint: https://10.0.0.10:6443\n"
}

// reports keeps every report of a run.
type reports struct {
	mu  sync.Mutex
	all []Report
}

func (r *reports) add(rep Report) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.all = append(r.all, rep)
}

func (r *reports) phases() []Phase {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []Phase
	for _, rep := range r.all {
		if len(out) == 0 || out[len(out)-1] != rep.Phase {
			out = append(out, rep.Phase)
		}
	}
	return out
}

// states is each machine's state and reason, by address.
func states(rep Report) map[string]string {
	out := map[string]string{}
	for _, m := range rep.Machines {
		out[m.Machine] = string(m.State) + "/" + string(m.Reason)
	}
	return out
}

func req() Request {
	return Request{ToVersion: target, Drain: true, DrainTimeout: 10 * time.Minute}
}

func eq(t *testing.T, what string, got, want []string) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Errorf("%s: %v, want %v", what, got, want)
	}
}
