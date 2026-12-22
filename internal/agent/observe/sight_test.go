package observe

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/siderolabs/talos/pkg/machinery/config/machine"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	k8sfake "k8s.io/client-go/kubernetes/fake"
)

type fakeSight struct {
	members  []Member
	merr     error
	cps      []netip.Addr
	cerr     error
	etcd     map[string][]EtcdMember // by the node asked
	etcdAsks []string
	types    map[string]string // the machine's own type, by address
	typeAsks []string
	// nodeIPs are the node IPs the machine answering at an address picks;
	// by default the address itself.
	nodeIPs map[string][]netip.Addr
	// nodeIPFails are the addresses whose node IP read fails.
	nodeIPFails map[string]bool
	mu          sync.Mutex
}

func (f *fakeSight) machineType(_ context.Context, node string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.typeAsks = append(f.typeAsks, node)
	if t, ok := f.types[node]; ok {
		return t, nil
	}
	return "", errors.New("no answer")
}

func (f *fakeSight) NodeIP(_ context.Context, node string) ([]netip.Addr, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.nodeIPFails[node] {
		return nil, errors.New("no answer")
	}
	if ips, ok := f.nodeIPs[node]; ok {
		return ips, nil
	}
	return []netip.Addr{netip.MustParseAddr(node)}, nil
}

func (f *fakeSight) discoveryMembers(context.Context) ([]Member, error) { return f.members, f.merr }
func (f *fakeSight) APIServerAddresses(context.Context) ([]netip.Addr, error) {
	return f.cps, f.cerr
}
func (f *fakeSight) EtcdMembers(_ context.Context, node string) ([]EtcdMember, error) {
	f.etcdAsks = append(f.etcdAsks, node)
	if l, ok := f.etcd[node]; ok {
		return l, nil
	}
	return nil, errors.New("no answer")
}

type fakeNodes struct {
	list []KubeNode
	err  error
	asks int
}

func (f *fakeNodes) ListNodes(context.Context) ([]KubeNode, error) {
	f.asks++
	return f.list, f.err
}

// The stand minosd-nd14 as it was read on 2026-12-17: Talos 1.14.7, three
// control planes and two workers, discovery off: no Member at all, the
// API servers' resource names the three control planes.
func nd14() (*fakeSight, *fakeNodes) {
	src := &fakeSight{
		cps: addrs("10.122.0.4", "10.122.0.2", "10.122.0.3"),
		etcd: map[string][]EtcdMember{"10.122.0.2": {
			{ID: 1, Hostname: "minosd-nd14-controlplane-1"},
			{ID: 2, Hostname: "minosd-nd14-controlplane-2"},
			{ID: 3, Hostname: "minosd-nd14-controlplane-3"},
		}},
	}
	src.types = map[string]string{"10.122.0.2": "controlplane", "10.122.0.3": "controlplane", "10.122.0.4": "controlplane", "10.122.0.5": "worker", "10.122.0.6": "worker"}
	nodes := &fakeNodes{list: []KubeNode{
		{Name: "minosd-nd14-worker-2", InternalIPs: addrs("10.122.0.6")},
		{Name: "minosd-nd14-controlplane-1", InternalIPs: addrs("10.122.0.2")},
		{Name: "minosd-nd14-controlplane-2", InternalIPs: addrs("10.122.0.3")},
		{Name: "minosd-nd14-controlplane-3", InternalIPs: addrs("10.122.0.4")},
		{Name: "minosd-nd14-worker-1", InternalIPs: addrs("10.122.0.5")},
	}}
	return src, nodes
}

func roles(ms []Member) (cp, wk int) {
	for _, m := range ms {
		if m.ControlPlane {
			cp++
		} else {
			wk++
		}
	}
	return
}

func TestWithoutDiscoveryEveryMachineIsListed(t *testing.T) {
	src, nodes := nd14()
	ms, err := listMachines(context.Background(), src, nodes)
	if err != nil {
		t.Fatal(err)
	}
	if cp, wk := roles(ms); cp != 3 || wk != 2 {
		t.Fatalf("listed %d control planes and %d workers, want 3 and 2: %+v", cp, wk, ms)
	}
	for i, want := range []string{"minosd-nd14-controlplane-1", "minosd-nd14-controlplane-2", "minosd-nd14-controlplane-3", "minosd-nd14-worker-1", "minosd-nd14-worker-2"} {
		m := ms[i]
		if m.ID != want || m.Hostname != want {
			t.Errorf("machine %d is %q, want %q", i, m.ID, want)
		}
		wantType := MachineTypeWorker
		if m.ControlPlane {
			wantType = MachineTypeControlPlane
		}
		if m.MachineType != wantType || len(m.Addresses) != 1 {
			t.Errorf("machine %s: type %q, addresses %v", m.ID, m.MachineType, m.Addresses)
		}
	}
}

// Talos 1.13 with discovery on and both registries off publishes the
// machine's own Member alone: a non-empty list that is not the cluster.
func TestTheMachinesOwnMemberAloneIsNotTheCluster(t *testing.T) {
	src, nodes := nd14()
	src.members = []Member{{ID: "minosd-nd14-controlplane-1", ControlPlane: true, Addresses: addrs("10.122.0.2")}}
	ms, err := listMachines(context.Background(), src, nodes)
	if err != nil {
		t.Fatal(err)
	}
	if len(ms) != 5 {
		t.Fatalf("listed %d machines, want the five of the Nodes", len(ms))
	}
}

