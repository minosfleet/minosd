package observe

import (
	"context"
	"errors"
	"net/netip"
	"slices"
	"strings"
	"sync"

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
//     whose machine says it is one; never by a Node's label, and never by
//     a Member's own word;
//   - every other Node of Kubernetes is a worker, at its InternalIPs;
//   - a control plane address that no Node holds is listed by its address;
//   - each machine so listed is asked its MachineType through Talos at
//     every address it was listed with. An address that does not answer
//     gives ErrRolesUnconfirmed; answers that differ, or a worker's answer
//     from a control plane, give ErrRolesConflict. The list is then shown
//     and never taken by an engine.
//
// Discovery's members that name every control plane while the Nodes
// cannot be listed are kept and come with ErrNodesUnchecked. Without the
// right to list Nodes (an agent attached before the right existed, or an
// owner who took it away) and members that miss a control plane, the
// control planes they miss are added by their address and the list comes
// with ErrWorkersUnseen: a partial list is never handed out as the whole.
// A Node list that failed otherwise, or came back empty, gives no list at
// all: the pass sends nothing and the hub keeps its last view. Apply and
// upgrade refuse every list that comes with an error.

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

// ErrNodesUnchecked says that discovery's members name every control
// plane and that the Nodes could not be listed to check that they name
// every worker too. The members stand for a view, as they did before the
// Nodes were read; an apply or an upgrade refuses them.
var ErrNodesUnchecked = errors.New("observe: the Nodes could not be listed to check Talos discovery's members")

// ErrRolesUnconfirmed says that a machine listed from a Node did not say
// at each of its addresses what it is; ErrRolesConflict, that what it said
// contradicts its place in the list or itself. The list stands for a view;
// an apply or an upgrade refuses it.
var (
	ErrRolesUnconfirmed = errors.New("observe: a machine listed from a Node did not say what it is")
	ErrRolesConflict    = errors.New("observe: a machine listed from a Node says it is other than the API servers and etcd make it")
)

// confirmWidth bounds the machines asked their type at once.
const confirmWidth = 16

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
	// NodeIP reads the kubelet's node IP the machine at node picks: what
	// tells one machine from another when two entries are answered by it.
	NodeIP(ctx context.Context, node string) ([]netip.Addr, error)
}

// MachineTypeControlPlane and MachineTypeWorker are the machine types of
// members listed without discovery, in Talos's own words.
const (
	MachineTypeControlPlane = "controlplane"
	MachineTypeWorker       = "worker"
)

// errNoLister is the Node list's error when the process has no lister.
var errNoLister = errors.New("observe: no lister of Nodes")

