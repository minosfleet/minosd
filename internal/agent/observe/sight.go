package observe

import (
	"context"
	"errors"
	"net/netip"
	"slices"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
)

// How the agent lists a cluster's machines.
//
// Talos's cluster discovery (the Member resources) is the first source:
// it names every machine, workers included. A cluster may run without
// it: an owner switches it off, an air-gapped site never had it. Talos
// 1.14 then publishes no Member at all, not even the machine's own, and
// 1.13 may publish the machine's own alone. With no other source the
// agent would list nothing and see no machine.
//
// So the members are taken only when they name every control plane that
// the API servers' own addresses name (Endpoints.kubernetes.talos.dev
// `kube-apiserver`, which Talos fills from Kubernetes) and, where the
// Nodes can be listed, every Node. Otherwise the machines are listed
// without discovery:
//
//   - a control plane is an address of that resource, or a Node whose
//     name is an etcd member's, as a control plane lists them, or a Node
//     whose machine says it is one (its MachineType, read through Talos at
//     the Node's address); never by a Node's label, and never by a
//     Member's own word;
//   - every other Node of Kubernetes is a worker, at its InternalIP;
//   - a control plane address that no Node holds is listed by its address.
//
// Without the right to list Nodes (an agent attached before the right
// existed, or an owner who took it away) discovery's members are kept,
// every control plane they miss is added by its address, and the list
// comes with ErrWorkersUnseen: a partial list is never handed out as the
// whole. A Node list that failed otherwise gives no list at all: the pass
// sends nothing and the hub keeps its last view.

// KubeNode is what the agent reads of a Kubernetes Node: its name and its
// InternalIP addresses, in the order the Node lists them. Nothing else of
// the Node is kept.
type KubeNode struct {
	Name        string
	InternalIPs []netip.Addr
}

// NodeLister lists the cluster's Kubernetes Nodes.
type NodeLister interface {
	ListNodes(ctx context.Context) ([]KubeNode, error)
}

// ErrWorkersUnseen says that the machines were listed without Talos
// discovery and without the Kubernetes Nodes: the list holds the control
// planes alone. The members that come with it are true but not all.
var ErrWorkersUnseen = errors.New("observe: Talos discovery names no machine and the Kubernetes Nodes cannot be listed: only the control planes are seen")

// errNoControlPlanes says that neither discovery nor the API servers'
// addresses name a control plane: the Nodes alone cannot tell control
// planes from workers.
var errNoControlPlanes = errors.New("observe: Talos discovery names no machine and the API servers' addresses cannot be read")

// ErrMembersPartial says that discovery's members do not name every Node,
// and that the control planes cannot be told without them: the members
// that come with it are true but not all.
var ErrMembersPartial = errors.New("observe: Talos discovery does not name every Node, and the API servers' addresses cannot be read")

// sightSource is what listing the machines reads through Talos.
type sightSource interface {
	// discoveryMembers lists Talos's Member resources.
	discoveryMembers(ctx context.Context) ([]Member, error)
	APIServerAddresses(ctx context.Context) ([]netip.Addr, error)
	EtcdMembers(ctx context.Context, node string) ([]EtcdMember, error)
	// machineType reads the machine's own type at node, in Talos's words
	// (MachineTypes.config.talos.dev): "controlplane", "init" or "worker".
	machineType(ctx context.Context, node string) (string, error)
}

// MachineTypeControlPlane and MachineTypeWorker are the machine types of
// members listed without discovery, in Talos's own words.
const (
	MachineTypeControlPlane = "controlplane"
	MachineTypeWorker       = "worker"
)

// errNoLister is the Node list's error when the process has no lister.
var errNoLister = errors.New("observe: no lister of Nodes")

// listMachines lists the cluster's machines as the comment above says.
func listMachines(ctx context.Context, src sightSource, nodes NodeLister) ([]Member, error) {
	members, merr := src.discoveryMembers(ctx)
	cpAddrs, cerr := src.APIServerAddresses(ctx)
	var cps []netip.Addr
	if cerr == nil {
		for _, a := range cpAddrs {
			if a = a.Unmap(); dialable(a) {
				cps = append(cps, a)
			}
		}
		slices.SortFunc(cps, netip.Addr.Compare)
		cps = slices.Compact(cps)
	}
	var kube []KubeNode
	kerr := errNoLister
	if nodes != nil {
		kube, kerr = nodes.ListNodes(ctx)
	}
	// Not allowed to list them: no other answer will come.
	unseen := kerr != nil && (nodes == nil || apierrors.IsForbidden(kerr))
	haveMembers := merr == nil && len(members) > 0

	if haveMembers && membersCover(members, cps) && (kerr != nil || membersHoldNodes(members, kube)) {
		return members, nil
	}
	if len(cps) == 0 {
		// Nothing tells a control plane but discovery.
		switch {
		case haveMembers && kerr == nil:
			// It misses Nodes: what it names, said to be not all.
			return members, ErrMembersPartial
		case haveMembers:
			return members, nil
		case merr != nil:
			return nil, merr
		}
		return nil, errNoControlPlanes
	}
	if kerr != nil {
		if !unseen {
			return nil, kerr
		}
		var out []Member
		if merr == nil {
			out = append(out, members...)
		}
		for _, a := range cps {
			if !membersCover(out, []netip.Addr{a}) {
				out = append(out, Member{MachineType: MachineTypeControlPlane, Addresses: []netip.Addr{a}, ControlPlane: true})
			}
		}
		return out, ErrWorkersUnseen
	}
	out := fromNodes(kube, cps, etcdHostnames(ctx, src, cps))
	confirmRoles(ctx, src, out)
	return out, nil
}