func TestMembersThatNameEveryMachineStand(t *testing.T) {
	src, nodes := nd14()
	src.members = []Member{
		{ID: "a", ControlPlane: true, Addresses: addrs("10.122.0.2")},
		{ID: "b", ControlPlane: true, Addresses: addrs("10.122.0.3", "192.168.1.3")},
		{ID: "c", ControlPlane: true, Addresses: addrs("10.122.0.4")},
		{ID: "minosd-nd14-worker-1", Addresses: addrs("192.168.1.5")},
		{ID: "w2", Addresses: addrs("10.122.0.6")},
	}
	ms, err := listMachines(context.Background(), src, nodes)
	if err != nil || len(ms) != 5 || ms[0].ID != "a" {
		t.Fatalf("members not taken as they are: %v %+v", err, ms)
	}
	if len(src.etcdAsks) != 0 || len(src.typeAsks) != 0 {
		t.Fatalf("etcd (%v) or machines (%v) were asked although discovery names every machine", src.etcdAsks, src.typeAsks)
	}
	// Without the Nodes they stand, said unchecked.
	if ms, err := listMachines(context.Background(), src, nil); !errors.Is(err, ErrNodesUnchecked) || len(ms) != 5 {
		t.Fatalf("without a lister: %v %+v", err, ms)
	}
}

// Talos 1.13 with its registries off, one control plane and two workers:
// the answering machine alone covers the control planes and is not the
// cluster (review finding 2).
func TestOneControlPlanesOwnMemberIsNotTheCluster(t *testing.T) {
	src, nodes := nd14()
	src.cps = addrs("10.122.0.2")
	nodes.list = []KubeNode{nodes.list[0], nodes.list[1], nodes.list[4]}
	src.members = []Member{{ID: "minosd-nd14-controlplane-1", ControlPlane: true, Addresses: addrs("10.122.0.2")}}
	ms, err := listMachines(context.Background(), src, nodes)
	if err != nil {
		t.Fatal(err)
	}
	if cp, wk := roles(ms); cp != 1 || wk != 2 {
		t.Fatalf("listed %d control planes and %d workers, want 1 and 2: %+v", cp, wk, ms)
	}
	// With the API servers' addresses unreadable, the machines are
	// listed from the Nodes as their Talos says, and the list says so.
	src.cerr = errors.New("unreadable")
	ms, err = listMachines(context.Background(), src, nodes)
	if !errors.Is(err, errNoControlPlanes) || errors.Is(err, ErrNoAPIServerAddresses) {
		t.Fatalf("err = %v; want errNoControlPlanes", err)
	}
	if cp, wk := roles(ms); cp != 1 || wk != 2 {
		t.Fatalf("listed %d control planes and %d workers, want 1 and 2: %+v", cp, wk, ms)
	}
	// With no machine that answers, the members are said to be partial.
	src.types = nil
	if ms, err := listMachines(context.Background(), src, nodes); !errors.Is(err, ErrMembersPartial) || len(ms) != 1 {
		t.Fatalf("err = %v, %d members; want ErrMembersPartial with the one member", err, len(ms))
	}
}

// A Node that names a control plane's second address is that control
// plane, whatever its name: the machine says so (review finding 1).
func TestANodeAtAControlPlanesOtherAddressIsAControlPlane(t *testing.T) {
	src, nodes := nd14()
	nodes.list = append(nodes.list, KubeNode{Name: "liar", InternalIPs: addrs("192.168.9.2")})
	src.types["192.168.9.2"] = "controlplane"
	ms, err := listMachines(context.Background(), src, nodes)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range ms {
		if m.ID == "liar" && !m.ControlPlane {
			t.Fatalf("a Node at a control plane's address is listed as a worker: %+v", m)
		}
	}
	// "init" is a control plane.
	src.types["10.122.0.5"] = "init"
	ms, err = listMachines(context.Background(), src, nodes)
	if cp, _ := roles(ms); err != nil || cp != 5 {
		t.Fatalf("listed %d control planes (%v), want 5 (the init machine, the liar and the three)", cp, err)
	}
}

// What a machine says of itself decides, or the list is said to be
// unconfirmed or in conflict, and no engine takes it (review of the fix,
// B1 and S1 to S3).
func TestRolesThatCannotBeConfirmed(t *testing.T) {
	for _, tc := range []struct {
		name string
		set  func(src *fakeSight, nodes *fakeNodes)
		want error
	}{
		{"a machine does not answer", func(src *fakeSight, _ *fakeNodes) { delete(src.types, "10.122.0.6") }, ErrRolesUnconfirmed},
		{"a Node's addresses answer apart", func(src *fakeSight, nodes *fakeNodes) {
			nodes.list[0].InternalIPs = addrs("10.122.0.6", "192.168.9.2")
			src.types["192.168.9.2"] = "controlplane"
		}, ErrRolesConflict},
		{"a control plane by its address says it is a worker", func(src *fakeSight, _ *fakeNodes) { src.types["10.122.0.3"] = "worker" }, ErrRolesConflict},
		{"a machine says something else", func(src *fakeSight, _ *fakeNodes) { src.types["10.122.0.5"] = "unknown" }, ErrRolesConflict},
	} {
		t.Run(tc.name, func(t *testing.T) {
			src, nodes := nd14()
			tc.set(src, nodes)
			ms, err := listMachines(context.Background(), src, nodes)
			if !errors.Is(err, tc.want) || len(ms) != 5 {
				t.Fatalf("err = %v, %d machines; want %v with the five listed", err, len(ms), tc.want)
			}
		})
	}
}

// Members that name every control plane, with the Nodes not listed: for a
// view they stand, said unchecked; no engine takes them (review of the
// fix, B2).
func TestMembersUncheckedByTheNodes(t *testing.T) {
	forbidden := apierrors.NewForbidden(schema.GroupResource{Resource: "nodes"}, "", errors.New("no"))
	for name, nodes := range map[string]NodeLister{
		"no lister": nil,
		"refused":   &fakeNodes{err: forbidden},
		"timed out": &fakeNodes{err: errors.New("the API server did not answer")},
	} {
		t.Run(name, func(t *testing.T) {
			src, _ := nd14()
			src.cps = addrs("10.122.0.2")
			src.members = []Member{{ID: "cp", ControlPlane: true, Addresses: addrs("10.122.0.2")}}
			ms, err := listMachines(context.Background(), src, nodes)
			if !errors.Is(err, ErrNodesUnchecked) || len(ms) != 1 {
				t.Fatalf("err = %v, %d members; want ErrNodesUnchecked with the member", err, len(ms))
			}
		})
	}
}