// errNoNodes is the Node list's error when the API server lists none.
var errNoNodes = errors.New("observe: the API server lists no Node")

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
		if kerr == nil && len(kube) == 0 {
			// A live API server lists at least the agent's own Node.
			kerr = errNoNodes
		}
	}
	// Not allowed to list them: no other answer will come.
	unseen := kerr != nil && (nodes == nil || apierrors.IsForbidden(kerr))
	haveMembers := merr == nil && len(members) > 0

	if haveMembers && membersCover(members, cps) {
		if kerr != nil {
			return members, errors.Join(ErrNodesUnchecked, kerr)
		}
		if membersHoldNodes(members, kube) {
			return members, nil
		}
	}
	if len(cps) == 0 {
		// Nothing tells a control plane but discovery.
		// Any members cover no address, so those that the Nodes did not
		// confirm are here.
		switch {
		case haveMembers:
			// It misses Nodes: what it names, said to be not all.
			return members, ErrMembersPartial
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
	return confirmRoles(ctx, src, out)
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

// confirmRoles asks each machine listed from a Node what it is, at every
// address the Node gives it: a Node is written by its kubelet, which may
// name any address, a control plane's included. A machine that says it is
// a control plane is one, whatever the Node says. A Node whose addresses
// answer apart, or that the API servers or etcd made a control plane and
// whose machine says it is a worker, is ErrRolesConflict; an address that
// does not answer, or an entry with no address that may be dialled, is
// ErrRolesUnconfirmed. The asks run at once, at most confirmWidth
// together, within ctx.
//
// Each answer also names the machine by the kubelet's node IP it picks:
// one machine is one entry. An entry listed by an API server's address
// alone that the same machine answers as a Node's entry is folded into
// that entry; two Nodes answered by one machine (a Node naming another
// machine's second address, or an address every machine answers for
// itself) are ErrRolesConflict. It returns the entries left.
func confirmRoles(ctx context.Context, src sightSource, out []Member) ([]Member, error) {
	type ask struct {
		member int
		addr   netip.Addr
	}
	var asks []ask
	unconfirmed, conflict := false, false
	for i, m := range out {
		if !m.FromNode {
			continue
		}
		if len(m.Addresses) == 0 {
			// Nothing to ask it at: what it is cannot be told.
			unconfirmed = true
		}
		for _, a := range m.Addresses {
			asks = append(asks, ask{i, a})
		}
	}
	answers := make([]string, len(asks))
	idents := make([]string, len(asks))
	failed := make([]bool, len(asks))
	sem := make(chan struct{}, confirmWidth)
	var wg sync.WaitGroup
	for k, q := range asks {
		wg.Add(1)
		sem <- struct{}{}
		go func() {
			defer wg.Done()
			defer func() { <-sem }()
			t, err := src.machineType(ctx, q.addr.String())
			var ips []netip.Addr
			if err == nil {
				ips, err = src.NodeIP(ctx, q.addr.String())
			}
			answers[k], idents[k], failed[k] = t, identity(ips), err != nil || identity(ips) == ""
		}()
	}
	wg.Wait()
	said := map[int]map[string]bool{}
	who := map[int]map[string]bool{}
	for k, q := range asks {
		if failed[k] {
			unconfirmed = true
			continue
		}
		if who[q.member] == nil {
			who[q.member] = map[string]bool{}
		}
		who[q.member][idents[k]] = true
		t := answers[k]
		if t == "init" {
			t = MachineTypeControlPlane
		}
		if t != MachineTypeControlPlane && t != MachineTypeWorker {
			conflict = true
			continue
		}
		if said[q.member] == nil {
			said[q.member] = map[string]bool{}
		}
		said[q.member][t] = true
	}
	for i, ts := range said {
		m := &out[i]
		switch {
		case len(ts) > 1:
			conflict = true
		case ts[MachineTypeControlPlane]:
			m.ControlPlane, m.MachineType = true, MachineTypeControlPlane
		case m.ControlPlane:
			conflict = true
		}
	}
	// One machine, one entry.
	byMachine := map[string]int{}
	drop := map[int]bool{}
	for i := range out {
		ids := who[i]
		if len(ids) > 1 {
			// Its addresses are answered by two machines.
			conflict = true
			continue
		}
		for id := range ids {
			j, seen := byMachine[id]
			if !seen {
				byMachine[id] = i
				continue
			}
			first, second := &out[j], &out[i]
			switch {
			case second.ID == "" && first.ControlPlane == second.ControlPlane:
				first.Addresses = append(first.Addresses, second.Addresses...)
				drop[i] = true
			case first.ID == "" && first.ControlPlane == second.ControlPlane:
				second.Addresses = append(second.Addresses, first.Addresses...)
				drop[j] = true
				byMachine[id] = i
			default:
				conflict = true
			}
		}
	}
	if len(drop) > 0 {
		kept := out[:0:0]
		for i, m := range out {
			if !drop[i] {
				kept = append(kept, m)
			}
		}
		out = kept
	}
	switch {
	case conflict:
		return out, ErrRolesConflict
	case unconfirmed:
		return out, ErrRolesUnconfirmed
	}
	return out, nil
}

// identity names a machine by the node IPs it picks, sorted; "" for none.
func identity(ips []netip.Addr) string {
	var s []string
	for _, a := range ips {
		if a = a.Unmap(); a.IsValid() {
			s = append(s, a.String())
		}
	}
	slices.Sort(s)
	return strings.Join(slices.Compact(s), ",")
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
		m := Member{ID: n.Name, Hostname: n.Name, MachineType: MachineTypeWorker, FromNode: true}
		for _, a := range n.InternalIPs {
			a = a.Unmap()
			// Only an address that names a machine on a network is asked:
			// a Node may name a loopback or link-local address, where any
			// machine answers for itself.
			if !dialable(a) {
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
			out = append(out, Member{MachineType: MachineTypeControlPlane, Addresses: []netip.Addr{a}, ControlPlane: true, FromNode: true})
		}
	}
	return out
}
