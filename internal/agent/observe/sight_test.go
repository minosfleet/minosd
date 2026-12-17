package observe

import (
	"context"
	"errors"
	"net/netip"
	"testing"
)

type fakeSight struct {
	members  []Member
	merr     error
	cps      []netip.Addr
	cerr     error
	etcd     map[string][]EtcdMember // by the node asked
	etcdAsks []string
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

func TestMembersThatNameEveryControlPlaneStand(t *testing.T) {
	src, nodes := nd14()
	src.members = []Member{
		{ID: "a", ControlPlane: true, Addresses: addrs("10.122.0.2")},
		{ID: "b", ControlPlane: true, Addresses: addrs("10.122.0.3", "192.168.1.3")},
		{ID: "c", ControlPlane: true, Addresses: addrs("10.122.0.4")},
		{ID: "w", Addresses: addrs("10.122.0.5")},
	}
	ms, err := listMachines(context.Background(), src, nodes)
	if err != nil || len(ms) != 4 || ms[0].ID != "a" {
		t.Fatalf("members not taken as they are: %v %+v", err, ms)
	}
	if nodes.asks != 0 || len(src.etcdAsks) != 0 {
		t.Fatalf("the Nodes (%d) or etcd (%v) were asked although discovery names every control plane", nodes.asks, src.etcdAsks)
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
	for name, nodes := range map[string]NodeLister{
		"no lister": nil,
		"refused":   &fakeNodes{err: errors.New("nodes is forbidden")},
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
	if ms, err := listMachines(context.Background(), src, nodes); err != nil || len(ms) != 1 {
		t.Fatalf("with discovery's members and nothing to hold them to, they stand: %v %+v", err, ms)
	}
	src.members, src.merr = nil, errors.New("members unreadable")
	if _, err := listMachines(context.Background(), src, nodes); err == nil || err.Error() != "members unreadable" {
		t.Fatalf("err = %v, want the members' own error", err)
	}
	if nodes.asks != 0 {
		t.Fatal("the Nodes were asked with nothing to tell control planes by")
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