// A transient failure of the Node list gives no list: the hub keeps its
// last view (review finding 4).
func TestANodeListThatFailsGivesNoList(t *testing.T) {
	src, nodes := nd14()
	nodes.err = errors.New("the API server did not answer")
	ms, err := listMachines(context.Background(), src, nodes)
	if err == nil || errors.Is(err, ErrWorkersUnseen) || ms != nil {
		t.Fatalf("err = %v, %d members; want the error alone", err, len(ms))
	}
}

// A worker that names itself a control plane does not make the members
// cover a control plane it is not.
func TestAMembersOwnWordDoesNotCoverAControlPlane(t *testing.T) {
	src, nodes := nd14()
	src.members = []Member{
		{ID: "a", ControlPlane: true, Addresses: addrs("10.122.0.2")},
		{ID: "b", ControlPlane: true, Addresses: addrs("10.122.0.3")},
		{ID: "w", ControlPlane: false, Addresses: addrs("10.122.0.4")},
	}
	ms, _ := listMachines(context.Background(), src, nodes)
	if len(ms) != 5 || nodes.asks != 1 {
		t.Fatalf("members that miss a control plane were taken: %+v", ms)
	}
}

// A control plane whose API server is down drops out of the API servers'
// addresses; etcd still names it, and it stays a control plane.
func TestEtcdKeepsAControlPlaneWhoseAPIServerIsDown(t *testing.T) {
	src, nodes := nd14()
	src.cps = addrs("10.122.0.2", "10.122.0.3")
	ms, err := listMachines(context.Background(), src, nodes)
	if err != nil {
		t.Fatal(err)
	}
	if cp, wk := roles(ms); cp != 3 || wk != 2 {
		t.Fatalf("listed %d control planes and %d workers, want 3 and 2", cp, wk)
	}
}

// A Node's label is not read: a worker labelled control-plane stays a
// worker (KubeNode carries no labels at all), and the etcd read goes on to
// the next control plane when the first does not answer.
func TestEtcdIsAskedUntilAControlPlaneAnswers(t *testing.T) {
	src, nodes := nd14()
	src.cps = addrs("10.122.0.2", "10.122.0.3")
	src.etcd = map[string][]EtcdMember{"10.122.0.3": src.etcd["10.122.0.2"]}
	ms, _ := listMachines(context.Background(), src, nodes)
	if cp, _ := roles(ms); cp != 3 {
		t.Fatalf("listed %d control planes, want 3 (etcd asked at %v)", cp, src.etcdAsks)
	}
	if len(src.etcdAsks) != 2 {
		t.Fatalf("etcd asked at %v, want both control planes in order", src.etcdAsks)
	}
}

func TestWithoutTheNodesRightOnlyControlPlanesAndSaidSo(t *testing.T) {
	forbidden := apierrors.NewForbidden(schema.GroupResource{Resource: "nodes"}, "", errors.New("no"))
	for name, nodes := range map[string]NodeLister{
		"no lister": nil,
		"refused":   &fakeNodes{err: forbidden},
	} {
		t.Run(name, func(t *testing.T) {
			src, _ := nd14()
			ms, err := listMachines(context.Background(), src, nodes)
			if !errors.Is(err, ErrWorkersUnseen) {
				t.Fatalf("err = %v, want ErrWorkersUnseen", err)
			}
			if cp, wk := roles(ms); cp != 3 || wk != 0 {
				t.Fatalf("listed %d control planes and %d workers, want 3 and 0", cp, wk)
			}
			// What discovery named is kept, and the control plane it
			// misses is added (review finding 3).
			src.members = []Member{
				{ID: "a", ControlPlane: true, Addresses: addrs("10.122.0.2")},
				{ID: "b", ControlPlane: true, Addresses: addrs("10.122.0.3")},
				{ID: "w", Addresses: addrs("10.122.0.5")},
			}
			ms, err = listMachines(context.Background(), src, nodes)
			if !errors.Is(err, ErrWorkersUnseen) {
				t.Fatalf("err = %v, want ErrWorkersUnseen", err)
			}
			if cp, wk := roles(ms); cp != 3 || wk != 1 || ms[2].ID != "w" {
				t.Fatalf("listed %+v, want the three members and the missed control plane", ms)
			}
		})
	}
}

func TestAControlPlaneNoNodeHoldsIsListedByItsAddress(t *testing.T) {
	src, nodes := nd14()
	nodes.list = nodes.list[:3] // controlplane-3 and worker-1 not registered
	ms, err := listMachines(context.Background(), src, nodes)
	if err != nil {
		t.Fatal(err)
	}
	last := ms[len(ms)-1]
	if len(ms) != 4 || last.ID != "" || !last.ControlPlane || last.Addresses[0] != netip.MustParseAddr("10.122.0.4") {
		t.Fatalf("the control plane without a Node: %+v", ms)
	}
}

func TestNoSourceOfControlPlanes(t *testing.T) {
	_, nodes := nd14()
	src := &fakeSight{cerr: errors.New("unreadable")}
	if _, err := listMachines(context.Background(), src, nodes); !errors.Is(err, errNoControlPlanes) {
		t.Fatalf("err = %v, want errNoControlPlanes", err)
	}
	src.members = []Member{{ID: "x", Addresses: addrs("10.0.0.1")}}
	if ms, err := listMachines(context.Background(), src, nil); !errors.Is(err, ErrNodesUnchecked) || len(ms) != 1 {
		t.Fatalf("with discovery's members and nothing to hold them to, they stand unchecked: %v %+v", err, ms)
	}
	asks := nodes.asks
	if ms, err := listMachines(context.Background(), src, nodes); !errors.Is(err, ErrMembersPartial) || len(ms) != 1 {
		t.Fatalf("members that miss Nodes: %v %+v, want ErrMembersPartial", err, ms)
	}
	nodes.asks = asks
	unreadable := errors.New("members unreadable")
	src.members, src.merr = nil, unreadable
	if _, err := listMachines(context.Background(), src, nodes); !errors.Is(err, unreadable) {
		t.Fatalf("err = %v, want the members' own error", err)
	}
}