// membersCover says whether the members name every control plane address:
// each is an address of a member that is a control plane. With no address
// to hold them to, any member list covers.
func membersCover(members []Member, cps []netip.Addr) bool {
	if len(members) == 0 {
		return false
	}
	have := map[netip.Addr]bool{}
	for _, m := range members {
		if !m.ControlPlane {
			continue
		}
		for _, a := range m.Addresses {
			have[a.Unmap()] = true
		}
	}
	for _, a := range cps {
		if !have[a] {
			return false
		}
	}
	return true
}

// membersHoldNodes says whether every Node is a member: by its name, or
// by one of its internal addresses. Talos 1.13 with its registries off
// publishes the answering machine alone, which covers a cluster of one
// control plane and is not the cluster when it has workers.
func membersHoldNodes(members []Member, kube []KubeNode) bool {
	ids, addrs := map[string]bool{}, map[netip.Addr]bool{}
	for _, m := range members {
		ids[m.ID] = true
		for _, a := range m.Addresses {
			addrs[a.Unmap()] = true
		}
	}
	for _, n := range kube {
		held := ids[n.Name]
		for _, a := range n.InternalIPs {
			held = held || addrs[a.Unmap()]
		}
		if !held {
			return false
		}
	}
	return true
}

// confirmRoles asks each machine listed from a Node what it is, at the
// Node's first address: a Node is written by its kubelet, which may name
// any address, a control plane's included. A machine that says it is a
// control plane is one, whatever the Node says; one that cannot be asked
// keeps what the API servers and etcd made it.
func confirmRoles(ctx context.Context, src sightSource, out []Member) {
	for i := range out {
		m := &out[i]
		if m.ID == "" || len(m.Addresses) == 0 || m.ControlPlane {
			continue
		}
		t, err := src.machineType(ctx, m.Addresses[0].String())
		if err != nil {
			continue
		}
		if t == MachineTypeControlPlane || t == "init" {
			m.ControlPlane, m.MachineType = true, MachineTypeControlPlane
		}
	}
}

// etcdHostnames reads the etcd members' names from the first control
// plane that answers. An etcd member that has not started yet has no
// name and names nothing.
func etcdHostnames(ctx context.Context, src sightSource, cps []netip.Addr) map[string]bool {
	for _, a := range cps {
		list, err := src.EtcdMembers(ctx, a.String())
		if err != nil {
			continue
		}
		names := map[string]bool{}
		for _, m := range list {
			if m.Hostname != "" {
				names[m.Hostname] = true
			}
		}
		return names
	}
	return nil
}

// fromNodes lists the machines from the Nodes: a Node at a control plane
// address, or named as an etcd member, is a control plane; every other
// Node is a worker. Control plane addresses that no Node holds follow,
// by their addresses alone. Sorted by name, then by address.
func fromNodes(list []KubeNode, cps []netip.Addr, etcdNames map[string]bool) []Member {
	isCP := map[netip.Addr]bool{}
	for _, a := range cps {
		isCP[a] = true
	}
	held := map[netip.Addr]bool{}
	var out []Member
	for _, n := range list {
		m := Member{ID: n.Name, Hostname: n.Name, MachineType: MachineTypeWorker}
		for _, a := range n.InternalIPs {
			a = a.Unmap()
			if !sendable(a) {
				continue
			}
			m.Addresses = append(m.Addresses, a)
			if isCP[a] {
				m.ControlPlane = true
				held[a] = true
			}
		}
		if etcdNames[n.Name] {
			m.ControlPlane = true
		}
		if m.ControlPlane {
			m.MachineType = MachineTypeControlPlane
		}
		out = append(out, m)
	}
	slices.SortStableFunc(out, func(a, b Member) int { return strings.Compare(a.ID, b.ID) })
	for _, a := range cps {
		if !held[a] {
			out = append(out, Member{MachineType: MachineTypeControlPlane, Addresses: []netip.Addr{a}, ControlPlane: true})
		}
	}
	return out
}
