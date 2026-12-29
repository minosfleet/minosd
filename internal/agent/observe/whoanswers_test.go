package observe

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/siderolabs/talos/pkg/machinery/config/machine"

	"github.com/minosfleet/minosd/internal/agentdocs"
)

// wireMachine is one machine of a wireNet: what it answers wherever it
// is asked.
type wireMachine struct {
	name    string
	nodeIP  netip.Addr
	version string
	etcdID  uint64
	config  []byte
}

// wireNet is a network: which machine answers at each address, as Talos's
// proxy finds it. An address nobody holds hangs until the call's context
// ends, as a machine that is switched off does behind a router.
type wireNet struct {
	members []Member
	at      map[string]*wireMachine
	// refusedAfter, when set, is how long after the first call to an
	// address nobody holds every call to it fails, as Talos's proxy has it:
	// it gives a connection 20 s, then fails the calls while it backs off.
	refusedAfter time.Duration
	mu           sync.Mutex
	first        map[string]time.Time
}

// goneAfter is how soon an address nobody holds fails in a test that is not
// about time: the others keep the whole deadline of a machine to answer in.
const goneAfter = 20 * time.Millisecond

func (n *wireNet) who(ctx context.Context, node string) (*wireMachine, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if m := n.at[node]; m != nil {
		return m, nil
	}
	refused := make(<-chan time.Time)
	if n.refusedAfter > 0 {
		n.mu.Lock()
		if n.first == nil {
			n.first = map[string]time.Time{}
		}
		if n.first[node].IsZero() {
			n.first[node] = time.Now()
		}
		refused = time.After(n.refusedAfter - time.Since(n.first[node]))
		n.mu.Unlock()
	}
	select {
	case <-refused:
		return nil, errDown
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (n *wireNet) Close() error                              { return nil }
func (n *wireNet) Members(context.Context) ([]Member, error) { return n.members, nil }
func (n *wireNet) Version(ctx context.Context, node string) (Version, error) {
	m, err := n.who(ctx, node)
	if err != nil {
		return Version{}, err
	}
	return Version{Tag: m.version, OS: "linux", Arch: "amd64"}, nil
}
func (n *wireNet) MachineStatus(ctx context.Context, node string) (MachineStatus, error) {
	if _, err := n.who(ctx, node); err != nil {
		return MachineStatus{}, err
	}
	return MachineStatus{Stage: "running", Ready: true}, nil
}
func (n *wireNet) Services(ctx context.Context, node string) ([]Service, error) {
	if _, err := n.who(ctx, node); err != nil {
		return nil, err
	}
	return []Service{{ID: "etcd", State: "Running", Healthy: true}, {ID: "kubelet", State: "Running", Healthy: true}}, nil
}
func (n *wireNet) EtcdMembers(ctx context.Context, node string) ([]EtcdMember, error) {
	if _, err := n.who(ctx, node); err != nil {
		return nil, err
	}
	return []EtcdMember{{ID: 0xa1, Hostname: "cp1"}, {ID: 0xa2, Hostname: "cp2"}, {ID: 0xa3, Hostname: "cp3"}}, nil
}
func (n *wireNet) rawConfig(ctx context.Context, node string) ([]byte, error) {
	m, err := n.who(ctx, node)
	if err != nil {
		return nil, err
	}
	return m.config, nil
}

// MachineConfig is the fake's configuration, split as the agent's reader splits it.
func (n *wireNet) MachineConfig(ctx context.Context, node string) (agentdocs.Machine, error) {
	return splitRead(n.rawConfig(ctx, node))
}

func (n *wireNet) StaticPodStatuses(ctx context.Context, node string) ([]StaticPodStatus, error) {
	m, err := n.who(ctx, node)
	if err != nil {
		return nil, err
	}
	return []StaticPodStatus{{ID: "kube-system/kube-apiserver-" + m.name, Ready: true, Images: []string{"registry.k8s.io/kube-apiserver:v1.35.0"}}}, nil
}
func (n *wireNet) KubeletImage(ctx context.Context, node string) (string, error) {
	if _, err := n.who(ctx, node); err != nil {
		return "", err
	}
	return "ghcr.io/siderolabs/kubelet:v1.35.0", nil
}
func (n *wireNet) EtcdStatus(ctx context.Context, node string) (EtcdStatus, error) {
	m, err := n.who(ctx, node)
	if err != nil {
		return EtcdStatus{}, err
	}
	return EtcdStatus{Version: "3.6.5", MemberID: m.etcdID, HasLeader: true}, nil
}
func (n *wireNet) NodeIP(ctx context.Context, node string) ([]netip.Addr, error) {
	m, err := n.who(ctx, node)
	if err != nil {
		return nil, err
	}
	return []netip.Addr{m.nodeIP}, nil
}
func (n *wireNet) KernelRelease(ctx context.Context, node string) (string, error) {
	_, err := n.who(ctx, node)
	return "6.12.0-talos", err
}
func (n *wireNet) BootTime(ctx context.Context, node string) (time.Time, error) {
	_, err := n.who(ctx, node)
	return time.Unix(1_790_000_000, 0), err
}

// Three control planes behind Talos's own virtual IP. The holder of the
// address is switched off: another control plane takes the address, and
// Talos discovery still lists the gone machine with it for half an hour
// (its affiliate's TTL), the virtual IP first (Talos sorts by value). What
// answers at the virtual IP is then another machine: the gone one must not
// be shown with its answers, nor lose its name.
func TestADeadHolderOfTheVirtualIPIsNotShownAlive(t *testing.T) {
	vip := netip.MustParseAddr("10.0.0.2")
	ip := func(i int) netip.Addr { return netip.MustParseAddr(fmt.Sprintf("10.0.0.1%d", i)) }
	cfg := generatedConfig(t, machine.TypeControlPlane)
	cp := func(i int) *wireMachine {
		return &wireMachine{name: fmt.Sprintf("cp%d", i), nodeIP: ip(i), version: "v1.14.6", etcdID: 0xa0 + uint64(i), config: cfg}
	}
	member := func(i int, addrs ...netip.Addr) Member {
		return Member{ID: fmt.Sprintf("cp%d", i), Hostname: fmt.Sprintf("cp%d", i), MachineType: MachineTypeControlPlane, ControlPlane: true, Addresses: addrs}
	}
	cp1, cp2, cp3 := cp(1), cp(2), cp(3)
	before := func() *wireNet {
		return &wireNet{
			members: []Member{member(1, vip, ip(1)), member(2, ip(2)), member(3, ip(3))},
			at:      map[string]*wireMachine{vip.String(): cp1, ip(1).String(): cp1, ip(2).String(): cp2, ip(3).String(): cp3},
		}
	}
	after := func() *wireNet {
		return &wireNet{
			refusedAfter: goneAfter,
			members:      []Member{member(1, vip, ip(1)), member(2, vip, ip(2)), member(3, ip(3))},
			at:           map[string]*wireMachine{vip.String(): cp2, ip(2).String(): cp2, ip(3).String(): cp3},
		}
	}
	check := func(t *testing.T, s Snapshot) {
		t.Helper()
		status := map[string]bool{}
		atVIP := 0
		for _, o := range s.Objects {
			if o.Machine == vip.String() {
				atVIP++
			}
			if o.Kind == KindMachineStatus {
				status[o.Machine] = true
			}
		}
		if atVIP > 0 {
			t.Errorf("%d objects of a machine named by the virtual IP %s: another machine's answers", atVIP, vip)
		}
		if len(status) != 2 {
			t.Errorf("%d machines say that they run and are ready (%v); two do", len(status), status)
		}
		if n := kinds(s, ip(1).String())["talos/"]; n == 0 {
			t.Errorf("the gone control plane is not in the snapshot at %s any more", ip(1))
		}
		said := false
		for _, p := range s.Problems {
			said = said || p.Machine == ip(1).String()
		}
		if !said {
			t.Errorf("no problem says that %s does not answer: %+v", ip(1), s.Problems)
		}
	}
	net := before()
	c := &Collector{Open: func(context.Context) (TalosReader, error) { return net, nil }, Keys: StaticKey{testKey(t)}}
	first, err := c.Collect(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, o := range first.Objects {
		if o.Machine == vip.String() {
			t.Fatalf("with every machine up: %s at the virtual IP", o.Kind)
		}
	}
	net = after()
	second, err := c.Collect(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	t.Run("the agent knew its node IP", func(t *testing.T) { check(t, second) })

	// An agent that starts after the machine went (it ran on it) knows no
	// node IP: the machine is to be shown at an address nobody else
	// answers for.
	c2 := &Collector{Open: func(context.Context) (TalosReader, error) { return net, nil }, Keys: StaticKey{testKey(t)}}
	fresh, err := c2.Collect(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	t.Run("a new agent", func(t *testing.T) { check(t, fresh) })
}

// The gone control plane's every address is answered by others. It is still
// a member, with the problems of a machine that answers nothing, and
// nothing that the others say there is shown as its own.
func TestAMemberWhoseEveryAddressIsAnotherMachinesIsNotRead(t *testing.T) {
	cfg := generatedConfig(t, machine.TypeControlPlane)
	a, b, own2, own3 := addrs("10.0.0.2")[0], addrs("10.0.0.3")[0], addrs("10.0.0.12")[0], addrs("10.0.0.13")[0]
	cp2 := &wireMachine{name: "cp2", nodeIP: own2, version: "v1.14.6", etcdID: 0xa2, config: cfg}
	cp3 := &wireMachine{name: "cp3", nodeIP: own3, version: "v1.14.6", etcdID: 0xa3, config: cfg}
	cp := func(id string, as ...netip.Addr) Member {
		return Member{ID: id, Hostname: id, MachineType: MachineTypeControlPlane, ControlPlane: true, Addresses: as}
	}
	see := func(at map[string]*wireMachine) (map[string]int, []Problem) {
		at[own2.String()], at[own3.String()] = cp2, cp3
		net := &wireNet{refusedAfter: goneAfter, members: []Member{cp("cp1", a, b), cp("cp2", own2), cp("cp3", own3)}, at: at}
		c := &Collector{Open: func(context.Context) (TalosReader, error) { return net, nil }, Keys: StaticKey{testKey(t)}}
		s, err := c.Collect(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		return kinds(s, a.String()), s.Problems
	}
	silent, said := see(map[string]*wireMachine{})
	got, problems := see(map[string]*wireMachine{a.String(): cp2, b.String(): cp3})
	if got[KindMember] != 1 || !reflect.DeepEqual(got, silent) {
		t.Errorf("objects of the gone machine: %v, want those of one that is silent: %v", got, silent)
	}
	if len(said) == 0 || !reflect.DeepEqual(problems, said) {
		t.Errorf("problems %+v, want those of a machine that is silent: %+v", problems, said)
	}
}

// The address a member is asked its node IP at: the next one only when
// another machine answers, and the asking ends with its own machine's word
// or its silence. What names no machine (no answer, an address with a zone,
// one the member has past those that may name it) is the member's own word.
func TestAskNodeIP(t *testing.T) {
	const vip, first, second = "10.0.0.2", "10.0.0.11", "10.9.0.11"
	own := addrs(vip, first, second)
	past := netip.MustParseAddr("10.9.9.9")
	down := errors.New("down")
	for _, tc := range []struct {
		name    string
		answers map[string][]string // an address without one does not answer
		at, ip  string
		err     error
	}{
		{"its own machine at the first", map[string][]string{vip: {second}}, vip, second, nil},
		{"another at the first", map[string][]string{vip: {"10.0.0.12"}, first: {first}}, first, first, nil},
		{"another at the first, silence at the next", map[string][]string{vip: {"10.0.0.12"}, second: {second}}, first, "", down},
		{"others at two", map[string][]string{vip: {"10.0.0.12"}, first: {"10.0.0.13"}, second: {second}}, second, second, nil},
		{"others at every one", map[string][]string{vip: {"10.0.0.12"}, first: {"10.0.0.12"}, second: {"10.0.0.13"}}, vip, "", ErrAnotherMachine},
		{"silence at the first", map[string][]string{first: {first}}, vip, "", down},
		{"no node IP", map[string][]string{vip: {}, first: {first}}, vip, "", nil},
		{"a node IP with a zone", map[string][]string{vip: {"fe80::1%eth0"}, first: {first}}, vip, "", nil},
		{"a node IP past those that name it", map[string][]string{vip: {past.String()}, first: {first}}, vip, "", nil},
		{"two node IPs, the second its own", map[string][]string{vip: {"fd00::7", first}}, vip, first, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			at, ip, err := AskNodeIP(context.Background(), func(_ context.Context, node string) ([]netip.Addr, error) {
				ips, ok := tc.answers[node]
				if !ok {
					return nil, down
				}
				return addrs(ips...), nil
			}, own, append(own[:len(own):len(own)], past))
			if at.String() != tc.at || (tc.ip == "") == ip.IsValid() || (tc.ip != "" && ip.String() != tc.ip) || !errors.Is(err, tc.err) {
				t.Errorf("asked last at %s: %v, %v; want %s, %q, %v", at, ip, err, tc.at, tc.ip, tc.err)
			}
		})
	}
}