// Addresses that are no machine's are not control planes.
func TestOnlyDialableAPIServerAddressesCount(t *testing.T) {
	src, nodes := nd14()
	src.cps = append(src.cps, addrs("127.0.0.1", "::")...)
	ms, _ := listMachines(context.Background(), src, nodes)
	if len(ms) != 5 {
		t.Fatalf("listed %d machines, want 5: %+v", len(ms), ms)
	}
}

// The control planes alone, with ErrWorkersUnseen: read, and said to be
// not all as a refused member list.
func TestCollectReadsAPartialListAndSaysSo(t *testing.T) {
	cp := "10.0.0.2"
	f := &fakeTalos{
		members:   []Member{{MachineType: MachineTypeControlPlane, ControlPlane: true, Addresses: addrs(cp)}},
		membersEr: ErrWorkersUnseen,
		versions:  map[string]Version{cp: {Tag: "v1.14.7", OS: "linux", Arch: "amd64"}},
		configs:   map[string][]byte{cp: generatedConfig(t, machine.TypeControlPlane)},
	}
	snap, err := collector(f, testKey(t)).Collect(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if kinds(snap, cp)[KindMember] != 1 {
		t.Errorf("the control plane is not in the snapshot: %v", kinds(snap, cp))
	}
	said := false
	for _, p := range snap.Problems {
		said = said || (p.Machine == "" && p.What == KindMember && p.Code == ProblemDenied)
	}
	if !said {
		t.Errorf("the partial list is not said: %+v", snap.Problems)
	}
}

// Of a Node, its name and its InternalIPs, in order; nothing else.
func TestListKubeNodes(t *testing.T) {
	cs := k8sfake.NewClientset(
		&corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "w-1", Labels: map[string]string{"node-role.kubernetes.io/control-plane": ""}},
			Status: corev1.NodeStatus{Addresses: []corev1.NodeAddress{
				{Type: corev1.NodeHostName, Address: "w-1"},
				{Type: corev1.NodeExternalIP, Address: "203.0.113.5"},
				{Type: corev1.NodeInternalIP, Address: "10.0.0.5"},
				{Type: corev1.NodeInternalIP, Address: "fd00::5"},
				{Type: corev1.NodeInternalIP, Address: "not an address"},
			}}},
		&corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "w-2"}},
	)
	got, err := listKubeNodes(context.Background(), cs)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].Name != "w-1" || len(got[0].InternalIPs) != 2 ||
		got[0].InternalIPs[0] != netip.MustParseAddr("10.0.0.5") || got[0].InternalIPs[1] != netip.MustParseAddr("fd00::5") ||
		got[1].Name != "w-2" || len(got[1].InternalIPs) != 0 {
		t.Fatalf("listed %+v", got)
	}
}

// Discovery's members, unchecked by the Nodes: no problem in the view.
func TestCollectTakesUncheckedMembersWithoutAProblem(t *testing.T) {
	cp := "10.0.0.2"
	f := &fakeTalos{
		members:   []Member{{ID: "cp-1", Hostname: "cp-1", MachineType: MachineTypeControlPlane, ControlPlane: true, Addresses: addrs(cp)}},
		membersEr: errors.Join(ErrNodesUnchecked, errors.New("timed out")),
		versions:  map[string]Version{cp: {Tag: "v1.14.7", OS: "linux", Arch: "amd64"}},
		configs:   map[string][]byte{cp: generatedConfig(t, machine.TypeControlPlane)},
	}
	snap, err := collector(f, testKey(t)).Collect(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range snap.Problems {
		if p.What == KindMember {
			t.Errorf("unchecked members are a problem: %+v", p)
		}
	}
}

// A control plane whose API server listens on an address its Node does not
// give is listed once, with both addresses, when its Talos at the second
// address answers with the same node IP; a list made so is marked listed
// without discovery for the engines.
func TestAControlPlaneOnTwoSubnetsIsMarkedForTheEngines(t *testing.T) {
	src, nodes := nd14()
	src.cps = addrs("10.122.0.3", "10.122.0.4", "10.122.9.2")
	src.etcd = map[string][]EtcdMember{"10.122.0.3": src.etcd["10.122.0.2"]}
	src.types["10.122.9.2"] = "controlplane"
	ms, err := listMachines(context.Background(), src, nodes)
	if err != nil {
		t.Fatal(err)
	}
	if cp, _ := roles(ms); cp != 4 {
		t.Fatalf("listed %d control planes, want 4: %+v", cp, ms)
	}
	// The second address is controlplane-2's own: one machine, one entry.
	src.nodeIPs = map[string][]netip.Addr{"10.122.9.2": addrs("10.122.0.3")}
	ms, err = listMachines(context.Background(), src, nodes)
	if err != nil {
		t.Fatal(err)
	}
	if cp, wk := roles(ms); cp != 3 || wk != 2 {
		t.Fatalf("listed %d control planes and %d workers, want 3 and 2: %+v", cp, wk, ms)
	}
	for _, m := range ms {
		if m.ID == "minosd-nd14-controlplane-2" && len(m.Addresses) != 2 {
			t.Errorf("controlplane-2 does not hold its second address: %+v", m)
		}
	}
	for _, m := range ms {
		if !m.FromNode {
			t.Errorf("%v is not marked as listed without discovery", m.Addresses)
		}
	}
}

// An API server that lists no Node gives no list.
func TestAnEmptyNodeListGivesNoList(t *testing.T) {
	src, _ := nd14()
	ms, err := listMachines(context.Background(), src, &fakeNodes{})
	if !errors.Is(err, errNoNodes) || ms != nil {
		t.Fatalf("err = %v, %+v; want errNoNodes and no list", err, ms)
	}
}

// Members that cover the control planes, with an empty Node list: shown,
// unchecked, never taken by an engine.
func TestAnEmptyNodeListLeavesMembersUnchecked(t *testing.T) {
	src, _ := nd14()
	src.cps = addrs("10.122.0.2")
	src.members = []Member{{ID: "cp", ControlPlane: true, Addresses: addrs("10.122.0.2")}}
	ms, err := listMachines(context.Background(), src, &fakeNodes{})
	if !errors.Is(err, ErrNodesUnchecked) || len(ms) != 1 {
		t.Fatalf("err = %v, %d members; want ErrNodesUnchecked with the member", err, len(ms))
	}
}

// A Node that names an address at which a control plane's Talos answers
// for itself (its second address) is not a fifth control plane: two
// Nodes answered by one machine are a conflict, and no engine takes it.
func TestOneMachineIsOneEntry(t *testing.T) {
	src, nodes := nd14()
	nodes.list = append(nodes.list, KubeNode{Name: "ghost", InternalIPs: addrs("10.122.9.2")})
	src.types["10.122.9.2"] = "controlplane"
	src.nodeIPs = map[string][]netip.Addr{"10.122.9.2": addrs("10.122.0.3")}
	ms, err := listMachines(context.Background(), src, nodes)
	if !errors.Is(err, ErrRolesConflict) {
		cp, wk := roles(ms)
		t.Fatalf("err = %v with %d control planes and %d workers; want ErrRolesConflict", err, cp, wk)
	}
}

// A machine whose node IP cannot be read, or is none, cannot be told from
// another: the list is not confirmed.
func TestAMachineWithoutANodeIPIsUnconfirmed(t *testing.T) {
	for name, set := range map[string]func(*fakeSight){
		"read fails": func(f *fakeSight) { f.nodeIPFails = map[string]bool{"10.122.0.2": true} },
		"none":       func(f *fakeSight) { f.nodeIPs = map[string][]netip.Addr{"10.122.0.2": nil} },
	} {
		src, nodes := nd14()
		set(src)
		if _, err := listMachines(context.Background(), src, nodes); !errors.Is(err, ErrRolesUnconfirmed) {
			t.Errorf("%s: err = %v, want ErrRolesUnconfirmed", name, err)
		}
	}
}

// A Node whose two addresses are answered by two machines of one type is
// a conflict, though both say the same type.
func TestANodeAnsweredByTwoMachinesIsAConflict(t *testing.T) {
	src, nodes := nd14()
	nodes.list = append(nodes.list, KubeNode{Name: "w3", InternalIPs: addrs("10.122.9.5", "10.122.9.6")})
	src.types["10.122.9.5"], src.types["10.122.9.6"] = "worker", "worker"
	if _, err := listMachines(context.Background(), src, nodes); !errors.Is(err, ErrRolesConflict) {
		t.Errorf("err = %v, want ErrRolesConflict", err)
	}
}

// Only an address that names a machine on a network is asked: at a
// loopback or link-local address any machine answers for itself.
func TestANodesLoopbackAddressIsNeverAsked(t *testing.T) {
	for _, a := range []string{"127.0.0.1", "169.254.3.4", "::1"} {
		src, nodes := nd14()
		nodes.list = append(nodes.list, KubeNode{Name: "lo", InternalIPs: addrs(a)})
		src.types[a] = "controlplane"
		ms, err := listMachines(context.Background(), src, nodes)
		if cp, _ := roles(ms); cp != 3 || !errors.Is(err, ErrRolesUnconfirmed) {
			t.Errorf("%s: %d control planes, err = %v; want 3 and ErrRolesUnconfirmed", a, cp, err)
		}
		for _, asked := range src.typeAsks {
			if asked == a {
				t.Errorf("%s was asked", a)
			}
		}
	}
}

// notFound is the COSI client's answer for a resource Talos does not hold.
type notFound struct{}

func (notFound) Error() string {
	return "resource Endpoints.kubernetes.talos.dev kube-apiserver not found"
}
func (notFound) NotFoundError() {}

// The author's cluster after a Talos upgrade (2026-12-19): discovery off,
// and the control planes' Talos never filled the API servers' addresses,
// because the cluster endpoint resolved where nothing answered. The
// machines are listed from the Nodes, each control plane confirmed by its
// own type read through Talos; the list says how it was made, so that no
// engine takes it.
func TestWithoutTheAPIServersAddressesTalosTellsTheControlPlanes(t *testing.T) {
	for name, set := range map[string]func(*fakeSight){
		"the resource is missing": func(s *fakeSight) { s.cps, s.cerr = nil, notFound{} },
		"the resource names none": func(s *fakeSight) { s.cps = nil },
		"it names none to dial":   func(s *fakeSight) { s.cps = addrs("127.0.0.1") },
	} {
		t.Run(name, func(t *testing.T) {
			src, nodes := nd14()
			set(src)
			ms, err := listMachines(context.Background(), src, nodes)
			if !errors.Is(err, ErrNoAPIServerAddresses) || errors.Is(err, ErrRolesConflict) || errors.Is(err, ErrRolesUnconfirmed) {
				t.Fatalf("err = %v, want ErrNoAPIServerAddresses alone", err)
			}
			if cp, wk := roles(ms); cp != 3 || wk != 2 {
				t.Fatalf("listed %d control planes and %d workers, want 3 and 2: %+v", cp, wk, ms)
			}
			for _, m := range ms {
				if !m.FromNode || len(m.Addresses) != 1 {
					t.Errorf("machine %+v is not marked as listed from its Node", m)
				}
			}
		})
	}
}

// A Node's name is the kubelet's word: a worker that names itself as a
// control plane stays a worker, and one that etcd names and whose machine
// says it is a worker is a conflict.
func TestWithoutTheAPIServersAddressesANodesNameMakesNoControlPlane(t *testing.T) {
	src, nodes := nd14()
	src.cps, src.cerr = nil, notFound{}
	nodes.list = append(nodes.list, KubeNode{Name: "controlplane-4", InternalIPs: addrs("10.122.0.9")})
	src.types["10.122.0.9"] = "worker"
	ms, err := listMachines(context.Background(), src, nodes)
	if err == nil || errors.Is(err, ErrRolesConflict) {
		t.Fatalf("err = %v, want ErrNoAPIServerAddresses without a conflict", err)
	}
	if cp, wk := roles(ms); cp != 3 || wk != 3 {
		t.Fatalf("listed %d control planes and %d workers, want 3 and 3: %+v", cp, wk, ms)
	}
	src.etcd["10.122.0.2"] = append(src.etcd["10.122.0.2"], EtcdMember{ID: 4, Hostname: "controlplane-4"})
	if _, err := listMachines(context.Background(), src, nodes); !errors.Is(err, ErrRolesConflict) {
		t.Fatalf("etcd names a machine that says it is a worker: err = %v, want ErrRolesConflict", err)
	}
	// A Node that names a control plane's address is a conflict, not a
	// second control plane.
	src, nodes = nd14()
	src.cps, src.cerr = nil, notFound{}
	nodes.list = append(nodes.list, KubeNode{Name: "liar", InternalIPs: addrs("10.122.0.2")})
	if _, err := listMachines(context.Background(), src, nodes); !errors.Is(err, ErrRolesConflict) {
		t.Fatalf("two Nodes at one address: err = %v, want ErrRolesConflict", err)
	}
}

// With no machine that says it is a control plane there is no list, and
// the failure says why in words: what discovery, the API servers'
// addresses and the Nodes gave.
func TestWhyNoMachineIsListed(t *testing.T) {
	forbidden := apierrors.NewForbidden(schema.GroupResource{Resource: "nodes"}, "", errors.New("no"))
	for name, c := range map[string]struct {
		set   func(*fakeSight, *fakeNodes) NodeLister
		want  SightFailure
		noAPI bool
	}{
		"no machine answers": {
			set: func(s *fakeSight, n *fakeNodes) NodeLister {
				s.cps, s.cerr, s.types = nil, notFound{}, nil
				return n
			},
			want:  SightFailure{Discovery: "none", APIServers: "missing", Nodes: "listed", Roles: "unconfirmed"},
			noAPI: true,
		},
		"every machine says it is a worker": {
			set: func(s *fakeSight, n *fakeNodes) NodeLister {
				s.cps = nil
				for a := range s.types {
					s.types[a] = "worker"
				}
				return n
			},
			want:  SightFailure{Discovery: "none", APIServers: "missing", Nodes: "listed", Roles: "noneSaid"},
			noAPI: true,
		},
		"no machine says a type Talos knows": {
			set: func(s *fakeSight, n *fakeNodes) NodeLister {
				s.cps = nil
				for a := range s.types {
					s.types[a] = "unknown"
				}
				return n
			},
			want:  SightFailure{Discovery: "none", APIServers: "missing", Nodes: "listed", Roles: "conflict"},
			noAPI: true,
		},
		"the Nodes are refused": {
			set: func(s *fakeSight, n *fakeNodes) NodeLister {
				s.cps, s.cerr = nil, notFound{}
				n.err = forbidden
				return n
			},
			want:  SightFailure{Discovery: "none", APIServers: "missing", Nodes: "forbidden"},
			noAPI: true,
		},
		"no right to the Nodes": {
			set: func(s *fakeSight, _ *fakeNodes) NodeLister {
				s.cps, s.cerr = nil, notFound{}
				return nil
			},
			want:  SightFailure{Discovery: "none", APIServers: "missing", Nodes: "forbidden"},
			noAPI: true,
		},
		"Talos times out": {
			set: func(s *fakeSight, n *fakeNodes) NodeLister {
				s.cps, s.cerr, s.merr = nil, context.DeadlineExceeded, nil
				n.err = errors.New("the API server did not answer")
				return n
			},
			want: SightFailure{Discovery: "none", APIServers: "timeout", Nodes: "unreadable"},
		},
		"the Node list fails": {
			set: func(s *fakeSight, n *fakeNodes) NodeLister {
				n.err = context.DeadlineExceeded
				return n
			},
			want: SightFailure{Discovery: "none", APIServers: "listed", Nodes: "timeout"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			src, nodes := nd14()
			lister := c.set(src, nodes)
			ms, err := listMachines(context.Background(), src, lister)
			var f *SightFailure
			if ms != nil || !errors.As(err, &f) {
				t.Fatalf("%d members, err = %v; want no list and a SightFailure", len(ms), err)
			}
			if f.Discovery != c.want.Discovery || f.APIServers != c.want.APIServers || f.Nodes != c.want.Nodes || f.Roles != c.want.Roles {
				t.Errorf("failure %+v, want %+v", *f, c.want)
			}
			if errors.Is(err, ErrNoAPIServerAddresses) != c.noAPI {
				t.Errorf("ErrNoAPIServerAddresses: %v, want %v", errors.Is(err, ErrNoAPIServerAddresses), c.noAPI)
			}
			if strings.Contains(err.Error(), "not found") || strings.Contains(err.Error(), "did not answer") {
				t.Errorf("the failure's text carries a source's own text: %q", err.Error())
			}
		})
	}
}

// A pass whose list was made without the API servers' addresses reads the
// machines and says that the list is not whole; a pass that lists nothing
// keeps why for the hub.
// A list that misses machines says so by its own code, alone or with the
// API servers' addresses missing; one whose machine did not say what it is
// is whole, and does not.
func TestCollectSaysAListThatMissesMachines(t *testing.T) {
	cp := "10.0.0.2"
	for name, c := range map[string]struct {
		err  error
		want []string
	}{
		"misses machines":                {ErrMembersPartial, []string{ProblemMembersPartial}},
		"and the addresses":              {errors.Join(ErrMembersPartial, ErrNoAPIServerAddresses), []string{ProblemNoAPIServerAddresses, ProblemMembersPartial}},
		"a machine without a role":       {ErrRolesUnconfirmed, []string{ProblemRead}},
		"the addresses, and such a role": {errors.Join(ErrRolesUnconfirmed, ErrNoAPIServerAddresses), []string{ProblemNoAPIServerAddresses, ProblemRead}},
	} {
		f := &fakeTalos{
			members:   []Member{{ID: "cp", MachineType: MachineTypeControlPlane, ControlPlane: true, Addresses: addrs(cp)}},
			membersEr: c.err,
			versions:  map[string]Version{cp: {Tag: "v1.14.7", OS: "linux", Arch: "amd64"}},
			configs:   map[string][]byte{cp: generatedConfig(t, machine.TypeControlPlane)},
		}
		snap, err := collector(f, testKey(t)).Collect(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		said := func(s Snapshot) (out []string) {
			for _, p := range s.Problems {
				if p.Machine == "" && p.What == KindMember {
					out = append(out, p.Code)
				}
			}
			return out
		}
		if got := said(snap); !slices.Equal(got, c.want) {
			t.Errorf("%s: said %v, want %v", name, got, c.want)
		}
		if got := said(WithoutMembersPartialProblem(snap)); slices.Contains(got, ProblemMembersPartial) || len(got) != len(c.want) {
			t.Errorf("%s: an older hub is told %v", name, got)
		}
	}
}

func TestCollectWithoutTheAPIServersAddresses(t *testing.T) {
	cp, wk := "10.0.0.2", "10.0.0.5"
	f := &fakeTalos{
		members: []Member{
			{ID: "cp", MachineType: MachineTypeControlPlane, ControlPlane: true, Addresses: addrs(cp), FromNode: true},
			{ID: "wk", MachineType: MachineTypeWorker, Addresses: addrs(wk), FromNode: true},
		},
		membersEr: ErrNoAPIServerAddresses,
		versions:  map[string]Version{cp: {Tag: "v1.14.7", OS: "linux", Arch: "amd64"}, wk: {Tag: "v1.14.7", OS: "linux", Arch: "amd64"}},
		configs:   map[string][]byte{cp: generatedConfig(t, machine.TypeControlPlane), wk: generatedConfig(t, machine.TypeWorker)},
	}
	snap, err := collector(f, testKey(t)).Collect(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if kinds(snap, cp)[KindMember] != 1 || kinds(snap, wk)[KindMember] != 1 {
		t.Errorf("the machines are not in the snapshot")
	}
	said := false
	for _, p := range snap.Problems {
		said = said || (p.Machine == "" && p.What == KindMember && p.Code == ProblemNoAPIServerAddresses)
	}
	if !said {
		t.Errorf("the list made without the API servers' addresses is not said by its code: %+v", snap.Problems)
	}
	if old := WithoutAPIServerAddressesProblem(snap); len(old.Problems) != len(snap.Problems) || old.Problems[0].Code != ProblemRead || snap.Problems[0].Code != ProblemNoAPIServerAddresses {
		t.Errorf("for an older hub the code is not told as read-failed: %+v, %+v", old.Problems, snap.Problems)
	}

	f.members, f.membersEr = nil, &SightFailure{Discovery: "none", APIServers: "missing", Nodes: "forbidden"}
	_, err = collector(f, testKey(t)).Collect(context.Background())
	if !errors.Is(err, ErrNoMachines) || !errors.Is(err, ErrNoAPIServerAddresses) {
		t.Fatalf("err = %v, want ErrNoMachines that keeps ErrNoAPIServerAddresses", err)
	}
	if !strings.Contains(err.Error(), "API servers' addresses missing") {
		t.Errorf("the error does not say why: %q", err.Error())
	}
}

// The state of the API servers' addresses a listing found.
func TestTheListingSaysWhatItFoundOfTheAddresses(t *testing.T) {
	for name, c := range map[string]struct {
		set  func(*fakeSight)
		want int
	}{
		"held":       {func(*fakeSight) {}, addrsHeld},
		"missing":    {func(s *fakeSight) { s.cps, s.cerr = nil, notFound{} }, addrsMissing},
		"empty":      {func(s *fakeSight) { s.cps = nil }, addrsMissing},
		"unreadable": {func(s *fakeSight) { s.cps, s.cerr = nil, errors.New("no answer") }, addrsUnknown},
	} {
		src, nodes := nd14()
		c.set(src)
		if _, got, _ := listMachinesSaying(context.Background(), src, nodes); got != c.want {
			t.Errorf("%s: state %d, want %d", name, got, c.want)
		}
	}
}

// saying is a reader that says the state of the addresses its Members found.
type saying struct {
	*fakeTalos
	addrs int
}

func (s saying) apiServerAddrs() int { return s.addrs }

// Each line the collector logs of the API servers' addresses is true when
// it is said: the list made without them is refused, discovery's members
// used without them are not said to be refused, and "again" comes only
// when Talos holds them again.
func TestTheLogSaysWhatTheAddressesAre(t *testing.T) {
	var buf strings.Builder
	c := &Collector{Log: slog.New(slog.NewTextHandler(&buf, nil))}
	said := func() string { s := buf.String(); buf.Reset(); return s }
	f := &fakeTalos{}
	c.sayAPIServers(saying{f, addrsMissing}, 2, ErrNoAPIServerAddresses)
	if s := said(); !strings.Contains(s, "level=WARN") || !strings.Contains(s, "apply and upgrade refuse the list") {
		t.Errorf("a list made without the addresses: %q", s)
	}
	c.sayAPIServers(saying{f, addrsMissing}, 2, nil)
	if s := said(); !strings.Contains(s, "level=WARN") || !strings.Contains(s, "discovery's members name every machine and are used") || strings.Contains(s, "again") || strings.Contains(s, "refuse") {
		t.Errorf("discovery's members used while the addresses are missing: %q", s)
	}
	c.sayAPIServers(saying{f, addrsMissing}, 2, nil)
	c.sayAPIServers(saying{f, addrsUnknown}, 2, errors.New("x"))
	if s := said(); s != "" {
		t.Errorf("no change, or a state not known, logged: %q", s)
	}
	c.sayAPIServers(saying{f, addrsHeld}, 2, nil)
	if s := said(); !strings.Contains(s, "level=INFO") || !strings.Contains(s, "holds the API servers' addresses again") {
		t.Errorf("the addresses held again: %q", s)
	}
	c.sayAPIServers(saying{f, addrsHeld}, 2, nil)
	if s := said(); s != "" {
		t.Errorf("held twice logged: %q", s)
	}
	// No machine listed: nothing is said to be listed or refused.
	c.sayAPIServers(saying{f, addrsMissing}, 0, &SightFailure{APIServers: "missing"})
	if s := said(); !strings.Contains(s, "no machine is listed") || strings.Contains(s, "refuse") || strings.Contains(s, "are used") {
		t.Errorf("nothing listed: %q", s)
	}
	// Discovery's members that the Nodes could not check: refused.
	c.sayAPIServers(saying{f, addrsMissing}, 2, ErrNodesUnchecked)
	if s := said(); !strings.Contains(s, "apply and upgrade refuse the list") || strings.Contains(s, "name every machine") {
		t.Errorf("discovery's members unchecked: %q", s)
	}
	c.sayAPIServers(saying{f, addrsHeld}, 2, nil)
	if s := said(); !strings.Contains(s, "again") {
		t.Errorf("held again after a refused list: %q", s)
	}
	c2 := &Collector{Log: slog.New(slog.NewTextHandler(&buf, nil))}
	c2.sayAPIServers(saying{f, addrsHeld}, 2, nil)
	if s := said(); s != "" {
		t.Errorf("held from the start logged: %q", s)
	}
}

// Discovery's member names are full names and its machines have a second
// network. One worker is gone for more than half an hour: discovery forgot
// it, and its Node stays. The others did not change and are shown as they
// were; the gone one is shown by its Node, and the list is still refused by
// the engines. A member that lacks the Node's address is not taken for the
// Node's machine, and one that says another role gives none.
func TestAGoneMachineDoesNotRenameTheOthers(t *testing.T) {
	full := func(id string, cp bool, as ...string) Member {
		m := Member{ID: id, Hostname: id + ".corp.example", MachineType: MachineTypeWorker, ControlPlane: cp, Addresses: addrs(as...)}
		if cp {
			m.MachineType = MachineTypeControlPlane
		}
		return m
	}
	for name, cps := range map[string][]netip.Addr{"the API servers' addresses are held": addrs("10.0.0.1"), "they are not": nil} {
		t.Run(name, func(t *testing.T) {
			src := &fakeSight{
				cps:     cps,
				members: []Member{full("cp1", true, "10.0.0.1", "10.9.0.1"), full("w1", false, "10.0.0.2", "10.9.0.2"), full("w2", false, "10.0.0.3", "10.9.0.3")},
				etcd:    map[string][]EtcdMember{"10.0.0.1": {{ID: 1, Hostname: "cp1"}}},
				types:   map[string]string{"10.0.0.1": "controlplane", "10.0.0.2": "worker"},
			}
			nodes := &fakeNodes{list: []KubeNode{
				{Name: "cp1", InternalIPs: addrs("10.0.0.1")}, {Name: "w1", InternalIPs: addrs("10.0.0.2")}, {Name: "w2", InternalIPs: addrs("10.0.0.3")}}}
			see := func(wantErr error) map[string]string {
				t.Helper()
				ms, err := listMachines(context.Background(), src, nodes)
				if !errors.Is(err, wantErr) || (wantErr == nil) != (err == nil) {
					t.Fatalf("err = %v, want %v", err, wantErr)
				}
				out := map[string]string{}
				for _, m := range ms {
					out[m.ID] = fmt.Sprintf("%s %v controlPlane=%v", m.Hostname, m.Addresses, m.ControlPlane)
				}
				return out
			}
			before := see(nil)
			src.members = src.members[:2]
			after := see(ErrRolesUnconfirmed)
			before["w2"] = "w2 [10.0.0.3] controlPlane=false"
			if !reflect.DeepEqual(after, before) {
				t.Errorf("after w2 went the machines are\n%v\nwant\n%v", after, before)
			}

			// The gone machine is back and discovery lacks it still: a list
			// the engines take holds only what the Nodes give.
			if cps != nil {
				src.types["10.0.0.3"] = "worker"
				for id, got := range see(nil) {
					if want := map[string]string{"cp1": "cp1 [10.0.0.1] controlPlane=true", "w1": "w1 [10.0.0.2] controlPlane=false", "w2": "w2 [10.0.0.3] controlPlane=false"}[id]; got != want {
						t.Errorf("in a list the engines take, %s, want %s", got, want)
					}
				}
				delete(src.types, "10.0.0.3")
			}

			src.members = []Member{full("cp1", true, "10.0.0.1", "10.9.0.1"), full("w1", true, "10.9.0.2")}
			if got := see(ErrRolesUnconfirmed)["w1"]; got != "w1 [10.0.0.2] controlPlane=false" {
				t.Errorf("a member without its Node's address is taken for its machine: %s", got)
			}
			src.members[1] = full("w1", true, "10.0.0.2", "10.9.0.2")
			if got := see(ErrRolesUnconfirmed)["w1"]; got != "w1.corp.example [10.0.0.2 10.9.0.2] controlPlane=false" {
				t.Errorf("a member's own word gave its machine a role: %s", got)
			}
		})
	}
}
